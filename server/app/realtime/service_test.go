// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtime

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
	"github.com/sudosylabs/proctor/server/model"
)

func TestRealtimePublishRequiresClusterFanout(t *testing.T) {
	t.Parallel()

	service := newTestService(t)
	_ = service.AttachSink(&recordingSink{})
	err := service.Publish(context.Background(), Event{
		Name:   "current_user.context.changed",
		UserID: model.UserID(model.NewID()),
	})
	require.Error(t, err, "Publish() error")
	require.True(t, apperror.Is(err, "websocket.internal"), "Publish() error")
}

func TestRealtimePublishMapsInvalidPublication(t *testing.T) {
	t.Parallel()

	service := newTestService(t)
	err := service.Publish(context.Background(), Event{Name: "missing.target"})
	require.Error(t, err, "Publish() error")
	require.True(t, apperror.Is(err, "websocket.request.invalid"), "Publish() error")
}

func TestServiceRequiresItsCollaborators(t *testing.T) {
	t.Parallel()

	delivery := mustNewDelivery(t, &recordingInvalidator{}, newDiscardLogger(t))
	diagnostics := newDiscardLogger(t)
	_, err := New(Dependencies{Diagnostics: diagnostics})
	require.Error(t, err, "nil delivery was accepted")
	_, err = New(Dependencies{Delivery: delivery})
	require.Error(t, err, "nil diagnostics were accepted")
	_, err = New(Dependencies{Delivery: delivery, Diagnostics: diagnostics})
	require.NoError(t, err)
}

func newTestService(t *testing.T) *Service {
	t.Helper()
	service, err := New(Dependencies{
		Delivery:    mustNewDelivery(t, &recordingInvalidator{}, newDiscardLogger(t)),
		Diagnostics: newDiscardLogger(t),
	})
	require.NoError(t, err)
	return service
}
