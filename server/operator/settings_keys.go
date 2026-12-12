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

// RotateSettingsDataKey promotes a fresh key and re-seals configuration, or
// retires the previous key after PostgreSQL proves the rollout is complete.
func RotateSettingsDataKey(ctx context.Context, env config.Environment, finish bool) (resultErr error) {
	key, err := settings.NewSettingsKey(env.SettingsKey)
	if err != nil {
		return err
	}
	db, sealer, err := OpenConfiguration(ctx, env, "")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	persistence := db.Settings()
	user := runtime.OSUser()
	input := store.SettingsDataKeyRotation{Key: key, OSUser: user}
	if finish {
		return persistence.FinishSettingsDataKey(ctx, input)
	}
	if err := persistence.PromoteSettingsDataKey(ctx, input); err != nil {
		return err
	}
	if err := runtime.ReloadDataKey(ctx, persistence, sealer); err != nil {
		return err
	}

	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: user}
	for _, category := range config.Categories() {
		if err := resealCurrentSettings(ctx, persistence, sealer, author, category); err != nil {
			return err
		}
	}
	return persistence.ResealSettingsHistoryAndCertificates(ctx, store.SettingsHistoryReseal{Ring: sealer})
}

func resealCurrentSettings(ctx context.Context, persistence store.SettingsStore, sealer *settings.SettingsSealer,
	author store.SettingsAuthor, category config.Category,
) error {
	for ctx.Err() == nil {
		rows, err := persistence.ListCategories(ctx)
		if err != nil {
			return err
		}
		revisions := make(map[string]int64, len(rows))
		var current store.SettingsCategory
		for _, row := range rows {
			revisions[row.Category] = row.Revision
			if row.Category == string(category) {
				current = row
			}
		}
		if current.Revision == 0 {
			return store.NewErrNotFound("settings", string(category))
		}
		value, paths, err := sealer.ResealCategory(category, current.Value)
		if err != nil || len(paths) == 0 {
			return err
		}
		_, err = persistence.Save(ctx, &store.SettingsSave{
			Category: string(category), ExpectedRevision: current.Revision, ExpectedRevisions: revisions,
			Author: author, Value: value, ChangedPaths: paths, Ring: sealer,
		})
		var conflict *store.ErrConflict
		if !errors.As(err, &conflict) || store.IsSettingsMFAKeyConflict(err) || store.IsSettingsMailKeyConflict(err) {
			return err
		}
		if err := runtime.ReloadDataKey(ctx, persistence, sealer); err != nil {
			return err
		}
	}
	return ctx.Err()
}
