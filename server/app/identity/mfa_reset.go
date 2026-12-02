// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// ResetUserMFACommand records an institution-assisted verification.
// VerificationReference points at the institution's record and must not
// contain documents, passwords, factor secrets or recovery codes.
type ResetUserMFACommand struct {
	UserID                model.UserID
	IdentityVerified      bool
	Reason                string
	VerificationReference string
}

// ResetUserMFA removes another user's second factor after institution-assisted
// identity verification and requires reenrollment.
func (s *Service) ResetUserMFA(ctx context.Context, inv invocation.Invocation, command ResetUserMFACommand) error {
	s = s.forOperation()
	principal := inv.Principal()
	if err := s.requireMFAStrongRecentSession(principal); err != nil {
		return err
	}
	if err := s.requireMFAEnabled(); err != nil {
		return err
	}

	reason, reference := strings.TrimSpace(command.Reason), strings.TrimSpace(command.VerificationReference)
	if !command.UserID.IsValid() ||
		command.UserID == principal.UserID ||
		!command.IdentityVerified ||
		reason == "" ||
		utf8.RuneCountInString(reason) > 512 ||
		reference == "" ||
		utf8.RuneCountInString(reference) > 128 {
		return apperror.New("authentication.mfa.reset_invalid")
	}

	resource := model.Resource{Type: model.ResourceUser, ID: command.UserID.String()}
	if err := s.authorizer.Authorize(ctx, inv, model.ActionUserMFAReset, resource); err != nil {
		return err
	}

	at := model.TimeUTC(s.now())
	prepared, err := s.prepareMFANotice(ctx, command.UserID, mail.MFANoticeReset, at)
	if err != nil {
		return err
	}

	auditID, err := s.beginMFAAudit(ctx, inv, model.ActionUserMFAReset, resource, map[string]any{
		"identity_verified":      true,
		"reason":                 reason,
		"verification_reference": reference,
	})
	if err != nil {
		return err
	}

	result, err := s.mfaCredentials.Reset(ctx, &store.MFAAssistedReset{
		Principal:               principal,
		UserID:                  command.UserID,
		IdentityVerified:        true,
		Reason:                  reason,
		VerificationReference:   reference,
		RecentAuthenticationTTL: s.recentAuthenticationTTL,
		AuditEventID:            auditID,
		Capabilities:            AccessDeploymentCapabilities(s.capabilities.Snapshot()),
		Notice:                  mfaSecurityNotice(prepared),
		NoticeAt:                at,
	})
	if err != nil {
		return s.failMFAMutation(ctx, auditID, err)
	}
	if result == nil || result.Recovery == nil {
		return authenticationUnavailable(errors.New("MFA reset returned no recovery state"))
	}

	s.security.SessionsRevoked(ctx, command.UserID, mfaResetSessionIDs(result.Sessions), result.AccessTokenHashes, result.FencedAttempts...)
	s.publishUserChanged(ctx, command.UserID)
	return nil
}

func mfaResetSessionIDs(sessions []*model.Session) []model.SessionID {
	ids := make([]model.SessionID, 0, len(sessions))
	for _, session := range sessions {
		ids = append(ids, session.ID)
	}
	return ids
}
