// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import "context"

// SystemActivityCounts reports live exam activity across the installation.
type SystemActivityCounts struct {
	OpenSittings     int64
	ActiveAttempts   int64
	LiveEnvironments int64
}

// SystemActivityStore reads current counts without a cache.
type SystemActivityStore interface {
	Read(context.Context) (SystemActivityCounts, error)
}
