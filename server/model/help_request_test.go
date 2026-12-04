// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHelpRequestAnswerMustMatchItsState(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 8, 1, 9, 20, 0, 0, time.UTC)
	waiting := func() HelpRequest {
		return HelpRequest{ID: NewHelpRequestID(), AttemptID: NewExamAttemptID(), ParticipationID: NewAttemptParticipationID(),
			Generation: 1, Sequence: 1, State: HelpRequestWaiting, RequestedAt: at}
	}
	answered := func(state HelpRequestState) HelpRequest {
		request := waiting()
		request.State, request.AnsweredAt, request.AnsweredByUserID = state, OptionalTimeFrom(at.Add(time.Minute)), NewUserID()
		return request
	}

	for name, request := range map[string]HelpRequest{
		"waiting":      waiting(),
		"acknowledged": answered(HelpRequestAcknowledged),
		"disregarded":  answered(HelpRequestDisregarded),
	} {
		require.NoError(t, request.Validate(), name)
	}

	invalid := map[string]func(*HelpRequest){
		"waiting with an answer time": func(r *HelpRequest) { r.AnsweredAt = OptionalTimeFrom(at) },
		"answered without a manager":  func(r *HelpRequest) { *r = answered(HelpRequestAcknowledged); r.AnsweredByUserID = "" },
		"answered before asked": func(r *HelpRequest) {
			*r = answered(HelpRequestDisregarded)
			r.AnsweredAt = OptionalTimeFrom(at.Add(-time.Second))
		},
		"sequence past the maximum": func(r *HelpRequest) { r.Sequence = HelpPolicyMaximumRequests + 1 },
		"unknown state":             func(r *HelpRequest) { r.State = "ignored" },
		"no generation":             func(r *HelpRequest) { r.Generation = 0 },
	}
	for name, change := range invalid {
		request := waiting()
		change(&request)
		require.Error(t, request.Validate(), name)
	}
	require.False(t, HelpRequestWaiting.IsAnswer())
	require.True(t, HelpRequestAcknowledged.IsAnswer())
}
