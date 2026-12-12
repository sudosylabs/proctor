// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/job"
	"github.com/sudosylabs/proctor/server/app/mail"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

// DeferredWork provides the durable queue, current author and conflict notice delivery.
type DeferredWork struct {
	Jobs  store.JobStore
	Users store.UserStore
	Mail  settingsNoticeComposer
	Wake  func()
}

// EnableDeferred connects the settings service to the job queue.
func (s *Service) EnableDeferred(work DeferredWork) { s.deferred = work }

type pendingCommand struct {
	ID string `json:"id"`
}

func applyJob(id model.JobID, pendingID, dedupe string, at, available time.Time) (*model.Job, error) {
	command, err := json.Marshal(pendingCommand{ID: pendingID})
	if err != nil {
		return nil, err
	}
	return model.NewJobWithDedupePolicy(id, model.JobTypeSettingsApply, command, dedupe, model.JobDedupePermanent, at, available, 8)
}

func (s *Service) schedule(ctx context.Context, candidate config.Config, input *store.SettingsSave, notify bool) (store.PendingSettings, error) {
	id := model.NewJobID()
	at := s.now()
	task, err := applyJob(id, id.String(), "settings.apply:"+id.String(), at, at)
	if err != nil {
		return store.PendingSettings{}, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		input.Value, err = s.sealer.SealCategory(config.Category(input.Category), candidate)
		if err != nil {
			return store.PendingSettings{}, err
		}
		pending, saveErr := s.persistence.ScheduleSettings(ctx, input, notify, task)
		if !store.IsSettingsDataKeyConflict(saveErr) {
			if saveErr == nil && s.deferred.Wake != nil {
				s.deferred.Wake()
			}
			return pending, saveErr
		}
		if attempt == 0 {
			if err = runtime.ReloadDataKey(ctx, s.persistence, s.sealer); err != nil {
				return store.PendingSettings{}, err
			}
		}
	}
	return store.PendingSettings{}, apperror.New("settings.data_key_conflict")
}

// CancelPending lets the author or a current category administrator cancel a pending draft.
func (s *Service) CancelPending(ctx context.Context, inv invocation.Invocation, id string) error {
	principal := inv.Principal()
	if principal.Validate() != nil || principal.CredentialType != model.CredentialSessionAccess {
		return apperror.New("authorization.denied")
	}
	draft, err := s.persistence.PendingDraft(ctx, id)
	if err != nil {
		return err
	}
	if draft.Author != inv.Principal().UserID {
		if err = s.authorize(ctx, inv, model.Action(config.Category(draft.Category).ManagePermission())); err != nil {
			return err
		}
	}
	return s.persistence.FinishPending(ctx, id, "canceled", "", inv.Principal().UserID, nil)
}

// DeferredModule registers the durable settings application job.
func (s *Service) DeferredModule() job.Module {
	descriptor := job.NewDescriptor(model.JobTypeSettingsApply, applyPendingJob{s})
	descriptor.Visibility = job.VisibilityDomain
	descriptor.PublicErrorCodes = []string{"dependency.unavailable", "job.command.invalid"}
	return job.Module{Jobs: []job.Registration{{Descriptor: descriptor}}}
}

type applyPendingJob struct{ s *Service }

func (h applyPendingJob) Run(ctx context.Context, execution job.Execution) job.Outcome {
	var command pendingCommand
	if json.Unmarshal(execution.Job.Command, &command) != nil || !model.IsValidOpaqueID(command.ID) {
		return job.PermanentFailure("job.command.invalid", errors.New("invalid deferred settings command"))
	}
	if err := h.s.applyPending(ctx, command.ID, execution.Job.ID); err != nil {
		return job.RetryableFailure("dependency.unavailable", errors.New("could not process the deferred settings change"))
	}
	return job.Outcome{Kind: job.OutcomeSucceeded, Result: json.RawMessage(`{}`)}
}

func (s *Service) waitForIdle(ctx context.Context, id string, parent model.JobID) error {
	at := s.now()
	next, err := applyJob(model.NewJobID(), id, "settings.apply:after:"+parent.String(), at, at.Add(30*time.Second))
	if err != nil {
		return err
	}
	_, _, err = s.deferred.Jobs.Enqueue(ctx, &store.JobEnqueue{Job: next})
	return err
}

func (s *Service) applyPending(ctx context.Context, id string, parent model.JobID) error {
	draft, err := s.persistence.PendingDraft(ctx, id)
	if err != nil {
		return err
	}
	if draft.State != "pending" {
		return nil
	}
	counts, err := s.reads.Activity.Read(ctx)
	if err != nil {
		return err
	}
	if counts.OpenSittings != 0 || counts.ActiveAttempts != 0 {
		return s.waitForIdle(ctx, id, parent)
	}
	category := config.Category(draft.Category)
	actor, err := s.deferred.Users.Get(ctx, draft.Author)
	if err != nil && !store.IsNotFound(err) {
		return err
	}
	resource, allowed, err := s.authorizer.CurrentInstitutionGrant(ctx, draft.Author, model.Action(category.ManagePermission()))
	if err != nil {
		return err
	}
	if !allowed || actor == nil || !actor.IsActive() {
		return s.persistence.FinishPending(ctx, id, "failed", "authorization.denied", draft.Author, nil)
	}
	// Rebuild the proposed configuration from today's values. A concurrent
	// change after validation is retried by the job with a fresh snapshot.
	prepared, err := s.prepare(ctx, category, nil, nil, func(_, candidate *config.Config) error {
		return runtime.OpenCategory(ctx, s.persistence, s.sealer, category, draft.Value, candidate)
	})
	if err != nil && prepared.revisions == nil {
		return err
	}
	if prepared.revisions[draft.Category] != draft.ExpectedRevisions[draft.Category] {
		same, compareErr := s.samePendingBase(ctx, category, draft.ExpectedRevisions[draft.Category], prepared.previous)
		if compareErr != nil {
			return compareErr
		}
		if !same {
			return s.pendingConflict(ctx, draft, actor)
		}
	}
	if prepared.draftError != nil {
		return s.persistence.FinishPending(ctx, id, "failed", "settings.invalid", draft.Author, nil)
	}
	if _, err = s.checkDraft(ctx, category, prepared, nil); err != nil {
		return s.persistence.FinishPending(ctx, id, "failed", "settings.test.failed", draft.Author, nil)
	}
	result, err := s.saveWithCurrentDataKey(ctx, prepared.candidate, &store.SettingsSave{
		Category: draft.Category, ExpectedRevision: prepared.revisions[draft.Category], ExpectedRevisions: prepared.revisions,
		Author: store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: draft.Author}, ChangedPaths: draft.ChangedPaths, PendingID: id,
	})
	if conflict, ok := errors.AsType[*store.ErrConflict](err); ok {
		if conflict.Resource == "pending_settings" {
			if conflict.Constraint == "activity" {
				return s.waitForIdle(ctx, id, parent)
			}
			return nil
		}
		if store.IsSettingsMFAKeyConflict(conflict) || store.IsSettingsMailKeyConflict(conflict) {
			return s.persistence.FinishPending(ctx, id, "failed", "settings.test.failed", draft.Author, nil)
		}
		if store.IsSettingsStorageMoveConflict(conflict) {
			return s.persistence.FinishPending(ctx, id, "failed", "settings.storage_move_conflict", draft.Author, nil)
		}
		return err
	}
	if err != nil {
		return err
	}
	if s.changed != nil {
		s.changed(ctx, result)
	}
	if draft.Notify && s.notify != nil {
		s.notify(ctx, resource, draft.Author, result, draft.ChangedPaths)
	}
	return nil
}

func (s *Service) samePendingBase(ctx context.Context, category config.Category, revision int64, current config.Config) (bool, error) {
	row, err := s.persistence.GetRevision(ctx, string(category), revision)
	if err != nil {
		return false, err
	}
	original := config.Default()
	if err = runtime.OpenCategory(ctx, s.persistence, s.sealer, category, row.Value, &original); err != nil {
		return false, err
	}
	before, err := category.Document(original)
	if err != nil {
		return false, err
	}
	after, err := category.Document(current)
	return bytes.Equal(before, after), err
}

func (s *Service) pendingConflict(ctx context.Context, draft store.PendingSettingsDraft, actor *model.User) error {
	var err error
	var prepared *store.PreparedMail
	if s.deferred.Mail != nil && s.deferred.Mail.Enabled() {
		prepared, err = s.deferred.Mail.PrepareSettingsChange(mail.NoticePreparation{Recipient: actor, At: s.now()}, mail.SettingsChangeDetails{
			Actor: actor.Username, Category: config.Category(draft.Category), Paths: draft.ChangedPaths, DeferredConflict: true,
		})
		if err != nil {
			return err
		}
	}
	return s.persistence.FinishPending(ctx, draft.ID, "failed", "settings.revision_conflict", draft.Author, prepared)
}
