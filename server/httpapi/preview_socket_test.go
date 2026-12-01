// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package httpapi

import (
	"context"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/websocket"
)

// pipeStream is a guest connection whose access always holds.
type pipeStream struct{ net.Conn }

func (pipeStream) CloseWrite() error           { return nil }
func (pipeStream) Check(context.Context) error { return nil }

// The idle timeout counts from the last byte in either direction, measured on
// the bubble's clock so a loaded runner can't stretch the gap between sends.
func TestPreviewIdleTimeoutFollowsTrafficInEitherDirection(t *testing.T) {
	for _, direction := range []string{"no traffic", "candidate to guest", "guest to candidate"} {
		t.Run(direction, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				server, guest := net.Pipe()
				defer func() { _ = guest.Close() }()
				socket := newPipeSocket()
				done := make(chan websocket.BinarySocketOutcome, 1)
				go func() {
					done <- servePreview(t.Context(), socket, pipeStream{server}, terminalRecheck, defaultPreviewIdle)
				}()

				// Traffic every half idle period for three periods would have
				// ended a stream that ignored it.
				if direction != "no traffic" {
					for range 6 {
						time.Sleep(defaultPreviewIdle / 2)
						switch direction {
						case "candidate to guest":
							socket.in <- []byte{previewClientData, 'x'}
							received := make([]byte, 1)
							_, err := io.ReadFull(guest, received)
							require.NoError(t, err)
							require.Equal(t, []byte("x"), received)
						case "guest to candidate":
							_, err := guest.Write([]byte("x"))
							require.NoError(t, err)
							require.Equal(t, []byte{previewServerData, 'x'}, socket.next(t))
						}
					}
				}

				time.Sleep(defaultPreviewIdle - time.Nanosecond)
				synctest.Wait()
				require.Empty(t, done, "the stream ended before a full idle period without traffic")
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				require.Len(t, done, 1, "the stream outlived a full idle period without traffic")
				require.Equal(t, websocket.BinarySocketDone, <-done)
			})
		})
	}
}
