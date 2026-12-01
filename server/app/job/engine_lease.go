// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package job

import (
	"context"
	"time"

	"github.com/sudosylabs/proctor/server/logging"
	"github.com/sudosylabs/proctor/server/store"
)

type claimHeartbeat struct {
	ctx           context.Context
	cancelHandler context.CancelFunc
	descriptor    Descriptor
	claim         *store.JobClaim
	startedAt     time.Time
	claimLost     chan<- struct{}
}

// heartbeatClaim renews the lease and, for cancelable types, observes
// cancellation on every tick until the handler finishes.
func (r *Engine) heartbeatClaim(h claimHeartbeat) {
	descriptor, claim := h.descriptor, h.claim
	ticker := time.NewTicker(descriptor.HeartbeatInterval)
	defer ticker.Stop()
	// The lease runs from the last renewal the store accepted. A failed
	// heartbeat abandons the attempt only when the store reports the claim
	// lost or when the next heartbeat could no longer land inside the lease.
	renewedAt := h.startedAt
	cancellationRequested := false
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticker.C:
			heartbeatStarted := time.Now()
			renewCtx, cancelRenew := context.WithTimeout(h.ctx, descriptor.HeartbeatInterval)
			_, err := r.deps.Store.Heartbeat(renewCtx, &store.JobHeartbeat{
				AttemptID:     claim.Attempt.ID,
				ClaimToken:    claim.Attempt.ClaimToken,
				LeaseDuration: descriptor.LeaseDuration,
			})
			cancelRenew()
			if h.ctx.Err() != nil {
				return
			}
			if err != nil {
				r.record(Activity{
					Kind:      "job",
					Name:      string(descriptor.Type),
					Operation: "heartbeat",
					Outcome:   "error",
					Duration:  time.Since(heartbeatStarted),
				})
				r.deps.Diagnostics.ErrorContext(h.ctx, "heartbeat durable job", logging.Err(err))
				if !heartbeatClaimLost(err) && time.Since(renewedAt)+descriptor.HeartbeatInterval < descriptor.LeaseDuration {
					continue
				}

				select {
				case h.claimLost <- struct{}{}:
				default:
				}

				h.cancelHandler()
				return
			}

			renewedAt = heartbeatStarted
			r.record(Activity{
				Kind:      "job",
				Name:      string(descriptor.Type),
				Operation: "heartbeat",
				Outcome:   "success",
				Duration:  time.Since(heartbeatStarted),
			})
			if descriptor.Cancelable && !cancellationRequested {
				cancellationStarted := time.Now()
				checkCtx, cancelCheck := context.WithTimeout(h.ctx, descriptor.HeartbeatInterval)
				requested, err := r.deps.Store.CancellationRequested(checkCtx, claim.Attempt.ID, claim.Attempt.ClaimToken)
				cancelCheck()
				if h.ctx.Err() != nil {
					return
				}
				if err != nil {
					r.record(Activity{
						Kind:      "job",
						Name:      string(descriptor.Type),
						Operation: "cancellation_check",
						Outcome:   "error",
						Duration:  time.Since(cancellationStarted),
					})
					r.deps.Diagnostics.ErrorContext(h.ctx, "observe durable job cancellation", logging.Err(err))
					if !heartbeatClaimLost(err) && time.Since(renewedAt)+descriptor.HeartbeatInterval < descriptor.LeaseDuration {
						continue
					}

					select {
					case h.claimLost <- struct{}{}:
					default:
					}

					h.cancelHandler()
					return
				}

				if requested {
					r.record(Activity{
						Kind:      "job",
						Name:      string(descriptor.Type),
						Operation: "cancellation_check",
						Outcome:   "requested",
						Duration:  time.Since(cancellationStarted),
					})
					cancellationRequested = true
					h.cancelHandler()
					continue
				}

				r.record(Activity{
					Kind:      "job",
					Name:      string(descriptor.Type),
					Operation: "cancellation_check",
					Outcome:   "clear",
					Duration:  time.Since(cancellationStarted),
				})
			}
		}
	}
}

// heartbeatClaimLost reports a heartbeat the store refused because another
// owner holds the attempt or its lease already expired. Any other failure is
// an unknown outcome that later heartbeats may still repair.
func heartbeatClaimLost(err error) bool {
	return store.IsConflict(err) || store.IsNotFound(err)
}
