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
	settingsruntime "github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store/sqlstore"
)

func openSettings(ctx context.Context, environment config.Environment) (*sqlstore.SQLStore, *settings.SettingsSealer, error) {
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
	sealer, err := settingsruntime.OpenDataKey(ctx, db.Settings(), wrappingKey)
	if err != nil {
		return nil, nil, errors.Join(err, db.Close())
	}
	return db, sealer, nil
}

// ValidateConfig validates the installation's stored configuration.
func ValidateConfig(ctx context.Context, environment config.Environment) error {
	_, err := ShowEffectiveConfiguration(ctx, environment)
	return err
}

type EffectiveConfiguration struct {
	Document []byte
}

// ShowEffectiveConfiguration returns the validated, masked settings.
func ShowEffectiveConfiguration(ctx context.Context, environment config.Environment) (_ EffectiveConfiguration, resultErr error) {
	db, sealer, err := openSettings(ctx, environment)
	if err != nil {
		return EffectiveConfiguration{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	snapshot, err := settingsruntime.Load(ctx, db.Settings(), sealer)
	if err != nil {
		return EffectiveConfiguration{}, err
	}
	document, err := snapshot.Config.RedactedJSON()
	return EffectiveConfiguration{Document: document}, err
}
