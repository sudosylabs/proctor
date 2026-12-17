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
	"testing"
	"time"

	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
	"github.com/sudosylabs/proctor/server/store"
)

func TestRunSQLTransactionPreservesLifecycleAndPrimaryErrors(t *testing.T) {
	t.Parallel()

	ctx := context.WithValue(context.Background(), transactionTestContextKey{}, "exact")
	// The transaction lifecycle order (begin, body, commit, deferred rollback)
	// is the contract under test, so these assertions compare exact sequences.
	var events []string
	beginFailure := errors.New("begin failed")
	beginFailed := func(got context.Context) (*transactionTestTx, error) {
		events = append(events, "begin")
		require.Equal(t, ctx, got, "begin received a replaced context")
		return nil, beginFailure
	}
	result, err := runSQLTransaction(ctx, beginFailed, "affiliation save", func(context.Context, *transactionTestTx) (string, error) {
		require.FailNow(t, "body called after begin failure")
		return "", nil
	})
	require.ErrorIs(t, err, beginFailure, "begin result")
	require.Equal(t, "begin affiliation save: begin failed", err.Error(), "begin result")
	require.Empty(t, result, "begin result")
	require.Equal(t, []string{"begin"}, events, "begin result")

	events = nil
	bodyFailure := errors.New("body failed")
	bodyTx := &transactionTestTx{events: &events, rollbackErr: errors.New("rollback failed")}
	result, err = runSQLTransaction(ctx, transactionTestBegin(bodyTx, &events), "affiliation save", func(context.Context, *transactionTestTx) (string, error) {
		events = append(events, "body")
		return "discarded", bodyFailure
	})
	require.ErrorIs(t, err, bodyFailure, "body outcome result")
	require.Empty(t, result, "body outcome result")
	require.Equal(t, []string{"begin", "body", "rollback"}, events, "body outcome result")

	events = nil
	commitFailure := errors.New("commit failed")
	commitTx := &transactionTestTx{events: &events, commitErr: commitFailure, rollbackErr: errors.New("rollback failed")}
	result, err = runSQLTransaction(ctx, transactionTestBegin(commitTx, &events), "affiliation save", func(context.Context, *transactionTestTx) (string, error) {
		events = append(events, "body")
		return "discarded", nil
	})
	require.ErrorIs(t, err, commitFailure, "commit outcome result")
	require.Equal(t, "commit affiliation save: commit failed", err.Error(), "commit outcome result")
	require.Empty(t, result, "commit outcome result")
	require.Equal(t, []string{"begin", "body", "commit", "rollback"}, events, "commit outcome result")

	events = nil
	successTx := &transactionTestTx{events: &events, rollbackErr: errors.New("rollback after commit failed")}
	result, err = runSQLTransaction(ctx, transactionTestBegin(successTx, &events), "affiliation save", func(got context.Context, tx *transactionTestTx) (string, error) {
		events = append(events, "body")
		require.Equal(t, ctx, got, "body received replaced transaction inputs")
		require.Same(t, successTx, tx, "body received replaced transaction inputs")
		return "result", nil
	})
	require.NoError(t, err, "success outcome result")
	require.Equal(t, "result", result, "success outcome result")
	require.Equal(t, []string{"begin", "body", "commit", "rollback"}, events, "success outcome result")
}

func TestRunSQLTransactionRollsBackPanic(t *testing.T) {
	t.Parallel()

	// The transaction lifecycle order is the contract under test.
	var events []string
	tx := &transactionTestTx{events: &events}
	defer func() {
		recovered := recover()
		require.Equal(t, "boom", recovered, "recovered")
		require.Equal(t, []string{"begin", "body", "rollback"}, events)
	}()
	_, _ = runSQLTransaction(context.Background(), transactionTestBegin(tx, &events), "affiliation save", func(context.Context, *transactionTestTx) (string, error) {
		events = append(events, "body")
		panic("boom")
	})
}

func TestExecuteSQLTransactionSupportsCharacterizedCompletionPolicies(t *testing.T) {
	t.Parallel()

	beginFailure := errors.New("raw begin")
	result, err := executeSQLTransaction(context.Background(),
		func(context.Context) (*transactionTestTx, error) { return nil, beginFailure },
		sqlTransactionPolicy[string]{beginError: func(err error) error { return err }},
		func(context.Context, *transactionTestTx) (string, error) { return "unexpected", nil },
	)
	require.Equal(t, beginFailure, err, "raw begin result")
	require.Empty(t, result, "raw begin result")

	// The transaction lifecycle order is the contract under test.
	var events []string
	rollbackOnly := &transactionTestTx{events: &events}
	result, err = executeSQLTransaction(context.Background(), transactionTestBegin(rollbackOnly, &events),
		sqlTransactionPolicy[string]{beginError: func(err error) error { return err }},
		func(context.Context, *transactionTestTx) (string, error) {
			events = append(events, "body")
			return "observed", nil
		},
	)
	require.NoError(t, err, "rollback-only result")
	require.Equal(t, "observed", result, "rollback-only result")
	require.Equal(t, []string{"begin", "body", "rollback"}, events, "rollback-only result")

	events = nil
	commitFailure := errors.New("commit")
	branchTx := &transactionTestTx{events: &events, commitErr: commitFailure}
	result, err = executeSQLTransaction(context.Background(), transactionTestBegin(branchTx, &events),
		sqlTransactionPolicy[string]{
			beginError: func(err error) error { return err }, commit: true,
			commitError: func(result string, err error) error { return errors.New(result + ": " + err.Error()) },
		},
		func(context.Context, *transactionTestTx) (string, error) {
			events = append(events, "body")
			return "deduplicated", nil
		},
	)
	require.Empty(t, result, "branch commit result")
	require.Error(t, err, "branch commit result")
	require.Equal(t, "deduplicated: commit", err.Error(), "branch commit result")
	require.Equal(t, []string{"begin", "body", "commit", "rollback"}, events, "branch commit result")
}

// A transaction PostgreSQL rolled back as a deadlock or serialization failure
// runs again in a fresh transaction, within the Store's attempts; nothing
// else does.
func TestExecuteSQLTransactionRetriesOnlyTransientRollbacks(t *testing.T) {
	t.Parallel()

	deadlock := fmt.Errorf("lock attempt: %w", &pq.Error{Code: postgresDeadlockDetected})
	serialization := &pq.Error{Code: postgresSerializationFailure}
	policy := TransactionRetry{Attempts: 3, InitialBackoff: time.Millisecond, MaxBackoff: 2 * time.Millisecond}
	run := func(t *testing.T, retrier *transactionRetrier, once bool, bodyErrs []error, commitErr error) ([]string, string, error) {
		t.Helper()
		var events []string
		begin := func(context.Context) (*transactionTestTx, error) {
			events = append(events, "begin")
			return &transactionTestTx{events: &events, commitErr: commitErr, retry: retrier}, nil
		}
		calls := 0
		var result string
		var err error
		body := func(context.Context, *transactionTestTx) (string, error) {
			events = append(events, "body")
			calls++
			if calls <= len(bodyErrs) {
				return "", bodyErrs[calls-1]
			}
			return "done", nil
		}
		if once {
			result, err = runSQLTransactionOnce(context.Background(), begin, "attempt", body)
		} else {
			result, err = runSQLTransaction(context.Background(), begin, "attempt", body)
		}
		return events, result, err
	}

	t.Run("transient failures run again in fresh transactions", func(t *testing.T) {
		t.Parallel()
		retrier := &transactionRetrier{policy: policy}
		events, result, err := run(t, retrier, false, []error{deadlock, serialization}, nil)
		require.NoError(t, err)
		require.Equal(t, "done", result)
		require.Equal(t, []string{"begin", "body", "rollback", "begin", "body", "rollback", "begin", "body", "commit", "rollback"}, events)
		require.Equal(t, uint64(2), retrier.retried.Load())
		require.Zero(t, retrier.exhausted.Load())
	})
	t.Run("the last attempt's failure is returned", func(t *testing.T) {
		t.Parallel()
		retrier := &transactionRetrier{policy: policy}
		events, _, err := run(t, retrier, false, []error{deadlock, deadlock, deadlock}, nil)
		require.ErrorIs(t, err, deadlock)
		require.Len(t, events, 9, "three attempts, then no fourth")
		require.Equal(t, uint64(2), retrier.retried.Load())
		require.Equal(t, uint64(1), retrier.exhausted.Load())
	})
	t.Run("a transient commit failure runs again", func(t *testing.T) {
		t.Parallel()
		retrier := &transactionRetrier{policy: TransactionRetry{Attempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond}}
		events, _, err := run(t, retrier, false, nil, serialization)
		require.ErrorIs(t, err, serialization)
		require.Equal(t, "commit attempt: "+serialization.Error(), err.Error())
		require.Equal(t, []string{"begin", "body", "commit", "rollback", "begin", "body", "commit", "rollback"}, events)
	})
	for name, failure := range map[string]error{
		"a unique violation":   fmt.Errorf("refused: %w", &pq.Error{Code: "23505"}),
		"an ordinary failure":  errors.New("connection reset"),
		"a translated failure": errors.Join(store.NewErrConflict("attempt", "lock", nil), deadlock),
	} {
		t.Run(name+" runs once", func(t *testing.T) {
			t.Parallel()
			retrier := &transactionRetrier{policy: policy}
			events, _, err := run(t, retrier, false, []error{failure}, nil)
			require.ErrorIs(t, err, failure)
			require.Equal(t, []string{"begin", "body", "rollback"}, events)
			require.Zero(t, retrier.retried.Load())
		})
	}
	t.Run("a body marked once runs once", func(t *testing.T) {
		t.Parallel()
		retrier := &transactionRetrier{policy: policy}
		events, _, err := run(t, retrier, true, []error{deadlock}, nil)
		require.ErrorIs(t, err, deadlock)
		require.Equal(t, []string{"begin", "body", "rollback"}, events)
	})
	t.Run("the zero policy runs once", func(t *testing.T) {
		t.Parallel()
		events, _, err := run(t, &transactionRetrier{}, false, []error{deadlock}, nil)
		require.ErrorIs(t, err, deadlock)
		require.Equal(t, []string{"begin", "body", "rollback"}, events)
	})
	t.Run("a canceled context ends the backoff", func(t *testing.T) {
		t.Parallel()
		retrier := &transactionRetrier{policy: TransactionRetry{Attempts: 3, InitialBackoff: time.Hour, MaxBackoff: time.Hour}}
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		begin := func(context.Context) (*transactionTestTx, error) {
			var events []string
			return &transactionTestTx{events: &events, retry: retrier}, nil
		}
		_, err := runSQLTransaction(ctx, begin, "attempt", func(context.Context, *transactionTestTx) (string, error) {
			calls++
			cancel()
			return "", deadlock
		})
		require.ErrorIs(t, err, context.Canceled, "a caller that went away")
		require.False(t, IsTransientError(err), "a canceled transaction reads as a deadlock")
		require.Equal(t, 1, calls)
	})
}

type transactionTestContextKey struct{}

func transactionTestBegin(tx *transactionTestTx, events *[]string) func(context.Context) (*transactionTestTx, error) {
	return func(context.Context) (*transactionTestTx, error) {
		*events = append(*events, "begin")
		return tx, nil
	}
}

type transactionTestTx struct {
	events      *[]string
	commitErr   error
	rollbackErr error
	retry       *transactionRetrier
}

func (t *transactionTestTx) retrier() *transactionRetrier { return t.retry }

func (t *transactionTestTx) Commit() error {
	*t.events = append(*t.events, "commit")
	return t.commitErr
}

func (t *transactionTestTx) Rollback() error {
	*t.events = append(*t.events, "rollback")
	return t.rollbackErr
}

func TestRehearsedRetryRunsEveryBodyTwiceAndCommitsOnce(t *testing.T) {
	t.Parallel()

	retrier := &transactionRetrier{policy: TransactionRetry{Attempts: 2, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond}, rehearse: true}
	run := func(once bool) []string {
		var events []string
		begin := func(context.Context) (*transactionTestTx, error) {
			events = append(events, "begin")
			return &transactionTestTx{events: &events, retry: retrier}, nil
		}
		body := func(context.Context, *transactionTestTx) (string, error) {
			events = append(events, "body")
			return "done", nil
		}
		var result string
		var err error
		if once {
			result, err = runSQLTransactionOnce(context.Background(), begin, "attempt", body)
		} else {
			result, err = runSQLTransaction(context.Background(), begin, "attempt", body)
		}
		require.NoError(t, err)
		require.Equal(t, "done", result)
		return events
	}

	require.Equal(t, []string{"begin", "body", "rollback", "begin", "body", "commit", "rollback"}, run(false),
		"the first attempt runs its whole body, then rolls back before commit")
	require.Equal(t, []string{"begin", "body", "commit", "rollback"}, run(true),
		"a body that must run once is not rehearsed")

	var attempts int
	_, err := runSQLTransaction(context.Background(), func(context.Context) (*transactionTestTx, error) {
		var events []string
		return &transactionTestTx{events: &events, retry: retrier}, nil
	}, "attempt", func(context.Context, *transactionTestTx) (string, error) {
		attempts++
		return "", &pq.Error{Code: postgresDeadlockDetected}
	})
	require.Error(t, err)
	require.Equal(t, 1, attempts, "a real deadlock is not retried while rehearsing")
}
