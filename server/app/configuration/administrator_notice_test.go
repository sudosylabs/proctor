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

	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/model"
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
			institution := model.Resource{ID: model.NewID()}
			queue := &noticeQueue{enabled: name != "mail disabled"}
			if name == "queue unavailable" {
				queue.failure = errors.New("queue unavailable")
			}
			recipients := noticeRecipients{
				roleID: model.NewRoleID(),
				users:  map[model.UserID]*model.User{actor: {ID: actor, Username: "operator"}, other: {ID: other}},
			}
			for _, id := range []model.UserID{actor, other, other} {
				recipients.bindings = append(recipients.bindings, &model.RoleBinding{UserID: id, ScopeType: model.RoleScopeInstitution, ScopeID: institution.ID})
			}
			var wake, reports int
			notices := AdministratorNotices{Roles: recipients, Bindings: recipients, Users: recipients, Mail: queue, Delivery: queue,
				Wake: func() { wake++ }, Report: func(context.Context, string, error) { reports++ },
			}
			notices.Send(ctx, institution, actor, store.SettingsCategory{Category: "Server", UpdatedAt: time.Now()}, []string{"Server.TLS.Mode"})
			if !queue.enabled {
				require.Empty(t, queue.recipients)
				require.Zero(t, reports)
				return
			}
			require.Equal(t, []model.UserID{other}, queue.recipients)
			require.Equal(t, mail.SettingsChangeDetails{Actor: "operator", Category: "Server", Paths: []string{"Server.TLS.Mode"}}, queue.details)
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
