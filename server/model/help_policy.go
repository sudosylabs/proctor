// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "fmt"

// HelpPolicyMaximumRequests bounds how many help requests one attempt may
// make, so a creator can't hand a candidate an unbounded way to call managers.
const HelpPolicyMaximumRequests = 20

// HelpPolicy says whether candidates may ask the exam's managers for help
// during an attempt, and how many times. It is frozen with the published
// revision; every request counts against Requests, whatever its answer.
type HelpPolicy struct {
	Enabled  bool
	Requests int
}

func (p HelpPolicy) Validate() error {
	if !p.Enabled {
		if p.Requests != 0 {
			return invalidModelError("HelpPolicy.Validate", "exam_policy_set", "help.requests", "a disabled help policy allows no requests", "")
		}
		return nil
	}
	if p.Requests < 1 || p.Requests > HelpPolicyMaximumRequests {
		return invalidModelError("HelpPolicy.Validate", "exam_policy_set", "help.requests", fmt.Sprintf("must be from 1 to %d", HelpPolicyMaximumRequests), "")
	}
	return nil
}

type helpPolicyWire struct {
	Enabled  bool `json:"enabled"`
	Requests int  `json:"requests"`
}
