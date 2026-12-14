// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/sudosylabs/proctor/server/app/exam/attempt"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/integrity"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/participation"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/submission"
	"github.com/sudosylabs/proctor/server/app/people"
	"github.com/sudosylabs/proctor/server/httpapi/route"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type browserActivityCursor struct {
	ReceivedAt      time.Time
	SourceSessionID model.BrowserSourceSessionID
	Sequence        int64
}

type browserActivityCursorWire struct {
	ReceivedAt      string `json:"received_at"`
	SourceSessionID string `json:"source_session_id"`
	Sequence        int64  `json:"sequence"`
}

func encodeBrowserActivityCursor(cursor browserActivityCursor) (string, error) {
	return route.EncodeCursor(browserActivityCursorWire{
		ReceivedAt:      model.FormatRFC3339(cursor.ReceivedAt),
		SourceSessionID: string(cursor.SourceSessionID),
		Sequence:        cursor.Sequence,
	}, browserActivityCursorSpec())
}

func decodeBrowserActivityCursor(raw string) (browserActivityCursor, error) {
	wire, err := route.DecodeCursor(raw, browserActivityCursorSpec())
	if err != nil {
		return browserActivityCursor{}, err
	}

	receivedAt, _ := model.ParseRFC3339(wire.ReceivedAt)
	return browserActivityCursor{
		ReceivedAt:      model.TimeUTC(receivedAt),
		SourceSessionID: model.BrowserSourceSessionID(wire.SourceSessionID),
		Sequence:        wire.Sequence,
	}, nil
}

func browserActivityCursorSpec() route.CursorSpec[browserActivityCursorWire] {
	return route.CursorSpec[browserActivityCursorWire]{
		Label:                "Browser Activity",
		MaximumEncodedLength: route.DefaultMaximumCursorLength,
		Members:              []string{"received_at", "source_session_id", "sequence"},
		Validate: func(cursor browserActivityCursorWire) error {
			receivedAt, err := model.ParseRFC3339(cursor.ReceivedAt)
			if err != nil || receivedAt.IsZero() || !model.BrowserSourceSessionID(cursor.SourceSessionID).IsValid() || cursor.Sequence < 1 {
				return errors.New("invalid Browser Activity keyset")
			}

			return nil
		},
	}
}

type examAttemptManagerCursor struct {
	CreatedAt time.Time
	ID        model.ExamAttemptID
}

type examAttemptManagerCursorWire struct {
	CreatedAt string `json:"created_at"`
	ID        string `json:"id"`
}

func encodeExamAttemptManagerCursor(cursor examAttemptManagerCursor) (string, error) {
	wire := examAttemptManagerCursorWire{
		CreatedAt: model.FormatRFC3339(cursor.CreatedAt),
		ID:        cursor.ID.String(),
	}
	return route.EncodeCursor(wire, examAttemptManagerCursorSpec())
}

func decodeExamAttemptManagerCursor(raw string) (examAttemptManagerCursor, error) {
	wire, err := route.DecodeCursor(raw, examAttemptManagerCursorSpec())
	if err != nil {
		return examAttemptManagerCursor{}, err
	}
	createdAt, _ := model.ParseRFC3339(wire.CreatedAt)
	id, _ := model.ParseExamAttemptID(wire.ID)
	return examAttemptManagerCursor{CreatedAt: model.TimeUTC(createdAt), ID: id}, nil
}

func examAttemptManagerCursorSpec() route.CursorSpec[examAttemptManagerCursorWire] {
	return route.CursorSpec[examAttemptManagerCursorWire]{
		Label:                "Exam Attempt",
		MaximumEncodedLength: route.DefaultMaximumCursorLength,
		Members:              []string{"created_at", "id"},
		Validate: func(cursor examAttemptManagerCursorWire) error {
			createdAt, err := model.ParseRFC3339(cursor.CreatedAt)
			if err != nil || createdAt.IsZero() || !model.ExamAttemptID(cursor.ID).IsValid() {
				return errors.New("invalid Exam Attempt keyset")
			}

			return nil
		},
	}
}

type sittingCandidateStatusCursor struct {
	Kind            string `json:"kind"`
	CandidateUserID string `json:"candidate_user_id"`
}

type sittingCandidateStatusListResponse struct {
	ServerTime      string                 `json:"server_time"`
	ExamID          string                 `json:"exam_id"`
	ExamSittingID   string                 `json:"exam_sitting_id"`
	SittingState    model.ExamSittingState `json:"sitting_state"`
	SittingRevision int64                  `json:"sitting_revision"`
	// EnvironmentsWaitingCapacity counts the sitting's execution
	// environments waiting for a host with room, across every page.
	EnvironmentsWaitingCapacity int64 `json:"environments_waiting_capacity"`
	// Counts is on the first page only and ignores the filters.
	Counts     *sittingCandidateStatusCountsResponse `json:"counts,omitempty"`
	Items      []sittingCandidateStatusItemResponse  `json:"items"`
	NextCursor string                                `json:"next_cursor,omitempty"`
}

// sittingCandidateStatusCountsResponse counts a sitting's candidates, other
// than the reader, by presence state.
type sittingCandidateStatusCountsResponse struct {
	Total            int64                                  `json:"total"`
	ByPresenceState  sittingCandidatePresenceCountsResponse `json:"by_presence_state"`
	WithFailedChecks int64                                  `json:"with_failed_checks"`
	WithAttention    int64                                  `json:"with_attention"`
	HelpWaiting      int64                                  `json:"help_waiting"`
}

type sittingCandidatePresenceCountsResponse struct {
	NotStarted   int64 `json:"not_started"`
	Ready        int64 `json:"ready"`
	Connected    int64 `json:"connected"`
	Reconnecting int64 `json:"reconnecting"`
	LeaseExpired int64 `json:"lease_expired"`
	Suspended    int64 `json:"suspended"`
	Submitted    int64 `json:"submitted"`
}

func sittingCandidateStatusCountsFrom(counts *store.SittingCandidateStatusCounts) *sittingCandidateStatusCountsResponse {
	if counts == nil {
		return nil
	}
	by := counts.ByPresenceState
	return &sittingCandidateStatusCountsResponse{
		Total: counts.Total,
		ByPresenceState: sittingCandidatePresenceCountsResponse{
			NotStarted: by[store.SittingCandidateNotStarted], Ready: by[store.SittingCandidateReady],
			Connected: by[store.SittingCandidateConnected], Reconnecting: by[store.SittingCandidateReconnecting],
			LeaseExpired: by[store.SittingCandidateLeaseExpired], Suspended: by[store.SittingCandidateSuspended],
			Submitted: by[store.SittingCandidateSubmitted],
		},
		WithFailedChecks: counts.WithFailedChecks,
		WithAttention:    counts.WithAttention,
		HelpWaiting:      counts.HelpWaiting,
	}
}

// sittingCandidateStatusFilter reads the board filters: presence_state may
// repeat, check takes only failing and attention only true.
func sittingCandidateStatusFilter(values url.Values) (store.SittingCandidateStatusFilter, error) {
	var filter store.SittingCandidateStatusFilter
	for _, raw := range values["presence_state"] {
		state := store.SittingCandidatePresenceState(raw)
		if !state.IsValid() || slices.Contains(filter.PresenceStates, state) {
			return filter, errors.New("invalid presence_state")
		}
		filter.PresenceStates = append(filter.PresenceStates, state)
	}
	switch values.Get("check") {
	case "":
	case "failing":
		filter.FailingChecks = true
	default:
		return filter, errors.New("check must be failing")
	}
	switch values.Get("attention") {
	case "", "false":
	case "true":
		filter.Attention = true
	default:
		return filter, errors.New("attention must be true or false")
	}
	filter.Query = values.Get("q")
	return filter, nil
}

// sittingCandidateEnvironmentResponse is a candidate's execution
// environment on the board.
type sittingCandidateEnvironmentResponse struct {
	State        model.AttemptEnvironmentState   `json:"state"`
	Desired      model.AttemptEnvironmentDesired `json:"desired"`
	Incarnation  int64                           `json:"incarnation"`
	WaitingSince *string                         `json:"waiting_since,omitempty"`
}

// nativeSecuritySummaryResponse presents a candidate's live native standing
// to the sitting manager without facts or application identities.
type nativeSecuritySummaryResponse struct {
	RetainedConditionRecords int64                        `json:"retained_condition_records"`
	LiveCoverageAvailable    bool                         `json:"live_coverage_available"`
	Rules                    []nativeRuleStandingResponse `json:"rules"`
	Contained                bool                         `json:"contained"`
	ScreenClips              screenClipCountsResponse     `json:"screen_clips"`
}

// nativeRuleStandingResponse is one enforce rule's live status. Reason is
// the registry's reason ID, which the client words.
type nativeRuleStandingResponse struct {
	RuleID         string                   `json:"rule_id"`
	Capability     model.NativeCapabilityID `json:"capability"`
	Reason         string                   `json:"reason"`
	Status         model.NativeRuleStatus   `json:"status"`
	UnknownCause   model.NativeUnknownCause `json:"unknown_cause,omitempty"`
	OpenOccurrence int64                    `json:"open_occurrence,omitempty"`
	Occurrences    int64                    `json:"occurrences"`
}

type screenClipCountsResponse struct {
	Requested int `json:"requested"`
	Recording int `json:"recording"`
	Uploading int `json:"uploading"`
	Ready     int `json:"ready"`
	Failed    int `json:"failed"`
}

func nativeSecuritySummaryFrom(value *model.NativeSecuritySummary) *nativeSecuritySummaryResponse {
	if value == nil {
		return nil
	}

	response := &nativeSecuritySummaryResponse{
		RetainedConditionRecords: value.RetainedConditionRecords,
		LiveCoverageAvailable:    value.LiveCoverageAvailable,
		Rules:                    make([]nativeRuleStandingResponse, 0, len(value.Rules)),
		Contained:                value.Contained,
		ScreenClips:              screenClipCountsResponse(value.ScreenClips),
	}
	for _, rule := range value.Rules {
		response.Rules = append(response.Rules, nativeRuleStandingResponse{
			RuleID: rule.Rule.RuleID, Capability: rule.Capability, Reason: rule.Reason,
			Status: rule.Rule.Status, UnknownCause: rule.Rule.UnknownCause,
			OpenOccurrence: rule.OpenOccurrence, Occurrences: rule.Occurrences,
		})
	}
	return response
}

type sittingCandidateStatusItemResponse struct {
	NativeSecurity          *nativeSecuritySummaryResponse       `json:"native_security,omitempty"`
	Environment             *sittingCandidateEnvironmentResponse `json:"environment,omitempty"`
	Candidate               personRefResponse                    `json:"candidate"`
	CurrentClassMembership  bool                                 `json:"current_class_membership"`
	Attempt                 *sittingCandidateAttemptResponse     `json:"attempt"`
	Presence                sittingCandidatePresenceResponse     `json:"presence"`
	Suspension              *sittingCandidateSuspensionResponse  `json:"suspension"`
	IntegrityAttentionCount int64                                `json:"integrity_attention_count"`
	Help                    *managerExamAttemptHelpResponse      `json:"help"`
	// DesktopSetup is present before the sitting opens.
	DesktopSetup *sittingCandidateDesktopSetupResponse `json:"desktop_setup,omitempty"`
	// AcknowledgedAt is when the candidate acknowledged the sitting's current
	// live correction; absent when it is not one or they have not.
	AcknowledgedAt *string `json:"acknowledged_at,omitempty"`
	// The panel members below are for callers who may manage the sitting.
	DeviceName       *string `json:"device_name,omitempty"`
	ChangedFileCount *int64  `json:"changed_file_count,omitempty"`
	FocusLossCount   *int64  `json:"focus_loss_count,omitempty"`
}

// sittingCandidateDesktopSetupResponse names the platform and release of the
// candidate's newest Desktop registration, never the device or build.
type sittingCandidateDesktopSetupResponse struct {
	State    string `json:"state"`
	Platform string `json:"platform,omitempty"`
	Release  string `json:"release,omitempty"`
}

type sittingCandidateAttemptResponse struct {
	ID         string                              `json:"id"`
	State      model.ExamAttemptState              `json:"state"`
	Revision   int64                               `json:"revision"`
	CreatedAt  string                              `json:"created_at"`
	UpdatedAt  string                              `json:"updated_at"`
	Submission *sittingCandidateSubmissionResponse `json:"submission"`
}

type sittingCandidateSubmissionResponse struct {
	ID          string                         `json:"id"`
	SubmittedAt string                         `json:"submitted_at"`
	Provenance  model.ExamSubmissionProvenance `json:"provenance"`
}

type sittingCandidatePresenceResponse struct {
	State              store.SittingCandidatePresenceState `json:"state"`
	LastLeaseRenewedAt *string                             `json:"last_lease_renewed_at,omitempty"`
	LeaseExpiresAt     *string                             `json:"lease_expires_at,omitempty"`
}

type sittingCandidateSuspensionResponse struct {
	ID               string                                 `json:"id"`
	CandidateReason  model.AttemptSuspensionCandidateReason `json:"candidate_reason"`
	ReallowAvailable bool                                   `json:"reallow_available"`
}

type examAttemptManagerResponse struct {
	ID                  string                            `json:"id"`
	ExamID              string                            `json:"exam_id"`
	SittingID           string                            `json:"exam_sitting_id"`
	CandidateUserID     string                            `json:"candidate_user_id"`
	AdmissionRevisionID string                            `json:"admission_revision_id"`
	State               string                            `json:"state"`
	CreatedAt           string                            `json:"created_at"`
	UpdatedAt           string                            `json:"updated_at"`
	SubmittedAt         string                            `json:"submitted_at,omitempty"`
	Revision            int64                             `json:"revision"`
	Workspace           examAttemptWorkspaceResponse      `json:"workspace"`
	LatestParticipation *examAttemptParticipationResponse `json:"latest_participation,omitempty"`
	CurrentConnection   *examAttemptConnectionResponse    `json:"current_connection,omitempty"`
	ActiveSuspension    *examAttemptSuspensionResponse    `json:"active_suspension,omitempty"`
	Help                managerExamAttemptHelpResponse    `json:"help"`
	// EndedByID, EndedBy and EndReasonText are present when a manager ended
	// the attempt, and only for callers who may manage the sitting.
	EndedByID     string             `json:"ended_by_user_id,omitempty"`
	EndedBy       *personRefResponse `json:"ended_by,omitempty"`
	EndReasonText string             `json:"end_reason_text,omitempty"`
}

type examAttemptWorkspaceResponse struct {
	ID        string `json:"id"`
	Cursor    int64  `json:"cursor"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

type examAttemptParticipationResponse struct {
	ID              string `json:"id"`
	State           string `json:"state"`
	Generation      int64  `json:"generation"`
	RenewalSequence int64  `json:"renewal_sequence"`
	StartedAt       string `json:"started_at"`
	UpdatedAt       string `json:"updated_at"`
	LeaseExpiresAt  string `json:"lease_expires_at"`
	EndedAt         string `json:"ended_at,omitempty"`
	EndReason       string `json:"end_reason,omitempty"`
}

type examAttemptConnectionResponse struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	OpenedAt    string `json:"opened_at"`
	ClosedAt    string `json:"closed_at,omitempty"`
	CloseReason string `json:"close_reason,omitempty"`
}

type examAttemptSuspensionResponse struct {
	ID                string `json:"id"`
	ParticipationID   string `json:"participation_id"`
	FlagID            string `json:"integrity_flag_id,omitempty"`
	Generation        int64  `json:"generation"`
	State             string `json:"state"`
	Source            string `json:"source"`
	CandidateReason   string `json:"candidate_reason"`
	StartedAt         string `json:"started_at"`
	EndedAt           string `json:"ended_at,omitempty"`
	ReallowedByUserID string `json:"reallowed_by_user_id,omitempty"`
	SuspendedByUserID string `json:"suspended_by_user_id,omitempty"`
}

type examAttemptManagerListResponse struct {
	Items      []examAttemptManagerResponse `json:"items"`
	NextCursor string                       `json:"next_cursor,omitempty"`
}

type browserActivityListResponse struct {
	Items      []browserActivityItemResponse `json:"items"`
	NextCursor string                        `json:"next_cursor,omitempty"`
}

type browserActivityItemResponse struct {
	RedirectFromSequence *int64                            `json:"redirect_from_sequence"`
	SourceSessionID      string                            `json:"source_session_id"`
	Generation           int64                             `json:"generation"`
	Sequence             int64                             `json:"sequence"`
	Kind                 model.BrowserActivityKind         `json:"kind"`
	PolicyRevision       string                            `json:"policy_revision_id"`
	ClientOccurred       string                            `json:"client_occurred_at"`
	Location             *browserActivityLocationResponse  `json:"location"`
	MatchedRuleID        *string                           `json:"matched_rule_id"`
	BlockReason          *model.BrowserActivityBlockReason `json:"block_reason"`
	ReceivedAt           string                            `json:"received_at"`
}

type browserActivityLocationResponse struct {
	Scheme string `json:"scheme"`
	Host   string `json:"host"`
	Port   string `json:"port,omitempty"`
	Path   string `json:"path"`
}

type reallowExamAttemptRequest struct {
	SuspensionID            string `json:"suspension_id"`
	ExpectedAttemptRevision int64  `json:"expected_revision"`
	Reason                  string `json:"reason"`
}

type examAttemptReallowResponse struct {
	ExamAttemptID     string `json:"exam_attempt_id"`
	ExamSittingID     string `json:"exam_sitting_id"`
	State             string `json:"state"`
	AttemptRevision   int64  `json:"attempt_revision"`
	SuspensionID      string `json:"suspension_id"`
	SuspensionState   string `json:"suspension_state"`
	CandidateReason   string `json:"candidate_reason"`
	ReallowedByUserID string `json:"reallowed_by_user_id"`
}

type suspendExamAttemptRequest struct {
	ExpectedAttemptRevision int64  `json:"expected_revision"`
	Reason                  string `json:"reason"`
}

type examAttemptSuspendResponse struct {
	ExamAttemptID     string `json:"exam_attempt_id"`
	ExamSittingID     string `json:"exam_sitting_id"`
	State             string `json:"state"`
	AttemptRevision   int64  `json:"attempt_revision"`
	SuspensionID      string `json:"suspension_id"`
	SuspensionState   string `json:"suspension_state"`
	Source            string `json:"source"`
	CandidateReason   string `json:"candidate_reason"`
	SuspendedByUserID string `json:"suspended_by_user_id"`
	ConnectionClosed  bool   `json:"connection_closed"`
}

type endExamAttemptByManagerRequest struct {
	ExpectedAttemptRevision int64  `json:"expected_revision"`
	Reason                  string `json:"reason"`
}

func (h examAttemptHandlers) endByManager(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body endExamAttemptByManagerRequest
	if err = decodeCandidateWorkspaceJSON(request, &body); err != nil {
		return route.Result{}, err
	}
	if body.ExpectedAttemptRevision < 1 {
		return route.Result{}, route.InvalidRequest(errors.New("must be positive"))
	}

	receipt, err := h.submissions.EndExamAttemptByManager(
		request.Context,
		request.Invocation(),
		submission.ManagerEndCommand{
			ExamID:                  examID,
			SittingID:               sittingID,
			AttemptID:               attemptID,
			ExpectedAttemptRevision: body.ExpectedAttemptRevision,
			PrivateReason:           body.Reason,
			IdempotencyKey:          request.IdempotencyKey,
		},
	)
	if err != nil {
		return route.Result{}, err
	}

	response := examSubmissionReceiptResponse{
		BrowserActivity:           receipt.BrowserActivity,
		SubmissionID:              receipt.SubmissionID.String(),
		ReceiptCode:               receipt.ReceiptCode.Display(),
		ExamAttemptID:             receipt.AttemptID.String(),
		ExamRevisionID:            receipt.ExamRevisionID.String(),
		State:                     string(receipt.State),
		WorkspaceCursor:           receipt.WorkspaceCursor,
		ManifestDigest:            receipt.ManifestDigest,
		AssistantTranscriptDigest: receipt.AssistantTranscriptDigest,
		SubmittedAt:               model.FormatRFC3339(receipt.SubmittedAt),
	}
	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

// withDetail adds a candidate's board details.
func (r sittingCandidateStatusItemResponse) withDetail(detail attempt.CandidateBoardDetail) sittingCandidateStatusItemResponse {
	if setup := detail.DesktopSetup; setup != nil {
		r.DesktopSetup = &sittingCandidateDesktopSetupResponse{State: string(setup.State), Platform: string(setup.Platform), Release: setup.Release}
	}
	if detail.CurrentCorrectionAcknowledgedAt.Valid {
		value := model.FormatRFC3339(detail.CurrentCorrectionAcknowledgedAt.Time)
		r.AcknowledgedAt = &value
	}
	if detail.PanelVisible {
		name, changed, focus := detail.DeviceName, detail.ChangedFileCount, detail.FocusLossCount
		if name != "" {
			r.DeviceName = &name
		}
		r.ChangedFileCount, r.FocusLossCount = &changed, &focus
	}
	return r
}

func (h examAttemptHandlers) listCandidateStatuses(request route.Request) (route.Result, error) {
	examID, sittingID, err := managedExamAttemptScope(request)
	if err != nil {
		return route.Result{}, err
	}

	query := attempt.SittingCandidateStatusesQuery{ExamID: examID, SittingID: sittingID, Limit: 50}
	values := request.HTTP.URL.Query()
	if query.Filter, err = sittingCandidateStatusFilter(values); err != nil {
		return route.Result{}, route.InvalidRequest(err)
	}
	if raw := values.Get("limit"); raw != "" {
		query.Limit, err = strconv.Atoi(raw)
		if err != nil || query.Limit < 1 || query.Limit > 200 {
			return route.Result{}, route.InvalidRequest(errors.New("must be between 1 and 200"))
		}
	}

	if raw := values.Get("cursor"); raw != "" {
		cursor, decodeErr := route.DecodeCursor(raw, sittingCandidateStatusCursorSpec())
		if decodeErr != nil {
			return route.Result{}, route.InvalidRequest(decodeErr)
		}

		query.AfterCandidateUserID = model.UserID(cursor.CandidateUserID)
	}

	page, err := h.views.ListSittingCandidateStatuses(request.Context, request.Invocation(), query)
	if err != nil {
		return route.Result{}, err
	}

	ids := make([]model.UserID, 0, len(page.Items))
	for _, item := range page.Items {
		if !item.Candidate.UserID.IsValid() {
			return route.Result{}, route.ErrUnpresentable
		}
		ids = append(ids, item.Candidate.UserID)
		if item.Help != nil {
			ids = append(ids, helpAnswerer(*item.Help))
		}
	}
	refs, err := namePeople(request, h.people, ids...)
	if err != nil {
		return route.Result{}, err
	}

	response := sittingCandidateStatusListResponse{
		ServerTime:                  model.FormatRFC3339(page.ServerTime),
		ExamID:                      page.ExamID.String(),
		ExamSittingID:               page.SittingID.String(),
		SittingState:                page.SittingState,
		SittingRevision:             page.SittingRevision,
		EnvironmentsWaitingCapacity: page.EnvironmentsWaitingCapacity,
		Counts:                      sittingCandidateStatusCountsFrom(page.Counts),
		Items:                       make([]sittingCandidateStatusItemResponse, 0, len(page.Items)),
	}
	for _, item := range page.Items {
		mapped := sittingCandidateStatusItemResponse{
			Candidate:               *personRef(refs, item.Candidate.UserID),
			CurrentClassMembership:  item.CurrentClassMembership,
			Presence:                sittingCandidatePresenceResponse{State: item.Presence.State},
			NativeSecurity:          nativeSecuritySummaryFrom(item.NativeSecurity),
			IntegrityAttentionCount: item.IntegrityAttentionCount,
		}
		if item.Help != nil {
			help := managerHelpResponse(*item.Help, refs)
			mapped.Help = &help
		}
		if item.Presence.LastLeaseRenewedAt.Valid {
			value := model.FormatRFC3339(item.Presence.LastLeaseRenewedAt.Time)
			mapped.Presence.LastLeaseRenewedAt = &value
		}
		if environment := item.Environment; environment != nil {
			mapped.Environment = &sittingCandidateEnvironmentResponse{State: environment.State,
				Desired: environment.Desired, Incarnation: environment.Incarnation}
			if environment.WaitingSince.Valid {
				value := model.FormatRFC3339(environment.WaitingSince.Time)
				mapped.Environment.WaitingSince = &value
			}
		}

		if item.Presence.LeaseExpiresAt.Valid {
			value := model.FormatRFC3339(item.Presence.LeaseExpiresAt.Time)
			mapped.Presence.LeaseExpiresAt = &value
		}

		if item.Attempt != nil {
			mapped.Attempt = &sittingCandidateAttemptResponse{
				ID:        item.Attempt.ID.String(),
				State:     item.Attempt.State,
				Revision:  item.Attempt.Revision,
				CreatedAt: model.FormatRFC3339(item.Attempt.CreatedAt),
				UpdatedAt: model.FormatRFC3339(item.Attempt.UpdatedAt),
			}
			if item.Attempt.Submission != nil {
				mapped.Attempt.Submission = &sittingCandidateSubmissionResponse{ID: item.Attempt.Submission.ID.String(),
					SubmittedAt: model.FormatRFC3339(item.Attempt.Submission.SubmittedAt),
					Provenance:  item.Attempt.Submission.Provenance}
			}
		}

		mapped = mapped.withDetail(page.Details[item.Candidate.UserID])
		if item.Suspension != nil {
			mapped.Suspension = &sittingCandidateSuspensionResponse{
				ID:               item.Suspension.ID.String(),
				CandidateReason:  item.Suspension.CandidateReason,
				ReallowAvailable: item.Suspension.ReallowAvailable,
			}
		}

		response.Items = append(response.Items, mapped)
	}

	if page.HasMore {
		if len(page.Items) == 0 {
			return route.Result{}, route.ErrUnpresentable
		}

		response.NextCursor, err = route.EncodeCursor(sittingCandidateStatusCursor{
			Kind:            sittingCandidateStatusCursorKind,
			CandidateUserID: page.Items[len(page.Items)-1].Candidate.UserID.String(),
		}, sittingCandidateStatusCursorSpec())
		if err != nil {
			return route.Result{}, route.Unpresentable(err)
		}
	}

	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

func sittingCandidateStatusCursorSpec() route.CursorSpec[sittingCandidateStatusCursor] {
	return route.CursorSpec[sittingCandidateStatusCursor]{Label: "Sitting candidate status",
		MaximumEncodedLength: route.DefaultMaximumCursorLength,
		Members:              []string{"kind", "candidate_user_id"},
		Validate: func(cursor sittingCandidateStatusCursor) error {
			if cursor.Kind != sittingCandidateStatusCursorKind || !model.UserID(cursor.CandidateUserID).IsValid() {
				return errors.New("invalid Sitting candidate-status keyset")
			}
			return nil
		}}
}

func (h examAttemptHandlers) reallow(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body reallowExamAttemptRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}

	suspensionID, err := model.ParseAttemptSuspensionID(body.SuspensionID)
	if err != nil {
		return route.Result{}, route.InvalidRequest(err)
	}

	result, err := h.participations.ReallowExamAttempt(request.Context, request.Invocation(), participation.ReallowCommand{
		ExamID:                  examID,
		SittingID:               sittingID,
		AttemptID:               attemptID,
		SuspensionID:            suspensionID,
		ExpectedAttemptRevision: body.ExpectedAttemptRevision,
		PrivateReason:           body.Reason,
		IdempotencyKey:          request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	response := examAttemptReallowResponse{
		ExamAttemptID:     result.Attempt.ID.String(),
		ExamSittingID:     result.SittingID.String(),
		State:             string(result.Attempt.State),
		AttemptRevision:   result.Attempt.Revision,
		SuspensionID:      result.Suspension.ID.String(),
		SuspensionState:   string(result.Suspension.State),
		CandidateReason:   string(result.Suspension.CandidateReason),
		ReallowedByUserID: result.Suspension.ReallowedByUserID.String(),
	}
	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

func (h examAttemptHandlers) suspend(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	var body suspendExamAttemptRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	if body.ExpectedAttemptRevision < 1 {
		return route.Result{}, route.InvalidRequest(errors.New("expected_revision must be positive"))
	}

	result, err := h.participations.SuspendExamAttempt(request.Context, request.Invocation(), participation.ManualSuspensionCommand{
		ExamID:                  examID,
		SittingID:               sittingID,
		AttemptID:               attemptID,
		ExpectedAttemptRevision: body.ExpectedAttemptRevision,
		PrivateReason:           body.Reason,
		IdempotencyKey:          request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}

	response := examAttemptSuspendResponse{
		ExamAttemptID:     result.Attempt.ID.String(),
		ExamSittingID:     result.SittingID.String(),
		State:             string(result.Attempt.State),
		AttemptRevision:   result.Attempt.Revision,
		SuspensionID:      result.Suspension.ID.String(),
		SuspensionState:   string(result.Suspension.State),
		Source:            string(result.Suspension.Source),
		CandidateReason:   string(result.Suspension.CandidateReason),
		SuspendedByUserID: result.Suspension.SuspendedByUserID.String(),
		ConnectionClosed:  result.ConnectionClosed,
	}
	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

// replaceEnvironmentRequest names the incarnation the manager saw.
type replaceEnvironmentRequest struct {
	ExpectedIncarnation int64 `json:"expected_incarnation"`
}

type replaceEnvironmentResponse struct {
	ExamAttemptID string                          `json:"exam_attempt_id"`
	State         model.AttemptEnvironmentState   `json:"state"`
	Desired       model.AttemptEnvironmentDesired `json:"desired"`
	Incarnation   int64                           `json:"incarnation"`
	ReplaceBefore int64                           `json:"replace_before"`
}

func (h examAttemptHandlers) replaceEnvironment(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}
	var body replaceEnvironmentRequest
	if err = request.DecodeJSON(&body); err != nil {
		return route.Result{}, err
	}
	if body.ExpectedIncarnation < 0 {
		return route.Result{}, route.InvalidRequest(errors.New("expected_incarnation must be zero or more"))
	}
	result, err := h.participations.ReplaceExamAttemptEnvironment(request.Context, request.Invocation(), participation.ReplaceEnvironmentCommand{
		ExamID: examID, SittingID: sittingID, AttemptID: attemptID,
		ExpectedIncarnation: body.ExpectedIncarnation, IdempotencyKey: request.IdempotencyKey,
	})
	if err != nil {
		return route.Result{}, err
	}
	return route.JSON(http.StatusOK, replaceEnvironmentResponse{
		ExamAttemptID: result.Environment.AttemptID.String(), State: result.Environment.State,
		Desired: result.Environment.Desired, Incarnation: result.Environment.Incarnation,
		ReplaceBefore: result.ReplaceBefore,
	}).WithHeaders(noStoreHeaders()), nil
}

func (h examAttemptHandlers) getManaged(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	view, err := h.views.GetExamAttempt(request.Context, request.Invocation(), examID, sittingID, attemptID)
	if err != nil {
		return route.Result{}, err
	}

	ids := []model.UserID{helpAnswerer(view.Help)}
	if view.ManagerEnd != nil {
		ids = append(ids, view.ManagerEnd.ActorUserID)
	}
	refs, err := namePeople(request, h.people, ids...)
	if err != nil {
		return route.Result{}, err
	}
	response, err := examAttemptManagerResponseFromView(view.ExamAttemptManagerSnapshot, refs)
	if err != nil {
		return route.Result{}, err
	}
	if view.ManagerEnd != nil {
		response = response.endedBy(*view.ManagerEnd, refs)
	}

	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

func (h examAttemptHandlers) listManaged(request route.Request) (route.Result, error) {
	examID, sittingID, err := managedExamAttemptScope(request)
	if err != nil {
		return route.Result{}, err
	}

	query := attempt.ListManagedAttemptsQuery{ExamID: examID, SittingID: sittingID, Limit: 50}
	values := request.HTTP.URL.Query()
	if raw := values.Get("limit"); raw != "" {
		query.Limit, err = strconv.Atoi(raw)
		if err != nil || query.Limit < 1 || query.Limit > 200 {
			return route.Result{}, route.InvalidRequest(errors.New("must be between 1 and 200"))
		}
	}

	seenStates := make(map[model.ExamAttemptState]struct{})
	for _, raw := range values["state"] {
		state := model.ExamAttemptState(raw)
		switch state {
		case model.ExamAttemptReady, model.ExamAttemptActive, model.ExamAttemptSuspended, model.ExamAttemptSubmitted:
		default:
			return route.Result{}, route.InvalidRequest(errors.New("is not supported"))
		}

		if _, duplicate := seenStates[state]; duplicate {
			return route.Result{}, route.InvalidRequest(errors.New("must not contain duplicates"))
		}

		seenStates[state] = struct{}{}
		query.States = append(query.States, state)
	}

	if raw := values.Get("cursor"); raw != "" {
		cursor, decodeErr := decodeExamAttemptManagerCursor(raw)
		if decodeErr != nil {
			return route.Result{}, route.InvalidRequest(decodeErr)
		}

		query.BeforeCreatedAt, query.BeforeAttemptID = cursor.CreatedAt, cursor.ID
	}

	page, err := h.views.ListExamAttempts(request.Context, request.Invocation(), query)
	if err != nil {
		return route.Result{}, err
	}

	ids := make([]model.UserID, 0, len(page.ManagerEnds)+len(page.Items))
	for _, end := range page.ManagerEnds {
		ids = append(ids, end.ActorUserID)
	}
	for _, item := range page.Items {
		ids = append(ids, helpAnswerer(item.Help))
	}
	refs, err := namePeople(request, h.people, ids...)
	if err != nil {
		return route.Result{}, err
	}

	response := examAttemptManagerListResponse{Items: make([]examAttemptManagerResponse, 0, len(page.Items))}
	for _, item := range page.Items {
		mapped, mapErr := examAttemptManagerResponseFromView(item, refs)
		if mapErr != nil {
			return route.Result{}, mapErr
		}
		if end, ended := page.ManagerEnds[item.Attempt.ID]; ended {
			mapped = mapped.endedBy(end, refs)
		}

		response.Items = append(response.Items, mapped)
	}

	if page.HasMore {
		if len(page.Items) == 0 || page.Items[len(page.Items)-1].Attempt == nil {
			return route.Result{}, errors.New("Exam Attempt application returned an invalid page")
		}

		last := page.Items[len(page.Items)-1].Attempt
		response.NextCursor, err = encodeExamAttemptManagerCursor(examAttemptManagerCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		if err != nil {
			return route.Result{}, route.Unpresentable(err)
		}
	}

	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

func (h examAttemptHandlers) listBrowserActivity(request route.Request) (route.Result, error) {
	examID, sittingID, attemptID, err := managedExamAttemptIDs(request)
	if err != nil {
		return route.Result{}, err
	}

	query := integrity.BrowserActivityPageQuery{ExamID: examID, SittingID: sittingID, AttemptID: attemptID, Limit: 50}
	values := request.HTTP.URL.Query()
	if raw := values.Get("limit"); raw != "" {
		query.Limit, err = strconv.Atoi(raw)
		if err != nil || query.Limit < 1 || query.Limit > 200 {
			return route.Result{}, route.InvalidRequest(errors.New("must be between 1 and 200"))
		}
	}

	if raw := values.Get("cursor"); raw != "" {
		cursor, decodeErr := decodeBrowserActivityCursor(raw)
		if decodeErr != nil {
			return route.Result{}, route.InvalidRequest(decodeErr)
		}

		query.AfterReceivedAt, query.AfterSourceID, query.AfterSequence = cursor.ReceivedAt, cursor.SourceSessionID, cursor.Sequence
	}

	page, err := h.integrity.ListExamAttemptBrowserActivity(request.Context, request.Invocation(), query)
	if err != nil {
		return route.Result{}, err
	}

	response := browserActivityListResponse{Items: make([]browserActivityItemResponse, 0, len(page.Items))}
	for _, record := range page.Items {
		event := record.Event
		item := browserActivityItemResponse{
			RedirectFromSequence: event.RedirectFromSequence,
			SourceSessionID:      string(record.SourceSessionID),
			Generation:           record.Generation,
			Sequence:             event.Sequence,
			Kind:                 event.Kind,
			PolicyRevision:       event.PolicyRevisionID.String(),
			ClientOccurred:       model.FormatRFC3339(event.ClientOccurredAt),
			MatchedRuleID:        event.MatchedRuleID,
			BlockReason:          event.BlockReason,
			ReceivedAt:           model.FormatRFC3339(event.ReceivedAt),
		}
		if event.Location != nil {
			item.Location = &browserActivityLocationResponse{
				Scheme: event.Location.Scheme,
				Host:   event.Location.Host,
				Port:   event.Location.Port,
				Path:   event.Location.Path,
			}
		}

		response.Items = append(response.Items, item)
	}

	if page.HasMore {
		if len(page.Items) == 0 {
			return route.Result{}, errors.New("Browser Activity application returned an invalid page")
		}

		last := page.Items[len(page.Items)-1]
		response.NextCursor, err = encodeBrowserActivityCursor(browserActivityCursor{
			ReceivedAt:      last.Event.ReceivedAt,
			SourceSessionID: last.SourceSessionID,
			Sequence:        last.Event.Sequence,
		})
		if err != nil {
			return route.Result{}, route.Unpresentable(err)
		}
	}

	return route.JSON(http.StatusOK, response).WithHeaders(noStoreHeaders()), nil
}

func managedExamAttemptScope(request route.Request) (model.ExamID, model.ExamSittingID, error) {
	examID, err := route.PathID[model.ExamID](request, "exam_id")
	if err != nil {
		return "", "", err
	}
	sittingID, err := route.PathID[model.ExamSittingID](request, "exam_sitting_id")
	if err != nil {
		return "", "", err
	}
	return examID, sittingID, nil
}

func managedExamAttemptIDs(request route.Request) (model.ExamID, model.ExamSittingID, model.ExamAttemptID, error) {
	examID, sittingID, err := managedExamAttemptScope(request)
	if err != nil {
		return "", "", "", err
	}
	attemptID, err := route.PathID[model.ExamAttemptID](request, "exam_attempt_id")
	if err != nil {
		return "", "", "", err
	}
	return examID, sittingID, attemptID, nil
}

// endedBy adds who ended the attempt and why.
func (r examAttemptManagerResponse) endedBy(end attempt.ManagerEnd, refs people.Refs) examAttemptManagerResponse {
	r.EndedByID, r.EndedBy, r.EndReasonText = end.ActorUserID.String(), personRef(refs, end.ActorUserID), end.Reason
	return r
}

func examAttemptManagerResponseFromView(view store.ExamAttemptManagerSnapshot, refs people.Refs) (examAttemptManagerResponse, error) {
	if view.Attempt == nil || view.Workspace == nil {
		return examAttemptManagerResponse{}, errors.New("Exam Attempt application returned an incomplete manager projection")
	}

	record, workspace := view.Attempt, view.Workspace
	response := examAttemptManagerResponse{
		ID:                  record.ID.String(),
		ExamID:              record.ExamID.String(),
		SittingID:           record.SittingID.String(),
		CandidateUserID:     record.CandidateUserID.String(),
		AdmissionRevisionID: record.AdmissionRevisionID.String(),
		State:               string(record.State),
		CreatedAt:           model.FormatRFC3339(record.CreatedAt),
		UpdatedAt:           model.FormatRFC3339(record.UpdatedAt),
		SubmittedAt:         record.SubmittedAt.FormatRFC3339(),
		Revision:            record.Revision,
		Help:                managerHelpResponse(view.Help, refs),
		Workspace: examAttemptWorkspaceResponse{
			ID:        workspace.ID.String(),
			Cursor:    workspace.Cursor,
			CreatedAt: model.FormatRFC3339(workspace.CreatedAt),
			UpdatedAt: model.FormatRFC3339(workspace.UpdatedAt),
		},
	}
	if participation := view.LatestParticipation; participation != nil {
		response.LatestParticipation = &examAttemptParticipationResponse{
			ID:              participation.ID.String(),
			State:           string(participation.State),
			Generation:      participation.Generation,
			RenewalSequence: participation.RenewalSequence,
			StartedAt:       model.FormatRFC3339(participation.StartedAt),
			UpdatedAt:       model.FormatRFC3339(participation.UpdatedAt),
			LeaseExpiresAt:  model.FormatRFC3339(participation.LeaseExpiresAt),
			EndedAt:         participation.EndedAt.FormatRFC3339(),
			EndReason:       string(participation.EndReason),
		}
	}

	if connection := view.CurrentConnection; connection != nil {
		response.CurrentConnection = &examAttemptConnectionResponse{
			ID:          connection.ID.String(),
			State:       string(connection.State),
			OpenedAt:    model.FormatRFC3339(connection.OpenedAt),
			ClosedAt:    connection.ClosedAt.FormatRFC3339(),
			CloseReason: string(connection.CloseReason),
		}
	}

	if suspension := view.ActiveSuspension; suspension != nil {
		response.ActiveSuspension = &examAttemptSuspensionResponse{
			ID:                suspension.ID.String(),
			ParticipationID:   suspension.ParticipationID.String(),
			FlagID:            suspension.FlagID.String(),
			Generation:        suspension.Generation,
			State:             string(suspension.State),
			Source:            string(suspension.Source),
			CandidateReason:   string(suspension.CandidateReason),
			StartedAt:         model.FormatRFC3339(suspension.StartedAt),
			EndedAt:           suspension.EndedAt.FormatRFC3339(),
			ReallowedByUserID: suspension.ReallowedByUserID.String(),
			SuspendedByUserID: suspension.SuspendedByUserID.String(),
		}
	}

	return response, nil
}
