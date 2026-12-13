// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package store

import (
	"context"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sudosylabs/proctor/server/model"
)

const (
	// SearchMaximumWords bounds the words one search matches, each of which
	// adds a condition to every type's statement.
	SearchMaximumWords = 8
	// SearchMaximumRunes bounds the query text.
	SearchMaximumRunes = 100
	// SearchMaximumLimit bounds the hits one type returns.
	SearchMaximumLimit = 20
)

// SearchTier says how well a hit matched; a lower tier ranks first.
type SearchTier int

const (
	// SearchTierExact is an exact identifier: a username, an email address,
	// or a short name such as a class code.
	SearchTierExact SearchTier = 1
	// SearchTierPrefix is the whole query at the start of a name.
	SearchTierPrefix SearchTier = 2
	// SearchTierWordPrefix is every word at the start of a word of the item.
	SearchTierWordPrefix SearchTier = 3
	// SearchTierContains is every word somewhere inside the item.
	SearchTierContains SearchTier = 4
	// SearchTierSimilar is a close spelling, by trigram word similarity.
	SearchTierSimilar SearchTier = 5
)

// SearchQuery is one ranked search. Text is the trimmed query; Words are its
// letter-and-digit runs, every one of which an item must contain to match
// below the similar tier. Matching ignores case and accents.
//
// A lookup sets IDs instead of Text: it returns those of the items that the
// same visibility admits, unranked, with an empty Matched.
type SearchQuery struct {
	Text  string
	Words []string
	IDs   []string
	Limit int
}

// NewSearchLookup reads the named items through a search's visibility.
func NewSearchLookup(ids []string) SearchQuery {
	return SearchQuery{IDs: ids, Limit: len(ids)}
}

// NewSearchQuery splits text into its words. It does not validate.
func NewSearchQuery(text string, limit int) SearchQuery {
	text = strings.TrimSpace(text)
	words := strings.FieldsFunc(text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	return SearchQuery{Text: text, Words: words, Limit: limit}
}

// Validate checks the bounds every search statement relies on.
func (q SearchQuery) Validate() error {
	if q.IDs != nil {
		if q.Text != "" || q.Words != nil || len(q.IDs) == 0 || len(q.IDs) > SearchMaximumLimit || q.Limit != len(q.IDs) {
			return NewErrInvalidInput("search", "lookup", nil)
		}
		for _, id := range q.IDs {
			if !model.IsValidOpaqueID(id) {
				return NewErrInvalidInput("search", "lookup", nil)
			}
		}
		return nil
	}
	if q.Text == "" || !utf8.ValidString(q.Text) || utf8.RuneCountInString(q.Text) > SearchMaximumRunes ||
		len(q.Words) == 0 || len(q.Words) > SearchMaximumWords || q.Limit < 1 || q.Limit > SearchMaximumLimit {
		return NewErrInvalidInput("search", "query", nil)
	}
	return nil
}

// SearchMatch is how one hit matched: its tier and the field that matched,
// such as "display_name" or "email".
type SearchMatch struct {
	Tier    SearchTier
	Matched string
}

// AcademicSubtreeScope is a visibility over academic structure: everything,
// or what lies under the named academic units, each root included. An
// empty scope matches nothing.
type AcademicSubtreeScope struct {
	InstitutionWide     bool
	AcademicUnitRootIDs []model.AcademicUnitID
}

// UserSearchHit is a visible, unarchived user. Email holds the address only
// when the search could match on it.
type UserSearchHit struct {
	SearchMatch
	User *model.User
}

// ClassSearchHit is a visible class with the names a result row shows.
type ClassSearchHit struct {
	SearchMatch
	Class              *model.Class
	ProgrammeName      string
	ProgrammeLevelName string
	AcademicPeriodName string
}

// AcademicUnitSearchHit is a visible academic unit and its parent's name.
type AcademicUnitSearchHit struct {
	SearchMatch
	Unit       *model.AcademicUnit
	ParentName string
}

// ProgrammeSearchHit is a visible programme and its academic unit's name.
type ProgrammeSearchHit struct {
	SearchMatch
	Programme        *model.Programme
	AcademicUnitName string
}

// ProgrammeLevelSearchHit is a visible programme level and its programme's
// name.
type ProgrammeLevelSearchHit struct {
	SearchMatch
	Level         *model.ProgrammeLevel
	ProgrammeName string
}

// AcademicPeriodSearchHit is a visible academic period.
type AcademicPeriodSearchHit struct {
	SearchMatch
	Period *model.AcademicPeriod
}

// RoleSearchHit is an unarchived role.
type RoleSearchHit struct {
	SearchMatch
	Role *model.Role
}

// InvitationSearchHit is a visible invitation, without its claim or
// delivery.
type InvitationSearchHit struct {
	SearchMatch
	ID          model.InvitationID
	Purpose     model.InvitationPurpose
	State       model.InvitationState
	ScopeType   model.RoleScopeType
	ScopeID     string
	TargetEmail string
	DisplayName string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

// OnboardingImportSearchHit is a visible, unexpired CSV import matched by its
// file name. Filter previews and progressions have no file and never match.
type OnboardingImportSearchHit struct {
	SearchMatch
	ID        model.OnboardingImportID
	Mode      model.OnboardingImportMode
	State     model.OnboardingImportState
	FileName  string
	CreatedAt time.Time
}

// SearchStore ranks items of each type for a cross-type search. Every method
// applies the same visibility its type's own listing applies, so a search
// never shows an item that listing would not, and returns at most
// query.Limit hits, best tier first, then by name.
type SearchStore interface {
	// SearchUsers matches names and the username, and the email address
	// only Institution-wide, where disabled users match too, after enabled
	// ones of the same tier.
	SearchUsers(context.Context, SearchQuery, UserVisibilityScope) ([]UserSearchHit, error)
	SearchClasses(context.Context, SearchQuery, ClassVisibilityScope) ([]ClassSearchHit, error)
	SearchAcademicUnits(context.Context, SearchQuery, AcademicSubtreeScope) ([]AcademicUnitSearchHit, error)
	SearchProgrammes(context.Context, SearchQuery, AcademicSubtreeScope) ([]ProgrammeSearchHit, error)
	SearchProgrammeLevels(context.Context, SearchQuery, AcademicSubtreeScope) ([]ProgrammeLevelSearchHit, error)
	SearchAcademicPeriods(context.Context, SearchQuery, AcademicPeriodVisibilityScope) ([]AcademicPeriodSearchHit, error)
	// SearchRoles has no scope: roles are visible Institution-wide or not
	// at all, which the caller decides.
	SearchRoles(context.Context, SearchQuery) ([]RoleSearchHit, error)
	SearchInvitations(context.Context, SearchQuery, InvitationVisibilityScope) ([]InvitationSearchHit, error)
	SearchOnboardingImports(context.Context, SearchQuery, OnboardingImportVisibilityScope) ([]OnboardingImportSearchHit, error)
}
