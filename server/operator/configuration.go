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
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

// OpenConfiguration opens the settings Store for a host command. A nonempty
// seedAuthor allows recovery writes to initialize settings after migrations.
func OpenConfiguration(ctx context.Context, environment config.Environment, seedAuthor string) (*sqlstore.SQLStore, *settings.SettingsSealer, error) {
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
	if seedAuthor != "" {
		if _, err = db.Settings().Seed(ctx, &store.SettingsSeed{WrappingKey: wrappingKey, OSUser: seedAuthor}); err != nil {
			return nil, nil, errors.Join(err, db.Close())
		}
	}
	sealer, err := runtime.OpenDataKey(ctx, db.Settings(), wrappingKey)
	if err != nil {
		return nil, nil, errors.Join(err, db.Close())
	}
	return db, sealer, nil
}
