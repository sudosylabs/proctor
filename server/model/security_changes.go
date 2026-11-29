// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import "time"

// SessionsRevoked names the committed revocations that view owners may need to
// observe. Token hashes are only needed for the immediate cache invalidation.
type SessionsRevoked struct {
	UserID         UserID
	SessionIDs     []SessionID
	FencedAttempts []SessionFencedAttempt
}

// SessionFencedAttempt identifies the committed suspension caused by revoking a Session.
type SessionFencedAttempt struct {
	SessionID       SessionID
	ExamID          ExamID
	SittingID       ExamSittingID
	AttemptID       ExamAttemptID
	CandidateUserID UserID
	ConnectionID    AttemptConnectionID
	FlagID          IntegrityFlagID
	SuspensionID    AttemptSuspensionID
	Revision        int64
	At              time.Time
}

// AuthorizationChanged asks view owners to refresh one user's projections
// after an authorization change commits.
type AuthorizationChanged struct {
	UserID UserID
}
