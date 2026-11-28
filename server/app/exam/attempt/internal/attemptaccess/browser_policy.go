// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attemptaccess

import "github.com/sudosylabs/proctor/server/store"

// CloneCandidateBrowserPolicy copies the candidate's frozen browser policy.
func CloneCandidateBrowserPolicy(value *store.CandidateBrowserPolicy) *store.CandidateBrowserPolicy {
	if value == nil {
		return nil
	}
	clone := *value
	clone.Policy = value.Policy.Clone()
	return &clone
}
