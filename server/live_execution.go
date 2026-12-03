// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package server

import (
	"context"
	"errors"
	"math"
	"reflect"
	"time"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

func placementHosts(cfg config.Execution) []config.ExecutionHost {
	if !cfg.Enabled {
		return nil
	}
	return cfg.Hosts
}

// executionHistory reads only sealed settings history. A grant stores its revision and host name.
type executionHistory struct {
	settings store.SettingsStore
	sealer   *settings.SettingsSealer
}

func (h executionHistory) hosts(ctx context.Context, rev int64) ([]config.ExecutionHost, error) {
	if h.settings == nil || h.sealer == nil {
		return nil, errors.New("execution settings history unavailable")
	}
	row, err := h.settings.GetRevision(ctx, "Execution", rev)
	if err != nil {
		return nil, err
	}
	var cfg config.Config
	if err = runtime.OpenCategory(ctx, h.settings, h.sealer, "Execution", row.Value, &cfg); err != nil {
		return nil, err
	}
	return placementHosts(cfg.Execution), nil
}

func (h executionHistory) match(settings config.Execution) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	before := int64(math.MaxInt64)
	for before > 1 {
		row, err := h.settings.PreviousRevision(ctx, "Execution", before)
		if err != nil {
			return 0, err
		}
		var cfg config.Config
		if err = runtime.OpenCategory(ctx, h.settings, h.sealer, "Execution", row.Value, &cfg); err == nil && reflect.DeepEqual(settings, cfg.Execution) {
			return row.Revision, nil
		}
		before = row.Revision
	}
	return 0, errors.New("execution settings revision unavailable")
}
