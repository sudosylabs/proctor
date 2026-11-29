// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package access

import (
	"context"

	"github.com/sudosylabs/proctor/server/model"
)

// SessionInvalidator closes revoked sessions and clears committed credential changes.
type SessionInvalidator interface {
	SessionsRevoked(context.Context, model.UserID, []model.SessionID, []string, ...model.SessionFencedAttempt)
	AuthenticationCacheInvalidated(context.Context, model.UserID, []string)
}

// AuthorizationInvalidator invalidates established authorization after commit.
type AuthorizationInvalidator interface {
	InvalidateAuthorization(context.Context, model.UserID)
}

// SecurityInvalidator is the application access port for immediate invalidation.
type SecurityInvalidator interface {
	SessionInvalidator
	AuthorizationInvalidator
}
