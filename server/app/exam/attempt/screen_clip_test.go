// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/realtime"
	"github.com/sudosylabs/proctor/server/app/realtime/realtimetest"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

func TestScreenClipRequestAuthorizesFirstAndKeepsItsReasonPrivate(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	managerID := useManagerCall(f)
	reason := "candidate seemed to read from a second screen"
	command := integrity.RequestScreenClipCommand{ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID,
		Range: model.ScreenClipRange{FromSessionStart: true, End: f.at}, PrivateReason: reason, IdempotencyKey: "clip-key"}

	result, err := f.integrity.RequestScreenClip(context.Background(), f.inv, command)
	require.NoError(t, err)
	input := f.persistence.screenClipRequest
	require.NotNil(t, input)
	require.Equal(t, managerID, input.Clip.RequestedByUserID)
	require.Equal(t, reason, input.Clip.PrivateReason, "the Store keeps the reason with the request")
	require.Equal(t, model.ScreenClipSourceManager, input.Clip.Source)
	require.NotEmpty(t, input.AuditEventID)
	require.Equal(t, model.ScreenClipRequested, result.Clip.State)
	require.NotContains(t, fmt.Sprintf("%#v", result), reason, "the result carries no reason")
	require.NotContains(t, fmt.Sprintf("%#v", f.audit().values), reason, "the audit carries no reason")
	require.Equal(t, model.ActionExamSittingManage, f.audit().action)
	require.Equal(t, store.ExamAttemptScreenClipRequestOperation, f.audit().operation)
	require.Equal(t, []string{"grants", "decision:exam.sitting.manage:success", "sitting", "audit-begin:exam.sitting.manage", "screen_clip", "effects"}, f.order,
		"authorization precedes the audit, which precedes the request; the candidate is told after it")
	require.Equal(t, []realtimetest.Call{
		published(t)(realtime.NewCandidateScreenClipsRequestedEvent(f.sitting.ExamID, f.sitting.ID, f.attemptID, f.userID, input.Clip.RequestedAt)),
		published(t)(realtime.NewScreenClipChangedEvent(f.sitting.ExamID, f.sitting.ID, f.attemptID, input.Clip.ID)),
	}, f.publisher.Calls(),
		"the candidate's Desktop is told to read its requests, and the sitting's managers to refetch the clips; neither hint carries the reason")
}

func TestScreenClipListShowsTheReasonOnlyToTheSittingsManagers(t *testing.T) {
	t.Parallel()
	reason := "candidate seemed to read from a second screen"
	managerClip := store.ExamAttemptManagedScreenClip{PrivateReason: reason, ExamAttemptScreenClipView: store.ExamAttemptScreenClipView{
		ID: model.NewScreenClipID(), Source: model.ScreenClipSourceManager, RequestedByUserID: model.NewUserID()}}
	incidentClip := store.ExamAttemptManagedScreenClip{ExamAttemptScreenClipView: store.ExamAttemptScreenClipView{
		ID: model.NewScreenClipID(), Source: model.ScreenClipSourceIncident, FlagID: model.NewIntegrityFlagID()}}

	manager := newFixture(t)
	useManagerCall(manager)
	manager.persistence.attemptScreenClips = []store.ExamAttemptManagedScreenClip{managerClip, incidentClip}
	clips, err := manager.integrity.ListScreenClips(context.Background(), manager.inv, manager.sitting.ExamID, manager.sitting.ID, manager.attemptID)
	require.NoError(t, err)
	require.Len(t, clips, 2)
	require.Equal(t, reason, clips[0].PrivateReason, "a sitting manager sees why the clip was asked for")
	require.Equal(t, managerClip.RequestedByUserID, clips[0].RequestedByUserID)
	require.Equal(t, incidentClip.FlagID, clips[1].FlagID)

	reviewer := newFixture(t)
	useReviewerCall(reviewer)
	reviewer.submissions.authorization = &store.ExamSubmissionAuthorization{SubmissionID: model.NewSubmissionID(),
		ExamID: reviewer.sitting.ExamID, SittingID: reviewer.sitting.ID, AttemptID: reviewer.attemptID,
		CandidateUserID: reviewer.userID, AcademicUnitID: reviewer.otherUnitID}
	reviewer.persistence.attemptScreenClips = []store.ExamAttemptManagedScreenClip{managerClip, incidentClip}
	clips, err = reviewer.integrity.ListScreenClips(context.Background(), reviewer.inv, reviewer.sitting.ExamID, reviewer.sitting.ID, reviewer.attemptID)
	require.NoError(t, err)
	require.Len(t, clips, 2)
	require.Empty(t, clips[0].PrivateReason, "a reviewer sees who asked for a clip, never why")
	require.Equal(t, managerClip.RequestedByUserID, clips[0].RequestedByUserID)
	require.NotContains(t, fmt.Sprintf("%#v", clips), reason)

	outsider := newFixture(t)
	useOutsiderCall(outsider)
	outsider.submissions.authorization = reviewer.submissions.authorization
	outsider.persistence.attemptScreenClips = []store.ExamAttemptManagedScreenClip{managerClip}
	_, err = outsider.integrity.ListScreenClips(context.Background(), outsider.inv, outsider.sitting.ExamID, outsider.sitting.ID, outsider.attemptID)
	require.Error(t, err, "a caller who neither manages nor reviews sees no clips")
}

func TestScreenClipReadsRefuseTheCandidateEvenWithManagementOverride(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	useManagerCall(f)
	useManagerOverride(f)
	f.userID = f.managerID
	clipID := model.NewScreenClipID()
	f.persistence.attemptScreenClips = []store.ExamAttemptManagedScreenClip{{
		PrivateReason: "manager-only reason",
		ExamAttemptScreenClipView: store.ExamAttemptScreenClipView{
			ID: clipID, AttemptID: f.attemptID, Source: model.ScreenClipSourceManager,
		},
	}}
	f.persistence.attemptScreenClip = &store.ExamAttemptScreenClipView{
		ID: clipID, AttemptID: f.attemptID, State: model.ScreenClipReady,
		Upload: &model.ScreenClipUpload{MediaType: "video/mp4", SizeBytes: 1},
	}

	clips, err := f.integrity.ListScreenClips(t.Context(), f.inv, f.sitting.ExamID, f.sitting.ID, f.attemptID)
	require.True(t, apperror.Is(err, "resource.not_found"), "own clip list: %v", err)
	require.Empty(t, clips)
	_, err = f.integrity.PlayScreenClip(t.Context(), f.inv, integrity.ScreenClipQuery{
		ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID, ClipID: clipID,
	})
	require.True(t, apperror.Is(err, "resource.not_found"), "own clip playback: %v", err)
	decisions := f.control.Audits.Decisions()
	require.Equal(t, model.AuditStatusFail, decisions[len(decisions)-1].Status, "the attempted read was refused and audited")
}

func TestScreenClipRequestRefusesAManagementOverride(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	useManagerCall(f)
	useManagerOverride(f)
	_, err := f.integrity.RequestScreenClip(context.Background(), f.inv, integrity.RequestScreenClipCommand{
		ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID,
		Range: model.ScreenClipRange{FromSessionStart: true, End: f.at}, PrivateReason: "r", IdempotencyKey: "clip-override",
	})
	require.True(t, apperror.Is(err, "resource.not_found"), "a denial is concealed like any other: err=%v", err)
	require.Nil(t, f.persistence.screenClipRequest, "nothing is requested")
	require.Empty(t, f.audit().action, "nothing is audited")
	require.Empty(t, f.publisher.Calls())
}

func TestScreenClipRequestValidatesBeforeAuthorizationAndTranslatesRefusals(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	useManagerCall(f)
	_, err := f.integrity.RequestScreenClip(context.Background(), f.inv, integrity.RequestScreenClipCommand{
		ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID,
		Range: model.ScreenClipRange{Start: f.at, End: f.at}, PrivateReason: "r", IdempotencyKey: "clip-bad",
	})
	require.True(t, apperror.Is(err, "exam.attempt.invalid"), "err=%v", err)
	require.Empty(t, f.order, "nothing is authorized or audited for an invalid request")

	for constraint, code := range map[string]string{
		"screen_recording_disabled": "exam.attempt.screen_recording_off",
		"screen_clip_limit":         "exam.attempt.screen_clip_limit_reached",
		"exam_attempt_state":        "exam.attempt.state_conflict",
	} {
		f := newFixture(t)
		useManagerCall(f)
		f.persistence.screenClipErr = store.NewErrConflict("screen_clip", constraint, nil)
		_, err = f.integrity.RequestScreenClip(context.Background(), f.inv, integrity.RequestScreenClipCommand{
			ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID,
			Range: model.ScreenClipRange{FromSessionStart: true, End: f.at}, PrivateReason: "r", IdempotencyKey: "clip-refused",
		})
		require.True(t, apperror.Is(err, code), "%s: err=%v", constraint, err)
	}
}

func TestScreenClipChunksAreStagedAgainstTheirDeclaredHashThenRecorded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	access := participation.CandidateAccess{AttemptID: f.attemptID, ConnectionID: f.connectionID, ContinuityCredential: model.NewCredentialToken()}
	clipID := model.NewScreenClipID()
	upload := &model.ScreenClipUpload{MediaType: "video/mp4", SizeBytes: model.ScreenClipChunkBytes + 3,
		ChunkSHA256: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}}
	f.persistence.screenClipUpload = &store.ExamAttemptScreenClipUploadStatus{Clip: store.ExamAttemptScreenClipView{
		ID: clipID, AttemptID: f.attemptID, State: model.ScreenClipUploading, Upload: upload,
	}}
	chunk := func(index int, size int64) error {
		return f.integrity.UploadScreenClipChunk(context.Background(), f.inv, integrity.UploadScreenClipChunkCommand{
			Access: access, ClipID: clipID, Index: index, Body: strings.NewReader(strings.Repeat("x", int(size))), Size: size,
		})
	}

	require.NoError(t, chunk(1, 3))
	require.Equal(t, strings.Repeat("b", 64), f.content.clipChunkSHA256, "the chunk is checked against its own declared hash")
	require.NotNil(t, f.persistence.screenClipChunk)
	require.Equal(t, 1, f.persistence.screenClipChunk.Index)
	require.Equal(t, int64(3), f.persistence.screenClipChunk.SizeBytes)

	for name, test := range map[string]struct {
		index int
		size  int64
	}{
		"wrong size":   {1, 4},
		"past the end": {2, 3},
		"negative":     {-1, 3},
	} {
		require.True(t, apperror.Is(chunk(test.index, test.size), "exam.attempt.invalid"), name)
	}

	f.persistence.screenClipChunk = nil
	f.content.clipChunkErr = model.ErrScreenClipChunkInvalid
	require.True(t, apperror.Is(chunk(1, 3), "exam.attempt.invalid"), "bytes that miss their hash are invalid")
	require.Nil(t, f.persistence.screenClipChunk, "an invalid chunk is never recorded")

	f.content.clipChunkErr = nil
	f.persistence.screenClipUpload.Clip.State = model.ScreenClipReady
	require.True(t, apperror.Is(chunk(1, 3), "exam.attempt.state_conflict"), "a finished clip takes no more chunks")
}

func TestScreenClipUploadConcealsAnotherParticipation(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	access := participation.CandidateAccess{AttemptID: f.attemptID, ConnectionID: f.connectionID,
		ContinuityCredential: model.NewCredentialToken()}
	status, err := f.integrity.ScreenClipUploadStatus(t.Context(), f.inv, access, model.NewScreenClipID())
	require.True(t, apperror.Is(err, "resource.not_found"), "%v", err)
	require.Empty(t, status)
}

func TestScreenClipPlaybackIsAuditedFromItsFirstByteOnly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	useManagerCall(f)
	clipID := model.NewScreenClipID()
	upload := &model.ScreenClipUpload{MediaType: "video/webm", SizeBytes: 100, ChunkSHA256: []string{strings.Repeat("a", 64)}}
	f.persistence.attemptScreenClip = &store.ExamAttemptScreenClipView{ID: clipID, AttemptID: f.attemptID,
		State: model.ScreenClipReady, Upload: upload, Signature: strings.Repeat("s", model.DesktopSignatureLength)}
	query := integrity.ScreenClipQuery{ExamID: f.sitting.ExamID, SittingID: f.sitting.ID, AttemptID: f.attemptID, ClipID: clipID}

	clip, err := f.integrity.PlayScreenClip(context.Background(), f.inv, query)
	require.NoError(t, err)
	require.Equal(t, "video/webm", clip.MediaType)
	require.Equal(t, int64(100), clip.SizeBytes)
	require.Equal(t, []string{"grants", "decision:exam.sitting.manage:success", "grants", "decision:submission.view:success", "sitting"}, f.order, "both managing and viewing Submissions are checked before playback")
	require.Empty(t, f.audit().operation, "nothing is played yet")

	body, err := clip.Open(0, 100)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Equal(t, integrity.ScreenClipPlaybackOperation, f.audit().operation, "starting a playback is audited")
	require.Equal(t, []string{"grants", "decision:exam.sitting.manage:success", "grants", "decision:submission.view:success", "sitting", "audit-begin:exam.sitting.manage", "audit-success"}, f.order,
		"opening the clip asks for no second authorization")
	require.Equal(t, model.ActionExamSittingManage, f.audit().action)
	require.Equal(t, model.RoleScopeClass, f.audit().scopeType)
	require.Equal(t, f.sitting.ClassID.String(), f.audit().scopeID, "a manager's playback is audited at the Sitting's Class")

	f.order = nil
	body, err = clip.Open(40, 10)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Len(t, f.control.Audits.Attempts(), 1, "the ranges a player reads after the start are not audited again")
	require.Empty(t, f.order)

	for name, r := range map[string][2]int64{"past the end": {95, 10}, "empty": {0, 0}, "negative": {-1, 5}} {
		_, err = clip.Open(r[0], r[1])
		require.True(t, apperror.Is(err, "exam.attempt.invalid"), name)
	}

	// A reviewer of the Submission plays it too, audited as a review.
	submissionID, unitID := model.NewSubmissionID(), f.otherUnitID
	useReviewerCall(f)
	f.submissions.authorization = &store.ExamSubmissionAuthorization{SubmissionID: submissionID, ExamID: f.sitting.ExamID,
		SittingID: f.sitting.ID, AttemptID: f.attemptID, CandidateUserID: f.userID, AcademicUnitID: unitID}
	reviewed, err := f.integrity.PlayScreenClip(context.Background(), f.inv, query)
	require.NoError(t, err)
	body, err = reviewed.Open(0, 100)
	require.NoError(t, err)
	require.NoError(t, body.Close())
	require.Equal(t, model.ActionSubmissionReview, f.audit().action)
	require.Equal(t, model.Resource{Type: model.ResourceSubmission, ID: submissionID.String()}, f.audit().resource)
	require.Equal(t, unitID.String(), f.audit().scopeID, "a reviewer's playback is audited at the Submission's unit")
	useManagerCall(f)

	f.persistence.attemptScreenClip.State = model.ScreenClipUploading
	_, err = f.integrity.PlayScreenClip(context.Background(), f.inv, query)
	require.True(t, apperror.Is(err, "exam.attempt.state_conflict"), "only a ready clip plays")
}
