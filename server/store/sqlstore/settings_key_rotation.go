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
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// RotateSettingsKey stages a wrapping copy or retires earlier wrapping keys.
func (s SQLSettingsStore) RotateSettingsKey(ctx context.Context, input store.SettingsKeyRotation) error {
	if input.Current == nil || !validSettingsAuthor(store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: input.OSUser}) {
		return store.NewErrInvalidInput("settings_key", "rotation", nil)
	}
	_, err := runSQLTransaction(ctx, s.GetMaster().Begin, "rotate settings key", func(ctx context.Context, tx *sqlxTxWrapper) (struct{}, error) {
		if err := lockAdvisory(ctx, tx, advisoryLockKey("seed-settings")); err != nil {
			return struct{}{}, err
		}
		copies, err := readSettingsKeys(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		currentID := input.Current.ID()
		var current store.SettingsKeyCopy
		for _, copy := range copies {
			if copy.SettingsKeyID == currentID && copy.Primary {
				current = copy
				break
			}
		}
		if current.KeyID == "" {
			return struct{}{}, settings.ErrSettingsKeyMismatch
		}
		for _, copy := range copies {
			if copy.DataKeyID != current.DataKeyID {
				return struct{}{}, errors.New("finish the data-key rotation before rotating the settings key")
			}
		}
		at, err := databaseWallTime(ctx, tx)
		if err != nil {
			return struct{}{}, err
		}
		if input.Next == nil {
			if current.KeyID != copies[0].KeyID {
				return struct{}{}, errors.New("run finish with the new settings key")
			}
			if _, openErr := input.Current.OpenDataKey(current.KeyID, current.Envelope); openErr != nil {
				return struct{}{}, openErr
			}
			var outdated bool
			if readErr := tx.Get(ctx, &outdated, `SELECT EXISTS (
				SELECT 1 FROM serving_node_leases lease LEFT JOIN node_settings status ON status.node_id = lease.node_id
				WHERE lease.expires_at > ? AND status.settings_key_id IS DISTINCT FROM ?
			)`, at, currentID); readErr != nil {
				return struct{}{}, readErr
			}
			if outdated {
				return struct{}{}, errors.New("cannot finish settings-key rotation while a live node uses a different settings key or has not reported its key")
			}
			if _, deleteErr := tx.Exec(ctx, `DELETE FROM key_settings WHERE settings_key_id <> ?`, currentID); deleteErr != nil {
				return struct{}{}, deleteErr
			}
			return struct{}{}, recordSettingsKeyRotation(ctx, tx, "rotate_finish", input.OSUser, at)
		}
		if input.Next.ID() == currentID {
			return struct{}{}, errors.New("the new settings key must differ from the current settings key")
		}
		if len(copies) != 1 {
			return struct{}{}, errors.New("finish the current settings-key rotation before starting another")
		}
		// Keep the newly staged copy newest even if the database clock moved
		// backwards or both copies were created in the same microsecond.
		stagedAt := at
		if !stagedAt.After(current.CreatedAt) {
			stagedAt = current.CreatedAt.Add(time.Microsecond)
		}
		newID := model.NewID()
		envelope, err := input.Current.RewrapDataKey(current.KeyID, current.Envelope, input.Next, newID)
		if err != nil {
			return struct{}{}, err
		}
		if err := insertSettingsKey(ctx, tx, &store.SettingsKeyCopy{
			KeyID: newID, SettingsKeyID: input.Next.ID(), DataKeyID: current.DataKeyID, Primary: true, Envelope: envelope,
		}, stagedAt); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, recordSettingsKeyRotation(ctx, tx, "rotate", input.OSUser, at)
	})
	return err
}

func recordSettingsKeyRotation(ctx context.Context, tx *sqlxTxWrapper, operation, user string, at time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO key_rotation_settings (id, operation, author_os_user, created_at)
		VALUES (?, ?, ?, ?)`, model.NewID(), operation, user, at); err != nil {
		return err
	}
	var institution model.InstitutionID
	err := tx.Get(ctx, &institution, `SELECT id FROM institutions WHERE singleton AND archived_at IS NULL`)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	parameters, err := model.EncodeAuditData(struct {
		Operation string `json:"operation"`
		OSUser    string `json:"author_os_user"`
	}{operation, user})
	if err != nil {
		return err
	}
	_, err = insertAuditEventAt(ctx, tx, &model.AuditEvent{
		Action:    string(model.ActionConfigurationChange),
		Resource:  model.Resource{Type: model.ResourceInstitution, ID: institution.String()},
		ScopeType: model.RoleScopeInstitution, ScopeID: institution.String(),
		Status: model.AuditStatusSuccess, RequestID: model.NewID(), NodeID: "configuration",
		Parameters: parameters,
	}, at)
	return err
}
