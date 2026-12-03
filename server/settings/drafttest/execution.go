// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package drafttest

import (
	"context"
	"fmt"

	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/platform/executionhost"
)

// Execution checks each configured host in list order with its own TLS identity and token.
func Execution(ctx context.Context, cfg config.Config) []Check {
	checks := Validation(ctx, cfg)
	for i, host := range cfg.Execution.Hosts {
		addresses, err := Resolve(ctx, host.Address)
		passed := false
		if err == nil {
			for _, addr := range addresses {
				host.Address = addr
				if executionhost.Probe(ctx, host) {
					passed = true
					break
				}
			}
		}
		checks = append(checks, Check{Code: "settings.check.execution_host", Field: fmt.Sprintf("Execution.Hosts.%d", i), Passed: passed})
	}
	return checks
}
