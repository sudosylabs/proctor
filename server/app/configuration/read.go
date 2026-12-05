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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sudosylabs/proctor/server/app/access"
	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/environment"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings/runtime"
	"github.com/sudosylabs/proctor/server/store"
)

// ExecutionHostInventory reports the execution hosts in use. It is a port
// because configuration must not import platform/executionhost.
type ExecutionHostInventory interface {
	Inventory(ctx context.Context) []environment.HostStatus
}

// Reads supplies the live information that settings previews and status use.
type Reads struct {
	Activity                store.SystemActivityStore
	Installation            store.InstallationStore
	AccessPolicy            store.AccessPolicyStore
	ExecutionHosts          ExecutionHostInventory
	RecentAuthenticationTTL func() time.Duration
}

// EnableAPI attaches the live readers and the post-commit change callback.
func (s *Service) EnableAPI(reads Reads, changed func(context.Context, store.SettingsCategory)) {
	s.reads = reads
	s.changed = changed
}

// EnableAuditAndNotices attaches the API audit writer and post-commit mail callback.
func (s *Service) EnableAuditAndNotices(auditor *access.Auditor, notify func(context.Context, model.Resource,
	model.UserID, store.SettingsCategory, []string),
) {
	s.auditor, s.notify = auditor, notify
}

// CategoryView is a saved revision with configured secrets masked.
type CategoryView struct {
	Category  string          `json:"category"`
	Revision  int64           `json:"revision"`
	Value     json.RawMessage `json:"value"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// Preview describes validation problems and the effects of applying a draft.
type Preview struct {
	LockoutRisk    bool                   `json:"lockout_risk"`
	Errors         []FieldProblem         `json:"errors"`
	Changes        []config.SettingChange `json:"changes"`
	AffectsExams   bool                   `json:"affects_exams"`
	Reauthenticate bool                   `json:"reauthenticate"`
	Activity       *Activity              `json:"activity,omitempty"`
}

// FieldProblem identifies an invalid setting by its draft path.
type FieldProblem struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Activity counts live exams across the installation.
type Activity struct {
	OpenSittings     int64 `json:"open_sittings"`
	ActiveAttempts   int64 `json:"active_attempts"`
	LiveEnvironments int64 `json:"live_environments"`
}

// Status reports the servers and computed setup checklist.
type Status struct {
	Pending   []store.PendingSettings
	Nodes     []store.SettingsNode `json:"nodes"`
	Checklist []ChecklistItem      `json:"checklist"`
}

// ChecklistItem reports whether one setup condition is met.
type ChecklistItem struct {
	Key  string `json:"key"`
	Done bool   `json:"done"`
}

// Schema describes the settings categories a System Administrator can read.
func (s *Service) Schema(ctx context.Context, inv invocation.Invocation) ([]config.SettingsDescription, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return nil, err
	}
	descriptions := config.DescribeSettings()
	for i := range descriptions {
		descriptions[i].TestAvailable = s.tests.Registry[descriptions[i].Category] != nil
	}
	return descriptions, nil
}

// List reads one masked snapshot of all the settings categories.
func (s *Service) List(ctx context.Context, inv invocation.Invocation) ([]CategoryView, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return nil, err
	}
	rows, err := s.persistence.ListCategories(ctx)
	if err != nil {
		return nil, err
	}
	views := make([]CategoryView, 0, len(rows))
	for _, row := range rows {
		view, viewErr := s.masked(ctx, row)
		if viewErr != nil {
			return nil, viewErr
		}
		views = append(views, view)
	}
	return views, nil
}

// ExecutionHosts reads the current execution host inventory as seen by this node.
func (s *Service) ExecutionHosts(ctx context.Context, inv invocation.Invocation) ([]environment.HostStatus, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		if apperror.Is(err, "administration.unavailable") {
			return nil, apperror.New("authorization.unavailable").Wrap(err)
		}
		return nil, err
	}
	if s.reads.ExecutionHosts == nil {
		return []environment.HostStatus{}, nil
	}
	return s.reads.ExecutionHosts.Inventory(ctx), nil
}

// Get reads the current masked value of a category.
func (s *Service) Get(ctx context.Context, inv invocation.Invocation, category config.Category) (CategoryView, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return CategoryView{}, err
	}
	row, err := s.current(ctx, category)
	if err != nil {
		return CategoryView{}, err
	}
	return s.masked(ctx, row)
}

// Revision reads a masked historical value.
func (s *Service) Revision(ctx context.Context, inv invocation.Invocation, category config.Category, revision int64) (CategoryView, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return CategoryView{}, err
	}
	row, err := s.persistence.GetRevision(ctx, string(category), revision)
	if err != nil {
		return CategoryView{}, err
	}
	return s.masked(ctx, store.SettingsCategory{Category: row.Category, Revision: row.Revision, UpdatedAt: row.CreatedAt, Value: row.Value})
}

func (s *Service) masked(ctx context.Context, row store.SettingsCategory) (CategoryView, error) {
	category := config.Category(row.Category)
	cfg := config.Default()
	if err := runtime.OpenCategory(ctx, s.persistence, s.sealer, category, row.Value, &cfg); err != nil {
		return CategoryView{}, err
	}
	value, err := category.MaskedDocument(cfg)
	return CategoryView{Category: row.Category, Revision: row.Revision, Value: value, UpdatedAt: row.UpdatedAt}, err
}

// HistoryPage reads revision metadata in descending revision order.
func (s *Service) HistoryPage(ctx context.Context, inv invocation.Invocation, category config.Category,
	before int64, limit int,
) ([]store.SettingsHistory, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return nil, err
	}
	return s.persistence.ListHistoryPage(ctx, string(category), before, limit)
}

// Preview validates a proposed category against the rest of the configuration.
func (s *Service) Preview(ctx context.Context, inv invocation.Invocation, category config.Category, draft json.RawMessage,
	expected map[string]int64,
) (Preview, error) {
	if err := s.authorize(ctx, inv, model.Action(category.ManagePermission())); err != nil {
		return Preview{}, err
	}
	prepared, err := s.prepare(ctx, category, expected, draft, func(previous, candidate *config.Config) error {
		return category.RestoreMaskedDraft(*previous, draft, candidate)
	})
	if err != nil && prepared.draftError == nil {
		return Preview{}, err
	}
	preview := Preview{Changes: append([]config.SettingChange{}, prepared.changes...), Errors: []FieldProblem{}}
	if prepared.draftError != nil {
		preview.Errors = draftProblems(category, prepared.draftError)
	}
	for _, change := range preview.Changes {
		preview.LockoutRisk = preview.LockoutRisk || change.LockoutRisk
		preview.AffectsExams = preview.AffectsExams || change.AffectsExams
		preview.Reauthenticate = preview.Reauthenticate || change.Reauthenticate
	}
	if preview.AffectsExams {
		if err := s.authorize(ctx, inv, model.ActionSystemActivityView); err != nil {
			return Preview{}, err
		}
		if s.reads.Activity == nil {
			return Preview{}, errors.New("system activity is unavailable")
		}
		counts, err := s.reads.Activity.Read(ctx)
		if err != nil {
			return Preview{}, err
		}
		activity := Activity(counts)
		preview.Activity = &activity
	}
	return preview, nil
}

func draftProblems(category config.Category, err error) []FieldProblem {
	if masked, ok := errors.AsType[*config.MaskedDraftError](err); ok {
		return []FieldProblem{{Path: masked.Path, Message: masked.Error()}}
	}
	var validation *config.ValidationError
	if !errors.As(err, &validation) {
		return []FieldProblem{{Path: string(category), Message: "Enter a valid settings document and supply any secret whose destination changed."}}
	}
	problems := make([]FieldProblem, 0, len(validation.Fields))
	for _, field := range validation.Fields {
		path := settingsValidationPath(field.Field)
		message := "Check the format, limits and related settings for this field."
		// Log validation uses only fixed messages and numeric limits.
		if strings.HasPrefix(path, "Log.") {
			message = field.Message
		}
		if path == "" {
			path = string(category)
		}
		problems = append(problems, FieldProblem{Path: path, Message: message})
	}
	return problems
}

// Map validator paths to the same JSON keys and numeric indices as draft paths.
func settingsValidationPath(path string) string {
	path = strings.NewReplacer("[", ".", "]", "").Replace(path)
	parts := strings.Split(path, ".")
	for _, category := range config.Categories() {
		if !sameValidationMember(string(category), parts[0]) {
			continue
		}
		description, _ := category.Description()
		for _, field := range description.Fields {
			template := strings.Split(strings.ReplaceAll(field.Path, "[]", ".#"), ".")
			if len(template) != len(parts) {
				continue
			}
			matches := true
			for i, member := range template {
				switch member {
				case "#":
					_, err := strconv.ParseUint(parts[i], 10, 32)
					matches = matches && err == nil
					template[i] = parts[i]
				case "*":
					// Keep the wildcard for map keys supplied by plugins.
				default:
					matches = matches && sameValidationMember(member, parts[i])
				}
			}
			if matches {
				return strings.Join(template, ".")
			}
		}
		return string(category)
	}
	return ""
}

func sameValidationMember(jsonKey, validatorName string) bool {
	return strings.EqualFold(jsonKey, strings.ReplaceAll(validatorName, "_", ""))
}

// Status reads the servers and computes the setup checklist.
func (s *Service) Status(ctx context.Context, inv invocation.Invocation) (Status, error) {
	if err := s.authorize(ctx, inv, model.ActionSettingsView); err != nil {
		return Status{}, err
	}
	nodes, err := s.persistence.ListNodes(ctx)
	if err != nil {
		return Status{}, err
	}
	snapshot, err := runtime.Load(ctx, s.persistence, s.sealer)
	if err != nil {
		return Status{}, err
	}
	_, err = s.reads.Installation.Get(ctx)
	if err != nil && !store.IsNotFound(err) {
		return Status{}, err
	}
	initialized := err == nil
	cfg := snapshot.Config
	signIn := slices.ContainsFunc(cfg.Authentication.External.Providers, func(provider config.ExternalAuthenticationProvider) bool {
		return provider.Enabled
	})
	if initialized {
		policy, policyErr := s.reads.AccessPolicy.Get(ctx, 0)
		if policyErr != nil {
			return Status{}, policyErr
		}
		signIn = signIn || policy.Policy.LocalLoginEnabled
	}
	pending, err := s.persistence.ListPending(ctx)
	if err != nil {
		return Status{}, err
	}
	online := 0
	for _, node := range nodes {
		if node.State == store.SettingsNodeOnline {
			online++
		}
	}
	return Status{Nodes: nodes, Pending: pending, Checklist: []ChecklistItem{
		{Key: "public_url", Done: cfg.Server.PublicURL != config.Default().Server.PublicURL},
		{Key: "mail", Done: cfg.Mail.Enabled},
		{Key: "sign_in", Done: signIn},
		{Key: "shared_file_storage", Done: online <= 1 || cfg.VFS.Backend == "s3"},
		{Key: "setup_secret", Done: initialized || cfg.Authentication.Bootstrap.Secret != ""},
	}}, nil
}
