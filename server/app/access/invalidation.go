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

// SessionInvalidator closes the connections of revoked sessions. No session
// IDs closes nothing.
type SessionInvalidator interface {
	SessionsRevoked(context.Context, model.UserID, []model.SessionID, ...model.SessionFencedAttempt)
}

// AuthorizationInvalidator invalidates established authorization after commit.
// InvalidateAuthorization reconnects every connection of the user, and every
// connection subscribed to the user's view; an empty user ID reconnects all.
// InvalidateSessionAuthorization reconnects only one live Session's
// connections, for a change such as a step-up that no other Session sees.
type AuthorizationInvalidator interface {
	InvalidateAuthorization(context.Context, model.UserID)
	InvalidateSessionAuthorization(context.Context, model.UserID, model.SessionID)
}

// SecurityInvalidator is the application access port for immediate invalidation.
type SecurityInvalidator interface {
	SessionInvalidator
	AuthorizationInvalidator
}
