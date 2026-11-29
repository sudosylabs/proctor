// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// revokeSession, revokeAllSessions and revokeAllSessionsCounted commit an
// already-authorized revocation and publish only its new effects. Callers own
// ownership checks, audit intent, public errors and mail, and set At, the
// instant the audit is stamped with.
func (s *Service) revokeSession(
	ctx context.Context,
	attempt access.Mutation,
	input *store.SessionRevocation,
	mapError func(error) error,
) error {
	result, err := access.RunAudited(
		ctx,
		s.auditor,
		attempt,
		func(ctx context.Context, reference access.MutationReference) (*store.SessionRevocationResult, error) {
			input.RevokedAt = reference.MutationAt
			input.AuditEventID, input.AuditAt = reference.ID, reference.MutationAt
			if err := input.Validate(); err != nil {
				return nil, err
			}
			return s.sessions.Revoke(ctx, input)
		},
		mapError,
	)
	if err != nil {
		return err
	}

	// The store reports a logout of an absent session as no affected session;
	// other single revocations keep their caller's not-found error.
	if result != nil && result.Session != nil {
		s.publishSessionsRevoked(ctx, input.UserID.String(), []*model.Session{result.Session}, result.TokenHashes, result.FencedAttempts...)
	}

	return nil
}

func (s *Service) revokeAllSessions(
	ctx context.Context,
	attempt access.Mutation,
	input *store.UserSessionsRevocation,
	mapError func(error) error,
	unchanged *bool,
) error {
	_, err := s.revokeAllSessionsCounted(ctx, attempt, input, mapError, unchanged)
	return err
}

// revokeAllSessionsCounted also reports how many sessions this call newly
// revoked; a replayed or no-op revocation reports zero.
func (s *Service) revokeAllSessionsCounted(
	ctx context.Context,
	attempt access.Mutation,
	input *store.UserSessionsRevocation,
	mapError func(error) error,
	unchanged *bool,
) (int, error) {
	result, err := access.RunAudited(
		ctx,
		s.auditor,
		attempt,
		func(ctx context.Context, reference access.MutationReference) (*store.UserSessionsRevocationResult, error) {
			input.RevokedAt = reference.MutationAt
			input.AuditEventID, input.AuditAt = reference.ID, reference.MutationAt
			if err := input.Validate(); err != nil {
				return nil, err
			}
			value, err := s.sessions.RevokeAllForUser(ctx, input)
			// Batch callers need the replay/no-op observation even when the
			// mutation fails; an unavailable audit attempt leaves it untouched.
			if unchanged != nil {
				*unchanged = input.Replayed || input.NoOp
			}

			return value, err
		},
		mapError,
	)
	if err != nil {
		return 0, err
	}
	if result == nil || input.Replayed || input.NoOp {
		return 0, nil
	}

	s.publishSessionsRevoked(ctx, input.UserID.String(), result.Sessions, result.TokenHashes, result.FencedAttempts...)
	return len(result.Sessions), nil
}

func (s *Service) publishSessionsRevoked(
	ctx context.Context,
	userID string,
	sessions []*model.Session,
	hashes []string,
	fenced ...model.SessionFencedAttempt,
) {
	if len(sessions) != 0 {
		s.security.SessionsRevoked(ctx, model.UserID(userID), sessionIDs(sessions), hashes, fenced...)
	}
}

func sessionIDs(sessions []*model.Session) []model.SessionID {
	ids := make([]model.SessionID, 0, len(sessions))
	for _, session := range sessions {
		if session != nil {
			ids = append(ids, session.ID)
		}
	}
	return ids
}
