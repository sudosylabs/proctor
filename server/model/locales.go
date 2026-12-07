// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "slices"

// locales are the languages with a message catalog under i18n. The server
// refuses to start when the catalogs differ from this list, so a new catalog
// is added here in the same change.
var locales = []string{"en"}

// Locales returns the language tags a person may choose, sorted.
func Locales() []string { return slices.Clone(locales) }

// IsLocale reports whether tag is exactly one of Locales.
func IsLocale(tag string) bool { return slices.Contains(locales, tag) }
