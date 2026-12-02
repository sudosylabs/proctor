// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package identity

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

var systemActivityStoreErrors = apperror.StoreTable{Unavailable: "administration.unavailable"}

// SystemActivity reports live activity to the installation's administrators.
func (s *Service) SystemActivity(ctx context.Context, inv invocation.Invocation) (store.SystemActivityCounts, error) {
	if _, err := s.authorizer.AuthorizeInstitution(ctx, inv, model.ActionSystemActivityView); err != nil {
		return store.SystemActivityCounts{}, err
	}
	if s.systemActivity == nil {
		return store.SystemActivityCounts{}, systemActivityStoreErrors.Translate(nil)
	}
	counts, err := s.systemActivity.Read(ctx)
	if err != nil {
		return store.SystemActivityCounts{}, systemActivityStoreErrors.Translate(err)
	}
	return counts, nil
}
