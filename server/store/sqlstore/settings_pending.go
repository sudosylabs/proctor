// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type pendingRow struct {
	ID        string          `db:"id"`
	Category  string          `db:"category"`
	Author    model.UserID    `db:"author_id"`
	State     string          `db:"state"`
	CreatedAt time.Time       `db:"created_at"`
	Failure   string          `db:"failure_code"`
	Value     []byte          `db:"value"`
	Revisions json.RawMessage `db:"expected_revisions"`
	Paths     pq.StringArray  `db:"changed_paths"`
	Notify    bool            `db:"notify_administrators"`
}

const pendingMetadata = "id, category, author_id, state, created_at, failure_code"

func (r pendingRow) metadata() store.PendingSettings {
	return store.PendingSettings{ID: r.ID, Category: r.Category, Author: r.Author, State: r.State, CreatedAt: r.CreatedAt, Failure: r.Failure}
}

// ListPending returns outstanding requests in category order.
func (s SQLSettingsStore) ListPending(ctx context.Context) ([]store.PendingSettings, error) {
	var rows []pendingRow
	if err := s.GetMaster().Select(ctx, &rows, "SELECT "+pendingMetadata+" FROM pending_settings WHERE state = 'pending' ORDER BY category"); err != nil {
		return nil, err
	}
	out := make([]store.PendingSettings, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.metadata())
	}
	return out, nil
}

// PendingDraft reads the stored draft for execution or cancellation.
func (s SQLSettingsStore) PendingDraft(ctx context.Context, id string) (store.PendingSettingsDraft, error) {
	var row pendingRow
	query := "SELECT " + pendingMetadata + ", value, expected_revisions, changed_paths, notify_administrators FROM pending_settings WHERE id = ?"
	err := s.GetMaster().Get(ctx, &row, query, id)
	if errors.Is(err, sql.ErrNoRows) {
		return store.PendingSettingsDraft{}, store.NewErrNotFound("pending_settings", id)
	}
	if err != nil {
		return store.PendingSettingsDraft{}, err
	}
	out := store.PendingSettingsDraft{PendingSettings: row.metadata(), Value: row.Value, ChangedPaths: row.Paths, Notify: row.Notify}
	err = json.Unmarshal(row.Revisions, &out.ExpectedRevisions)
	return out, err
}

// ScheduleSettings commits the sealed draft with its job and audit outcome.
func (s SQLSettingsStore) ScheduleSettings(ctx context.Context, input *store.SettingsSave, notify bool, job *model.Job) (store.PendingSettings, error) {
	if input == nil || job == nil || job.Validate() != nil || job.Type != model.JobTypeSettingsApply ||
		!input.Author.UserID.IsValid() || !input.AuditID.IsValid() {
		return store.PendingSettings{}, store.NewErrInvalidInput("pending_settings", "schedule", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "defer settings", func(ctx context.Context, tx *sqlxTxWrapper) (store.PendingSettings, error) {
		if err := lockSettingsRevisions(ctx, tx, input); err != nil {
			return store.PendingSettings{}, err
		}
		if err := guardStorageMove(ctx, tx, input); err != nil {
			return store.PendingSettings{}, err
		}
		key, err := settingsPrimaryDataKey(ctx, tx)
		if err != nil {
			return store.PendingSettings{}, err
		}
		correct, err := settings.CategoryUsesDataKey(config.Category(input.Category), input.Value, key)
		if err != nil {
			return store.PendingSettings{}, err
		}
		if !correct {
			return store.PendingSettings{}, store.NewErrConflict("settings", "data key", nil)
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return store.PendingSettings{}, err
		}
		revisions, err := json.Marshal(input.ExpectedRevisions)
		if err != nil {
			return store.PendingSettings{}, err
		}
		pending := store.PendingSettings{ID: job.ID.String(), Category: input.Category, Author: input.Author.UserID, CreatedAt: at, State: "pending"}
		result, err := tx.Exec(ctx, `INSERT INTO pending_settings (id,category,author_id,state,value,
 expected_revisions,changed_paths,notify_administrators,created_at)
			VALUES (?,?,?,'pending',?::jsonb,?::jsonb,?,?,?) ON CONFLICT DO NOTHING`, pending.ID, pending.Category, pending.Author.String(),
			string(input.Value), string(revisions), pq.Array(input.ChangedPaths), notify, at)
		if err != nil {
			return store.PendingSettings{}, err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return store.PendingSettings{}, err
		}
		if n == 0 {
			return store.PendingSettings{}, store.NewErrConflict("pending_settings", "pending", nil)
		}
		if _, err = insertQueuedJob(ctx, tx, job, false); err != nil {
			return store.PendingSettings{}, err
		}
		_, err = completeAuditEvent(ctx, tx, input.AuditID, model.AuditStatusSuccess, "", nil, at)
		return pending, err
	})
}

func processPendingSeals(ctx context.Context, tx *sqlxTxWrapper, ring *settings.SettingsSealer, proof bool) error {
	// One pending row per category bounds this result. The seed lock fences
	// concurrent key changes and row locks serialize cancellation and apply.
	var rows []pendingRow
	if err := tx.Select(ctx, &rows, `SELECT id, category, value FROM pending_settings WHERE state = 'pending' ORDER BY category FOR UPDATE`); err != nil {
		return err
	}
	for _, row := range rows {
		category := config.Category(row.Category)
		if proof {
			if err := proveSettingsSealed(ring, category, row.Value); err != nil {
				return err
			}
			continue
		}
		value, paths, err := ring.ResealCategory(category, row.Value)
		if err != nil {
			return err
		}
		if len(paths) > 0 {
			if _, err = tx.Exec(ctx, "UPDATE pending_settings SET value=?::jsonb WHERE id=?", string(value), row.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// FinishPending atomically clears the draft, records the disposition, and queues any author notice.
func (s SQLSettingsStore) FinishPending(ctx context.Context, id, state, failure string, actor model.UserID, mail *store.PreparedMail) error {
	if (state != "failed" && state != "canceled") || !actor.IsValid() {
		return store.NewErrInvalidInput("pending_settings", "finish", nil)
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "finish pending settings", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		var row pendingRow
		if err := tx.Get(ctx, &row, "SELECT "+pendingMetadata+" FROM pending_settings WHERE id = ? FOR UPDATE", id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return struct{}{}, store.NewErrNotFound("pending_settings", id)
			}
			return struct{}{}, err
		}
		if row.State != "pending" {
			return struct{}{}, store.NewErrConflict("pending_settings", "state", nil)
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		if _, err = tx.Exec(ctx, `UPDATE pending_settings SET state=?, failure_code=?, value=NULL WHERE id=?`, state, failure, id); err != nil {
			return struct{}{}, err
		}
		if mail != nil {
			if mail.Delivery == nil {
				return struct{}{}, store.NewErrInvalidInput("pending_settings", "mail", nil)
			}
			key, checkErr := validateSecurityNoticeMail(row.Author, mail.Occurrence, mail.Delivery, mail.Job,
				model.MailTemplateSystemSettingsChanged, mail.Delivery.CreatedAt)
			if checkErr != nil {
				return struct{}{}, checkErr
			}
			if err = insertSecurityNoticeMail(ctx, tx, mail.Occurrence, mail.Delivery, mail.Job, key); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, auditPending(ctx, tx, row, actor, state, failure, at)
	})
	return err
}

func auditPending(ctx context.Context, tx *sqlxTxWrapper, row pendingRow, actor model.UserID, state, failure string, at time.Time) error {
	var institution model.InstitutionID
	if err := tx.Get(ctx, &institution, "SELECT id FROM institutions WHERE singleton AND archived_at IS NULL"); err != nil {
		return err
	}
	metadata, err := json.Marshal(struct {
		ID       string `json:"pending_id"`
		Category string `json:"category"`
		State    string `json:"state"`
	}{row.ID, row.Category, state})
	if err != nil {
		return err
	}
	status := model.AuditStatusSuccess
	if state == "failed" {
		status = model.AuditStatusFail
	}
	_, err = insertAuditEventAt(ctx, tx, &model.AuditEvent{
		Action: string(model.ActionConfigurationChange), ActorID: actor, Resource: model.Resource{Type: model.ResourceInstitution, ID: institution.String()},
		ScopeType: model.RoleScopeInstitution, ScopeID: institution.String(), Status: status, ErrorCode: failure, Parameters: metadata,
		RequestID: model.NewID(), NodeID: "configuration",
	}, at)
	return err
}

func lockPendingApply(ctx context.Context, tx *sqlxTxWrapper, input *store.SettingsSave) (pendingRow, error) {
	var row pendingRow
	if err := tx.Get(ctx, &row, "SELECT "+pendingMetadata+" FROM pending_settings WHERE id = ? FOR UPDATE", input.PendingID); err != nil {
		return row, err
	}
	if row.State != "pending" || row.Category != input.Category || row.Author != input.Author.UserID {
		return row, store.NewErrConflict("pending_settings", "state", nil)
	}
	// Starting a sitting or an attempt must serialize with the zero-activity
	// decision and the settings commit.
	if _, err := tx.Exec(ctx, "LOCK TABLE exam_sittings, exam_attempts IN SHARE MODE"); err != nil {
		return row, err
	}
	var count int64
	if err := tx.Get(ctx, &count, "SELECT ("+countOpenSittingsSQL+") + ("+countActiveAttemptsSQL+")"); err != nil {
		return row, err
	}
	if count != 0 {
		return row, store.NewErrConflict("pending_settings", "activity", nil)
	}
	return row, nil
}
