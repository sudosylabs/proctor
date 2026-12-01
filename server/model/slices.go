// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

// CloneNonNilSlice copies values and returns an empty slice for nil input.
func CloneNonNilSlice[T any](values []T) []T {
	return append([]T{}, values...)
}
