// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package notification

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestSittingRecountResolvesWhatNoLongerWaits(t *testing.T) {
	sittingID := model.NewExamSittingID()
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	event, err := model.NewAttemptAttentionChangedEvent(model.NewDomainEventID(), model.NowUTC(), model.AttemptAttentionChanged{
		AttemptID: model.NewExamAttemptID(), SittingID: sittingID, ExamID: model.NewExamID(), Change: model.AttemptAttentionHelpAnswered,
	})
	require.NoError(t, err)

	require.NoError(t, service.onAttentionChanged(t.Context(), *event))

	require.Equal(t, []string{sittingGroup(sittingID, "help"), sittingGroup(sittingID, "attention")}, inbox.resolved)
	require.Empty(t, inbox.published, "nothing waits, so nobody is told")
}

func TestClosedSittingSettlesWhatWasWaiting(t *testing.T) {
	sittingID := model.NewExamSittingID()
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})
	event, err := model.NewExamSittingEvent(model.NewDomainEventID(), model.DomainEventTopicExamSittingClosed, model.NowUTC(), sittingID, model.NewExamID())
	require.NoError(t, err)

	require.NoError(t, service.onSittingClosed(t.Context(), *event))

	require.Equal(t, []string{sittingGroup(sittingID, "help"), sittingGroup(sittingID, "attention")}, inbox.resolved)
	require.Empty(t, inbox.published, "the exam has no managers to tell")
}

func TestSittingNewsAlsoLooksForOverrideHolders(t *testing.T) {
	inbox := &fakeInbox{}
	service, _ := newTestService(t, inbox, accesstest.Options{})

	require.NoError(t, service.publishToSittingManagers(t.Context(), model.NewExamSittingID(), news{
		kind: model.NotificationExamSittingClosed, group: "exam_sitting:closed", subject: model.NewExamSittingID().String(),
	}))

	require.Equal(t, []model.Action{model.ActionExamSittingManageOverride}, inbox.actionsListed,
		"CanManageSitting decides which of them the sitting's scope admits")
}

func TestActionHoldersAreCheckedOneByOne(t *testing.T) {
	holder, actor, stranger := model.NewUserID(), model.NewUserID(), model.NewUserID()
	inbox := &fakeInbox{candidates: []model.UserID{holder, actor, stranger}}
	service, publisher := newTestService(t, inbox, accesstest.Options{Grants: []accesstest.Grant{
		{UserID: holder, Actions: []model.Action{model.ActionAccessPolicyView}},
		{UserID: actor, Actions: []model.Action{model.ActionAccessPolicyView}},
		{UserID: stranger, Actions: []model.Action{model.ActionMailView}},
	}})

	require.NoError(t, service.publishToActionHolders(t.Context(), model.ActionAccessPolicyView, actor, news{
		kind: model.NotificationDesktopReleaseRevoked, group: "desktop_compatibility:4", subject: "4",
		params: map[string]string{paramCount: "2"}, renotify: true,
	}))

	require.Len(t, inbox.published, 1)
	require.Equal(t, []model.UserID{holder}, inbox.published[0].Recipients, "the actor and a user without the action are left out")
	require.True(t, inbox.published[0].Renotify)
	requireAnnounced(t, publisher, holder, 1)
}

func TestPurgeStopsAtAShortBatch(t *testing.T) {
	inbox := &fakeInbox{purged: []int{purgeBatch, 12}}
	require.NoError(t, purge{inbox}.Run(t.Context()))
	require.Empty(t, inbox.purged, "a full batch is followed by another")
}

func (f *fakeInbox) Publish(_ context.Context, publication *store.NotificationPublication) (*store.NotificationChange, error) {
	f.published = append(f.published, *publication)
	change := &store.NotificationChange{NotificationID: publication.Notification.ID}
	for _, userID := range publication.Recipients {
		change.Changed = append(change.Changed, store.NotificationInboxCursor{UserID: userID, SyncCursor: 1})
	}
	return change, nil
}

func (f *fakeInbox) Resolve(_ context.Context, group string) (*store.NotificationChange, error) {
	f.resolved = append(f.resolved, group)
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	return &store.NotificationChange{}, nil
}

func (f *fakeInbox) ReconcileSittingAttention(ctx context.Context, projection *store.NotificationSittingProjection) (*store.NotificationChange, error) {
	suffix := "attention"
	if projection.Kind == model.NotificationExamSittingHelpWaiting {
		suffix = "help"
	}
	return f.Resolve(ctx, sittingGroup(projection.SittingID, suffix))
}

func (f *fakeInbox) ListExamManagers(context.Context, model.ExamSittingID, model.UserID, int) ([]model.UserID, error) {
	return nil, nil
}

func (f *fakeInbox) ListActionCandidates(_ context.Context, action model.Action, after model.UserID, _ int) ([]model.UserID, error) {
	f.actionsListed = append(f.actionsListed, action)
	if after != "" {
		return nil, nil
	}
	return f.candidates, nil
}

func (f *fakeInbox) Purge(context.Context, int) (int, error) {
	next := f.purged[0]
	f.purged = f.purged[1:]
	return next, nil
}
