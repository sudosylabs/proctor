// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// UserSettingsStore persists each user's settings document. It is not a
// generic file or configuration store.
type UserSettingsStore interface {
	Get(context.Context, model.UserID) (*model.UserSettingsDocument, error)
	Replace(context.Context, *UserSettingsReplacement, *CommandIdempotency) (*UserSettingsReplacementResult, error)
}

type UserSettingsReplacement struct {
	UserID           model.UserID
	Source           string
	FormatVersion    int
	ExpectedRevision model.UserSettingsRevision
	NextRevision     model.UserSettingsRevision
	UpdatedAt        time.Time
	AuditEvent       *model.AuditEvent
}

// Validate checks the shape of the settings document the application will write.
func (input *UserSettingsReplacement) Validate() error {
	candidate := &model.UserSettingsDocument{
		UserID:        input.UserID,
		Source:        input.Source,
		FormatVersion: input.FormatVersion,
		Revision:      input.NextRevision,
		CreatedAt:     input.UpdatedAt,
		UpdatedAt:     input.UpdatedAt,
	}
	if err := candidate.Validate(); err != nil {
		return NewErrInvalidInput("user_settings_document", "replacement", nil).Wrap(err)
	}
	return nil
}

type UserSettingsReplacementResult struct {
	Revision      model.UserSettingsRevision
	FormatVersion int
	UpdatedAt     time.Time
	Changed       bool
	Replayed      bool
}
