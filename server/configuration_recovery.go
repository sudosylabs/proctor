// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/configuration"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/operator"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

// GetConfiguration reads a masked setting through the host recovery command.
func GetConfiguration(ctx context.Context, env config.Environment, path config.SettingPath) (json.RawMessage, error) {
	return withOfflineConfiguration(ctx, env, false, func(s *configuration.Service, inv invocation.Invocation) (json.RawMessage, error) {
		return s.GetField(ctx, inv, path)
	})
}

// SetConfiguration validates and changes one setting through the host recovery command.
func SetConfiguration(ctx context.Context, env config.Environment, path config.SettingPath, input []byte) error {
	_, err := withOfflineConfiguration(ctx, env, true, func(s *configuration.Service, inv invocation.Invocation) (store.SettingsCategory, error) {
		return s.SetField(ctx, inv, path, input)
	})
	return err
}

// RotateMFAKey generates and promotes a fresh primary, or retires a fallback
// after its rekey proof. The host command never receives key material.
func RotateMFAKey(ctx context.Context, env config.Environment, retire string) error {
	_, err := withOfflineConfiguration(ctx, env, true, func(s *configuration.Service, inv invocation.Invocation) (store.SettingsCategory, error) {
		return s.RotateMFAKey(ctx, inv, retire)
	})
	return err
}

// ConfigurationHistory reads settings revision metadata from the host.
func ConfigurationHistory(ctx context.Context, env config.Environment, category config.Category) ([]store.SettingsHistory, error) {
	return withOfflineConfiguration(ctx, env, false, func(s *configuration.Service, inv invocation.Invocation) ([]store.SettingsHistory, error) {
		return s.History(ctx, inv, category)
	})
}

// RollbackConfiguration restores a past value as a new revision from the host.
func RollbackConfiguration(ctx context.Context, env config.Environment, category config.Category, revision int64) error {
	_, err := withOfflineConfiguration(ctx, env, true, func(s *configuration.Service, inv invocation.Invocation) (store.SettingsCategory, error) {
		result, err := s.Rollback(ctx, inv, category, revision, nil)
		return result.SettingsCategory, err
	})
	return err
}

// Recovery must stay available when the operational settings cannot start a node.
func withOfflineConfiguration[T any](ctx context.Context, env config.Environment, write bool,
	run func(*configuration.Service, invocation.Invocation) (T, error),
) (value T, resultErr error) {
	user := runtime.OSUser()
	var seedAuthor string
	if write {
		seedAuthor = user
	}
	db, sealer, err := operator.OpenConfiguration(ctx, env, seedAuthor)
	if err != nil {
		return value, err
	}
	defer func() { resultErr = errors.Join(resultErr, db.Close()) }()
	return run(configuration.New(db.Settings(), sealer, nil, time.Now), invocation.Operator(user))
}
