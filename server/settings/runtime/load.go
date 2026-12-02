// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

// Package runtime loads installation settings for a node or operator.
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"strconv"
	"strings"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

// OpenDataKey tries the copies sealed for the configured wrapping key.
func OpenDataKey(ctx context.Context, persistence store.SettingsStore, key *settings.SettingsKey) (*settings.SettingsSealer, error) {
	copies, err := persistence.ListKeys(ctx)
	if err != nil {
		return nil, err
	}
	return store.OpenSettingsKeyRing(copies, key)
}

// ReloadDataKey reads PostgreSQL and installs the key ring used by a running node.
func ReloadDataKey(ctx context.Context, persistence store.SettingsStore, sealer *settings.SettingsSealer) error {
	return sealer.Reload(func(wrappingKey *settings.SettingsKey) (*settings.SettingsSealer, error) {
		return OpenDataKey(ctx, persistence, wrappingKey)
	})
}

type dataKeyReloadError struct{ error }

func (e *dataKeyReloadError) Unwrap() error { return e.error }

// OpenCategory retries a failed open against the current data-key ring.
func OpenCategory(ctx context.Context, persistence store.SettingsStore, sealer *settings.SettingsSealer,
	category config.Category, value json.RawMessage, cfg *config.Config,
) error {
	if err := sealer.OpenCategory(category, value, cfg); err == nil {
		return nil
	}
	if err := ReloadDataKey(ctx, persistence, sealer); err != nil {
		return &dataKeyReloadError{err}
	}
	return sealer.OpenCategory(category, value, cfg)
}

// OSUser identifies the operating-system account running a host command.
func OSUser() string {
	account, err := user.Current()
	if err != nil || account == nil || strings.TrimSpace(account.Username) == "" || len(account.Username) > 255 {
		return "uid:" + strconv.Itoa(os.Geteuid())
	}
	return account.Username
}

// Fallback records the current revision the node rejected and the one it can run.
// Applied is zero when the category uses the compiled default.
type Fallback struct {
	Category config.Category
	Current  int64
	Applied  int64
}

type Snapshot struct {
	Config    config.Config
	Current   map[string]int64
	Applied   map[string]int64
	Fallbacks []Fallback
}

// Load reads current rows, then walks backward only for categories that fail
// decryption or validation. Revision ceilings decrease on every retry.
func Load(ctx context.Context, persistence store.SettingsStore, sealer *settings.SettingsSealer) (Snapshot, error) {
	rows, err := persistence.ListCategories(ctx)
	if err != nil {
		return Snapshot{}, err
	}

	defaults := config.Default()
	snapshot := Snapshot{Config: defaults.Clone(), Current: make(map[string]int64), Applied: make(map[string]int64)}
	rejected := make(map[config.Category]bool)
	for _, row := range rows {
		category := config.Category(row.Category)
		if !category.IsValid() {
			continue
		}
		snapshot.Current[row.Category] = row.Revision
		snapshot.Applied[row.Category] = row.Revision
		openErr := OpenCategory(ctx, persistence, sealer, category, row.Value, &snapshot.Config)
		if _, reloadFailed := errors.AsType[*dataKeyReloadError](openErr); reloadFailed {
			return Snapshot{}, openErr
		}
		rejected[category] = openErr != nil
	}

	for {
		for category := range invalidCategories(snapshot.Config) {
			rejected[category] = true
		}
		changed := false
		for _, category := range config.Categories() {
			if !rejected[category] || snapshot.Applied[string(category)] == 0 {
				continue
			}
			revision, err := olderRevision(ctx, persistence, sealer, category, snapshot.Applied[string(category)], &snapshot.Config, defaults)
			if err != nil {
				return Snapshot{}, err
			}
			snapshot.Applied[string(category)] = revision
			delete(rejected, category)
			changed = true
		}
		if !changed {
			break
		}
	}

	// Dependent settings can outlive the revision they were validated with.
	// Keep the other categories when replacing an incompatible dependency.
	for snapshot.Config.Validate() != nil {
		invalid := invalidCategories(snapshot.Config)
		changed := false
		for _, category := range config.Categories() {
			if !invalid[category] && !validationDependency(category, invalid) {
				continue
			}
			if err := copyCategory(category, &snapshot.Config, defaults); err != nil {
				return Snapshot{}, err
			}
			changed = changed || snapshot.Applied[string(category)] != 0
			snapshot.Applied[string(category)] = 0
		}
		if !changed {
			return Snapshot{}, errors.New("compiled configuration defaults are invalid")
		}
	}

	for _, category := range config.Categories() {
		name := string(category)
		current, applied := snapshot.Current[name], snapshot.Applied[name]
		if current != applied {
			snapshot.Fallbacks = append(snapshot.Fallbacks, Fallback{Category: category, Current: current, Applied: applied})
		}
	}
	return snapshot, nil
}

func olderRevision(ctx context.Context, persistence store.SettingsStore, sealer *settings.SettingsSealer,
	category config.Category, before int64, current *config.Config, defaults config.Config,
) (int64, error) {
	for before > 1 {
		revision, err := persistence.PreviousRevision(ctx, string(category), before)
		if store.IsNotFound(err) {
			break
		}
		if err != nil {
			return 0, err
		}
		next := current.Clone()
		openErr := OpenCategory(ctx, persistence, sealer, category, revision.Value, &next)
		if _, reloadFailed := errors.AsType[*dataKeyReloadError](openErr); reloadFailed {
			return 0, openErr
		}
		if openErr == nil && !invalidCategories(next)[category] {
			*current = next
			return revision.Revision, nil
		}
		before = revision.Revision
	}
	return 0, copyCategory(category, current, defaults)
}

func copyCategory(category config.Category, current *config.Config, source config.Config) error {
	document, err := category.Document(source)
	if err != nil {
		return err
	}
	return category.Decode(current, document)
}

func invalidCategories(cfg config.Config) map[config.Category]bool {
	invalid := make(map[config.Category]bool)
	var validation *config.ValidationError
	if !errors.As(cfg.Validate(), &validation) {
		return invalid
	}
	for _, field := range validation.Fields {
		prefix, _, _ := strings.Cut(field.Field, ".")
		prefix, _, _ = strings.Cut(prefix, "[")
		for _, category := range config.Categories() {
			if strings.EqualFold(strings.ReplaceAll(prefix, "_", ""), string(category)) {
				invalid[category] = true
				break
			}
		}
	}
	return invalid
}

func validationDependency(category config.Category, invalid map[config.Category]bool) bool {
	switch category {
	case "Cluster":
		return invalid["VFS"] || invalid["Cache"] || invalid["Server"]
	case "Server":
		return invalid["Metrics"] || invalid["Authentication"]
	case "Mail":
		return invalid["Authentication"]
	default:
		return false
	}
}

// CheckCategory returns a value-free validation error for a proposed snapshot.
func CheckCategory(snapshot config.Config) error {
	if snapshot.Validate() != nil {
		return errors.New("settings are invalid")
	}
	return nil
}
