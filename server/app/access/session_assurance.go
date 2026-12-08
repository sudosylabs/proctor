// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package access

import (
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
)

// RequireStrongRecentSession guards sensitive administrative use cases. The
// transport's check is only an early rejection; each use case must call this
// itself.
func RequireStrongRecentSession(
	principal model.Principal,
	now time.Time,
	recentAuthenticationTTL time.Duration,
) error {
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return InvalidTokenAppError()
	}
	if !principal.HasStrongAuthentication() {
		return apperror.New("authentication.strong_required")
	}
	if !principal.IsRecentlyAuthenticated(now, recentAuthenticationTTL) {
		return apperror.New("authentication.reauthentication_required")
	}
	return nil
}

// RequireRecentSession requires a valid Session with recent user verification.
func RequireRecentSession(principal model.Principal, now time.Time, ttl time.Duration) error {
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return InvalidTokenAppError()
	}
	if !principal.IsRecentlyAuthenticated(now, ttl) {
		return apperror.New("authentication.reauthentication_required")
	}
	return nil
}
