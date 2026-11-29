// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import "context"

func getOne[T any](ctx context.Context, db sqlxExecutor, resource, id, query string, args ...any) (T, error) {
	var row T
	err := db.Get(ctx, &row, query, args...)
	return row, translateError(resource, id, err)
}

func list[T any](ctx context.Context, db sqlxExecutor, resource, id, query string, args ...any) ([]T, error) {
	rows := []T{}
	if err := db.Select(ctx, &rows, query, args...); err != nil {
		return nil, translateError(resource, id, err)
	}
	return rows, nil
}

type keysetCursor [2]any

// keysetOrder describes a sort column and its unique tie-breaker. Its SQL
// expressions come from the query, while cursor values are bound parameters.
type keysetOrder struct {
	first, second string
	descending    bool
}

func (o keysetOrder) appendPage(query string, args []any, cursor *keysetCursor, limit int) (string, []any) {
	operator, direction := ">", ""
	if o.descending {
		operator, direction = "<", " DESC"
	}
	if cursor != nil {
		query += ` AND (` + o.first + `, ` + o.second + `) ` + operator + ` (?, ?)`
		args = append(args, cursor[:]...)
	}
	query += ` ORDER BY ` + o.first + direction + `, ` + o.second + direction + ` LIMIT ?`
	return query, append(args, limit)
}

// trimLookahead removes the extra row a query fetched to prove there is
// another page. The caller's cursor still comes from the last returned item.
func trimLookahead[T any](rows []T, limit int) ([]T, bool) {
	return rows[:min(len(rows), limit)], len(rows) > limit
}
