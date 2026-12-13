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
	"slices"
	"time"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/config"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/settings/drafttest"
)

// TestNode identifies the machine whose local resources were checked.
type TestNode struct {
	ID       string
	Hostname string
}

// DraftTestResult carries only public check outcomes and the answering node.
// Errors holds the same problems a preview reports when the draft is
// invalid, and is empty otherwise.
type DraftTestResult struct {
	TestedOn TestNode
	Checks   []drafttest.Check
	Errors   []FieldProblem
}

// DraftTests supplies node-local probes and installation-wide rate accounting.
type DraftTests struct {
	PrepareReceipts func(config.Mail) error
	User            func(context.Context, model.UserID) (*model.User, error)
	MailTo          func(context.Context, config.Config, string) []drafttest.Check
	Node            TestNode
	Registry        drafttest.Registry
	Account         func(context.Context, model.UserID, time.Duration, int) (bool, error)
}

// EnableDraftTests installs the probes available on this node.
func (s *Service) EnableDraftTests(tests DraftTests) { s.tests = tests }

// TestDraft restores masks and validates an unsaved draft before checking its dependencies.
func (s *Service) TestDraft(ctx context.Context, inv invocation.Invocation, category config.Category,
	value json.RawMessage, expected map[string]int64, sendToMe bool,
) (DraftTestResult, error) {
	if err := s.authorize(ctx, inv, model.Action(category.ManagePermission())); err != nil {
		return DraftTestResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.accountTest(ctx, inv); err != nil {
		return DraftTestResult{}, err
	}
	prepared, err := s.prepare(ctx, category, expected, value, func(previous, candidate *config.Config) error {
		return category.RestoreMaskedDraft(*previous, value, candidate)
	})
	result := DraftTestResult{TestedOn: s.tests.Node}
	if prepared.draftError != nil {
		result.Checks = []drafttest.Check{{Code: "settings.check.validation"}}
		result.Errors = draftProblems(category, prepared.draftError)
		return result, nil
	}
	if err != nil {
		return DraftTestResult{}, err
	}
	if sendToMe {
		if category != "Mail" {
			return DraftTestResult{}, apperror.New("settings.invalid").WithField("send_to_me", "Choose the Mail category to send a test message.")
		}
		user, readErr := s.tests.User(ctx, inv.Principal().UserID)
		if readErr != nil {
			return DraftTestResult{}, apperror.New("settings.unavailable")
		}
		if user == nil || !user.EmailVerified || !user.IsActive() {
			result.Checks = []drafttest.Check{{Code: "settings.check.verified_address"}}
			return result, nil
		}
		result.Checks = s.tests.MailTo(ctx, prepared.candidate, user.Email)
		return result, nil
	}
	result.Checks = s.tests.Registry.Run(ctx, category, prepared.candidate)
	return result, nil
}

func (s *Service) accountTest(ctx context.Context, inv invocation.Invocation) error {
	if s.tests.Account == nil {
		return apperror.New("settings.unavailable")
	}
	limited, err := s.tests.Account(ctx, inv.Principal().UserID, time.Minute, 6)
	if err != nil {
		return apperror.New("settings.unavailable")
	}
	if limited {
		return apperror.New("settings.test.rate_limited")
	}
	return nil
}

func (s *Service) checkBeforeSave(ctx context.Context, inv invocation.Invocation, category config.Category, draft preparedDraft) ([]drafttest.Check, error) {
	return s.checkDraft(ctx, category, draft, func() error { return s.accountTest(ctx, inv) })
}

func (s *Service) checkDraft(ctx context.Context, category config.Category, draft preparedDraft, account func() error) ([]drafttest.Check, error) {
	before := category.EnabledFeatures(draft.previous)
	enabled := category.EnabledFeatures(draft.candidate)
	required := slices.ContainsFunc(draft.changes, func(change config.SettingChange) bool { return change.Apply == config.SettingsRestart })
	for feature := range enabled {
		if !before[feature] {
			required = true
		}
	}
	if len(enabled) == 0 && !required {
		return nil, nil
	}
	if account != nil {
		if err := account(); err != nil {
			return nil, err
		}
	}
	var warnings []drafttest.Check
	for _, check := range s.tests.Registry.Run(ctx, category, draft.candidate) {
		if !check.Passed {
			warnings = append(warnings, check)
		}
	}
	if required && len(warnings) != 0 {
		fields := make(map[string]string, len(warnings))
		for _, check := range warnings {
			fields[check.Code] = "failed"
		}
		return nil, apperror.New("settings.test.failed").WithFields(fields)
	}
	return warnings, nil
}
