// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package job

import (
	"github.com/sudosylabs/proctor/server/app/events"
)

// Module contributes the jobs, recurring tasks, durable subscriptions and
// post-commit job observers of a feature to the runtime.
type Module struct {
	Jobs          []Registration
	Tasks         []PeriodicTask
	Subscriptions []events.Subscription
	Observers     []ChangeListener
}
