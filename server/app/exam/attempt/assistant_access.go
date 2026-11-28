// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attempt

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

// AssistantCandidate is the candidate's live editor proof. The assistant
// carries it for a whole turn and the store rechecks it on every step, so the
// assistant acts only while the candidate could act themselves.
type AssistantCandidate struct {
	ExamID    model.ExamID
	Editor    store.ExamAttemptWorkspaceEditorAccess
	SittingID model.ExamSittingID
	ClassID   model.ClassID
}

// VerifyAssistantCandidate proves the candidate's access as the editor does
// and binds the proof to the participation generation that holds now.
func (s *Service) VerifyAssistantCandidate(
	ctx context.Context,
	inv invocation.Invocation,
	candidateAccess CandidateAccess,
) (_ AssistantCandidate, resultErr error) {
	defer func() { resultErr = publicFailures.Conceal(resultErr) }()
	verified, err := s.VerifyCandidateAttemptAccess(ctx, inv, candidateAccess)
	if err != nil {
		return AssistantCandidate{}, err
	}
	editor, err := attemptaccess.Editor(inv, WorkspaceMutationAccess{
		CandidateAccess: candidateAccess, ParticipationID: verified.ParticipationID, Generation: verified.Generation,
	})
	if err != nil {
		return AssistantCandidate{}, err
	}
	return AssistantCandidate{ExamID: verified.ExamID, Editor: editor, SittingID: verified.SittingID, ClassID: verified.ClassID}, nil
}

// AssistantStoreError presents a store refusal as the editor would see it,
// after the assistant's own rules.
func AssistantStoreError(err error, rules ...apperror.StoreRule) error {
	return storeError(storeErrors.With(rules...), err)
}
