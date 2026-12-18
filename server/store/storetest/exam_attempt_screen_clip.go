// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package storetest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// TestExamAttemptScreenClipStore verifies managers' screen clip requests:
// refused when the exam does not record the screen, bounded per attempt,
// replayed exactly, private-reason-free outside their row, and taken once by
// the Desktop of the live connection.
func TestExamAttemptScreenClipStore(t *testing.T, ss store.Store) {
	t.Helper()
	ctx := context.Background()

	t.Run("RecordingOff", func(t *testing.T) {
		fixture := newExamAttemptFixture(t, ctx, ss)
		connected, _, _ := connectScreenClipAttempt(t, ctx, ss, fixture, "off")
		_, err := ss.ExamAttemptScreenClip().RequestScreenClip(ctx, screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID),
			examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, "clip-off", "clip-off"))
		requireConflictConstraint(t, err, "screen_recording_disabled")
	})

	t.Run("ParticipationOwnership", func(t *testing.T) {
		TestScreenClipParticipationOwnership(t, ss, nil)
	})

	t.Run("IncidentClip", func(t *testing.T) {
		testIncidentScreenClip(t, ctx, ss)
	})

	fixture := newExamAttemptFixtureWithScreenRecording(t, ctx, ss)
	supervising := supervisingCandidate(t, ctx, ss, fixture)
	connected, access, _ := connectScreenClipAttempt(t, ctx, ss, fixture, "on")

	self := screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID)
	self.Clip.RequestedByUserID, self.Authority = supervising.UserID(), supervising
	_, err := ss.ExamAttemptScreenClip().RequestScreenClip(ctx, self,
		examCommand(fixture.candidate.ID, store.ExamAttemptScreenClipRequestOperation, "clip-override", "clip-override"))
	require.ErrorAs(t, err, new(*store.ErrInvalidInput), "only a manager of the exam asks for a clip")
	self.Authority.Action = model.ActionExamSittingManage
	_, err = ss.ExamAttemptScreenClip().RequestScreenClip(ctx, self,
		examCommand(fixture.candidate.ID, store.ExamAttemptScreenClipRequestOperation, "clip-self", "clip-self"))
	requireCommandAuthorityRefused(t, err)

	future := screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID)
	future.Clip.Range = model.ScreenClipRange{Start: DatabaseNow(t, ss), End: DatabaseNow(t, ss).Add(time.Hour)}
	_, err = ss.ExamAttemptScreenClip().RequestScreenClip(ctx, future,
		examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, "clip-future", "clip-future"))
	var invalid *store.ErrInvalidInput
	require.ErrorAs(t, err, &invalid, "a range may not end long after the request")
	require.Equal(t, "range", invalid.Field)

	first := screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID)
	command := examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, "clip-1", "clip-1")
	requested, err := ss.ExamAttemptScreenClip().RequestScreenClip(ctx, first, command)
	require.NoError(t, err)
	require.False(t, requested.Replayed)
	require.Equal(t, fixture.candidate.ID, requested.CandidateUserID)
	require.Equal(t, first.Clip.ID, requested.Clip.ID)
	require.Equal(t, model.ScreenClipRequested, requested.Clip.State)
	require.Equal(t, fixture.manager.ID, requested.Clip.RequestedByUserID)
	requireSuccessfulAudit(t, ctx, ss, first.AuditEventID)
	assertReviewAuditPrivate(t, ctx, ss, first.AuditEventID, first.Clip.PrivateReason)

	replay := *first
	replay.AuditEventID = saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID
	replayed, err := ss.ExamAttemptScreenClip().RequestScreenClip(ctx, &replay, command)
	require.NoError(t, err)
	require.True(t, replayed.Replayed)
	require.Equal(t, requested.Clip, replayed.Clip, "a replay returns the request as made")

	pending, err := ss.ExamAttemptScreenClip().ListPendingScreenClips(ctx, access)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, first.Clip.ID, pending[0].ID)

	delivered, err := ss.ExamAttemptScreenClip().DeliverScreenClip(ctx, &store.ExamAttemptScreenClipDelivery{Access: access, ClipID: first.Clip.ID})
	require.NoError(t, err)
	require.Equal(t, first.Clip.ID, delivered.ID, "the taken clip is the one asked for")
	require.Equal(t, model.ScreenClipRecording, delivered.State)
	require.Equal(t, connected.Participation.ID, delivered.DeliveredParticipationID)
	again, err := ss.ExamAttemptScreenClip().DeliverScreenClip(ctx, &store.ExamAttemptScreenClipDelivery{Access: access, ClipID: first.Clip.ID})
	require.NoError(t, err)
	require.Equal(t, *delivered, *again, "taking a request again through the same Participation changes nothing")

	pending, err = ss.ExamAttemptScreenClip().ListPendingScreenClips(ctx, access)
	require.NoError(t, err)
	require.Empty(t, pending, "a taken request is no longer pending")

	testScreenClipUpload(t, ctx, ss, access, first.Clip.ID)

	listed, err := ss.ExamAttemptScreenClip().ListAttemptScreenClips(ctx, store.ExamAttemptClips{ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	require.Equal(t, first.Clip.ID, listed[0].ID)
	require.Equal(t, "candidate appeared to read from a second screen", listed[0].PrivateReason,
		"the attempt's clip list carries the manager's reason for the use case to show or withhold")
	require.Equal(t, fixture.manager.ID, listed[0].RequestedByUserID)
	played, err := ss.ExamAttemptScreenClip().GetAttemptScreenClip(ctx, store.ExamAttemptClips{ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID}, first.Clip.ID)
	require.NoError(t, err)
	require.Equal(t, model.ScreenClipReady, played.State)
	require.NotEmpty(t, played.Signature)
	_, err = ss.ExamAttemptScreenClip().GetAttemptScreenClip(ctx, store.ExamAttemptClips{ExamID: fixture.examID, SittingID: model.NewExamSittingID(), AttemptID: connected.Attempt.ID}, first.Clip.ID)
	require.True(t, store.IsNotFound(err), "a clip is read only through its own Exam, Sitting and Attempt")

	_, err = ss.ExamAttemptScreenClip().DeliverScreenClip(ctx, &store.ExamAttemptScreenClipDelivery{Access: access, ClipID: model.NewScreenClipID()})
	require.True(t, store.IsNotFound(err))

	for i := 1; i < model.ScreenClipManagerRequestLimit; i++ {
		key := fmt.Sprintf("clip-%d", i+1)
		_, err = ss.ExamAttemptScreenClip().RequestScreenClip(ctx, screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID),
			examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, key, key))
		require.NoError(t, err)
	}
	_, err = ss.ExamAttemptScreenClip().RequestScreenClip(ctx, screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID),
		examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, "clip-over", "clip-over"))
	requireConflictConstraint(t, err, "screen_clip_limit")
}

// TestScreenClipParticipationOwnership exercises real clips across two
// generations. A use-case check can reuse the replacement's valid proof.
func TestScreenClipParticipationOwnership(t *testing.T, ss store.Store,
	check func(*testing.T, *model.Session, store.CandidateAttemptProof, string, model.ScreenClipID),
) {
	t.Helper()
	ctx := t.Context()
	fixture := newExamAttemptFixtureWithScreenRecording(t, ctx, ss)
	first, original, originalToken := connectScreenClipAttempt(t, ctx, ss, fixture, "ownership-first")
	clips := ss.ExamAttemptScreenClip()
	request := screenClipRequest(t, ctx, ss, fixture, first.Attempt.ID)
	_, err := clips.RequestScreenClip(ctx, request,
		examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, "ownership-clip", "ownership-clip"))
	require.NoError(t, err)
	id := request.Clip.ID
	_, err = clips.DeliverScreenClip(ctx, &store.ExamAttemptScreenClipDelivery{Access: original, ClipID: id})
	require.NoError(t, err)

	closeResult, err := ss.ExamAttemptParticipation().CloseConnection(ctx, &store.ExamAttemptConnectionClose{
		ConnectionID: first.Connection.ID, CandidateUserID: fixture.candidate.ID, SessionID: fixture.session.ID,
		Reason:       model.AttemptConnectionCloseTransport,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	require.True(t, closeResult.Changed)
	resumed, restored, _ := connectScreenClipAttempt(t, ctx, ss, fixture, "ownership-resume",
		screenClipResume{
			security: model.ConnectSecurity{Kind: "resume", ParticipationID: first.Participation.ID,
				Generation: first.Participation.Generation, PolicyDigest: first.Security.Policy.Digest},
			credential: originalToken,
		})
	require.Equal(t, first.Participation.ID, resumed.Participation.ID)
	require.NotEqual(t, first.Connection.ID, resumed.Connection.ID)
	upload := &model.ScreenClipUpload{MediaType: "video/webm", SizeBytes: 10, ChunkSHA256: []string{strings.Repeat("a", 64)}}
	begun, err := clips.BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: restored, ClipID: id, Upload: upload})
	require.NoError(t, err)
	require.Equal(t, first.Participation.ID, begun.DeliveredParticipationID)
	_, err = clips.GetScreenClipUpload(ctx, restored, id)
	require.NoError(t, err)

	AdvanceClockPast(t, ss, resumed.Participation.LeaseExpiresAt)
	expired, err := ss.ExamAttemptParticipation().ExpireParticipation(ctx, &store.ExamAttemptParticipationExpiry{
		AttemptID: first.Attempt.ID, ParticipationID: first.Participation.ID, Generation: first.Participation.Generation,
		EvidenceID: model.NewIntegrityEvidenceID(), FlagID: model.NewIntegrityFlagID(), SuspensionID: model.NewAttemptSuspensionID(),
		AuditEventID: saveExamAttemptSystemAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	})
	require.NoError(t, err)
	closed := restored
	closed.ConnectionID, closed.ContinuityCredentialHash = "", ""
	err = clips.RecordScreenClipChunk(ctx, &store.ExamAttemptScreenClipChunk{
		Access: closed, ClipID: id, SizeBytes: upload.SizeBytes, SHA256: upload.ChunkSHA256[0],
	})
	require.NoError(t, err)
	_, err = ss.ExamAttemptSupervision().ReallowAttempt(ctx, &store.ExamAttemptReallow{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: first.Attempt.ID, SuspensionID: expired.Suspension.ID,
		Authority: examAuthority(t, ctx, ss, fixture.examID, fixture.manager.ID, model.ActionExamSittingManage), ExpectedRevision: expired.Attempt.Revision, PrivateReason: "verified device replacement",
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}, examCommand(fixture.manager.ID, store.ExamAttemptReallowOperation, "ownership-reallow", "ownership-reallow"))
	require.NoError(t, err)

	newKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	secondJWK := model.DesktopPublicJWK{Kty: "EC", Crv: "P-256",
		X: base64.RawURLEncoding.EncodeToString(newKey.X.FillBytes(make([]byte, 32))),
		Y: base64.RawURLEncoding.EncodeToString(newKey.Y.FillBytes(make([]byte, 32)))}
	fixture.session = saveDesktopSessionWithKey(t, ctx, ss, fixture.candidate.ID, fixture.institutionID, secondJWK)
	second, replacement, replacementToken := connectScreenClipAttempt(t, ctx, ss, fixture, "ownership-replacement")
	require.Equal(t, first.Attempt.ID, second.Attempt.ID)
	require.Greater(t, second.Participation.Generation, first.Participation.Generation)
	require.NotEqual(t, original.DesktopRegistrationID, replacement.DesktopRegistrationID)

	if check != nil {
		check(t, fixture.session, replacement, replacementToken, id)
	}

	_, err = clips.BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: replacement, ClipID: id, Upload: upload})
	require.True(t, store.IsNotFound(err))
	_, err = clips.GetScreenClipUpload(ctx, replacement, id)
	require.True(t, store.IsNotFound(err))
	err = clips.RecordScreenClipChunk(ctx, &store.ExamAttemptScreenClipChunk{
		Access: replacement, ClipID: id, SizeBytes: upload.SizeBytes, SHA256: upload.ChunkSHA256[0],
	})
	require.True(t, store.IsNotFound(err))
	digest := upload.Digest()
	proof := sha256.Sum256([]byte(digest))
	r, s, err := ecdsa.Sign(rand.Reader, newKey, proof[:])
	require.NoError(t, err)
	signature := base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
	_, err = clips.CompleteScreenClipUpload(ctx, &store.ExamAttemptScreenClipCompletion{
		Access: replacement, ClipID: id, ContentDigest: digest, Signature: signature,
	})
	require.True(t, store.IsNotFound(err))
	maintained, err := clips.GetAttemptScreenClip(ctx, store.ExamAttemptClips{ExamID: fixture.examID,
		SittingID: fixture.sitting.ID, AttemptID: first.Attempt.ID}, id)
	require.NoError(t, err)
	require.Equal(t, begun, maintained)
}

type screenClipResume struct {
	security   model.ConnectSecurity
	credential string
}

func connectScreenClipAttempt(
	t *testing.T,
	ctx context.Context,
	ss store.Store,
	fixture examAttemptFixture,
	key string, resume ...screenClipResume,
) (*store.ExamAttemptConnectResult, store.CandidateAttemptProof, string) {
	t.Helper()
	credential := model.NewCredentialToken()
	if len(resume) != 0 {
		credential = resume[0].credential
	}
	digest := model.HashToken(credential)
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: digest,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	if len(resume) != 0 {
		input.Security = resume[0].security
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "clip-connect-"+key, "clip-connect-"+key))
	require.NoError(t, err)
	return connected, store.CandidateAttemptProof{
		AttemptID: connected.Attempt.ID, ConnectionID: input.ConnectionID, ContinuityCredentialHash: digest,
		CandidateUserID: fixture.candidate.ID, SessionID: fixture.session.ID,
		DesktopRegistrationID: fixture.session.DesktopRegistrationID, DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint,
	}, credential
}

func screenClipRequest(
	t *testing.T,
	ctx context.Context,
	ss store.Store,
	fixture examAttemptFixture,
	attemptID model.ExamAttemptID,
) *store.ExamAttemptScreenClipRequest {
	t.Helper()
	clip, err := model.NewManagerScreenClip(model.NewScreenClipID(), attemptID, fixture.manager.ID,
		"candidate appeared to read from a second screen", model.ScreenClipRange{FromSessionStart: true, End: DatabaseNow(t, ss)}, DatabaseNow(t, ss))
	require.NoError(t, err)
	return &store.ExamAttemptScreenClipRequest{
		ExamID: fixture.examID, SittingID: fixture.sitting.ID, Clip: clip,
		Authority:    examAuthority(t, ctx, ss, fixture.examID, clip.RequestedByUserID, model.ActionExamSittingManage),
		AuditEventID: saveExamAttemptReallowAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
}

// testScreenClipUpload verifies a taken clip's upload: declared once,
// bounded by the attempt's byte limit, chunk by chunk against the declared
// hashes, and ready only once whole.
func testScreenClipUpload(t *testing.T, ctx context.Context, ss store.Store, access store.CandidateAttemptProof, clipID model.ScreenClipID) {
	t.Helper()
	tooLarge := &model.ScreenClipUpload{MediaType: "video/mp4", SizeBytes: model.ScreenClipMaxBytes}
	for range tooLarge.ChunkCount() {
		tooLarge.ChunkSHA256 = append(tooLarge.ChunkSHA256, strings.Repeat("c", 64))
	}
	require.NoError(t, tooLarge.Validate())

	upload := &model.ScreenClipUpload{MediaType: "video/webm", SizeBytes: model.ScreenClipChunkBytes + 10,
		ChunkSHA256: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}}
	begun, err := ss.ExamAttemptScreenClip().BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: access, ClipID: clipID, Upload: upload})
	require.NoError(t, err)
	require.Equal(t, clipID, begun.ID, "the declared clip is the one asked for")
	require.Equal(t, model.ScreenClipUploading, begun.State)
	require.Equal(t, upload.Digest(), begun.Upload.Digest())
	again, err := ss.ExamAttemptScreenClip().BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: access, ClipID: clipID, Upload: upload})
	require.NoError(t, err)
	require.Equal(t, begun.Revision, again.Revision, "declaring the same clip again changes nothing")
	changed := upload.Clone()
	changed.MediaType = "video/mp4"
	_, err = ss.ExamAttemptScreenClip().BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: access, ClipID: clipID, Upload: changed})
	requireConflictConstraint(t, err, "screen_clip_state")

	chunk := func(index int, sha string, size int64) error {
		return ss.ExamAttemptScreenClip().RecordScreenClipChunk(ctx, &store.ExamAttemptScreenClipChunk{
			Access: access, ClipID: clipID, Index: index, SHA256: sha, SizeBytes: size,
		})
	}
	var invalid *store.ErrInvalidInput
	require.ErrorAs(t, chunk(0, strings.Repeat("b", 64), model.ScreenClipChunkBytes), &invalid, "a chunk must match its declared hash")
	require.ErrorAs(t, chunk(1, strings.Repeat("b", 64), 11), &invalid, "a chunk must be its declared size")
	require.ErrorAs(t, chunk(2, strings.Repeat("b", 64), 10), &invalid, "a chunk must be inside the clip")
	require.NoError(t, chunk(1, strings.Repeat("b", 64), 10))
	require.NoError(t, chunk(1, strings.Repeat("b", 64), 10), "recording a chunk again changes nothing")

	digest := upload.Digest()
	complete := func(contentDigest, signature string) (*store.ExamAttemptScreenClipView, error) {
		return ss.ExamAttemptScreenClip().CompleteScreenClipUpload(ctx, &store.ExamAttemptScreenClipCompletion{
			Access: access, ClipID: clipID, ContentDigest: contentDigest, Signature: signature,
		})
	}
	_, err = complete(digest, storetestDesktopSignature(t, []byte(digest)))
	requireConflictConstraint(t, err, "screen_clip_incomplete")
	status, err := ss.ExamAttemptScreenClip().GetScreenClipUpload(ctx, access, clipID)
	require.NoError(t, err)
	require.Equal(t, clipID, status.Clip.ID)
	require.Equal(t, []int{1}, status.Received, "Desktop resumes with what is missing")

	require.NoError(t, chunk(0, strings.Repeat("a", 64), model.ScreenClipChunkBytes))
	_, err = complete(strings.Repeat("0", 64), storetestDesktopSignature(t, []byte(strings.Repeat("0", 64))))
	require.ErrorAs(t, err, &invalid, "the digest must be the clip's own")
	require.Equal(t, "content_digest", invalid.Field)
	_, err = complete(digest, storetestDesktopSignature(t, []byte("something else")))
	require.ErrorAs(t, err, &invalid, "the signature must sign the clip's digest with the installation's key")
	require.Equal(t, "signature", invalid.Field)

	signature := storetestDesktopSignature(t, []byte(digest))
	ready, err := complete(digest, signature)
	require.NoError(t, err)
	require.Equal(t, model.ScreenClipReady, ready.State)
	require.Equal(t, signature, ready.Signature, "the signature is kept with the clip")
	readyAgain, err := complete(digest, signature)
	require.NoError(t, err)
	require.Equal(t, ready.Revision, readyAgain.Revision, "completing again changes nothing")
	requireConflictConstraint(t, chunk(0, strings.Repeat("a", 64), model.ScreenClipChunkBytes), "screen_clip_state")
}

// storetestDesktopSignature signs message as the storetest Desktop key, whose
// public point is the P-256 base point and whose private scalar is therefore 1.
func storetestDesktopSignature(t *testing.T, message []byte) string {
	t.Helper()
	curve := elliptic.P256()
	key := &ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: curve, X: curve.Params().Gx, Y: curve.Params().Gy}, D: big.NewInt(1)}
	digest := sha256.Sum256(message)
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	require.NoError(t, err)
	return base64.RawURLEncoding.EncodeToString(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
}

// testIncidentScreenClip checks that a flag on a recording attempt asks for
// the minute either side of it, linked to the flag, and that a second
// occurrence on the same flag asks for nothing more.
func testIncidentScreenClip(t *testing.T, ctx context.Context, ss store.Store) {
	t.Helper()
	fixture := newExamAttemptFixtureWithScreenRecording(t, ctx, ss)
	credential := model.HashToken(model.NewCredentialToken())
	input := &store.ExamAttemptConnect{
		SittingID: fixture.sitting.ID, CandidateUserID: fixture.candidate.ID,
		SessionID: fixture.session.ID, DesktopRegistrationID: fixture.session.DesktopRegistrationID,
		DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint, AttemptID: model.NewExamAttemptID(),
		WorkspaceID: model.NewExamAttemptWorkspaceID(), ParticipationID: model.NewAttemptParticipationID(),
		ConnectionID: model.NewAttemptConnectionID(), ContinuityCredentialHash: credential,
		AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss),
	}
	prepareExamAttemptConnect(t, ctx, ss, input)
	connected, err := ss.ExamAttemptParticipation().Connect(ctx, input,
		examCommand(fixture.candidate.ID, store.ExamAttemptConnectOperation, "incident-connect", "incident-connect"))
	require.NoError(t, err)
	access := store.CandidateAttemptProof{
		AttemptID: connected.Attempt.ID, ConnectionID: input.ConnectionID, ContinuityCredentialHash: credential,
		CandidateUserID: fixture.candidate.ID, SessionID: fixture.session.ID,
		DesktopRegistrationID: fixture.session.DesktopRegistrationID, DPoPKeyThumbprint: fixture.session.DPoPKeyThumbprint,
	}
	delivery := store.NativeDeliveryAccess{Access: access, StreamID: connected.Security.DeliveryStreamID,
		ParticipationID: connected.Participation.ID, Generation: connected.Participation.Generation}
	at := DatabaseNow(t, ss).Truncate(time.Millisecond)
	appendRecords := func(sequence int64, records ...model.NativeRecord) *store.NativeDeliveryAppended {
		batch := model.NativeSecurityBatch{StreamID: delivery.StreamID, BatchSequence: sequence, ParticipationID: delivery.ParticipationID,
			Generation: delivery.Generation, SecuritySessionID: connected.Security.SecuritySessionID, PolicyDigest: connected.Security.Policy.Digest,
			ApplicationReleaseID: connected.Security.Policy.ApplicationReleaseID, MatrixID: connected.Security.Policy.MatrixID, Records: records}
		raw, canonicalErr := batch.Canonical()
		require.NoError(t, canonicalErr)
		key := fmt.Sprintf("incident-%d", sequence)
		appended, appendErr := ss.NativeDelivery().AppendNativeDelivery(ctx, &store.NativeDeliveryAppend{Access: delivery, Batch: batch,
			DesktopBuild: input.DesktopBuild, AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)},
			examCommand(fixture.candidate.ID, store.NativeDeliveryAppendOperation, key, model.SHA256Fingerprint(raw)))
		require.NoError(t, appendErr)
		return appended
	}

	flagged := appendRecords(1, secondDisplay(2, at)).Flagged
	require.Len(t, flagged, 1)
	require.True(t, flagged[0].ScreenClipRequested, "the append says it asked for a clip")
	pending, err := ss.ExamAttemptScreenClip().ListPendingScreenClips(ctx, access)
	require.NoError(t, err)
	require.Len(t, pending, 1, "the Flag asks for an incident clip")
	require.Equal(t, model.ScreenClipSourceIncident, pending[0].Source)
	require.Equal(t, flagged[0].FlagID, pending[0].FlagID)
	require.Equal(t, 2*model.ScreenClipIncidentMargin, pending[0].Range.End.Sub(pending[0].Range.Start))

	AdvanceClock(t, ss, time.Second) // Refill the shared append allowance.
	later := at.Add(5 * time.Second)
	again := appendRecords(2, singleDisplay(3, later), secondDisplay(4, later.Add(2*time.Second)))
	require.Len(t, again.Flagged, 1, "a new occurrence adds evidence to the same Flag")
	require.Equal(t, flagged[0].FlagID, again.Flagged[0].FlagID)
	require.False(t, again.Flagged[0].ScreenClipRequested)
	pending, err = ss.ExamAttemptScreenClip().ListPendingScreenClips(ctx, access)
	require.NoError(t, err)
	require.Len(t, pending, 1, "only a new Flag asks for a clip")
	incident := pending[0].ID

	// Desktop's own rule statuses are measured against the server's: the
	// display rule is not met, so "met" disagrees and "not met" agrees.
	disagreeing := model.NativeRuleStatusReport{Kind: "rule_status", RuleID: "baseline.single_display",
		Status: model.NativeRuleMet, ObservedAt: later.Add(3 * time.Second)}
	agreeing := model.NativeRuleStatusReport{Kind: "rule_status", RuleID: "baseline.single_display",
		Status: model.NativeRuleNotMet, Contained: true, ObservedAt: later.Add(4 * time.Second)}
	measured := appendRecords(3, model.NativeRecord{RuleStatus: &disagreeing}, model.NativeRecord{RuleStatus: &agreeing})
	require.Equal(t, int64(1), measured.StatusDiscrepancies, "one status disagreed with the server")
	replayed := appendRecords(3, model.NativeRecord{RuleStatus: &disagreeing}, model.NativeRecord{RuleStatus: &agreeing})
	require.Zero(t, replayed.StatusDiscrepancies, "a replay counts nothing")

	// A manager clip Desktop took before submission may finish uploading
	// after it, without the connection; one never taken fails.
	taken := screenClipRequest(t, ctx, ss, fixture, connected.Attempt.ID)
	_, err = ss.ExamAttemptScreenClip().RequestScreenClip(ctx, taken,
		examCommand(fixture.manager.ID, store.ExamAttemptScreenClipRequestOperation, "incident-manager", "incident-manager"))
	require.NoError(t, err)
	_, err = ss.ExamAttemptScreenClip().DeliverScreenClip(ctx, &store.ExamAttemptScreenClipDelivery{Access: access, ClipID: taken.Clip.ID})
	require.NoError(t, err)
	seal := &store.ExamSubmissionSeal{SubmissionID: model.NewSubmissionID(), ReceiptCode: model.NewSubmissionReceiptCode(), Access: store.ExamSubmissionSealAccess{
		CandidateAttemptProof: store.CandidateAttemptProof{
			AttemptID:                connected.Attempt.ID,
			ParticipationID:          connected.Participation.ID,
			Generation:               connected.Participation.Generation,
			ConnectionID:             connected.Connection.ID,
			CandidateUserID:          fixture.candidate.ID,
			SessionID:                fixture.session.ID,
			ContinuityCredentialHash: credential,
		},
		ExpectedCurrentRevisionID: fixture.revisionID,
		ExpectedWorkspaceCursor:   connected.Workspace.Cursor,
	}, AuditEventID: saveExamAttemptAudit(t, ctx, ss, fixture).ID, AuditAt: DatabaseNow(t, ss)}
	attachSubmissionReceipt(t, ctx, ss, fixture.candidate, seal)
	_, err = ss.ExamSubmission().Seal(ctx, seal, examCommand(fixture.candidate.ID, store.ExamSubmissionSealOperation, "incident-submit", "incident-submit"))
	require.NoError(t, err)

	clips, err := ss.ExamAttemptScreenClip().ListAttemptScreenClips(ctx, store.ExamAttemptClips{ExamID: fixture.examID, SittingID: fixture.sitting.ID, AttemptID: connected.Attempt.ID})
	require.NoError(t, err)
	states := map[model.ScreenClipID]store.ExamAttemptScreenClipView{}
	for _, clip := range clips {
		states[clip.ID] = clip.ExamAttemptScreenClipView
	}
	require.Equal(t, model.ScreenClipFailed, states[incident].State, "a request never taken fails at submission")
	require.Equal(t, flagged[0].FlagID, states[incident].FlagID, "an incident clip names its Flag")
	for _, clip := range clips {
		if clip.ID == incident {
			require.Empty(t, clip.PrivateReason, "an incident clip has no manager reason")
		}
	}
	require.Equal(t, model.ScreenClipFailureAttemptEnded, states[incident].Failure)
	require.Equal(t, model.ScreenClipRecording, states[taken.Clip.ID].State, "a taken clip is still owed")

	closed := access
	closed.ConnectionID, closed.ContinuityCredentialHash = "", ""
	upload := &model.ScreenClipUpload{MediaType: "video/mp4", SizeBytes: 10, ChunkSHA256: []string{strings.Repeat("a", 64)}}
	begun, err := ss.ExamAttemptScreenClip().BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: closed, ClipID: taken.Clip.ID, Upload: upload})
	require.NoError(t, err, "the upload continues after submission")
	require.Equal(t, model.ScreenClipUploading, begun.State)
	require.NoError(t, ss.ExamAttemptScreenClip().RecordScreenClipChunk(ctx, &store.ExamAttemptScreenClipChunk{
		Access: closed, ClipID: taken.Clip.ID, SizeBytes: 10, SHA256: upload.ChunkSHA256[0],
	}))
	digest := upload.Digest()
	ready, err := ss.ExamAttemptScreenClip().CompleteScreenClipUpload(ctx, &store.ExamAttemptScreenClipCompletion{
		Access: closed, ClipID: taken.Clip.ID, ContentDigest: digest, Signature: storetestDesktopSignature(t, []byte(digest)),
	})
	require.NoError(t, err, "the original device completes the upload after submission")
	require.Equal(t, model.ScreenClipReady, ready.State)

	other := closed
	other.DPoPKeyThumbprint = strings.Repeat("A", len(closed.DPoPKeyThumbprint))
	_, err = ss.ExamAttemptScreenClip().BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: other, ClipID: taken.Clip.ID, Upload: upload})
	require.Error(t, err, "only the Desktop that took the clip continues it")
	_, err = ss.ExamAttemptScreenClip().BeginScreenClipUpload(ctx, &store.ExamAttemptScreenClipUploadBegin{Access: closed, ClipID: incident, Upload: upload})
	require.Error(t, err, "a failed clip takes no upload")
}
