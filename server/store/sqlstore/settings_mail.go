// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/lib/pq"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/secretseal"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// guardMailSettings serializes a settings save with every payload insert and
// rekey. An earlier insert is visible to the coverage check. A later one
// must use a key that the committed ring still covers.
func guardMailSettings(ctx context.Context, tx *sqlxTxWrapper, ring *settings.SettingsSealer, value json.RawMessage, at time.Time, restoring bool) error {
	cfg := config.Default()
	if ring == nil || ring.OpenCategory("Mail", value, &cfg) != nil {
		return store.NewErrInvalidInput("settings", "sealed mail", nil)
	}
	keys, err := secretseal.NewMailSealer(cfg.Mail)
	if err != nil || (cfg.Mail.Enabled && keys == nil) {
		return store.NewErrInvalidInput("settings", "mail keys", nil)
	}
	var current string
	if err = tx.Get(ctx, &current, `SELECT COALESCE(NULLIF(settings_primary_key_id, ''), required_primary_key_id, '')
		FROM mail_key_state WHERE singleton FOR UPDATE`); err != nil {
		return fmt.Errorf("lock mail settings fence: %w", err)
	}
	// A zero-reference proof permits an explicit promotion. Restoring the
	// seed must still preserve the current key even when no mail is queued.
	if restoring && current != "" && !keys.HasKey(current) {
		return store.NewErrConflict("settings", "mail key in use", nil)
	}
	state, err := inspectMailKeyState(ctx, tx)
	if err != nil {
		return err
	}
	for _, usage := range state.Active {
		if !keys.HasKey(usage.KeyID) {
			return store.NewErrConflict("settings", "mail key in use", nil)
		}
	}
	primary := keys.PrimaryKeyID()
	if state.RequiredPrimaryKeyID != "" && primary != state.RequiredPrimaryKeyID {
		// A completed rekey may release its old write fence only with a
		// verified zero-reference proof. The new settings fence takes over
		// atomically. Active payloads still require the previous read key.
		if !state.PrimaryPromotionAllowed {
			return store.NewErrConflict("settings", "mail key in use", nil)
		}
		if _, err = tx.Exec(ctx, `UPDATE mail_key_state SET required_primary_key_id = NULL, active_rekey_job_id = NULL WHERE singleton`); err != nil {
			return fmt.Errorf("release completed mail rekey fence: %w", err)
		}
	}
	if !cfg.Mail.Enabled {
		primary = ""
	}
	_, err = tx.Exec(ctx, `UPDATE mail_key_state SET settings_primary_key_id = ?, settings_fallback_key_ids = ?,
		updated_at = GREATEST(updated_at, ?) WHERE singleton`, primary, pq.Array(keys.FallbackKeyIDs()), at)
	return err
}
