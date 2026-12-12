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
	"fmt"
	"time"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// guardMFASettings checks the exact sealed head to be committed. Holding the
// rekey fence exclusively makes enrollment either visible to the usage check
// or subject to the new settings primary, even on a node awaiting reload.
func guardMFASettings(ctx context.Context, tx *sqlxTxWrapper, ring *settings.SettingsSealer,
	value json.RawMessage, retire string, at time.Time,
) error {
	cfg := config.Default()
	if ring == nil || ring.OpenCategory("Authentication", value, &cfg) != nil {
		return store.NewErrInvalidInput("settings", "sealed authentication", nil)
	}
	keys, err := secretseal.NewMFASealer(cfg.Authentication.MFA)
	if err != nil {
		return store.NewErrInvalidInput("settings", "MFA keys", nil)
	}
	var fence struct {
		Required sql.NullString `db:"required_primary_key_id"`
		Job      sql.NullString `db:"active_rekey_job_id"`
	}
	if err = tx.Get(ctx, &fence, `SELECT required_primary_key_id, active_rekey_job_id
		FROM mfa_key_state WHERE singleton FOR UPDATE`); err != nil {
		return fmt.Errorf("lock MFA settings fence: %w", err)
	}
	usage, err := listMFASecretKeyUsage(ctx, tx)
	if err != nil {
		return err
	}
	state := store.MFAKeyState{RequiredPrimaryKeyID: fence.Required.String, Active: usage}
	if !state.CoveredBy(keys.HasKey) || (retire != "" && (!fence.Job.Valid || keys.HasKey(retire))) {
		return store.NewErrConflict("settings", "MFA key in use", nil)
	}
	if fence.Job.Valid {
		var job mfaRekeyCompletionRow
		if err = tx.Get(ctx, &job, `SELECT type, status, command, result FROM jobs WHERE id = ?`, fence.Job.String); err != nil {
			return fmt.Errorf("read MFA rekey proof: %w", err)
		}
		var command mfaRekeyCommandDocument
		if decodeStrictRekeyDocument(json.RawMessage(job.Command), &command) != nil {
			return store.NewErrConflict("settings", "MFA key in use", nil)
		}
		// The proof establishes the current primary. CoveredBy checks all
		// live references under this lock, including older fallback keys.
		if !completedMFARekeyProves(job, fence.Required.String) &&
			(retire != "" || keys.PrimaryKeyID() != fence.Required.String || !keys.HasKey(command.RetiringKeyID)) {
			return store.NewErrConflict("settings", "MFA key in use", nil)
		}
	}
	_, err = tx.Exec(ctx, `UPDATE mfa_key_state SET settings_primary_key_id = ?,
		updated_at = GREATEST(updated_at, ?) WHERE singleton`, keys.PrimaryKeyID(), at)
	return err
}
