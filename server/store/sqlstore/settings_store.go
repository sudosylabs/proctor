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
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

const settingsNotificationChannel = "proctor_settings"

// SQLSettingsStore persists installation configuration.
type SQLSettingsStore struct{ *SQLStore }

type settingsCategoryRow struct {
	Category  string          `db:"category"`
	Revision  int64           `db:"revision"`
	Value     json.RawMessage `db:"value"`
	UpdatedAt time.Time       `db:"updated_at"`
}

func (r settingsCategoryRow) category() store.SettingsCategory {
	return store.SettingsCategory{Category: r.Category, Revision: r.Revision, Value: r.Value, UpdatedAt: model.TimeUTC(r.UpdatedAt)}
}

type settingsHistoryRow struct {
	Category     string                   `db:"category"`
	Revision     int64                    `db:"revision"`
	AuthorKind   store.SettingsAuthorKind `db:"author_kind"`
	AuthorUserID sql.NullString           `db:"author_user_id"`
	AuthorOSUser sql.NullString           `db:"author_os_user"`
	ChangedPaths pq.StringArray           `db:"changed_paths"`
	CreatedAt    time.Time                `db:"created_at"`
}

func (r settingsHistoryRow) history() store.SettingsHistory {
	return store.SettingsHistory{
		Category: r.Category, Revision: r.Revision,
		Author:       store.SettingsAuthor{Kind: r.AuthorKind, UserID: model.UserID(r.AuthorUserID.String), OSUser: r.AuthorOSUser.String},
		ChangedPaths: r.ChangedPaths, CreatedAt: model.TimeUTC(r.CreatedAt),
	}
}

const settingsHistoryColumns = "category, revision, author_kind, author_user_id, author_os_user, changed_paths, created_at"

func (s SQLSettingsStore) ListCategories(ctx context.Context) ([]store.SettingsCategory, error) {
	var rows []settingsCategoryRow
	if err := s.GetMaster().Select(ctx, &rows, `SELECT category, revision, value, updated_at FROM category_settings ORDER BY category`); err != nil {
		return nil, fmt.Errorf("list settings categories: %w", err)
	}
	out := make([]store.SettingsCategory, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.category())
	}
	return out, nil
}

func (s SQLSettingsStore) ListHistory(ctx context.Context, category string) ([]store.SettingsHistory, error) {
	var rows []settingsHistoryRow
	if err := s.GetMaster().Select(ctx, &rows, `SELECT `+settingsHistoryColumns+` FROM revision_settings
		WHERE (? = '' OR category = ?) ORDER BY category, revision DESC`, category, category); err != nil {
		return nil, fmt.Errorf("list settings history: %w", err)
	}
	out := make([]store.SettingsHistory, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.history())
	}
	return out, nil
}

// ListHistoryPage returns revision metadata before the supplied revision.
func (s SQLSettingsStore) ListHistoryPage(ctx context.Context, category string, before int64, limit int) ([]store.SettingsHistory, error) {
	if !config.Category(category).IsValid() || before < 0 || limit < 1 {
		return nil, store.NewErrInvalidInput("settings_revision", "page", nil)
	}
	var rows []settingsHistoryRow
	if err := s.GetMaster().Select(ctx, &rows, `SELECT `+settingsHistoryColumns+` FROM revision_settings
		WHERE category = ? AND (? = 0 OR revision < ?) ORDER BY revision DESC LIMIT ?`, category, before, before, limit); err != nil {
		return nil, err
	}
	history := make([]store.SettingsHistory, 0, len(rows))
	for _, row := range rows {
		history = append(history, row.history())
	}
	return history, nil
}

// ListLiveNodes reports settings state for nodes that hold unexpired serving leases.
func (s SQLSettingsStore) ListLiveNodes(ctx context.Context) ([]store.SettingsNode, error) {
	db := s.GetMaster()
	at, err := databaseWallTime(ctx, db)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID            string          `db:"node_id"`
		SettingsKeyID string          `db:"settings_key_id"`
		Hostname      string          `db:"hostname"`
		Address       string          `db:"advertise_address"`
		Revisions     json.RawMessage `db:"applied_revisions"`
		Pending       pq.StringArray  `db:"restart_pending"`
		ApplyErrors   json.RawMessage `db:"apply_errors"`
		Fallbacks     json.RawMessage `db:"fallbacks"`
	}
	if readErr := db.Select(ctx, &rows, `SELECT node.node_id, node.settings_key_id, node.hostname, node.advertise_address,
		node.applied_revisions, node.restart_pending, node.fallbacks, node.apply_errors FROM node_settings node
		JOIN serving_node_leases lease ON lease.node_id = node.node_id
		WHERE lease.expires_at > ? ORDER BY node.node_id`, at); readErr != nil {
		return nil, readErr
	}
	nodes := make([]store.SettingsNode, 0, len(rows))
	for _, row := range rows {
		node := store.SettingsNode{NodeID: row.ID, SettingsKeyID: row.SettingsKeyID, Hostname: row.Hostname, AdvertiseAddress: row.Address,
			RestartPending: append([]string{}, row.Pending...)}
		if decodeErr := json.Unmarshal(row.Revisions, &node.AppliedRevisions); decodeErr != nil {
			return nil, decodeErr
		}
		if decodeErr := json.Unmarshal(row.Fallbacks, &node.Fallbacks); decodeErr != nil {
			return nil, decodeErr
		}
		if decodeErr := json.Unmarshal(row.ApplyErrors, &node.ApplyErrors); decodeErr != nil {
			return nil, decodeErr
		}
		nodes = append(nodes, node)
	}
	return nodes, nil
}

type settingsRevisionRow struct {
	settingsHistoryRow
	Value json.RawMessage `db:"value"`
}

const settingsRevisionSelect = `SELECT ` + settingsHistoryColumns + `, value FROM revision_settings `

func (s SQLSettingsStore) GetRevision(ctx context.Context, category string, revision int64) (store.SettingsRevision, error) {
	return s.readRevision(ctx, settingsRevisionSelect+`WHERE category = ? AND revision = ?`, category, revision)
}

func (s SQLSettingsStore) PreviousRevision(ctx context.Context, category string, before int64) (store.SettingsRevision, error) {
	return s.readRevision(ctx, settingsRevisionSelect+`WHERE category = ? AND revision < ? ORDER BY revision DESC LIMIT 1`, category, before)
}

func (s SQLSettingsStore) readRevision(ctx context.Context, query, category string, revision int64) (store.SettingsRevision, error) {
	var row settingsRevisionRow
	if err := s.GetMaster().Get(ctx, &row, query, category, revision); err != nil {
		return store.SettingsRevision{}, translateError("settings_revision", "", err)
	}
	return store.SettingsRevision{SettingsHistory: row.history(), Value: row.Value}, nil
}

func (s SQLSettingsStore) Save(ctx context.Context, input *store.SettingsSave) (store.SettingsCategory, error) {
	if input == nil || !config.Category(input.Category).IsValid() || input.ExpectedRevision < 1 ||
		!validSettingsAuthor(input.Author) || !json.Valid(input.Value) ||
		(input.Author.Kind == store.SettingsAuthorUser) != (input.AuditID.IsValid() || input.PendingID != "") {
		return store.SettingsCategory{}, store.NewErrInvalidInput("settings", "save", nil)
	}
	db := s.GetMaster()
	result, err := runSQLTransaction(ctx, db.Begin, "save settings", func(ctx context.Context, tx *sqlxTxWrapper) (store.SettingsCategory, error) {
		if err := lockSettingsRevisions(ctx, tx, input); err != nil {
			return store.SettingsCategory{}, err
		}
		if err := guardStorageMove(ctx, tx, input); err != nil {
			return store.SettingsCategory{}, err
		}
		var pending pendingRow
		if input.PendingID != "" {
			var lockErr error
			pending, lockErr = lockPendingApply(ctx, tx, input)
			if lockErr != nil {
				return store.SettingsCategory{}, lockErr
			}
		}
		primary, err := settingsPrimaryDataKey(ctx, tx)
		if err != nil {
			return store.SettingsCategory{}, err
		}
		correct, err := settings.CategoryUsesDataKey(config.Category(input.Category), input.Value, primary)
		if err != nil {
			return store.SettingsCategory{}, store.NewErrInvalidInput("settings", "sealed secrets", nil)
		}
		if !correct {
			return store.SettingsCategory{}, store.NewErrConflict("settings", "data key", nil)
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return store.SettingsCategory{}, err
		}
		var row settingsCategoryRow
		if err := tx.Get(ctx, &row, `UPDATE category_settings SET revision = revision + 1,
			value = ?::jsonb, updated_at = GREATEST(updated_at, ?) WHERE category = ?
			RETURNING category, revision, value, updated_at`, string(input.Value), at, input.Category); err != nil {
			return store.SettingsCategory{}, fmt.Errorf("update settings category: %w", err)
		}
		result := row.category()
		if err := insertSettingsHistory(ctx, tx, result, input.Author, input.ChangedPaths); err != nil {
			return store.SettingsCategory{}, err
		}
		if input.PendingID != "" {
			if _, err := tx.Exec(ctx, "UPDATE pending_settings SET state='applied', value=NULL WHERE id=?", input.PendingID); err != nil {
				return store.SettingsCategory{}, err
			}
			return result, auditPending(ctx, tx, pending, input.Author.UserID, "applied", "", at)
		}
		if input.AuditID.IsValid() {
			resultData, err := model.EncodeAuditData(struct {
				Category         string   `json:"category"`
				PreviousRevision int64    `json:"previous_revision"`
				Revision         int64    `json:"revision"`
				ChangedPaths     []string `json:"changed_paths"`
			}{result.Category, input.ExpectedRevision, result.Revision, input.ChangedPaths})
			if err != nil {
				return store.SettingsCategory{}, err
			}
			_, err = completeAuditEvent(ctx, tx, input.AuditID, model.AuditStatusSuccess, "", resultData, at)
			return result, err
		}
		return result, recordSettingsAudit(ctx, tx, result, input.Author, input.ChangedPaths)
	})
	if err != nil {
		return store.SettingsCategory{}, err
	}
	s.notifySettings(ctx, result.Category)
	return result, nil
}

func (s SQLSettingsStore) notifySettings(ctx context.Context, category string) {
	// The committed change is authoritative even if notification fails.
	notifyContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if _, err := s.GetMaster().Exec(notifyContext, `SELECT pg_notify(?, ?)`, settingsNotificationChannel, category); err != nil && s.settings.Diagnostics != nil {
		s.settings.Diagnostics.WarnContext(ctx, "could not notify nodes of a settings change", logging.String("category", category))
	}
}

// Lock every row in the same category order, taking the stronger lock only
// on the row being edited. The shared seed lock also fences new categories.
func lockSettingsRevisions(ctx context.Context, tx *sqlxTxWrapper, input *store.SettingsSave) error {
	if err := lockAdvisoryShared(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
		return err
	}
	var before, after []settingsCategoryRow
	if err := tx.Select(ctx, &before, `SELECT category, revision FROM category_settings
		WHERE category < ? ORDER BY category FOR SHARE`, input.Category); err != nil {
		return err
	}
	var current int64
	if err := tx.Get(ctx, &current, `SELECT revision FROM category_settings WHERE category = ? FOR UPDATE`, input.Category); err != nil {
		return translateError("settings", input.Category, err)
	}
	if err := tx.Select(ctx, &after, `SELECT category, revision FROM category_settings
		WHERE category > ? ORDER BY category FOR SHARE`, input.Category); err != nil {
		return err
	}
	if len(before)+len(after)+1 != len(input.ExpectedRevisions) ||
		current != input.ExpectedRevision || current != input.ExpectedRevisions[input.Category] {
		return store.NewErrConflict("settings", "revision", nil)
	}
	for _, row := range append(before, after...) {
		if row.Revision != input.ExpectedRevisions[row.Category] {
			return store.NewErrConflict("settings", "revision", nil)
		}
	}
	return nil
}

func recordSettingsAudit(ctx context.Context, tx *sqlxTxWrapper, revision store.SettingsCategory, author store.SettingsAuthor, paths []string) error {
	var institution model.InstitutionID
	err := tx.Get(ctx, &institution, `SELECT id FROM institutions WHERE singleton AND archived_at IS NULL`)
	// Before setup, the revision row is the durable operator audit. There
	// is no Institution resource for the general audit stream yet.
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("resolve settings audit scope: %w", err)
	}
	parameters, err := json.Marshal(struct {
		Category     string                   `json:"category"`
		Revision     int64                    `json:"revision"`
		AuthorKind   store.SettingsAuthorKind `json:"author_kind"`
		AuthorOSUser string                   `json:"author_os_user,omitempty"`
		ChangedPaths []string                 `json:"changed_paths"`
	}{revision.Category, revision.Revision, author.Kind, author.OSUser, paths})
	if err != nil {
		return errors.New("encode settings audit metadata")
	}
	_, err = insertAuditEventAt(ctx, tx, &model.AuditEvent{
		Action: string(model.ActionConfigurationChange), ActorID: author.UserID,
		Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.String()},
		ScopeType: model.RoleScopeInstitution, ScopeID: institution.String(),
		Status: model.AuditStatusSuccess, RequestID: model.NewID(), NodeID: "configuration",
		Parameters: parameters,
	}, revision.UpdatedAt)
	return err
}

func validSettingsAuthor(author store.SettingsAuthor) bool {
	switch author.Kind {
	case store.SettingsAuthorUser:
		return author.UserID.IsValid() && author.OSUser == ""
	case store.SettingsAuthorOperator:
		return author.UserID.IsZero() && strings.TrimSpace(author.OSUser) != "" && len(author.OSUser) <= 255
	default:
		return false
	}
}

func insertSettingsHistory(ctx context.Context, tx *sqlxTxWrapper, category store.SettingsCategory, author store.SettingsAuthor, paths []string) error {
	if paths == nil {
		paths = []string{}
	}
	_, err := tx.Exec(ctx, `INSERT INTO revision_settings
		(category, revision, value, author_kind, author_user_id, author_os_user, changed_paths, created_at)
		VALUES (?, ?, ?::jsonb, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
		category.Category, category.Revision, string(category.Value), author.Kind,
		author.UserID.String(), author.OSUser, pq.Array(paths), category.UpdatedAt)
	if err != nil {
		return fmt.Errorf("record settings author and revision: %w", err)
	}
	return nil
}

func (s SQLSettingsStore) Seed(ctx context.Context, input *store.SettingsSeed) (bool, error) {
	if input == nil || input.WrappingKey == nil {
		return false, store.NewErrInvalidInput("settings", "seed", nil)
	}
	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: input.OSUser}
	if !validSettingsAuthor(author) {
		return false, store.NewErrInvalidInput("settings", "author", nil)
	}
	return runSQLTransaction(ctx, s.GetMaster().Begin, "seed settings", func(ctx context.Context, tx *sqlxTxWrapper) (bool, error) {
		if err := lockAdvisory(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return false, fmt.Errorf("lock settings seed: %w", err)
		}
		var present []string
		if err := tx.Select(ctx, &present, `SELECT category FROM category_settings`); err != nil {
			return false, err
		}
		var missing []config.Category
		for _, category := range config.Categories() {
			if !slices.Contains(present, string(category)) {
				missing = append(missing, category)
			}
		}
		if len(missing) == 0 {
			return false, nil
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return false, err
		}
		cfg, sealer, err := seedSettingsMaterial(ctx, tx, input.WrappingKey, len(present) == 0, at)
		if err != nil {
			return false, err
		}
		for _, category := range missing {
			if err := seedSettingsCategory(ctx, tx, category, cfg, sealer, author, at); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

func seedSettingsMaterial(ctx context.Context, tx *sqlxTxWrapper, key *settings.SettingsKey, noCategories bool,
	at time.Time,
) (config.Config, *settings.SettingsSealer, error) {
	copies, err := readSettingsKeys(ctx, tx)
	if err != nil {
		return config.Config{}, nil, err
	}
	if len(copies) != 0 || !noCategories {
		sealer, openErr := store.OpenSettingsKeyRing(copies, key)
		return config.Default(), sealer, openErr
	}

	cfg, err := seedSettingsDefaults()
	if err != nil {
		return config.Config{}, nil, err
	}
	copyID := model.NewID()
	sealer, envelope, err := key.NewDataKey(copyID)
	if err != nil {
		return config.Config{}, nil, err
	}
	if err := insertSettingsKey(ctx, tx, &store.SettingsKeyCopy{
		KeyID: copyID, SettingsKeyID: key.ID(), DataKeyID: sealer.DataKeyID(), Primary: true, Envelope: envelope,
	}, at); err != nil {
		return config.Config{}, nil, err
	}
	return cfg, sealer, nil
}

func seedSettingsCategory(ctx context.Context, tx *sqlxTxWrapper, category config.Category, cfg config.Config,
	sealer *settings.SettingsSealer, author store.SettingsAuthor, at time.Time,
) error {
	// If only the current row was lost, restore its original seed document
	// with its original secrets and leave the author and history intact.
	var value json.RawMessage
	err := tx.Get(ctx, &value, `SELECT value FROM revision_settings WHERE category = ? AND revision = 1`, string(category))
	newCategory := errors.Is(err, sql.ErrNoRows)
	if newCategory {
		value, err = sealer.SealCategory(category, cfg)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO category_settings (category, revision, value, updated_at)
		VALUES (?, 1, ?::jsonb, ?)`, string(category), string(value), at); err != nil {
		return fmt.Errorf("insert default settings category: %w", err)
	}
	if !newCategory {
		return nil
	}
	return insertSettingsHistory(ctx, tx, store.SettingsCategory{
		Category: string(category), Revision: 1, Value: value, UpdatedAt: at,
	}, author, nil)
}

func seedSettingsDefaults() (config.Config, error) {
	cfg := config.Default()
	for _, key := range []*string{
		// The first node can serve safely before the operator sets a
		// bootstrap secret of their choosing for Desktop.
		&cfg.Authentication.Bootstrap.Secret, &cfg.Authentication.MFA.EncryptionKey,
		&cfg.Mail.SecretSealing.EncryptionKey, &cfg.Cluster.Memberlist.EncryptionKey,
	} {
		var err error
		if *key, err = settings.GenerateSettingsSecret(); err != nil {
			return config.Config{}, err
		}
	}
	return cfg, cfg.Validate()
}

type settingsKeyRow struct {
	DataKeyID     string    `db:"data_key_id"`
	Primary       bool      `db:"is_primary"`
	KeyID         string    `db:"key_id"`
	SettingsKeyID string    `db:"settings_key_id"`
	Envelope      []byte    `db:"envelope"`
	CreatedAt     time.Time `db:"created_at"`
}

func (s SQLSettingsStore) ListKeys(ctx context.Context) ([]store.SettingsKeyCopy, error) {
	return readSettingsKeys(ctx, s.GetMaster())
}

func readSettingsKeys(ctx context.Context, db sqlxExecutor) ([]store.SettingsKeyCopy, error) {
	var rows []settingsKeyRow
	if err := db.Select(ctx, &rows, `SELECT key_id, settings_key_id, data_key_id, is_primary, envelope, created_at
		FROM key_settings ORDER BY created_at DESC, key_id`); err != nil {
		return nil, fmt.Errorf("list settings keys: %w", err)
	}
	out := make([]store.SettingsKeyCopy, 0, len(rows))
	for _, row := range rows {
		out = append(out, store.SettingsKeyCopy{
			KeyID: row.KeyID, SettingsKeyID: row.SettingsKeyID, DataKeyID: row.DataKeyID,
			Primary: row.Primary, Envelope: row.Envelope, CreatedAt: model.TimeUTC(row.CreatedAt),
		})
	}
	return out, nil
}

func insertSettingsKey(ctx context.Context, db sqlxExecutor, key *store.SettingsKeyCopy, at time.Time) error {
	_, err := db.Exec(ctx, `INSERT INTO key_settings (key_id, settings_key_id, data_key_id, is_primary, envelope, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, key.KeyID, key.SettingsKeyID, key.DataKeyID, key.Primary, key.Envelope, at)
	if err != nil {
		return fmt.Errorf("insert sealed settings key: %w", err)
	}
	return nil
}

func (s SQLSettingsStore) UpsertNode(ctx context.Context, node *store.SettingsNode) error {
	if node == nil || !model.IsValidOpaqueID(node.NodeID) || !secretseal.ValidKeyID(node.SettingsKeyID) || !secretseal.ValidKeyID(node.DataKeyID) {
		return store.NewErrInvalidInput("node_settings", "upsert", nil)
	}
	revisions := node.AppliedRevisions
	if revisions == nil {
		revisions = map[string]int64{}
	}
	applied, marshalErr := json.Marshal(revisions)
	if marshalErr != nil {
		return errors.New("encode applied settings revisions")
	}
	fallbacks, marshalErr := json.Marshal(append([]store.SettingsFallback{}, node.Fallbacks...))
	if marshalErr != nil {
		return marshalErr
	}
	applyErrors := node.ApplyErrors
	if applyErrors == nil {
		applyErrors = map[string]string{}
	}
	encodedErrors, marshalErr := json.Marshal(applyErrors)
	if marshalErr != nil {
		return marshalErr
	}
	pending := node.RestartPending
	if pending == nil {
		pending = []string{}
	}
	started, err := runSQLTransaction(ctx, s.GetMaster().Begin, "record settings node", func(ctx context.Context, tx *sqlxTxWrapper) (time.Time, error) {
		if err := lockAdvisoryShared(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return time.Time{}, err
		}
		var available bool
		if err := tx.Get(ctx, &available, `SELECT EXISTS (
			SELECT 1 FROM key_settings WHERE settings_key_id = ? AND data_key_id = ?
		)`, node.SettingsKeyID, node.DataKeyID); err != nil {
			return time.Time{}, err
		}
		if !available {
			return time.Time{}, settings.ErrSettingsKeyMismatch
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return time.Time{}, err
		}
		started := node.StartedAt
		if started.IsZero() {
			started = at
		}
		var persisted time.Time
		err = tx.Get(ctx, &persisted, `INSERT INTO node_settings (node_id, settings_key_id, data_key_id, hostname, advertise_address,
			applied_revisions, restart_pending, fallbacks, apply_errors, started_at, seen_at)
			SELECT ?, ?, ?, ?, ?, ?::jsonb, ?, ?::jsonb, ?::jsonb, ?, ?
			WHERE EXISTS (SELECT 1 FROM serving_node_leases WHERE node_id = ? AND expires_at > ?)
			ON CONFLICT (node_id) DO UPDATE SET settings_key_id = EXCLUDED.settings_key_id, data_key_id = EXCLUDED.data_key_id,
			hostname = EXCLUDED.hostname, advertise_address = EXCLUDED.advertise_address,
			applied_revisions = EXCLUDED.applied_revisions, restart_pending = EXCLUDED.restart_pending,
			fallbacks = EXCLUDED.fallbacks, apply_errors = EXCLUDED.apply_errors,
			started_at = LEAST(node_settings.started_at, EXCLUDED.started_at),
			seen_at = GREATEST(node_settings.seen_at, EXCLUDED.seen_at)
			RETURNING started_at`, node.NodeID, node.SettingsKeyID, node.DataKeyID, node.Hostname, node.AdvertiseAddress,
			string(applied), pq.Array(pending), string(fallbacks), string(encodedErrors), model.TimeUTC(started), at, node.NodeID, at)
		if errors.Is(err, sql.ErrNoRows) {
			return node.StartedAt, nil
		}
		return model.TimeUTC(persisted), err
	})
	if err == nil {
		node.StartedAt = started
	}
	return err
}

func (s SQLSettingsStore) DeleteInactiveNodes(ctx context.Context) error {
	db := s.GetMaster()
	at, err := databaseWallTime(ctx, db)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `DELETE FROM node_settings node WHERE NOT EXISTS (
		SELECT 1 FROM serving_node_leases lease WHERE lease.node_id = node.node_id AND lease.expires_at > ?
	)`, at)
	return err
}

func (s SQLSettingsStore) GetCertificate(ctx context.Context, name string) ([]byte, error) {
	var envelope []byte
	if err := s.GetMaster().Get(ctx, &envelope, `SELECT envelope FROM certificate_settings WHERE name = ?`, name); err != nil {
		return nil, translateError("certificate_settings", "", err)
	}
	return envelope, nil
}

func (s SQLSettingsStore) PutCertificate(ctx context.Context, input *store.SettingsCertificate) error {
	if input == nil || input.Name == "" || len(input.Envelope) == 0 {
		return store.NewErrInvalidInput("certificate_settings", "put", nil)
	}
	keyID, envelopeErr := settings.EnvelopeDataKey(input.Envelope)
	if envelopeErr != nil {
		return store.NewErrInvalidInput("certificate_settings", "envelope", nil)
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "put settings certificate", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if err := lockAdvisoryShared(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return struct{}{}, err
		}
		primary, err := settingsPrimaryDataKey(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		if keyID != primary {
			return struct{}{}, store.NewErrConflict("certificate_settings", "data key", nil)
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO certificate_settings (name, envelope, updated_at) VALUES (?, ?, ?)
			ON CONFLICT (name) DO UPDATE SET envelope = EXCLUDED.envelope,
			updated_at = GREATEST(certificate_settings.updated_at, EXCLUDED.updated_at)`, input.Name, input.Envelope, at)
		return struct{}{}, err
	})
	return err
}

func (s SQLSettingsStore) DeleteCertificate(ctx context.Context, name string) error {
	_, err := s.GetMaster().Exec(ctx, `DELETE FROM certificate_settings WHERE name = ?`, name)
	return err
}

func (s SQLSettingsStore) DatabaseCapacity(ctx context.Context) (store.DatabaseCapacity, error) {
	var capacity store.DatabaseCapacity
	err := s.GetMaster().Get(ctx, &capacity, `SELECT GREATEST(COUNT(*),1) AS nodes,
 current_setting('max_connections')::bigint AS maximum,
 current_setting('superuser_reserved_connections')::bigint + COALESCE(current_setting('reserved_connections',true)::bigint,0) AS reserved
 FROM serving_node_leases WHERE expires_at > `+sqlClockNow, s.GetMaster().clock().offsetMicroseconds())
	return capacity, err
}
