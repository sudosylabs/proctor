// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package websocket

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sudosylabs/proctor/server/internal/realtimeadmissiontest"

	"github.com/stretchr/testify/require"
)

func TestCommandRegistryRejectsDuplicateAndBuiltinNames(t *testing.T) {
	t.Parallel()
	command := Command{
		Name: "example.run", Auth: CommandSession, MaxBytes: 2,
		Handle: func(context.Context, *Conn, Request) Reply { return Reply{} },
	}
	_, err := newCommandRegistry([]Command{command, command})
	require.ErrorContains(t, err, "duplicate WebSocket command")
	undeclared := command
	undeclared.Auth = 0
	_, err = newCommandRegistry([]Command{undeclared})
	require.ErrorContains(t, err, "requires a credential declaration")
	for name := range builtinCommands {
		command.Name = name
		_, err = newCommandRegistry([]Command{command})
		require.ErrorContains(t, err, "is built in")
	}
}

func TestRegisteredCommandDispatchBoundsDataAndMetricLabel(t *testing.T) {
	t.Parallel()
	called := false
	commands, err := newCommandRegistry([]Command{{
		Name: "example.run", Auth: CommandSession, MaxBytes: 2,
		Handle: func(_ context.Context, _ *Conn, request Request) Reply {
			called = true
			return Reply{Data: request.Data}
		},
	}})
	require.NoError(t, err)
	runtime, _ := newInboundRuntime(t, realtimeadmissiontest.New(t, realtimeadmissiontest.Options{}))
	runtime.commands = commands

	runtime.handleRequest(t.Context(), &Request{Action: "example.run", Sequence: 1, Data: json.RawMessage(`123`)})
	refused := nextInboundResponse(t, runtime)
	require.Equal(t, int64(1), refused.Sequence)
	require.NotNil(t, refused.Error)
	require.Equal(t, "websocket.request.invalid", refused.Error.Code)
	require.False(t, called)

	runtime.handleRequest(t.Context(), &Request{Action: "example.run", Sequence: 2, Data: json.RawMessage(`12`)})
	accepted := nextInboundResponse(t, runtime)
	require.Equal(t, int64(2), accepted.Sequence)
	require.Equal(t, "ok", accepted.Status)
	require.JSONEq(t, `12`, string(accepted.Data))
	require.True(t, called)
	require.Equal(t, "example.run", commands.metricAction("example.run"))
	require.Equal(t, "ping", commands.metricAction("ping"))
	require.Equal(t, "unknown", commands.metricAction("user-supplied"))
}
