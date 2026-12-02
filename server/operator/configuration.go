// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package operator

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/settings"
	settingsruntime "github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

func openSettings(ctx context.Context, environment config.Environment, seed bool) (*sqlstore.SQLStore, *settings.SettingsSealer, error) {
	if err := environment.Validate(); err != nil {
		return nil, nil, err
	}
	wrappingKey, err := settings.NewSettingsKey(environment.SettingsKey)
	if err != nil {
		return nil, nil, err
	}
	db, err := sqlstore.New(ctx, sqlstore.BootstrapSettings(environment.Database))
	if err != nil {
		return nil, nil, err
	}
	if seed {
		author, err := settingsruntime.OSUser()
		if err != nil {
			return nil, nil, errors.Join(err, db.Close())
		}
		if _, err := db.Settings().Seed(ctx, &store.SettingsSeed{WrappingKey: wrappingKey, OSUser: author}); err != nil {
			return nil, nil, errors.Join(err, db.Close())
		}
	}
	sealer, err := settingsruntime.OpenDataKey(ctx, db.Settings(), wrappingKey)
	if err != nil {
		return nil, nil, errors.Join(err, db.Close())
	}
	return db, sealer, nil
}

// GetConfiguration reads a stored category or one field with secrets masked.
func GetConfiguration(ctx context.Context, environment config.Environment, path config.SettingPath) (_ json.RawMessage, resultErr error) {
	db, sealer, err := openSettings(ctx, environment, false)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	current, err := currentSettings(ctx, db.Settings(), path.Category)
	if err != nil {
		return nil, err
	}
	cfg := config.Default()
	if err := sealer.OpenCategory(path.Category, current.Value, &cfg); err != nil {
		return nil, err
	}
	return path.MaskedValue(cfg)
}

func SetConfiguration(ctx context.Context, environment config.Environment, path config.SettingPath, input []byte) error {
	return editConfiguration(ctx, environment, path.Category, func(
		_ context.Context, _ store.SettingsStore, _ *settings.SettingsSealer, candidate *config.Config,
	) error {
		return path.Replace(candidate, input)
	})
}

func ConfigurationHistory(ctx context.Context, environment config.Environment, category config.Category) (_ []store.SettingsHistory, resultErr error) {
	if category != "" && !category.IsValid() {
		return nil, errors.New("unknown settings category")
	}
	db, _, err := openSettings(ctx, environment, false)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	return db.Settings().ListHistory(ctx, string(category))
}

func RollbackConfiguration(ctx context.Context, environment config.Environment, category config.Category, revision int64) error {
	if !category.IsValid() || revision < 1 {
		return errors.New("unknown settings category or revision")
	}
	return editConfiguration(ctx, environment, category, func(
		ctx context.Context, persistence store.SettingsStore, sealer *settings.SettingsSealer, candidate *config.Config,
	) error {
		selected, err := persistence.GetRevision(ctx, string(category), revision)
		if err != nil {
			return err
		}
		return sealer.OpenCategory(category, selected.Value, candidate)
	})
}

func editConfiguration(ctx context.Context, environment config.Environment, category config.Category,
	edit func(context.Context, store.SettingsStore, *settings.SettingsSealer, *config.Config) error,
) (resultErr error) {
	db, sealer, err := openSettings(ctx, environment, true)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	persistence := db.Settings()
	current, err := currentSettings(ctx, persistence, category)
	if err != nil {
		return err
	}
	snapshot, err := settingsruntime.Load(ctx, persistence, sealer)
	if err != nil {
		return err
	}
	previous := snapshot.Config
	// A corrupt current row can still be recovered using a valid revision.
	_ = sealer.OpenCategory(category, current.Value, &previous)
	candidate := previous.Clone()
	if err := edit(ctx, persistence, sealer, &candidate); err != nil {
		return err
	}
	if err := settingsruntime.CheckCategory(candidate); err != nil {
		return err
	}
	document, err := sealer.SealCategory(category, candidate)
	if err != nil {
		return err
	}
	osUser, err := settingsruntime.OSUser()
	if err != nil {
		return err
	}
	var paths []string
	for _, change := range config.Diff(previous, candidate) {
		paths = append(paths, change.Path)
	}
	_, err = persistence.Save(ctx, &store.SettingsSave{
		Category: string(category), ExpectedRevision: current.Revision, Value: document,
		Author: store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: osUser}, ChangedPaths: paths,
	})
	return err
}

func currentSettings(ctx context.Context, persistence store.SettingsStore, category config.Category) (store.SettingsCategory, error) {
	rows, err := persistence.ListCategories(ctx)
	if err != nil {
		return store.SettingsCategory{}, err
	}
	for _, row := range rows {
		if row.Category == string(category) {
			return row, nil
		}
	}
	return store.SettingsCategory{}, store.NewErrNotFound("settings", string(category))
}
