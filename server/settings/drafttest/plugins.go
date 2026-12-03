// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/sudosylabs/proctor/server/config"
)

// Plugins checks both compiled plugins and any entries naming a missing plugin.
func Plugins(ids func() []string, validate func(context.Context, string, json.RawMessage) error) Tester {
	return func(ctx context.Context, cfg config.Config) []Check {
		names := slices.Collect(maps.Keys(cfg.Plugins))
		if ids != nil {
			names = append(names, ids()...)
		}
		slices.Sort(names)
		checks := Validation(ctx, cfg)
		for _, id := range slices.Compact(names) {
			passed := validate != nil && validate(ctx, id, cfg.Plugins[id].SecretsDocument()) == nil
			checks = append(checks, Check{Code: "settings.check.plugin_secrets", Field: "Plugins." + id + ".Secrets", Passed: passed})
		}
		return checks
	}
}
