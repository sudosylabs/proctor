// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"context"
	"errors"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/cluster"
	"github.com/sudosylabs/proctor/server/logging"
)

// Dependencies are the collaborators New requires.
type Dependencies struct {
	Delivery    *Delivery
	Diagnostics *logging.Logger
}

// Service is the production Publisher and socket delivery adapter.
type Service struct{ deps Dependencies }

// New returns a Service whose sink and cluster fan-out are attached later.
func New(deps Dependencies) (*Service, error) {
	if deps.Delivery == nil {
		return nil, errors.New("realtime delivery is required")
	}
	if deps.Diagnostics == nil {
		return nil, errors.New("realtime diagnostics are required")
	}
	return &Service{deps: deps}, nil
}

// AttachClusterFanout must be called once before the node becomes ready. Peer
// handlers apply only local effects, so a broadcast never loops.
func (s *Service) AttachClusterFanout(fanout cluster.Transport) error {
	return s.deps.Delivery.SetClusterFanout(fanout)
}

// AttachSink must be called once before the node becomes ready.
func (s *Service) AttachSink(sink Sink) error {
	return s.deps.Delivery.SetSink(sink)
}

// Publish delivers locally first, then to peers best effort. Call it only
// after the change has committed.
func (s *Service) Publish(ctx context.Context, event Event) error {
	err := s.deps.Delivery.Publish(ctx, event)
	if err == nil {
		return nil
	}
	var invalid *InvalidPublicationError
	if errors.As(err, &invalid) {
		return invalidRealtimeRequest(invalid.Error())
	}
	return internalRealtimeError(err)
}

// Unbind clears one binding locally and then
// on peers, leaving its socket open.
func (s *Service) Unbind(ctx context.Context, key, id string) error {
	err := s.deps.Delivery.Unbind(ctx, key, id)
	if err == nil {
		return nil
	}
	var invalid *InvalidPublicationError
	if errors.As(err, &invalid) {
		return invalidRealtimeRequest(invalid.Error())
	}
	return internalRealtimeError(err)
}

// Report records an effect that failed after commit; the use case still
// succeeds.
func (s *Service) Report(ctx context.Context, operation string, err error) {
	if s.deps.Diagnostics == nil {
		return
	}
	fields := []logging.Field{logging.String("event", operation)}
	if err != nil {
		fields = append(fields, logging.Err(err))
	}
	s.deps.Diagnostics.ErrorContext(ctx, "transient realtime publication failed", fields...)
}

var _ Publisher = (*Service)(nil)

func invalidRealtimeRequest(field string) error {
	return apperror.New("websocket.request.invalid").WithField("field", field)
}

func internalRealtimeError(err error) error {
	return apperror.New("websocket.internal").Wrap(err)
}
