// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"github.com/sudosylabs/proctor/server/app/apperror"
)

// AssistantStoreError presents a store refusal as the editor would see it,
// after the assistant's own rules.
func AssistantStoreError(err error, rules ...apperror.StoreRule) error {
	return storeError(storeErrors.With(rules...), err)
}
