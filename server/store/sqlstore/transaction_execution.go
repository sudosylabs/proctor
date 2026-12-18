// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"fmt"
	"time"
)

// transactionFinalizer is a transaction executeSQLTransaction can end. Its
// retrier, nil for none, decides whether a transient failure runs the body
// again.
type transactionFinalizer interface {
	Commit() error
	Rollback() error
	retrier() *transactionRetrier
}

type sqlTransactionPolicy[T any] struct {
	beginError  func(error) error
	commit      bool
	commitError func(T, error) error
	// once runs the body a single time whatever the Store's TransactionRetry,
	// for a body with an effect outside its transaction.
	once bool
}

func rawSQLTransactionPolicy[T any](commit bool, commitError func(T, error) error) sqlTransactionPolicy[T] {
	return sqlTransactionPolicy[T]{
		beginError:  func(err error) error { return err },
		commit:      commit,
		commitError: commitError,
	}
}

// runSQLTransaction owns the ordinary transaction lifecycle; operation bodies
// keep their own locks, queries and error translation, and application code
// never receives the transaction. A body may run more than once: see
// TransactionRetry.
func runSQLTransaction[Tx transactionFinalizer, T any](
	ctx context.Context,
	begin func(context.Context) (Tx, error),
	operation string,
	body func(context.Context, Tx) (T, error),
) (T, error) {
	return executeSQLTransaction(ctx, begin, labelledSQLTransactionPolicy[T](operation), body)
}

// runSQLTransactionOnce is runSQLTransaction for a body that must not run
// twice because it has an effect outside its transaction.
func runSQLTransactionOnce[Tx transactionFinalizer, T any](
	ctx context.Context,
	begin func(context.Context) (Tx, error),
	operation string,
	body func(context.Context, Tx) (T, error),
) (T, error) {
	policy := labelledSQLTransactionPolicy[T](operation)
	policy.once = true
	return executeSQLTransaction(ctx, begin, policy, body)
}

func labelledSQLTransactionPolicy[T any](operation string) sqlTransactionPolicy[T] {
	return sqlTransactionPolicy[T]{
		beginError: func(err error) error { return fmt.Errorf("begin %s: %w", operation, err) },
		commit:     true,
		commitError: func(_ T, err error) error {
			return fmt.Errorf("commit %s: %w", operation, err)
		},
	}
}

// executeSQLTransaction is the single transaction lifecycle implementation.
// The policy exists for characterized legacy branches that deliberately expose
// raw errors, branch-specific commit labels, or rollback-only read completion.
// A transient failure of the body or the commit begins a fresh transaction
// while the Store's TransactionRetry allows.
func executeSQLTransaction[Tx transactionFinalizer, T any](
	ctx context.Context,
	begin func(context.Context) (Tx, error),
	policy sqlTransactionPolicy[T],
	body func(context.Context, Tx) (T, error),
) (T, error) {
	var delay time.Duration
	for attempt := 1; ; attempt++ {
		result, retrier, err := attemptSQLTransaction(ctx, begin, policy, body, attempt)
		if err == nil || policy.once {
			return result, err
		}
		if again, final := retrier.again(ctx, attempt, &delay, err); !again {
			return result, final
		}
	}
}

// attemptSQLTransaction runs the body in one transaction, rolled back before
// it returns unless committed.
func attemptSQLTransaction[Tx transactionFinalizer, T any](
	ctx context.Context,
	begin func(context.Context) (Tx, error),
	policy sqlTransactionPolicy[T],
	body func(context.Context, Tx) (T, error),
	attempt int,
) (T, *transactionRetrier, error) {
	var zero T
	tx, err := begin(ctx)
	if err != nil {
		return zero, nil, policy.beginError(err)
	}
	defer func() { _ = tx.Rollback() }()

	result, err := body(ctx, tx)
	if err != nil {
		return zero, tx.retrier(), err
	}
	if retrier := tx.retrier(); retrier != nil && retrier.rehearse && attempt == 1 && !policy.once {
		return zero, retrier, rehearsedDeadlock
	}
	if !policy.commit {
		return result, nil, nil
	}
	if err := tx.Commit(); err != nil {
		return zero, tx.retrier(), policy.commitError(result, err)
	}
	return result, nil, nil
}
