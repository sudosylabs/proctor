// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package user

import (
	"errors"
	"time"

	"github.com/sudosylabs/proctor/server/model"
)

// PrepareNew returns a copy of account ready to insert: a new ID, creation
// times and a picture seed, with every server-owned field cleared so a caller's
// candidate can't carry state into the new user.
func PrepareNew(account *model.User, at time.Time) (*model.User, error) {
	if account == nil {
		return nil, errors.New("user is missing")
	}

	candidate := *account
	candidate.ID = ""
	candidate.CreatedAt = time.Time{}
	candidate.UpdatedAt = time.Time{}
	candidate.ArchivedAt = model.OptionalTime{}
	candidate.Revision = 0
	candidate.LastLoginAt = model.OptionalTime{}
	candidate.LastActivityAt = model.OptionalTime{}
	candidate.DisabledAt = model.OptionalTime{}
	candidate.CustomProfilePictureFileID = ""
	candidate.ProfilePictureChangedAt = model.OptionalTime{}
	candidate.PrepareCreate(model.NewUserID(), at)
	if err := candidate.Validate(); err != nil {
		return nil, err
	}
	return &candidate, nil
}
