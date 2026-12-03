// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/app/access/accesstest"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/store"
)

type pendingWorkStore struct {
	editStore
	original store.SettingsRevision
	draft    store.PendingSettingsDraft
	write    *store.SettingsSave
	saveErr  error
	notice   *store.PreparedMail
}

func (s *pendingWorkStore) GetRevision(context.Context, string, int64) (store.SettingsRevision, error) {
	return s.original, nil
}
func (s *pendingWorkStore) PendingDraft(context.Context, string) (store.PendingSettingsDraft, error) {
	return s.draft, nil
}
func (s *pendingWorkStore) Save(_ context.Context, input *store.SettingsSave) (store.SettingsCategory, error) {
	if s.saveErr != nil {
		return store.SettingsCategory{}, s.saveErr
	}
	s.write = input
	return store.SettingsCategory{Category: input.Category, Revision: input.ExpectedRevision + 1}, nil
}
func (s *pendingWorkStore) FinishPending(_ context.Context, _, state, code string, _ model.UserID, notice *store.PreparedMail) error {
	s.notice = notice
	s.draft.State, s.draft.Failure = state, code
	return nil
}

type pendingActivity struct{ counts store.SystemActivityCounts }

func (a *pendingActivity) Read(context.Context) (store.SystemActivityCounts, error) {
	return a.counts, nil
}

type pendingJobs struct {
	store.JobStore
	next *model.Job
}

func (j *pendingJobs) Enqueue(_ context.Context, in *store.JobEnqueue) (*model.Job, bool, error) {
	j.next = in.Job
	return in.Job, true, nil
}

type pendingUsers struct{ store.UserStore }

func (pendingUsers) Get(_ context.Context, id model.UserID) (*model.User, error) {
	return &model.User{ID: id}, nil
}

func TestDeferredJobUsesCurrentGrantAndCheckedRevisions(t *testing.T) {
	t.Parallel()
	actor := model.NewUserID()
	category := config.Category("Authentication")
	raw, err := settings.GenerateSettingsSecret()
	require.NoError(t, err)
	key, err := settings.NewSettingsKey(raw)
	require.NoError(t, err)
	ring, _, err := key.NewDataKey(model.NewID())
	require.NoError(t, err)
	base := config.Default()
	base.Authentication.Bootstrap.Secret = "checked-base-secret-long-enough-for-bootstrap"
	value, err := ring.SealCategory(category, base)
	require.NoError(t, err)
	for _, scenario := range []string{"apply", "resealed", "stale", "revoked", "cancel"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			options := accesstest.Options{}
			if scenario != "revoked" && scenario != "cancel" {
				options.Grants = []accesstest.Grant{{UserID: actor, Actions: []model.Action{model.Action(category.ManagePermission()), model.Action(config.Category("Execution").ManagePermission())}}}
			}
			fixture := accesstest.New(t, options)
			id := model.NewID()
			persistence := &pendingWorkStore{draft: store.PendingSettingsDraft{PendingSettings: store.PendingSettings{
				ID: id, Category: string(category), State: "pending", Author: actor},
				Value: value, ExpectedRevisions: map[string]int64{string(category): 13, "Execution": 4},
				ChangedPaths: []string{"Authentication.SessionTTL"}, Notify: true}}
			activeRing := ring
			if scenario == "resealed" {
				// rotate-data re-encrypts the head, history and pending draft with the new primary key.
				activeRing, _, err = key.NewDataKey(model.NewID())
				require.NoError(t, err)
				persistence.draft.Value, err = activeRing.SealCategory(category, base)
				require.NoError(t, err)
			}
			current := base.Clone()
			rev := int64(13)
			if scenario == "resealed" || scenario == "stale" {
				rev++
			}
			if scenario == "stale" {
				current.Authentication.Bootstrap.Secret = "actually-edited-secret-long-enough-for-bootstrap"
			}
			head, err := activeRing.SealCategory(category, current)
			require.NoError(t, err)
			local, err := activeRing.SealCategory("Execution", current)
			require.NoError(t, err)
			persistence.rows = []store.SettingsCategory{{Category: string(category), Revision: rev, Value: head}, {Category: "Execution", Revision: 5, Value: local}}
			persistence.original.Value, err = activeRing.SealCategory(category, base)
			require.NoError(t, err)
			jobs := &pendingJobs{}
			service := New(persistence, activeRing, fixture.Authorizer, time.Now)
			activity := &pendingActivity{counts: store.SystemActivityCounts{ActiveAttempts: 1}}
			var published, notified int
			service.EnableAPI(Reads{Activity: activity}, func(context.Context, store.SettingsCategory) { published++ })
			service.EnableAuditAndNotices(fixture.Auditor, func(context.Context, model.Resource, model.UserID, store.SettingsCategory, []string) { notified++ })
			queue := &noticeQueue{enabled: true}
			service.EnableDeferred(DeferredWork{Jobs: jobs, Users: pendingUsers{}, Mail: queue})
			if scenario == "cancel" {
				principal := model.Principal{UserID: actor, SessionID: model.NewSessionID(), CredentialID: model.PrincipalCredentialID(model.NewID()),
					CredentialType:       model.CredentialSessionAccess,
					AuthenticationMethod: "password", AuthenticationStrength: model.AuthenticationMultiFactor, AuthenticatedAt: model.NowUTC(),
					ClientType: model.SessionClientWeb}
				require.NoError(t, service.CancelPending(ctx, invocation.New(principal, model.RequestMetadata{}), id))
				require.NoError(t, service.applyPending(ctx, id, model.NewJobID()))
				require.Equal(t, "canceled", persistence.draft.State)
				require.Nil(t, jobs.next)
				return
			}
			require.NoError(t, service.applyPending(ctx, id, model.NewJobID()))
			require.NotNil(t, jobs.next)
			require.Nil(t, persistence.write)
			activity.counts = store.SystemActivityCounts{}

			require.NoError(t, service.applyPending(ctx, id, jobs.next.ID))
			switch scenario {
			case "apply", "resealed":
				require.NotNil(t, persistence.write)
				require.Equal(t, map[string]int64{string(category): rev, "Execution": 5}, persistence.write.ExpectedRevisions)
				require.Equal(t, id, persistence.write.PendingID)
				require.Equal(t, 1, published)
				require.Equal(t, 1, notified)
				if scenario == "apply" {
					// A second job checked before Authentication committed sees its new revision.
					persistence.rows[0].Revision = rev + 1
					persistence.rows[0].Value = persistence.write.Value
					persistence.draft.Category = "Execution"
					persistence.draft.ExpectedRevisions = map[string]int64{string(category): 13, "Execution": 5}
					current.Execution.Owners++
					persistence.draft.Value, err = ring.SealCategory("Execution", current)
					require.NoError(t, err)
					require.NoError(t, service.applyPending(ctx, id, model.NewJobID()))
					require.Equal(t, "Execution", persistence.write.Category)
					require.Equal(t, rev+1, persistence.write.ExpectedRevisions[string(category)])
				}
			case "revoked", "stale":
				require.Nil(t, persistence.write)
				require.Equal(t, "failed", persistence.draft.State)
				code := "authorization.denied"
				if scenario == "stale" {
					code = "settings.revision_conflict"
					require.True(t, queue.details.DeferredConflict)
					require.Equal(t, actor, persistence.notice.Delivery.TargetUserID)
				}
				require.Equal(t, code, persistence.draft.Failure)
				require.Zero(t, published)
				require.Zero(t, notified)
			}
		})
	}
}
