// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/app/events"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/model"
)

// tokenExpiryNotice is how far ahead a token's owner hears it will expire.
const tokenExpiryNotice = 7 * 24 * time.Hour

func (s *Service) accountSubscriptions() []events.Subscription {
	return []events.Subscription{
		{Key: "notification:desktop_registration_created", Topic: model.DomainEventTopicDesktopRegistrationCreated, Handle: s.onDesktopRegistered},
		{Key: "notification:sessions_ended", Topic: model.DomainEventTopicSessionsEnded, Handle: s.onSessionsEnded},
		{Key: "notification:role_binding_changed", Topic: model.DomainEventTopicRoleBindingChanged, Handle: s.onRoleBindingChanged},
	}
}

func (s *Service) onDesktopRegistered(ctx context.Context, event model.DomainEvent) error {
	created, err := model.DecodeDomainEventData[model.DesktopRegistrationCreated](&event, model.DomainEventTopicDesktopRegistrationCreated)
	if err != nil {
		return err
	}
	id := created.RegistrationID.String()
	return s.publish(ctx, news{kind: model.NotificationDesktopRegistered, group: "desktop_registration:" + id, subject: id},
		[]model.UserID{created.UserID})
}

func (s *Service) onSessionsEnded(ctx context.Context, event model.DomainEvent) error {
	ended, err := model.DecodeDomainEventData[model.SessionsEnded](&event, model.DomainEventTopicSessionsEnded)
	if err != nil {
		return err
	}
	by := endedByAccount
	if ended.ByAdministrator {
		by = endedByAdmin
	}
	for _, sessionID := range ended.SessionIDs {
		id := sessionID.String()
		if err = s.publish(ctx, news{
			kind: model.NotificationSessionEnded, group: "session:" + id + ":ended", subject: id,
			params: map[string]string{paramEndedBy: by},
		}, []model.UserID{ended.UserID}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) onRoleBindingChanged(ctx context.Context, event model.DomainEvent) error {
	changed, err := model.DecodeDomainEventData[model.RoleBindingChanged](&event, model.DomainEventTopicRoleBindingChanged)
	if err != nil {
		return err
	}
	// A person who changed their own role already knows.
	if changed.ActorUserID == changed.UserID {
		return nil
	}
	change := changeGranted
	if changed.Ended {
		change = changeEnded
	}
	id := changed.BindingID.String()
	// Ending reuses the grant's group: the item now says the role ended and
	// is unread again.
	return s.publish(ctx, news{
		kind: model.NotificationRoleChanged, group: "role_binding:" + id, subject: id,
		params: map[string]string{paramChange: change, paramRoleID: changed.RoleID.String()}, renotify: true,
	}, []model.UserID{changed.UserID})
}

// tokenExpiry recomputes the open expiry notices: one for each enabled token
// expiring soon, and none for a token revoked, disabled or expired since. It
// reads both sets a page at a time, so its queries stay bounded however many
// tokens there are.
type tokenExpiry struct{ service *Service }

func (s *Service) tokenExpiryTask() job.PeriodicTask {
	return job.PeriodicTask{Name: "notification.token_expiry", Interval: time.Hour, Runner: tokenExpiry{s}}
}

func tokenExpiryGroup(id model.PersonalAccessTokenID) string {
	return "personal_access_token:" + id.String() + ":expiring"
}

func (t tokenExpiry) Run(ctx context.Context) error {
	expiring := map[string]bool{}
	var after model.PersonalAccessTokenID
	for {
		tokens, err := t.service.inbox.ListExpiringTokens(ctx, tokenExpiryNotice, after, audiencePage)
		if err != nil {
			return err
		}
		for _, token := range tokens {
			group := tokenExpiryGroup(token.ID)
			if err = t.service.publish(ctx, news{kind: model.NotificationTokenExpiring, group: group, subject: token.ID.String()},
				[]model.UserID{token.UserID}); err != nil {
				return err
			}
			expiring[group] = true
		}
		if len(tokens) < audiencePage {
			break
		}
		after = tokens[len(tokens)-1].ID
	}
	var afterGroup string
	for {
		groups, err := t.service.inbox.ListOpenGroups(ctx, model.NotificationTokenExpiring, afterGroup, audiencePage)
		if err != nil {
			return err
		}
		for _, group := range groups {
			if !expiring[group] {
				if err = t.service.resolve(ctx, group); err != nil {
					return err
				}
			}
		}
		if len(groups) < audiencePage {
			return nil
		}
		afterGroup = groups[len(groups)-1]
	}
}
