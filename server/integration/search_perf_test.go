//go:build integration && perf

// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package integration_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/identity"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/app/search"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store/storetest"
	"github.com/sudosylabs/proctor/server/testlib"
)

const (
	perfPeople      = 50_000
	perfUnits       = 25
	perfIterations  = 25
	perfPercentile  = 0.95
	perfCallerPause = 60 * time.Millisecond
)

// TestSearchPerformanceOverFiftyThousandPeople measures the palette search
// over a seeded directory of 50,000 people and reports p50, p95 and the
// slowest search, for an Institution-wide caller and for one who sees a
// single Academic Unit. It fails only when a type runs past its own timeout
// and the result comes back partial. It is too heavy for CI; run it by hand
// on the reference install:
//
//	go test -tags integration,perf -run TestSearchPerformance -v ./integration/
func TestSearchPerformanceOverFiftyThousandPeople(t *testing.T) {
	dataSource := os.Getenv("PROCTOR_TEST_DATABASE_URL")
	require.NotEmpty(t, dataSource, "PROCTOR_TEST_DATABASE_URL is not set")
	persistence := openAuthenticationStore(t, dataSource)
	helper := testlib.Setup(t, testlib.WithStore(persistence))
	ctx := context.Background()
	password := "correct horse battery staple"
	bootstrap, appErr := helper.App.Identity.BootstrapInstallation(ctx, invocation.Invocation{}, identity.BootstrapInstallationCommand{
		InstitutionName: "northbridge", InstitutionDisplayName: "Northbridge University",
		AdministratorUsername: "perf-admin", AdministratorEmail: "perf-admin@example.edu",
		AdministratorDisplayName: "Perf Administrator", AdministratorLocale: "en", AdministratorTimezone: "UTC",
		Password: password, BootstrapSecret: testlib.BootstrapSecret, Source: "203.0.113.10",
	})
	require.NoError(t, appErr)
	institutionID := bootstrap.Institution.ID
	startedAt := model.TimeFromMillis(model.GetMillis() - 60_000)

	units := make([]*model.AcademicUnit, perfUnits)
	for index := range units {
		name := fmt.Sprintf("perf-unit-%02d", index)
		unit, err := storetest.SaveAcademicUnit(ctx, persistence, &model.AcademicUnit{InstitutionID: institutionID, Name: name, DisplayName: name})
		require.NoError(t, err)
		units[index] = unit
	}

	seeded := time.Now()
	sample := seedSearchPerfPeople(t, ctx, persistence.GetMaster().Exec, units, startedAt)
	_, err := persistence.GetMaster().Exec(ctx, `ANALYZE users; ANALYZE academic_unit_members`)
	require.NoError(t, err)
	t.Logf("seeded %d people across %d units in %s", perfPeople, perfUnits, time.Since(seeded).Round(time.Millisecond))

	viewer, err := storetest.SaveRole(ctx, persistence, &model.Role{Name: "perf-viewer", DisplayName: "Perf Viewer", Permissions: []string{
		string(model.ActionUserView), string(model.ActionClassView), string(model.ActionAcademicUnitView),
		string(model.ActionProgrammeView), string(model.ActionProgrammeLevelView), string(model.ActionAcademicPeriodView),
		string(model.ActionInvitationView), string(model.ActionOnboardingBatchView), string(model.ActionRoleView),
	}})
	require.NoError(t, err)
	newCaller := func(username string, scope model.RoleScopeType, scopeID string) invocation.Invocation {
		user, callerErr := helper.App.Identity.CreateLocalUser(ctx, identity.CreateLocalUserCommand{User: &model.User{
			Username: username, Email: username + "@example.edu", DisplayName: username,
		}, Password: password})
		require.NoError(t, callerErr)
		_, callerErr = storetest.SaveRoleBinding(ctx, persistence, &model.RoleBinding{UserID: user.ID, RoleID: viewer.ID,
			ScopeType: scope, ScopeID: scopeID, StartsAt: startedAt})
		require.NoError(t, callerErr)
		login := loginIntegrationUser(t, helper.Handler(), username, password, model.SessionClientCLI, username+"-cli")
		principal, callerErr := helper.App.Identity.AuthenticateAccess(ctx, login.Tokens.AccessToken)
		require.NoError(t, callerErr)
		return invocation.New(*principal, model.RequestMetadata{RequestID: username + "-search"})
	}
	callers := []struct {
		name string
		call invocation.Invocation
	}{
		{"institution-wide", newCaller("perf-wide", model.RoleScopeInstitution, institutionID.String())},
		{"one unit", newCaller("perf-unit", model.RoleScopeAcademicUnit, units[0].ID.String())},
	}

	// Each query is something a person types into the palette: growing
	// prefixes, an accent typed without it, two partial words, an exact
	// username, a typo only trigram similarity finds, and no match at all.
	queries := []string{"ma", "mar", "martin", "zoe", "dan men", "dubois", sample, "marrtin", "qzxv"}

	type measurement struct {
		caller, query string
		took          time.Duration
	}
	var measured []measurement
	partial := 0
	run := func(record bool) {
		for range perfIterations {
			for _, query := range queries {
				for _, caller := range callers {
					started := time.Now()
					result, searchErr := helper.App.Search.Search(ctx, caller.call, search.Query{Query: query})
					took := time.Since(started)
					require.NoError(t, searchErr, "%s searching %q", caller.name, query)
					if result.Partial {
						partial++
					}
					if record {
						measured = append(measured, measurement{caller: caller.name, query: query, took: took})
					}
					// Stay under each person's ten searches a second.
					time.Sleep(perfCallerPause)
				}
			}
			if !record {
				return
			}
		}
	}
	run(false) // Warm the pool, the plans and the caches once.
	partial = 0
	run(true)

	durations := func(keep func(measurement) bool) []time.Duration {
		var kept []time.Duration
		for _, m := range measured {
			if keep(m) {
				kept = append(kept, m.took)
			}
		}
		slices.Sort(kept)
		return kept
	}
	var report strings.Builder
	fmt.Fprintf(&report, "\n%-18s %-20s %8s %8s %8s %5s\n", "caller", "query", "p50", "p95", "max", "n")
	line := func(caller, query string, kept []time.Duration) {
		fmt.Fprintf(&report, "%-18s %-20s %8s %8s %8s %5d\n", caller, query,
			percentile(kept, 0.5), percentile(kept, perfPercentile), kept[len(kept)-1].Round(time.Microsecond*100), len(kept))
	}
	for _, caller := range callers {
		for _, query := range queries {
			line(caller.name, query, durations(func(m measurement) bool { return m.caller == caller.name && m.query == query }))
		}
		line(caller.name, "(all)", durations(func(m measurement) bool { return m.caller == caller.name }))
	}
	t.Log(report.String())
	require.Zero(t, partial, "searches that left out a type after its %s timeout", "500ms")
}

// seedSearchPerfPeople inserts the people and their unit memberships in two
// statements, far faster than creating accounts one by one, and returns one
// username for an exact-match query. Names mix accents and shared parts, so
// prefixes, words and folding all have many candidates to rank.
func seedSearchPerfPeople(
	t *testing.T,
	ctx context.Context,
	exec func(context.Context, string, ...any) (sql.Result, error),
	units []*model.AcademicUnit,
	startedAt time.Time,
) string {
	t.Helper()
	firsts := [][2]string{
		{"Zoë", "zoe"}, {"Dániel", "daniel"}, {"Marie", "marie"}, {"Martin", "martin"},
		{"Daniel", "daniel"}, {"Amélie", "amelie"}, {"Oluwaseun", "oluwaseun"}, {"Chen", "chen"},
		{"Fatima", "fatima"}, {"Lukas", "lukas"}, {"Ana", "ana"}, {"Søren", "soren"},
		{"Priya", "priya"}, {"Mateo", "mateo"}, {"Hannah", "hannah"}, {"Kwame", "kwame"},
	}
	lasts := [][2]string{
		{"Mendes", "mendes"}, {"Menon", "menon"}, {"Martins", "martins"}, {"Dubois", "dubois"},
		{"Okafor", "okafor"}, {"Nguyen", "nguyen"}, {"García", "garcia"}, {"Müller", "muller"},
		{"Silva", "silva"}, {"Kowalski", "kowalski"}, {"Andersen", "andersen"}, {"Haddad", "haddad"},
		{"Ivanova", "ivanova"}, {"Tanaka", "tanaka"}, {"Brennan", "brennan"}, {"Mensah", "mensah"},
		{"Marchetti", "marchetti"}, {"Lindqvist", "lindqvist"}, {"Adeyemi", "adeyemi"}, {"Novak", "novak"},
	}
	ids := make([]string, perfPeople)
	usernames := make([]string, perfPeople)
	emails := make([]string, perfPeople)
	displayNames := make([]string, perfPeople)
	firstNames := make([]string, perfPeople)
	lastNames := make([]string, perfPeople)
	seeds := make([]string, perfPeople)
	memberIDs := make([]string, perfPeople)
	memberUnits := make([]string, perfPeople)
	for index := range perfPeople {
		first, last := firsts[index%len(firsts)], lasts[(index/len(firsts))%len(lasts)]
		ids[index] = string(model.NewUserID())
		usernames[index] = fmt.Sprintf("%s.%s.%d", first[1], last[1], index)
		emails[index] = usernames[index] + "@example.edu"
		displayNames[index] = first[0] + " " + last[0]
		firstNames[index], lastNames[index] = first[0], last[0]
		seeds[index] = fmt.Sprintf("%064x", index)
		memberIDs[index] = string(model.NewAcademicUnitMemberID())
		memberUnits[index] = units[index%len(units)].ID.String()
	}
	_, err := exec(ctx, `
		INSERT INTO users (id, created_at, updated_at, username, email, display_name, first_name, last_name,
			locale, timezone, default_profile_picture_seed)
		SELECT id, now(), now(), username, email, display_name, first_name, last_name, 'en', 'UTC', seed
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[])
			AS seeded(id, username, email, display_name, first_name, last_name, seed)`,
		pq.Array(ids), pq.Array(usernames), pq.Array(emails), pq.Array(displayNames),
		pq.Array(firstNames), pq.Array(lastNames), pq.Array(seeds))
	require.NoError(t, err)
	_, err = exec(ctx, `
		INSERT INTO academic_unit_members (id, created_at, updated_at, academic_unit_id, user_id, start_at)
		SELECT id, now(), now(), unit_id, user_id, $4
		FROM unnest($1::text[], $2::text[], $3::text[]) AS seeded(id, unit_id, user_id)`,
		pq.Array(memberIDs), pq.Array(memberUnits), pq.Array(ids), startedAt)
	require.NoError(t, err)
	return usernames[perfPeople/2]
}

// percentile reads the nearest-rank percentile of sorted durations.
func percentile(sorted []time.Duration, fraction float64) time.Duration {
	rank := max(int(float64(len(sorted))*fraction+0.999999)-1, 0)
	return sorted[rank].Round(100 * time.Microsecond)
}
