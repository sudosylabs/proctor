// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package configuration

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/drafttest"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

// ErrEditingUnavailable marks a category that the API can read but cannot save.
var ErrEditingUnavailable = errors.New("this category cannot be edited in Desktop yet")

// Service edits installation settings for authenticated callers and host operators.
type Service struct {
	deferred    DeferredWork
	tests       DraftTests
	authorizer  *access.Authorizer
	now         func() time.Time
	persistence store.SettingsStore
	sealer      *settings.SettingsSealer
	reads       Reads
	changed     func(context.Context, store.SettingsCategory)
	auditor     *access.Auditor
	notify      func(context.Context, model.Resource, model.UserID, store.SettingsCategory, []string)

	recentAuthenticationTTL func() time.Duration
}

// New constructs the shared configuration use case.
func New(persistence store.SettingsStore, sealer *settings.SettingsSealer, authorizer *access.Authorizer, now func() time.Time) *Service {
	return &Service{persistence: persistence, sealer: sealer, authorizer: authorizer, now: now}
}

// SetRecentAuthenticationTTL supplies the running sign-in window for server removal.
func (s *Service) SetRecentAuthenticationTTL(ttl func() time.Duration) {
	s.recentAuthenticationTTL = ttl
}

// GetField reads a setting with stored secrets masked.
func (s *Service) GetField(ctx context.Context, inv invocation.Invocation, path config.SettingPath) (json.RawMessage, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return nil, err
	}
	current, err := s.current(ctx, path.Category)
	if err != nil {
		return nil, err
	}
	cfg := config.Default()
	if err := runtime.OpenCategory(ctx, s.persistence, s.sealer, path.Category, current.Value, &cfg); err != nil {
		return nil, err
	}
	return path.MaskedValue(cfg)
}

// History reads revision metadata for one category or the whole installation.
func (s *Service) History(ctx context.Context, inv invocation.Invocation, category config.Category) ([]store.SettingsHistory, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return nil, err
	}
	if category != "" && !category.IsValid() {
		return nil, errors.New("unknown settings category")
	}
	return s.persistence.ListHistory(ctx, string(category))
}

// ChangeResult includes any nonblocking warnings from validating the committed revision.
type ChangeResult struct {
	LockoutRisk bool
	PendingID   string
	store.SettingsCategory
	Warnings []drafttest.Check
}

// SetField replaces one field through the host recovery path.
func (s *Service) SetField(ctx context.Context, inv invocation.Invocation, path config.SettingPath, input []byte) (store.SettingsCategory, error) {
	result, err := s.edit(ctx, inv, path.Category, nil, "set", 0, nil, func(_, candidate *config.Config) error {
		return path.Replace(candidate, input)
	})
	return result.SettingsCategory, err
}

// Save validates the whole configuration and commits against the expected revisions.
func (s *Service) Save(ctx context.Context, inv invocation.Invocation, category config.Category, draft json.RawMessage,
	expected map[string]int64,
) (ChangeResult, error) {
	return s.edit(ctx, inv, category, expected, "save", 0, draft, func(previous, candidate *config.Config) error {
		return category.RestoreMaskedDraft(*previous, draft, candidate)
	})
}

// Schedule validates a draft and enqueues it for the first quiet interval.
func (s *Service) Schedule(ctx context.Context, inv invocation.Invocation, category config.Category, draft json.RawMessage,
	expected map[string]int64,
) (ChangeResult, error) {
	return s.edit(ctx, inv, category, expected, "schedule", 0, draft, func(previous, candidate *config.Config) error {
		return category.RestoreMaskedDraft(*previous, draft, candidate)
	})
}

// Rollback restores a past value as a new revision.
func (s *Service) Rollback(ctx context.Context, inv invocation.Invocation, category config.Category, revision int64,
	expected map[string]int64,
) (ChangeResult, error) {
	if !category.IsValid() || revision < 1 {
		return ChangeResult{}, errors.New("unknown settings category or revision")
	}
	return s.edit(ctx, inv, category, expected, "rollback", revision, nil, func(_, candidate *config.Config) error {
		selected, err := s.persistence.GetRevision(ctx, string(category), revision)
		if err != nil {
			return err
		}
		return runtime.OpenCategory(ctx, s.persistence, s.sealer, category, selected.Value, candidate)
	})
}

func (s *Service) edit(ctx context.Context, inv invocation.Invocation, category config.Category, expected map[string]int64,
	operation string, rollbackRevision int64, submitted json.RawMessage, change func(previous, candidate *config.Config) error,
) (_ ChangeResult, resultErr error) {
	var institution model.Resource
	var auditID model.AuditEventID

	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: inv.OSUser()}
	if author.OSUser == "" {
		var err error
		institution, err = s.authorizeInstitution(ctx, inv, model.Action(category.ManagePermission()))
		if err != nil {
			return ChangeResult{}, err
		}
		if s.auditor == nil {
			return ChangeResult{}, access.AuditUnavailable(nil)
		}
		attempt, err := s.auditor.BeginCriticalAction(ctx, inv.Principal(), model.ActionConfigurationChange,
			institution, inv.RequestMetadata(), settingsAuditAttempt{
				Operation: operation, Category: category, ExpectedRevision: expected[string(category)], RestoredRevision: rollbackRevision,
			}, nil)
		if err != nil {
			return ChangeResult{}, err
		}
		auditID = attempt.ID
		defer func() {
			if resultErr != nil {
				_, auditErr := s.auditor.CompleteCriticalAction(ctx, auditID, model.AuditStatusFail, settingsFailureCode(resultErr), nil)
				if auditErr != nil {
					resultErr = auditErr
				}
			}
		}()
		author = store.SettingsAuthor{Kind: store.SettingsAuthorUser, UserID: inv.Principal().UserID}
		description, _ := category.Description()
		if !description.EditableInDesktop {
			return ChangeResult{}, ErrEditingUnavailable
		}
		if len(expected) == 0 {
			return ChangeResult{}, store.NewErrConflict("settings", "revision", nil)
		}
	}
	prepared, err := s.prepare(ctx, category, expected, submitted, change)
	if err != nil {
		if prepared.draftError != nil && inv.OSUser() == "" {
			return ChangeResult{}, apperror.New("settings.invalid").Wrap(&InvalidDraftError{Problems: draftProblems(category, prepared.draftError)})
		}
		if _, invalid := errors.AsType[*config.ValidationError](err); invalid {
			return ChangeResult{}, errors.New("settings are invalid")
		}
		return ChangeResult{}, err
	}
	paths := make([]string, 0, len(prepared.changes))
	var notify, lockoutRisk bool
	for _, changed := range prepared.changes {
		if changed.Reauthenticate && inv.OSUser() == "" {
			if assuranceErr := access.RequireStrongRecentSession(inv.Principal(), s.now(), prepared.recentAuthenticationTTL); assuranceErr != nil {
				return ChangeResult{}, assuranceErr
			}
		}
		paths = append(paths, changed.Path)
		notify = notify || changed.NotifyAdministrators
		lockoutRisk = lockoutRisk || changed.LockoutRisk
	}
	var warnings []drafttest.Check
	if inv.OSUser() == "" {
		warnings, err = s.checkBeforeSave(ctx, inv, category, prepared)
		if err != nil {
			return ChangeResult{}, err
		}
	}
	input := &store.SettingsSave{
		Category: string(category), ExpectedRevision: prepared.revisions[string(category)], ExpectedRevisions: prepared.revisions,
		Author: author, ChangedPaths: paths, AuditID: auditID,
	}
	if operation == "schedule" {
		if !slices.ContainsFunc(prepared.changes, func(change config.SettingChange) bool { return change.AffectsExams }) {
			return ChangeResult{}, apperror.New("settings.invalid").WithField("apply_when_idle", "The change does not affect exams.")
		}
		pending, scheduleErr := s.schedule(ctx, prepared.candidate, input, notify)
		return ChangeResult{LockoutRisk: lockoutRisk, SettingsCategory: store.SettingsCategory{Category: string(category), Revision: input.ExpectedRevision},
			PendingID: pending.ID, Warnings: warnings}, scheduleErr
	}
	saved, err := s.saveWithCurrentDataKey(ctx, prepared.candidate, input)
	if store.IsSettingsMailKeyConflict(err) {
		if inv.OSUser() != "" {
			return ChangeResult{}, errors.New("keep mail keys in use configured until queued deliveries finish or rekey succeeds")
		}
		return ChangeResult{}, apperror.New("settings.test.failed").WithField("settings.check.mail_keys", "failed")
	}
	if store.IsSettingsMFAKeyConflict(err) {
		if inv.OSUser() != "" {
			return ChangeResult{}, errors.New("MFA keys still in use must remain configured until rekey succeeds")
		}
		return ChangeResult{}, apperror.New("settings.test.failed").WithField("settings.check.mfa_keys", "failed")
	}
	if err == nil {
		if s.changed != nil {
			s.changed(ctx, saved)
		}
		if notify && s.notify != nil && author.Kind == store.SettingsAuthorUser {
			s.notify(ctx, institution, author.UserID, saved, paths)
		}
	}
	return ChangeResult{LockoutRisk: lockoutRisk, SettingsCategory: saved, Warnings: warnings}, err
}

func (s *Service) saveWithCurrentDataKey(ctx context.Context, candidate config.Config, input *store.SettingsSave) (store.SettingsCategory, error) {
	sealAndSave := func() (store.SettingsCategory, error) {
		document, err := s.sealer.SealCategory(config.Category(input.Category), candidate)
		if err != nil {
			return store.SettingsCategory{}, err
		}
		input.Value = document
		if input.Category == "Authentication" || input.Category == "Mail" {
			input.Ring = s.sealer
		}
		return s.persistence.Save(ctx, input)
	}
	saved, err := sealAndSave()
	if !store.IsSettingsDataKeyConflict(err) {
		return saved, err
	}
	if reloadErr := runtime.ReloadDataKey(ctx, s.persistence, s.sealer); reloadErr != nil {
		return store.SettingsCategory{}, reloadErr
	}
	saved, err = sealAndSave()
	if store.IsSettingsDataKeyConflict(err) {
		return store.SettingsCategory{}, apperror.New("settings.data_key_conflict")
	}
	return saved, err
}

type settingsAuditAttempt struct {
	Operation        string          `json:"operation"`
	Category         config.Category `json:"category"`
	ExpectedRevision int64           `json:"expected_revision"`
	RestoredRevision int64           `json:"restored_revision,omitempty"`
}

func settingsFailureCode(err error) string {
	var conflict *store.ErrConflict
	if errors.As(err, &conflict) {
		if store.IsSettingsStorageMoveConflict(conflict) {
			return "settings.storage_move_conflict"
		}
		return "settings.revision_conflict"
	}
	if errors.Is(err, ErrEditingUnavailable) {
		return "settings.editing_unavailable"
	}
	if store.IsNotFound(err) {
		return "settings.not_found"
	}
	return apperror.CodeOf(err, "settings.unavailable")
}

type preparedDraft struct {
	previous                config.Config
	candidate               config.Config
	revisions               map[string]int64
	changes                 []config.SettingChange
	draftError              error
	recentAuthenticationTTL time.Duration
}

func (s *Service) prepare(ctx context.Context, category config.Category, expected map[string]int64, submitted json.RawMessage,
	change func(previous, candidate *config.Config) error,
) (preparedDraft, error) {
	current, err := s.current(ctx, category)
	if err != nil {
		return preparedDraft{}, err
	}
	snapshot, err := runtime.Load(ctx, s.persistence, s.sealer)
	if err != nil {
		return preparedDraft{}, err
	}
	if snapshot.Current[string(category)] != current.Revision || (expected != nil && !maps.Equal(expected, snapshot.Current)) {
		return preparedDraft{}, store.NewErrConflict("settings", "revision", nil)
	}
	previous := snapshot.Config
	if snapshot.Applied[string(category)] != current.Revision {
		// If validation rejected the head, still allow the operator to repair it
		// in place when its value is readable.
		_ = runtime.OpenCategory(ctx, s.persistence, s.sealer, category, current.Value, &previous)
	}
	candidate := previous.Clone()
	if changeErr := change(&previous, &candidate); changeErr != nil {
		if store.IsNotFound(changeErr) {
			return preparedDraft{}, changeErr
		}
		return preparedDraft{draftError: changeErr}, changeErr
	}
	changes, err := category.Changes(previous, candidate, submitted)
	if err != nil {
		return preparedDraft{}, err
	}
	draft := preparedDraft{
		previous: previous, candidate: candidate, revisions: snapshot.Current, changes: changes,
		recentAuthenticationTTL: snapshot.Config.Authentication.RecentAuthenticationTTL.Duration,
	}
	draft.draftError = candidate.Validate()
	if draft.draftError == nil && category == "Mail" && s.tests.PrepareReceipts != nil {
		draft.draftError = s.tests.PrepareReceipts(candidate.Mail)
	}
	return draft, draft.draftError
}

func (s *Service) authorize(ctx context.Context, inv invocation.Invocation, action model.Action) error {
	if inv.OSUser() != "" {
		return nil
	}
	_, err := s.authorizeInstitution(ctx, inv, action)
	return err
}

func (s *Service) authorizeInstitution(ctx context.Context, inv invocation.Invocation, action model.Action) (model.Resource, error) {
	if s.authorizer == nil {
		return model.Resource{}, apperror.New("authorization.denied")
	}
	resource, err := s.authorizer.AuthorizeInstitution(ctx, inv, action)
	if apperror.Is(err, "administration.unavailable") {
		return model.Resource{}, apperror.New("authorization.unavailable").Wrap(err)
	}
	return resource, err
}

func (s *Service) current(ctx context.Context, category config.Category) (store.SettingsCategory, error) {
	rows, err := s.persistence.ListCategories(ctx)
	if err != nil {
		return store.SettingsCategory{}, err
	}
	for _, row := range rows {
		if row.Category == string(category) {
			return row, nil
		}
	}
	return store.SettingsCategory{}, store.NewErrNotFound("settings", string(category))
}
