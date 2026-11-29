// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package delivery

import (
	"context"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptaccess"
	"github.com/sudosylabs/proctor/server/app/exam/attempt/internal/attemptfault"
	"github.com/sudosylabs/proctor/server/app/invocation"
	"github.com/sudosylabs/proctor/server/model"
	"github.com/sudosylabs/proctor/server/store"
)

type BrowserSourceQuery struct {
	Access          attemptaccess.CandidateAccess
	SourceSessionID model.BrowserSourceSessionID
	ParticipationID model.AttemptParticipationID
}

func browserSourceSelector(inv invocation.Invocation, query BrowserSourceQuery) (store.BrowserDeliveryAccess, error) {
	selector := string(query.SourceSessionID)
	if query.SourceSessionID == "" {
		selector = query.ParticipationID.String()
	} else if !query.SourceSessionID.IsValid() {
		return store.BrowserDeliveryAccess{}, apperror.Invalid("exam.attempt.invalid", "browser_source")
	}

	if query.ParticipationID != "" && !query.ParticipationID.IsValid() {
		return store.BrowserDeliveryAccess{}, apperror.Invalid("exam.attempt.invalid", "participation_id")
	}

	deliveryAccess, err := nativeDeliverySelector(inv, NativeDeliveryQuery{Access: query.Access, StreamID: selector})
	if err != nil {
		return store.BrowserDeliveryAccess{}, err
	}

	return store.BrowserDeliveryAccess{
		Access:          deliveryAccess.Access,
		SourceSessionID: query.SourceSessionID,
		ParticipationID: query.ParticipationID,
	}, nil
}

// BrowserSourceStatus returns one source session's delivery status, as seen
// from a registered desktop.
func (s *Service) BrowserSourceStatus(
	ctx context.Context,
	inv invocation.Invocation,
	query BrowserSourceQuery,
) (_ *model.BrowserSourceStatus, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	deliveryAccess, err := browserSourceSelector(inv, query)
	if err != nil {
		return nil, err
	}

	value, err := s.browserDelivery.BrowserSourceStatus(ctx, deliveryAccess)
	if err != nil {
		return nil, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	if value == nil || value.Validate() != nil || value.SourceSessionID != query.SourceSessionID {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
	}

	return value, nil
}

// BrowserSourceList returns the delivery status of every source session in
// one participation. The query must name the participation and no source
// session.
func (s *Service) BrowserSourceList(
	ctx context.Context,
	inv invocation.Invocation,
	query BrowserSourceQuery,
) (_ []model.BrowserSourceStatus, resultErr error) {
	defer func() { resultErr = attemptfault.PublicFailures.Conceal(resultErr) }()
	release, admissionErr := s.enterControl(ctx, inv)
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer release()

	if !query.ParticipationID.IsValid() || query.SourceSessionID != "" {
		return nil, apperror.Invalid("exam.attempt.invalid", "participation_id")
	}

	deliveryAccess, err := browserSourceSelector(inv, query)
	if err != nil {
		return nil, err
	}

	values, err := s.browserDelivery.BrowserSourceList(ctx, deliveryAccess)
	if err != nil {
		return nil, attemptfault.Store(attemptfault.StoreErrors, err)
	}
	if values == nil || len(values) > model.BrowserSourceMaximumPerParticipation {
		return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
	}

	for _, value := range values {
		if value.Validate() != nil || value.ParticipationID != query.ParticipationID || value.AttemptID != query.Access.AttemptID {
			return nil, apperror.New("exam.attempt.unavailable").Wrap(model.ErrDeliveryInvalid)
		}
	}

	return values, nil
}
