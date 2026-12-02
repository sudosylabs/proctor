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
	"time"

	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AdministratorNotices queues settings change notices for the current System Administrators.
type AdministratorNotices struct {
	Roles interface {
		GetByName(context.Context, string) (*model.Role, error)
	}
	Bindings interface {
		ListCurrentByRoles(context.Context, store.RoleBindingRoleListOptions) ([]*model.RoleBinding, error)
	}
	Users interface {
		Get(context.Context, model.UserID) (*model.User, error)
	}
	Mail     settingsNoticeComposer
	Delivery interface {
		EnqueueSettingsNotice(context.Context, *store.PreparedMail) error
	}
	Wake   func()
	Report func(context.Context, string, error)
}

type settingsNoticeComposer interface {
	Enabled() bool
	PrepareSettingsChange(mail.NoticePreparation, mail.SettingsChangeDetails) (*store.PreparedMail, error)
}

// Send queues notices to the other administrators after a settings change commits.
func (n AdministratorNotices) Send(ctx context.Context, institution model.Resource, actorID model.UserID, change store.SettingsCategory, paths []string) {
	if !n.Mail.Enabled() {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := n.enqueue(ctx, institution, actorID, change, paths); err != nil {
		// Delivery errors may identify recipients. Report only the bounded operation.
		n.Report(ctx, "settings.administrator_notice", errors.New("could not queue a settings notice"))
	}
}

func (n AdministratorNotices) enqueue(ctx context.Context, institution model.Resource, actorID model.UserID,
	change store.SettingsCategory, paths []string,
) error {
	actor, err := n.Users.Get(ctx, actorID)
	if err != nil {
		return err
	}
	role, err := n.Roles.GetByName(ctx, model.SystemAdministratorRoleName)
	if err != nil {
		return err
	}
	details := mail.SettingsChangeDetails{Actor: actor.Username, Category: config.Category(change.Category), Paths: paths}
	seen := map[model.UserID]bool{actorID: true}
	query := store.RoleBindingRoleListOptions{
		RoleIDs: []model.RoleID{role.ID}, Visibility: store.UserVisibilityScope{InstitutionWide: true}, Limit: 100,
	}
	var failed error
	queued := false
	defer func() {
		if queued {
			n.Wake()
		}
	}()
	for {
		bindings, err := n.Bindings.ListCurrentByRoles(ctx, query)
		if err != nil {
			return err
		}
		for _, binding := range bindings {
			if binding.ScopeType != model.RoleScopeInstitution || binding.ScopeID != institution.ID || seen[binding.UserID] {
				continue
			}
			seen[binding.UserID] = true
			user, err := n.Users.Get(ctx, binding.UserID)
			if err != nil {
				failed = err
				continue
			}
			if !user.IsActive() {
				continue
			}
			prepared, err := n.Mail.PrepareSettingsChange(mail.NoticePreparation{Recipient: user, At: change.UpdatedAt}, details)
			if err == nil && prepared != nil && prepared.Delivery.State == model.MailDeliveryQueued {
				err = n.Delivery.EnqueueSettingsNotice(ctx, prepared)
				queued = queued || err == nil
			}
			if err != nil {
				failed = err
			}
		}
		if len(bindings) < query.Limit {
			return failed
		}
		last := bindings[len(bindings)-1]
		query.BeforeCreatedAt, query.BeforeID = last.CreatedAt, last.ID
	}
}
