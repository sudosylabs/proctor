// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/idempotency"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

var forgetNodeErrors = apperror.StoreTable{
	Unavailable: "settings.unavailable",
	Rules: []apperror.StoreRule{
		{Kind: apperror.StoreNotFound, Entity: "node_settings", Code: "settings.not_found"},
		{Kind: apperror.StoreConflict, Entity: "node_settings", Constraint: "node_online", Code: "settings.node_online"},
	},
}

// ForgetNode removes the retained settings status of a stopped or offline server.
func (s *Service) ForgetNode(ctx context.Context, inv invocation.Invocation, hostname, idempotencyKey string) error {
	now := s.now()
	ttl := config.Default().Authentication.RecentAuthenticationTTL.Duration
	if s.reads.RecentAuthenticationTTL != nil {
		ttl = s.reads.RecentAuthenticationTTL()
	}
	if err := access.RequireStrongRecentSession(inv.Principal(), now, ttl); err != nil {
		return err
	}
	if s.authorizer == nil {
		return apperror.New("authorization.denied")
	}
	resource, err := s.authorizer.AuthorizeInstitution(ctx, inv, model.ActionClusterSettingsManage)
	if err != nil {
		return err
	}
	if strings.TrimSpace(hostname) == "" || !utf8.ValidString(hostname) || utf8.RuneCountInString(hostname) > 255 ||
		strings.ContainsRune(hostname, '/') || strings.ContainsFunc(hostname, unicode.IsControl) {
		return apperror.Invalid("request.invalid", "hostname")
	}
	value := map[string]any{"hostname": hostname}
	command, err := idempotency.Require(inv, store.SettingsForgetNodeOperation, idempotencyKey, value)
	if err != nil {
		return err
	}
	if s.auditor == nil {
		return access.AuditUnavailable(nil)
	}
	_, err = access.RunAudited(ctx, s.auditor.MutationAudit(), access.Mutation{
		Invocation: inv, Action: model.ActionClusterSettingsManage, Resource: resource,
		Operation: "forget_node", Value: value, At: now,
	}, func(ctx context.Context, reference access.MutationReference) (struct{}, error) {
		return struct{}{}, s.persistence.ForgetNode(ctx, &store.SettingsNodeForget{
			Hostname: hostname, AuditEventID: reference.ID, AuditAt: reference.MutationAt,
		}, command)
	}, forgetNodeErrors.Translate)
	return err
}
