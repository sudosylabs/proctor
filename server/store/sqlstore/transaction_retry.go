// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"time"

	"github.com/lib/pq"
)

// TransactionRetry bounds how often a transaction runs again after
// PostgreSQL rolled it back as a serialization failure or a deadlock
// (IsTransientError). Such a transaction committed nothing, so running its
// body again is safe as long as the body touches nothing outside the
// transaction: no file, message, cache or input it cannot reset. Every body
// in this package keeps to that; one that cannot opts out with
// runSQLTransactionOnce.
//
// The zero value runs every transaction once. Tests leave it so, which keeps
// a lock-order test failing on its first deadlock instead of retrying past
// it. To check that bodies really can run twice, run the integration suite
// with PROCTOR_TEST_REHEARSE_RETRIES set: see rehearsedDeadlock. That run
// still fails on a real deadlock, so lock-order tests keep their meaning.
type TransactionRetry struct {
	// Attempts counts the first run; 1 or less runs once.
	Attempts       int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// DefaultTransactionRetry makes three attempts, waiting 10 ms and then 20 ms.
func DefaultTransactionRetry() TransactionRetry {
	return TransactionRetry{Attempts: 3, InitialBackoff: 10 * time.Millisecond, MaxBackoff: 100 * time.Millisecond}
}

func (r TransactionRetry) validate() error {
	if r.Attempts <= 1 {
		return nil
	}
	if r.Attempts > 10 {
		return errors.New("transaction retry attempts must be at most 10")
	}
	if r.InitialBackoff <= 0 || r.MaxBackoff < r.InitialBackoff {
		return fmt.Errorf("transaction retry backoff %s..%s is invalid", r.InitialBackoff, r.MaxBackoff)
	}
	return nil
}

// transactionRetrier applies one Store's TransactionRetry and counts its
// decisions for the proctor_store_retries_total metric.
type transactionRetrier struct {
	policy    TransactionRetry
	retried   atomic.Uint64
	exhausted atomic.Uint64
	// rehearse, for tests only, fails the first attempt of every transaction
	// as a deadlock once its body has run, so the body runs again on a fresh
	// transaction: see rehearsedDeadlock. It needs no policy: the rehearsal is
	// the one failure a rehearsing retrier retries, and turning rehearse off
	// leaves a test Store's zero policy, which runs every transaction once.
	rehearse bool
}

// rehearsedDeadlock is the failure a rehearsing retrier gives a first
// attempt. It is what PostgreSQL would report had a deadlock struck after the
// body finished and before COMMIT, when the body has done all it would do
// outside the transaction: a test suite run this way shows whether every body
// really can run twice. It does not rehearse a failure raised by COMMIT itself
// or one in the middle of a body. Only the rehearsal is retried: a real
// deadlock under rehearsal fails as it would in any test.
var rehearsedDeadlock = &pq.Error{Code: postgresDeadlockDetected, Message: "rehearsed deadlock: the transaction runs again"}

// TransactionRetryCounts is how many transactions this Store ran again, and
// how many still failed transiently on their last attempt.
type TransactionRetryCounts struct {
	Retried   uint64
	Exhausted uint64
}

// TransactionRetries reports this Store's retry decisions since it opened.
func (ss *SQLStore) TransactionRetries() TransactionRetryCounts {
	return TransactionRetryCounts{Retried: ss.retrier.retried.Load(), Exhausted: ss.retrier.exhausted.Load()}
}

// again reports whether a transaction that failed with err on the given
// attempt runs once more, after waiting out the backoff. When it does not, it
// returns the error the transaction ends with: err, or the context's own error
// when the context ends during the backoff, so a caller that went away is not
// reported as a deadlock. A nil retrier runs once.
func (r *transactionRetrier) again(ctx context.Context, attempt int, delay *time.Duration, err error) (bool, error) {
	if r == nil {
		return false, err
	}
	// A rehearsing test Store retries its own rehearsal and nothing else,
	// whatever its policy says, so a real deadlock still fails a lock-order
	// test on its first occurrence.
	if r.rehearse {
		if err != rehearsedDeadlock { //nolint:errorlint // the rehearsal's own value, never wrapped
			return false, err
		}
		r.retried.Add(1)
		return true, nil
	}
	if r.policy.Attempts <= 1 || !IsTransientError(err) {
		return false, err
	}
	if attempt >= r.policy.Attempts {
		r.exhausted.Add(1)
		return false, err
	}
	if *delay == 0 {
		*delay = r.policy.InitialBackoff
	} else {
		*delay = min(*delay*2, r.policy.MaxBackoff)
	}
	timer := time.NewTimer(*delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		// The failure's text, not the failure: wrapped, it would still read
		// as transient to every caller that asks.
		return false, fmt.Errorf("wait to run a rolled-back transaction again (%s): %w", err.Error(), context.Cause(ctx))
	case <-timer.C:
	}
	r.retried.Add(1)
	return true, nil
}
