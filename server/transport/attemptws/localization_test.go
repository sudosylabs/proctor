// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package attemptws

import (
	"encoding/json"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/localization"
	"github.com/sudosylabs/proctor/server/websocket"
)

func TestAttemptCommandLocalizesErrorWithoutChangingCode(t *testing.T) {
	t.Parallel()
	localizer, err := localization.New(fstest.MapFS{
		"en.json": {Data: []byte(`[{"id":"websocket.error.exam_attempt.focus_loss.signal_invalid","translation":"Invalid Focus Loss signal."}]`)},
		"fr.json": {Data: []byte(`[{"id":"websocket.error.exam_attempt.focus_loss.signal_invalid","translation":"Signal de perte de focus invalide."}]`)},
	}, localization.EnglishLocale)
	require.NoError(t, err)
	client := newLocalizedTestClient(t, newAttemptFixture(t).service, localizer, "fr")
	client.handleRequest(t.Context(), &websocket.Request{Action: examAttemptFocusLossAction, Sequence: 1, Data: json.RawMessage(`{}`)})
	reply := nextInboundResponse(t, client)
	require.Equal(t, int64(1), reply.Sequence)
	require.NotNil(t, reply.Error)
	require.Equal(t, "websocket.request.invalid", reply.Error.Code)
	require.Equal(t, "Signal de perte de focus invalide.", reply.Error.Message)
}
