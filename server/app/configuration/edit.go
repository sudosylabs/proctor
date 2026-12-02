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
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

// ErrEditingUnavailable marks a category that the API can read but cannot save.
var ErrEditingUnavailable = errors.New("this category cannot be edited in Desktop yet")

// Service edits installation settings for authenticated callers and host operators.
type Service struct {
	authorizer  *access.Authorizer
	now         func() time.Time
	persistence store.SettingsStore
	sealer      *settings.SettingsSealer
	reads       Reads
	changed     func(context.Context, store.SettingsCategory)
	auditor     *access.Auditor
	notify      func(context.Context, model.Resource, model.UserID, store.SettingsCategory, []string)
}

// New constructs the shared configuration use case.
func New(persistence store.SettingsStore, sealer *settings.SettingsSealer, authorizer *access.Authorizer, now func() time.Time) *Service {
	return &Service{persistence: persistence, sealer: sealer, authorizer: authorizer, now: now}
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

// SetField replaces one field through the host recovery path.
func (s *Service) SetField(ctx context.Context, inv invocation.Invocation, path config.SettingPath, input []byte) (store.SettingsCategory, error) {
	return s.edit(ctx, inv, path.Category, nil, "set", 0, nil, func(_, candidate *config.Config) error {
		return path.Replace(candidate, input)
	})
}

// Save validates the whole configuration and commits against the expected revisions.
func (s *Service) Save(ctx context.Context, inv invocation.Invocation, category config.Category, draft json.RawMessage,
	expected map[string]int64,
) (store.SettingsCategory, error) {
	return s.edit(ctx, inv, category, expected, "save", 0, draft, func(previous, candidate *config.Config) error {
		return category.RestoreMaskedDraft(*previous, draft, candidate)
	})
}

// Rollback restores a past value as a new revision.
func (s *Service) Rollback(ctx context.Context, inv invocation.Invocation, category config.Category, revision int64,
	expected map[string]int64,
) (store.SettingsCategory, error) {
	if !category.IsValid() || revision < 1 {
		return store.SettingsCategory{}, errors.New("unknown settings category or revision")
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
) (_ store.SettingsCategory, resultErr error) {
	var institution model.Resource
	var auditID model.AuditEventID

	author := store.SettingsAuthor{Kind: store.SettingsAuthorOperator, OSUser: inv.OSUser()}
	if author.OSUser == "" {
		if s.authorizer == nil {
			return store.SettingsCategory{}, apperror.New("authorization.denied")
		}
		var err error
		institution, err = s.authorizer.AuthorizeInstitution(ctx, inv, model.Action(category.ManagePermission()))
		if err != nil {
			return store.SettingsCategory{}, err
		}
		if s.auditor == nil {
			return store.SettingsCategory{}, access.AuditUnavailable(nil)
		}
		attempt, err := s.auditor.BeginCriticalAction(ctx, inv.Principal(), model.ActionConfigurationChange,
			institution, inv.RequestMetadata(), settingsAuditAttempt{
				Operation: operation, Category: category, ExpectedRevision: expected[string(category)], RestoredRevision: rollbackRevision,
			}, nil)
		if err != nil {
			return store.SettingsCategory{}, err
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
			return store.SettingsCategory{}, ErrEditingUnavailable
		}
		if len(expected) == 0 {
			return store.SettingsCategory{}, store.NewErrConflict("settings", "revision", nil)
		}
	}
	prepared, err := s.prepare(ctx, category, expected, submitted, change)
	if err != nil {
		if prepared.draftError != nil && inv.OSUser() == "" {
			return store.SettingsCategory{}, apperror.New("settings.invalid").WithFields(draftProblemFields(category, prepared.draftError))
		}
		if _, invalid := errors.AsType[*config.ValidationError](err); invalid {
			return store.SettingsCategory{}, errors.New("settings are invalid")
		}
		return store.SettingsCategory{}, err
	}
	paths := make([]string, 0, len(prepared.changes))
	var notify bool
	for _, changed := range prepared.changes {
		if changed.Reauthenticate && inv.OSUser() == "" {
			if assuranceErr := access.RequireStrongRecentSession(inv.Principal(), s.now(), prepared.recentAuthenticationTTL); assuranceErr != nil {
				return store.SettingsCategory{}, assuranceErr
			}
		}
		paths = append(paths, changed.Path)
		notify = notify || changed.NotifyAdministrators
	}
	saved, err := s.saveWithCurrentDataKey(ctx, prepared.candidate, &store.SettingsSave{
		Category: string(category), ExpectedRevision: prepared.revisions[string(category)], ExpectedRevisions: prepared.revisions,
		Author: author, ChangedPaths: paths, AuditID: auditID,
	})
	if err == nil {
		if s.changed != nil {
			s.changed(ctx, saved)
		}
		if notify && s.notify != nil && author.Kind == store.SettingsAuthorUser {
			s.notify(ctx, institution, author.UserID, saved, paths)
		}
	}
	return saved, err
}

func draftProblemFields(category config.Category, err error) map[string]string {
	messages := make(map[string][]string)
	for _, problem := range draftProblems(category, err) {
		messages[problem.Path] = append(messages[problem.Path], problem.Message)
	}
	fields := make(map[string]string, len(messages))
	for path, atPath := range messages {
		fields[path] = strings.Join(atPath, "\n")
	}
	return fields
}

func (s *Service) saveWithCurrentDataKey(ctx context.Context, candidate config.Config, input *store.SettingsSave) (store.SettingsCategory, error) {
	sealAndSave := func() (store.SettingsCategory, error) {
		document, err := s.sealer.SealCategory(config.Category(input.Category), candidate)
		if err != nil {
			return store.SettingsCategory{}, err
		}
		input.Value = document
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
		candidate: candidate, revisions: snapshot.Current, changes: changes,
		recentAuthenticationTTL: snapshot.Config.Authentication.RecentAuthenticationTTL.Duration,
	}
	draft.draftError = candidate.Validate()
	return draft, draft.draftError
}

func (s *Service) authorize(ctx context.Context, inv invocation.Invocation, action model.Action) error {
	if inv.OSUser() != "" {
		return nil
	}
	if s.authorizer == nil {
		return apperror.New("authorization.denied")
	}
	_, err := s.authorizer.AuthorizeInstitution(ctx, inv, action)
	return err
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
