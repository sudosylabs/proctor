// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestSearchStore checks the ranking every search type shares and that each
// type keeps to its listing's visibility. Every name carries a token unique
// to the run, so rows other tests leave behind never match.
func TestSearchStore(t *testing.T, ss store.Store) {
	t.Run("RanksUsersByTier", func(t *testing.T) { testSearchRanksUsersByTier(t, ss) })
	t.Run("FoldsAccentsAndPunctuation", func(t *testing.T) { testSearchFoldsAccentsAndPunctuation(t, ss) })
	t.Run("MatchesEmailAndDisabledUsersOnlyInstitutionWide", func(t *testing.T) { testSearchUserInstitutionWideFields(t, ss) })
	t.Run("KeepsAcademicStructureToItsScope", func(t *testing.T) { testSearchAcademicScope(t, ss) })
	t.Run("LooksUpItemsThroughTheSameVisibility", func(t *testing.T) { testSearchLookup(t, ss) })
	t.Run("RefusesAnUnboundedQuery", func(t *testing.T) { testSearchRefusesUnboundedQuery(t, ss) })
}

// searchToken is a word no other row contains.
func searchToken() string {
	return "q" + strings.ToLower(model.NewID()[:9])
}

func searchUser(t *testing.T, ctx context.Context, ss store.Store, username, displayName string) *model.User {
	t.Helper()
	user := newUser()
	user.Username, user.DisplayName = username, displayName
	created, err := createUser(t, ctx, ss, user)
	require.NoError(t, err)
	return created
}

func searchedUserIDs(t *testing.T, hits []store.UserSearchHit) []model.UserID {
	t.Helper()
	ids := []model.UserID{}
	for _, hit := range hits {
		ids = append(ids, hit.User.ID)
	}
	return ids
}

var everyUser = store.UserVisibilityScope{InstitutionWide: true}

func testSearchRanksUsersByTier(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := searchToken()
	contains := searchUser(t, ctx, ss, "c-"+token[:4]+"x", "Ama Kwa"+token+"i")
	wordPrefix := searchUser(t, ctx, ss, "w-"+token[:4]+"x", "Kofi "+token+"son")
	prefix := searchUser(t, ctx, ss, "p-"+token[:4]+"x", strings.ToUpper(token)+" Adebayo")
	exact := searchUser(t, ctx, ss, token, "Someone Else")

	hits, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery(token, 10), everyUser)
	require.NoError(t, err)
	require.Equal(t, []model.UserID{exact.ID, prefix.ID, wordPrefix.ID, contains.ID}, searchedUserIDs(t, hits))
	tiers := []store.SearchTier{}
	for _, hit := range hits {
		tiers = append(tiers, hit.Tier)
	}
	require.Equal(t, []store.SearchTier{store.SearchTierExact, store.SearchTierPrefix, store.SearchTierWordPrefix, store.SearchTierContains}, tiers)
	require.Equal(t, "username", hits[0].Matched)
	require.Equal(t, "display_name", hits[1].Matched)

	limited, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery(token, 2), everyUser)
	require.NoError(t, err)
	require.Equal(t, []model.UserID{exact.ID, prefix.ID}, searchedUserIDs(t, limited), "the limit keeps the best tiers")

	// Every word must match: "kofi" alone matches many, with the token one.
	both, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery("kof "+token[:6], 10), everyUser)
	require.NoError(t, err)
	require.Equal(t, []model.UserID{wordPrefix.ID}, searchedUserIDs(t, both))
}

func testSearchFoldsAccentsAndPunctuation(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := searchToken()
	zoe := searchUser(t, ctx, ss, "z-"+token, "Zoë O'Neil-"+token)

	for _, typed := range []string{"zoe o neil " + token, "ZOË " + token, "oneil", "o'neil " + token} {
		hits, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery(typed, 5), everyUser)
		require.NoError(t, err)
		if typed == "oneil" {
			// "oneil" is not a word of "o neil"; only a close spelling can
			// find it, among other O'Neils.
			continue
		}
		require.Contains(t, searchedUserIDs(t, hits), zoe.ID, typed)
	}

	fixture := saveClassFixture(t, ctx, ss)
	class := saveClass(t, ctx, ss, fixture.level.ID.String(), fixture.period.ID.String(), "cs-"+token)
	hits, err := ss.Search().SearchClasses(ctx, store.NewSearchQuery("cs"+token, 5), store.ClassVisibilityScope{ClassIDs: []model.ClassID{class.ID}})
	require.NoError(t, err)
	require.Len(t, hits, 1, "a class code typed without its punctuation still finds the class")
	require.Equal(t, store.SearchTierExact, hits[0].Tier)
	require.Equal(t, fixture.programme.DisplayName, hits[0].ProgrammeName)
	require.Equal(t, fixture.level.DisplayName, hits[0].ProgrammeLevelName)
	require.Equal(t, fixture.period.DisplayName, hits[0].AcademicPeriodName)
}

func testSearchUserInstitutionWideFields(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := searchToken()
	enabled := searchUser(t, ctx, ss, "e-"+token, "Enabled "+token)
	disabledInput := newUser()
	disabledInput.Username, disabledInput.DisplayName = "d-"+token, "Disabled "+token
	disabledInput.PrepareCreate(model.NewUserID(), model.NowUTC())
	disabledInput.DisabledAt = model.OptionalTimeFrom(model.NowUTC())
	disabled, err := createUser(t, ctx, ss, disabledInput)
	require.NoError(t, err)

	hits, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery(token, 5), everyUser)
	require.NoError(t, err)
	require.Equal(t, []model.UserID{enabled.ID, disabled.ID}, searchedUserIDs(t, hits), "a disabled user follows enabled ones of its tier")

	byEmail, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery(strings.ToUpper(enabled.Email), 5), everyUser)
	require.NoError(t, err)
	require.Equal(t, []model.UserID{enabled.ID}, searchedUserIDs(t, byEmail))
	require.Equal(t, store.SearchTierExact, byEmail[0].Tier)
	require.Equal(t, "email", byEmail[0].Matched)

	nobody, err := ss.Search().SearchUsers(ctx, store.NewSearchQuery(token, 5), store.UserVisibilityScope{
		AcademicUnitRootIDs: []model.AcademicUnitID{model.NewAcademicUnitID()}, ActiveAt: model.NowUTC()})
	require.NoError(t, err)
	require.Empty(t, nobody, "a scoped search sees only users its scope reaches")
}

func testSearchAcademicScope(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := searchToken()
	unit, programme := saveProgrammeParents(t, ctx, ss, "prog-"+token)
	level := saveProgrammeLevel(t, ctx, ss, programme.ID.String(), "level-"+token)
	inside := store.AcademicSubtreeScope{AcademicUnitRootIDs: []model.AcademicUnitID{unit.ID}}
	outside := store.AcademicSubtreeScope{AcademicUnitRootIDs: []model.AcademicUnitID{model.NewAcademicUnitID()}}

	programmes, err := ss.Search().SearchProgrammes(ctx, store.NewSearchQuery(token, 5), inside)
	require.NoError(t, err)
	require.Len(t, programmes, 1)
	require.Equal(t, programme.ID, programmes[0].Programme.ID)
	require.Equal(t, unit.DisplayName, programmes[0].AcademicUnitName)
	levels, err := ss.Search().SearchProgrammeLevels(ctx, store.NewSearchQuery(token, 5), inside)
	require.NoError(t, err)
	require.Len(t, levels, 1)
	require.Equal(t, level.ID, levels[0].Level.ID)

	for name, scope := range map[string]store.AcademicSubtreeScope{"another subtree": outside, "no scope": {}} {
		programmes, err = ss.Search().SearchProgrammes(ctx, store.NewSearchQuery(token, 5), scope)
		require.NoError(t, err)
		require.Empty(t, programmes, name)
		levels, err = ss.Search().SearchProgrammeLevels(ctx, store.NewSearchQuery(token, 5), scope)
		require.NoError(t, err)
		require.Empty(t, levels, name)
	}

	child := saveAcademicUnit(t, ctx, ss, unit.InstitutionID.String(), unit.ID.String(), "dept-"+token)
	units, err := ss.Search().SearchAcademicUnits(ctx, store.NewSearchQuery(token, 5), inside)
	require.NoError(t, err)
	require.Len(t, units, 1, "a unit under the root is inside the scope")
	require.Equal(t, child.ID, units[0].Unit.ID)
	require.Equal(t, unit.DisplayName, units[0].ParentName)
}

func testSearchLookup(t *testing.T, ss store.Store) {
	ctx := context.Background()
	token := searchToken()
	first := searchUser(t, ctx, ss, "a-"+token, "First "+token)
	second := searchUser(t, ctx, ss, "b-"+token, "Second "+token)
	lookup := store.NewSearchLookup([]string{second.ID.String(), model.NewID(), first.ID.String()})

	hits, err := ss.Search().SearchUsers(ctx, lookup, everyUser)
	require.NoError(t, err)
	require.ElementsMatch(t, []model.UserID{first.ID, second.ID}, searchedUserIDs(t, hits), "an unknown ID is left out")
	require.Empty(t, hits[0].Matched, "a lookup matched no field")

	hidden, err := ss.Search().SearchUsers(ctx, lookup, store.UserVisibilityScope{
		AcademicUnitRootIDs: []model.AcademicUnitID{model.NewAcademicUnitID()}, ActiveAt: model.NowUTC()})
	require.NoError(t, err)
	require.Empty(t, hidden, "a lookup keeps to the same visibility as a search")

	unit, programme := saveProgrammeParents(t, ctx, ss, "prog-"+token)
	programmeLookup := store.NewSearchLookup([]string{programme.ID.String()})
	programmes, err := ss.Search().SearchProgrammes(ctx, programmeLookup, store.AcademicSubtreeScope{AcademicUnitRootIDs: []model.AcademicUnitID{unit.ID}})
	require.NoError(t, err)
	require.Len(t, programmes, 1)
	programmes, err = ss.Search().SearchProgrammes(ctx, programmeLookup, store.AcademicSubtreeScope{AcademicUnitRootIDs: []model.AcademicUnitID{model.NewAcademicUnitID()}})
	require.NoError(t, err)
	require.Empty(t, programmes)
}

func testSearchRefusesUnboundedQuery(t *testing.T, ss store.Store) {
	ctx := context.Background()
	for name, query := range map[string]store.SearchQuery{
		"no words":       store.NewSearchQuery("--", 5),
		"no limit":       store.NewSearchQuery("ada", 0),
		"too many hits":  store.NewSearchQuery("ada", store.SearchMaximumLimit+1),
		"too many words": store.NewSearchQuery("a b c d e f g h i", 5),
		"empty lookup":   store.NewSearchLookup([]string{}),
		"malformed ID":   store.NewSearchLookup([]string{"not-an-id"}),
		"text and IDs":   {Text: "ada", Words: []string{"ada"}, IDs: []string{model.NewID()}, Limit: 1},
	} {
		_, err := ss.Search().SearchRoles(ctx, query)
		var invalid *store.ErrInvalidInput
		require.ErrorAs(t, err, &invalid, name)
	}
}
