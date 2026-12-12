// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestBoundedParticipationLeaseStopsAtSittingDeadline(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.August, 15, 12, 0, 0, 0, time.UTC)
	ceiling := now.Add(model.AttemptParticipationInitialLease)
	require.Equal(t, ceiling, boundedParticipationLease(now, ceiling))
	require.Equal(t, ceiling, boundedParticipationLease(now, ceiling.Add(time.Microsecond)))
	shorter := ceiling.Add(-time.Microsecond)
	require.Equal(t, shorter, boundedParticipationLease(now, shorter))
}

func TestExamAttemptConnectOutcomeIsBoundedAndCredentialFree(t *testing.T) {
	outcome := examAttemptConnectOutcome{
		AttemptID: "01J00000000000000000000001", WorkspaceID: "01J00000000000000000000002",
		ParticipationID: "01J00000000000000000000003", ConnectionID: "01J00000000000000000000004",
		ExamID: "01J00000000000000000000005", SittingID: "01J00000000000000000000006",
		CandidateID: "01J00000000000000000000007", RevisionID: "01J00000000000000000000008",
		SessionID: "01J00000000000000000000009", ClassID: "01J0000000000000000000000A",
		StartedAt:      time.Date(2026, time.August, 15, 12, 0, 0, 0, time.UTC),
		LeaseExpiresAt: time.Date(2026, time.August, 15, 12, 0, 20, 0, time.UTC), EntryCount: 1000,
		Generation: 1, FirstAdmission: true, ConnectionOpened: true,
	}
	credentialHash := []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	for range 200 {
		outcome.RevokedSessionIDs = append(outcome.RevokedSessionIDs, model.NewSessionID().String())
		outcome.RevokedTokenHashes = append(outcome.RevokedTokenHashes, string(credentialHash))
	}
	encoded, err := encodeExamAttemptConnectOutcome(outcome)
	require.NoError(t, err)
	require.LessOrEqual(t, len(encoded), examAttemptConnectOutcomeMaximumBytes, "connect outcome size")
	require.NotContains(t, string(encoded), outcome.RevokedSessionIDs[0])
	require.False(t, bytes.Contains(encoded, credentialHash))
	require.False(t, bytes.Contains(encoded, []byte("credential")))
}

func TestExistingAttemptConfigurationRetainsOriginalProvenanceOnPatchedBuild(t *testing.T) {
	t.Parallel()
	manifest := model.EmptyAttemptConfigurationManifest()
	candidate := model.AttemptConfigurationCandidate{ManifestFingerprint: manifest.Fingerprint(), RegistryFingerprint: "fnv1a64:aaaaaaaaaaaaaaaa",
		DesktopBuild: "original-build", DesktopTarget: "original-target", UserSettingsRevision: model.NewUserSettingsRevision(),
		Presentation: model.AttemptConfigurationPresentation{ColorTheme: "hcDark", ZoomPercent: 100, EditorFontSizePX: 24, EditorLineHeightPX: 16,
			ScreenReaderMode: "on", AnnouncementMode: "minimal", CursorStyle: "underline", CursorBlinking: "phase", UIFontFamily: "ibm-plex-sans", EditorFontFamily: "ibm-plex-mono"}, ApprovedCommands: []string{}, ApprovedKeybindings: []string{}}
	frozen, err := candidate.Freeze(model.NewID())
	require.NoError(t, err)
	canonical, err := frozen.CanonicalAdmission()
	require.NoError(t, err)
	input := &store.ExamAttemptConnect{ConfigurationManifestFingerprint: manifest.Fingerprint(), InitialConfiguration: &candidate,
		DesktopBuild: model.DesktopBuildTuple{DesktopRelease: "1.0.1", DesktopBuildID: "patched-build", DesktopTarget: "patched-target",
			Platform: model.DesktopPlatformDarwin, Architecture: model.DesktopArchitectureARM64, RealtimeProtocol: 1,
			ConfigurationManifest: manifest, AttemptConfigurationManifestFingerprint: manifest.Fingerprint(),
			DesktopSettingsRegistryFingerprint: "fnv1a64:bbbbbbbbbbbbbbbb", CapabilityMatrixIdentity: "patched-matrix"}}
	require.NoError(t, input.DesktopBuild.Validate(), "invalid test build")
	for _, proposal := range []*model.AttemptConfigurationCandidate{nil, &candidate} {
		input.InitialConfiguration = proposal
		retained, validateErr := validateExistingAttemptConfiguration(canonical, frozen.Digest, input)
		require.NoError(t, validateErr)
		actual, _ := retained.CanonicalAdmission()
		require.True(t, bytes.Equal(actual, canonical), "rejoin rewrote original provenance")
	}
	changed := candidate.Clone()
	changed.Presentation.ColorTheme = "light"
	input.InitialConfiguration = &changed
	_, err = validateExistingAttemptConfiguration(canonical, frozen.Digest, input)
	require.Error(t, err, "rejoin changed the frozen candidate")
	input.InitialConfiguration = nil
	input.ConfigurationManifestFingerprint = model.SHA256Fingerprint([]byte("unknown"))
	_, err = validateExistingAttemptConfiguration(canonical, frozen.Digest, input)
	require.Error(t, err, "unknown manifest reproduced a frozen configuration")
}

type starterMetadataWrites struct {
	sqlxExecutor
	rows []int64
}

func (w *starterMetadataWrites) Exec(context.Context, string, ...any) (sql.Result, error) {
	affected := w.rows[0]
	w.rows = w.rows[1:]
	return driver.RowsAffected(affected), nil
}

func TestAdmissionBatchesStarterMetadata(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		files    int
		affected []int64
	}{
		{0, nil}, {1, []int64{1, 1}}, {10, []int64{10, 10}}, {100, []int64{100, 100}},
		{500, []int64{500, 500}}, {501, []int64{500, 500, 1, 1}},
	} {
		starter := make([]examAttemptStarterRow, test.files)
		for i := range starter {
			starter[i] = examAttemptStarterRow{EntryID: model.NewStarterWorkspaceEntryID().String(), Kind: string(model.StarterWorkspaceEntryFile)}
		}
		writes := &starterMetadataWrites{rows: test.affected}
		require.NoError(t, insertStarterMetadata(t.Context(), writes, model.NewExamAttemptWorkspaceID(), examAttemptAdmissionGuard{}, starter))
		require.Empty(t, writes.rows)
	}
}
