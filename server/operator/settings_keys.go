// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package operator

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

// RotateSettingsKey adds a wrapping copy, or finishes a completed rollout.
func RotateSettingsKey(ctx context.Context, env config.Environment, next []byte, finish bool) (resultErr error) {
	current, err := settings.NewSettingsKey(env.SettingsKey)
	if err != nil {
		return err
	}
	var replacement *settings.SettingsKey
	if !finish {
		replacement, err = settings.NewSettingsKey(string(next))
		if err != nil {
			return err
		}
	}
	db, _, err := OpenConfiguration(ctx, env, "")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	return db.Settings().RotateSettingsKey(ctx, store.SettingsKeyRotation{Current: current, Next: replacement, OSUser: runtime.OSUser()})
}
