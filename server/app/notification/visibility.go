// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// actionAudience names the institution action a kind's readers must still
// hold. Kinds sent to one account (its own jobs, imports and security news)
// stay visible to it; sitting kinds follow the sitting's manage rule.
var actionAudience = map[model.NotificationKind]model.Action{
	model.NotificationDesktopReleaseRevoked:    model.ActionAccessPolicyView,
	model.NotificationMailDeliveryFailing:      model.ActionMailView,
	model.NotificationExecutionHostUnreachable: model.ActionSettingsView,
}

func sittingKind(kind model.NotificationKind) bool {
	return kind.Subject() == model.NotificationSubjectExamSitting
}

// present checks each item against the reader's current access and renders
// it. It returns the IDs of items the reader may no longer see and has not
// dismissed, for the caller to dismiss. A check that fails hides the item
// without dismissing it, so a passing outage loses nothing.
func (s *Service) present(ctx context.Context, userID model.UserID, rows []store.NotificationItem) ([]Item, []model.NotificationID, error) {
	visible := visibilityCache{service: s, userID: userID, sittings: map[model.ExamSittingID]verdict{}, actions: map[model.Action]verdict{}}
	items := make([]Item, len(rows))
	var gone []model.NotificationID
	var query store.NotificationNameQuery
	for i, row := range rows {
		items[i].NotificationItem = row
		switch visible.check(ctx, &row.Notification) {
		case denied:
			items[i].Hidden = true
			if !row.DismissedAt.Valid {
				gone = append(gone, row.Notification.ID)
			}
			continue
		case unknown:
			items[i].Hidden = true
			continue
		}
		addNameQuery(&query, &row.Notification)
	}

	names, err := s.inbox.Names(ctx, query)
	if err != nil {
		return nil, nil, storeErrors.Translate(err)
	}
	for i := range items {
		if items[i].Hidden {
			items[i].Notification = hiddenNotification(&items[i].Notification)
			items[i].Message = hiddenMessage()
			continue
		}
		items[i].Message = render(&items[i].Notification, nameOf(&items[i].Notification, names))
	}
	return items, gone, nil
}

// hiddenNotification keeps only what the reader's own row and the inbox
// order need, so a hidden item tells nothing about its subject.
func hiddenNotification(n *model.Notification) model.Notification {
	return model.Notification{ID: n.ID, Kind: n.Kind, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, ResolvedAt: n.ResolvedAt}
}

type verdict int

const (
	allowed verdict = iota
	denied
	unknown
)

// visibilityCache answers each sitting and action once per read.
type visibilityCache struct {
	service  *Service
	userID   model.UserID
	sittings map[model.ExamSittingID]verdict
	actions  map[model.Action]verdict
}

func (v *visibilityCache) check(ctx context.Context, n *model.Notification) verdict {
	if sittingKind(n.Kind) {
		sittingID, err := model.ParseExamSittingID(n.SubjectID)
		if err != nil {
			return denied
		}
		if cached, ok := v.sittings[sittingID]; ok {
			return cached
		}
		v.sittings[sittingID] = decide(v.service.sittings.CanManageSitting(ctx, v.userID, sittingID))
		return v.sittings[sittingID]
	}
	action, guarded := actionAudience[n.Kind]
	if !guarded {
		return allowed
	}
	if cached, ok := v.actions[action]; ok {
		return cached
	}
	_, granted, err := v.service.authorizer.CurrentInstitutionGrant(ctx, v.userID, action)
	v.actions[action] = decide(granted, err)
	return v.actions[action]
}

func decide(granted bool, err error) verdict {
	switch {
	case err != nil:
		return unknown
	case granted:
		return allowed
	}
	return denied
}

func addNameQuery(query *store.NotificationNameQuery, n *model.Notification) {
	switch messageSpecs[n.Kind].name {
	case examTitleName:
		if id, err := model.ParseExamSittingID(n.SubjectID); err == nil {
			query.SittingIDs = append(query.SittingIDs, id)
		}
	case roleName:
		if id, err := model.ParseRoleID(n.Params[paramRoleID]); err == nil {
			query.RoleIDs = append(query.RoleIDs, id)
		}
	case desktopRegistrationName:
		if id, err := model.ParseDesktopRegistrationID(n.SubjectID); err == nil {
			query.DesktopRegistrationIDs = append(query.DesktopRegistrationIDs, id)
		}
	}
}

func nameOf(n *model.Notification, names *store.NotificationNames) string {
	switch messageSpecs[n.Kind].name {
	case examTitleName:
		return names.ExamTitles[model.ExamSittingID(n.SubjectID)]
	case roleName:
		return names.RoleNames[model.RoleID(n.Params[paramRoleID])]
	case desktopRegistrationName:
		return names.DesktopRegistrations[model.DesktopRegistrationID(n.SubjectID)]
	case hostParamName:
		return n.Params[paramHost]
	}
	return ""
}
