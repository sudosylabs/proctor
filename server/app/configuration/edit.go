// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"encoding/json"
	"errors"
	"maps"

	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

type Service struct {
	persistence store.SettingsStore
	sealer      *settings.SettingsSealer
}

func New(persistence store.SettingsStore, sealer *settings.SettingsSealer) *Service {
	return &Service{persistence: persistence, sealer: sealer}
}

func (s *Service) GetField(ctx context.Context, _ invocation.Invocation, path config.SettingPath) (json.RawMessage, error) {
	current, err := s.current(ctx, path.Category)
	if err != nil {
		return nil, err
	}
	cfg := config.Default()
	if err := s.sealer.OpenCategory(path.Category, current.Value, &cfg); err != nil {
		return nil, err
	}
	return path.MaskedValue(cfg)
}

func (s *Service) History(ctx context.Context, _ invocation.Invocation, category config.Category) ([]store.SettingsHistory, error) {
	if category != "" && !category.IsValid() {
		return nil, errors.New("unknown settings category")
	}
	return s.persistence.ListHistory(ctx, string(category))
}

func (s *Service) SetField(ctx context.Context, inv invocation.Invocation, path config.SettingPath, input []byte) (store.SettingsCategory, error) {
	return s.edit(ctx, inv, path.Category, nil, func(_, candidate *config.Config) error {
		return path.Replace(candidate, input)
	})
}

func (s *Service) Save(ctx context.Context, inv invocation.Invocation, category config.Category, draft json.RawMessage,
	expected map[string]int64,
) (store.SettingsCategory, error) {
	return s.edit(ctx, inv, category, expected, func(previous, candidate *config.Config) error {
		return category.RestoreMaskedDraft(*previous, draft, candidate)
	})
}

func (s *Service) Rollback(ctx context.Context, inv invocation.Invocation, category config.Category, revision int64,
	expected map[string]int64,
) (store.SettingsCategory, error) {
	if !category.IsValid() || revision < 1 {
		return store.SettingsCategory{}, errors.New("unknown settings category or revision")
	}
	return s.edit(ctx, inv, category, expected, func(_, candidate *config.Config) error {
		selected, err := s.persistence.GetRevision(ctx, string(category), revision)
		if err != nil {
			return err
		}
		return s.sealer.OpenCategory(category, selected.Value, candidate)
	})
}

func (s *Service) edit(ctx context.Context, inv invocation.Invocation, category config.Category, expected map[string]int64,
	change func(previous, candidate *config.Config) error,
) (store.SettingsCategory, error) {
	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: inv.OSUser()}
	if author.OSUser == "" {
		author = store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: inv.Principal().UserID}
		if !author.UserID.IsValid() {
			return store.SettingsCategory{}, errors.New("settings edit requires an actor")
		}
		if len(expected) == 0 {
			return store.SettingsCategory{}, store.NewErrConflict("settings", "revision", nil)
		}
	}
	current, err := s.current(ctx, category)
	if err != nil {
		return store.SettingsCategory{}, err
	}
	snapshot, err := runtime.Load(ctx, s.persistence, s.sealer)
	if err != nil {
		return store.SettingsCategory{}, err
	}
	if snapshot.Current[string(category)] != current.Revision || (expected != nil && !maps.Equal(expected, snapshot.Current)) {
		return store.SettingsCategory{}, store.NewErrConflict("settings", "revision", nil)
	}

	previous := snapshot.Config
	// A corrupt current row can still be recovered using a valid revision.
	_ = s.sealer.OpenCategory(category, current.Value, &previous)
	candidate := previous.Clone()
	if changeErr := change(&previous, &candidate); changeErr != nil {
		return store.SettingsCategory{}, changeErr
	}
	if validationErr := runtime.CheckCategory(candidate); validationErr != nil {
		return store.SettingsCategory{}, validationErr
	}
	document, err := s.sealer.SealCategory(category, candidate)
	if err != nil {
		return store.SettingsCategory{}, err
	}
	var paths []string
	for _, change := range config.Diff(previous, candidate) {
		paths = append(paths, change.Path)
	}
	return s.persistence.Save(ctx, &store.SettingsSave{
		Category: string(category), ExpectedRevision: current.Revision, ExpectedRevisions: snapshot.Current,
		Value: document, Author: author, ChangedPaths: paths,
	})
}

func (s *Service) current(ctx context.Context, category config.Category) (store.SettingsCategory, error) {
	rows, err := s.persistence.ListCategories(ctx)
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
