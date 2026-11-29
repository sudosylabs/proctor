// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"context"
	"strings"
)

func getOne[T any](ctx context.Context, db interface {
	Get(context.Context, any, string, ...any) error
}, resource, id, query string, args ...any) (T, error) {
	var row T
	err := db.Get(ctx, &row, query, args...)
	return row, translateError(resource, id, err)
}

func list[T any](ctx context.Context, db interface {
	Select(context.Context, any, string, ...any) error
}, resource, id, query string, args ...any) ([]T, error) {
	rows := []T{}
	if err := db.Select(ctx, &rows, query, args...); err != nil {
		return nil, translateError(resource, id, err)
	}
	return rows, nil
}

func getOneBuilder[T any](ctx context.Context, db interface {
	GetBuilder(context.Context, any, builder) error
}, resource, id string, query builder) (T, error) {
	var row T
	err := db.GetBuilder(ctx, &row, query)
	return row, translateError(resource, id, err)
}

func listBuilder[T any](ctx context.Context, db interface {
	SelectBuilder(context.Context, any, builder) error
}, resource, id string, query builder) ([]T, error) {
	rows := []T{}
	if err := db.SelectBuilder(ctx, &rows, query); err != nil {
		return nil, translateError(resource, id, err)
	}
	return rows, nil
}

type keysetCursor []any

// keysetOrder describes up to three equal-direction SQL order terms ending in
// a unique tie-breaker. Columns and the optional cast come from the query.
type keysetOrder struct {
	first, second, third string
	secondCast           string
	descending           bool
}

func (o keysetOrder) columns() []string {
	columns := []string{o.first}
	if o.second != "" {
		columns = append(columns, o.second)
	}
	if o.third != "" {
		columns = append(columns, o.third)
	}
	return columns
}

func (o keysetOrder) predicate() string {
	operator := " > "
	if o.descending {
		operator = " < "
	}
	columns := o.columns()
	if len(columns) == 1 {
		return o.first + operator + "?"
	}
	params := []string{"?", "?"}
	if o.secondCast != "" {
		params[1] += "::" + o.secondCast
	}
	if len(columns) == 3 {
		params = append(params, "?")
	}
	return "(" + strings.Join(columns, ", ") + ")" + operator + "(" + strings.Join(params, ", ") + ")"
}

func (o keysetOrder) orderColumns() []string {
	columns := o.columns()
	if o.descending {
		for index := range columns {
			columns[index] += " DESC"
		}
	}
	return columns
}

func (o keysetOrder) appendPage(query string, args []any, cursor *keysetCursor, limit int) (string, []any) {
	if cursor != nil {
		query += " AND " + o.predicate()
		args = append(args, (*cursor)...)
	}
	query += " ORDER BY " + strings.Join(o.orderColumns(), ", ") + " LIMIT ?"
	return query, append(args, limit)
}

// lookaheadLimit asks for the one extra row used to detect another page.
func lookaheadLimit(limit int) int { return limit + 1 }

// trimLookahead removes the extra row a query fetched to prove there is
// another page. The caller's cursor still comes from the last returned item.
func trimLookahead[T any](rows []T, limit int) ([]T, bool) {
	return rows[:min(len(rows), limit)], len(rows) > limit
}
