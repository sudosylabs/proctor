// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/config"
)

// Check contains only public identifiers and an outcome. A tester must discard
// transport errors because they may carry credentials or destination details.
type Check struct {
	Code   string
	Passed bool
	Field  string
}

// Tester checks one validated category on the answering node.
type Tester func(context.Context, config.Config) []Check

// Registry binds each settings category to its probe.
type Registry map[config.Category]Tester

// Validation reports a successful configuration validation for categories without external dependencies.
func Validation(context.Context, config.Config) []Check {
	return []Check{{Code: "settings.check.validation", Passed: true}}
}

// Localization checks the draft against the catalogs installed on this node.
func Localization(supports func(string) bool) Tester {
	return func(_ context.Context, cfg config.Config) []Check {
		return []Check{{Code: "settings.check.validation", Passed: supports != nil && supports(cfg.Localization.DefaultLocale)}}
	}
}

// Log checks the configured file targets using the server process credentials.
func Log(ctx context.Context, cfg config.Config) []Check {
	checks := Validation(ctx, cfg)
	for _, target := range cfg.Log.Targets {
		if target.Type == "file" {
			checks = append(checks, Check{Code: "settings.check.log_file", Passed: checkLogTarget(ctx, target)})
		}
	}
	return checks
}

// Run limits the time available to a category probe.
func (r Registry) Run(ctx context.Context, category config.Category, cfg config.Config) []Check {
	tester := r[category]
	if tester == nil {
		return []Check{{Code: "settings.check.unavailable"}}
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	checks := tester(ctx, cfg)
	if ctx.Err() != nil {
		return []Check{{Code: "settings.check.deadline"}}
	}
	return checks
}
