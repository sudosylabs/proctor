// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package search

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// recentItemStoreErrors maps recent item store failures. The store reads
// and writes only the caller's own rows, so nothing it refuses is a
// caller's to act on.
var recentItemStoreErrors = apperror.StoreTable{Unavailable: "recent_items.unavailable"}

// recentTypes are the types a recent item may name: every type a search
// returns by default. Exams are left out until a client opens exam pages.
var recentTypes = defaultTypes

// OpenRecent records that the caller opened the item now. It checks only
// the item's shape: whether the caller may see it is decided on each read,
// so recording an item the caller cannot see reveals nothing. Nothing is
// audited.
func (s *Service) OpenRecent(ctx context.Context, inv invocation.Invocation, kind Type, id string) error {
	if !slices.Contains(recentTypes, kind) {
		return apperror.Invalid("recent_items.invalid", "type")
	}
	if !model.IsValidOpaqueID(id) {
		return apperror.Invalid("recent_items.invalid", "id")
	}
	if err := s.deps.Recents.Open(ctx, inv.Principal().UserID, string(kind), id); err != nil {
		return recentItemStoreErrors.Translate(err)
	}
	return nil
}

// ClearRecents removes all of the caller's recent items.
func (s *Service) ClearRecents(ctx context.Context, inv invocation.Invocation) error {
	if err := s.deps.Recents.Clear(ctx, inv.Principal().UserID); err != nil {
		return recentItemStoreErrors.Translate(err)
	}
	return nil
}

// Recents returns the caller's recent items, newest first, each re-read
// through the visibility its type's search applies, without recording. An
// item the caller can no longer see is left out and forgotten. A type that
// fails or takes too long only leaves its items out of this answer.
func (s *Service) Recents(ctx context.Context, inv invocation.Invocation) ([]Hit, error) {
	userID := inv.Principal().UserID
	items, err := s.deps.Recents.List(ctx, userID)
	if err != nil {
		return nil, recentItemStoreErrors.Translate(err)
	}
	idsByType := map[Type][]string{}
	for _, item := range items {
		kind := Type(item.Type)
		if slices.Contains(recentTypes, kind) {
			idsByType[kind] = append(idsByType[kind], item.ID)
		}
	}

	type outcome struct {
		hits map[string]Hit
		// settled is false when the type's visibility is unknown, so none
		// of its items may be forgotten.
		settled bool
	}
	outcomes := make(map[Type]*outcome, len(idsByType))
	for kind := range idsByType {
		outcomes[kind] = &outcome{hits: map[string]Hit{}}
	}
	var wait sync.WaitGroup
	for kind, ids := range idsByType {
		result := outcomes[kind]
		wait.Go(func() {
			typeCtx, cancel := context.WithTimeout(ctx, typeTimeout)
			defer cancel()
			hits, lookupErr := s.searchType(typeCtx, inv, kind, store.NewSearchLookup(ids))
			switch {
			case errors.Is(lookupErr, errNotVisible) || apperror.Is(lookupErr, "authorization.denied"):
				result.settled = true
			case lookupErr == nil:
				result.settled = true
				for _, hit := range hits {
					result.hits[hit.id()] = hit
				}
			}
		})
	}
	wait.Wait()
	if err = ctx.Err(); err != nil {
		return nil, err
	}

	visible := make([]Hit, 0, len(items))
	var gone []store.RecentItem
	for _, item := range items {
		result, known := outcomes[Type(item.Type)]
		if !known {
			gone = append(gone, item)
			continue
		}
		if hit, found := result.hits[item.ID]; found {
			visible = append(visible, hit)
		} else if result.settled {
			gone = append(gone, item)
		}
	}
	if len(gone) > 0 {
		// The read already left these out; if forgetting fails, the next
		// read forgets them again.
		_ = s.deps.Recents.Forget(ctx, userID, gone)
	}
	return visible, nil
}

// id is the identifier of the item a hit names.
func (h Hit) id() string {
	switch h.Type {
	case TypeUser:
		return h.User.User.ID.String()
	case TypeClass:
		return h.Class.Class.ID.String()
	case TypeAcademicUnit:
		return h.AcademicUnit.Unit.ID.String()
	case TypeProgramme:
		return h.Programme.Programme.ID.String()
	case TypeProgrammeLevel:
		return h.ProgrammeLevel.Level.ID.String()
	case TypeAcademicPeriod:
		return h.AcademicPeriod.Period.ID.String()
	case TypeRole:
		return h.Role.Role.ID.String()
	case TypeInvitation:
		return h.Invitation.ID.String()
	case TypeOnboardingImport:
		return h.OnboardingImport.ID.String()
	case TypeExam:
		return h.Exam.ID.String()
	}
	return ""
}
