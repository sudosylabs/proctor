// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type noticeRecipients struct {
	roleID   model.RoleID
	bindings []*model.RoleBinding
	users    map[model.UserID]*model.User
}

func (n noticeRecipients) GetByName(_ context.Context, name string) (*model.Role, error) {
	return &model.Role{ID: n.roleID, Name: name}, nil
}

func (n noticeRecipients) ListCurrentByRoles(context.Context, store.RoleBindingRoleListOptions) ([]*model.RoleBinding, error) {
	return n.bindings, nil
}

func (n noticeRecipients) Get(_ context.Context, id model.UserID) (*model.User, error) {
	return n.users[id], nil
}

type noticeQueue struct {
	store.MailStore
	enabled    bool
	recipients []model.UserID
	details    mail.SettingsChangeDetails
	failure    error
}

func (n *noticeQueue) Enabled() bool { return n.enabled }

func (n *noticeQueue) PrepareSettingsChange(in mail.NoticePreparation, details mail.SettingsChangeDetails) (*store.PreparedMail, error) {
	n.details = details
	return &store.PreparedMail{Delivery: &model.MailDelivery{TargetUserID: in.Recipient.ID, State: model.MailDeliveryQueued}}, nil
}

func (n *noticeQueue) EnqueueSettingsNotice(_ context.Context, in *store.PreparedMail) error {
	n.recipients = append(n.recipients, in.Delivery.TargetUserID)
	return n.failure
}

func TestSettingsAdministratorNoticeAfterSave(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"queued", "queue unavailable", "mail disabled"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			actor, other := model.NewUserID(), model.NewUserID()
			auth := accesstest.New(t, accesstest.Options{Grants: []accesstest.Grant{
				{UserID: actor, Actions: []model.Action{model.ActionLogSettingsManage}},
			}})
			cfg := config.Default()
			cfg.Log.Targets[0].Type = "file"
			cfg.Log.Targets[0].File = "old.log"
			cfg.Log.Targets[0].MaxSizeMB = 1
			raw, err := settings.GenerateSettingsSecret()
			require.NoError(t, err)
			key, err := settings.NewSettingsKey(raw)
			require.NoError(t, err)
			sealer, _, err := key.NewDataKey(model.NewID())
			require.NoError(t, err)
			document, err := sealer.SealCategory("Log", cfg)
			require.NoError(t, err)
			db := &editStore{rows: []store.SettingsCategory{{Category: "Log", Revision: 1, Value: document}}}
			service := New(db, sealer, auth.Authorizer, time.Now)
			queue := &noticeQueue{enabled: name != "mail disabled"}
			if name == "queue unavailable" {
				queue.failure = errors.New("queue unavailable")
			}
			recipients := noticeRecipients{
				roleID: model.NewRoleID(),
				users:  map[model.UserID]*model.User{actor: {ID: actor, Username: "operator"}, other: {ID: other}},
			}
			for _, id := range []model.UserID{actor, other, other} {
				recipients.bindings = append(recipients.bindings, &model.RoleBinding{UserID: id, ScopeType: model.RoleScopeInstitution, ScopeID: auth.Institution.ID.String()})
			}
			var wake, reports int
			notices := AdministratorNotices{Roles: recipients, Bindings: recipients, Users: recipients, Mail: queue, Delivery: queue,
				Wake: func() { wake++ }, Report: func(context.Context, string, error) { reports++ },
			}
			service.EnableAuditAndNotices(auth.Auditor, func(ctx context.Context, r model.Resource, actor model.UserID, result store.SettingsCategory, paths []string) {
				require.NotNil(t, db.save, "the notice follows the committed mutation")
				notices.Send(ctx, r, actor, result, paths)
			})
			inv := invocation.New(model.Principal{
				UserID: actor, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
				CredentialType: model.CredentialSessionAccess, AuthenticationMethod: "password",
				AuthenticationStrength: model.AuthenticationMultiFactor, AuthenticatedAt: time.Now(), ClientType: model.SessionClientWeb,
			}, model.RequestMetadata{RequestID: model.NewID()})
			cfg.Log.Targets[0].File = "do-not-include-this-value.log"
			draft, err := config.Category("Log").Document(cfg)
			require.NoError(t, err)
			_, err = service.Save(ctx, inv, "Log", draft, map[string]int64{"Log": 1})
			require.NoError(t, err)
			require.True(t, db.save.AuditID.IsValid())
			if !queue.enabled {
				require.Empty(t, queue.recipients)
				require.Zero(t, reports)
				return
			}
			require.Equal(t, []model.UserID{other}, queue.recipients)
			require.Equal(t, mail.SettingsChangeDetails{Actor: "operator", Category: "Log", Paths: []string{"Log.Targets.0.File"}}, queue.details)
			if queue.failure != nil {
				require.Equal(t, 1, reports)
				require.Zero(t, wake)
			} else {
				require.Equal(t, 1, wake)
				require.Zero(t, reports)
			}
		})
	}
}
