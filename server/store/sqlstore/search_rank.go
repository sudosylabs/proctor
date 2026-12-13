// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package sqlstore

import (
	"strconv"
	"strings"

	sq "github.com/Masterminds/squirrel"

	"github.com/sudosylabs/proctor/server/store"
)

// searchRank ranks one table the same way every search type ranks, over its
// search_text column (see proctor_fold in the baseline schema). Each word is
// folded in SQL by the same function that built search_text, so the query
// and the stored text can never fold differently; a folded word holds only
// letters, digits and spaces, so it needs no LIKE escaping.
type searchRank struct {
	// id is the table's identifier column, which a lookup matches.
	id string
	// text is the table's search_text column.
	text string
	// admit are exact matches that select a row on their own; each must be
	// an indexed equality, such as a username.
	admit []sq.Sqlizer
	// exact are exact matches that only rank a row another condition
	// selected, such as a class code typed without its punctuation.
	exact []sq.Sqlizer
	// labels are the names the whole query may start, best first.
	labels []string
	// fields name what matched, in the order they are tried.
	fields []searchField
}

type searchField struct {
	name   string
	column string
}

// where selects rows containing every word, rows whose text is a close
// spelling of the query, and rows an admitting exact match selects.
func (r searchRank) where(query store.SearchQuery) sq.Sqlizer {
	alternatives := sq.Or{r.allWords(r.text, query, "'%' || proctor_fold(?) || '%'")}
	alternatives = append(alternatives, sq.Expr("proctor_fold(?) <% "+r.text, query.Text))
	return append(alternatives, r.admit...)
}

// columns are the search_tier and search_matched columns of a hit.
func (r searchRank) columns(query store.SearchQuery) []sq.Sqlizer {
	exact := append(sq.Or{}, r.admit...)
	exact = append(exact, r.exact...)
	prefix := sq.Or{}
	for _, label := range r.labels {
		prefix = append(prefix, sq.Expr("proctor_fold("+label+") LIKE proctor_fold(?) || '%'", query.Text))
	}
	wordPrefix := r.allWords("(' ' || "+r.text+")", query, "'% ' || proctor_fold(?) || '%'")
	contains := r.allWords(r.text, query, "'%' || proctor_fold(?) || '%'")

	tier := searchCase([]searchWhen{
		{exact, strconv.Itoa(int(store.SearchTierExact))},
		{prefix, strconv.Itoa(int(store.SearchTierPrefix))},
		{wordPrefix, strconv.Itoa(int(store.SearchTierWordPrefix))},
		{contains, strconv.Itoa(int(store.SearchTierContains))},
	}, strconv.Itoa(int(store.SearchTierSimilar)), "search_tier")

	matched := []searchWhen{}
	for _, field := range r.fields {
		matched = append(matched, searchWhen{
			r.allWords("proctor_fold("+field.column+")", query, "'%' || proctor_fold(?) || '%'"),
			quoteSearchField(field.name),
		})
	}
	return []sq.Sqlizer{tier, searchCase(matched, quoteSearchField(r.fields[0].name), "search_matched")}
}

func (r searchRank) allWords(text string, query store.SearchQuery, pattern string) sq.And {
	all := sq.And{}
	for _, word := range query.Words {
		all = append(all, sq.Expr(text+" LIKE "+pattern, word))
	}
	return all
}

type searchWhen struct {
	condition sq.Sqlizer
	result    string
}

// searchCase renders CASE WHEN ... END AS alias. An empty condition, such
// as a type with no exact identifier, never matches.
func searchCase(whens []searchWhen, otherwise, alias string) sq.Sqlizer {
	sql := strings.Builder{}
	args := []any{}
	sql.WriteString("CASE")
	for _, when := range whens {
		condition, conditionArgs, err := when.condition.ToSql()
		if err != nil {
			return failedSearchSQL{err}
		}
		if condition == "" || condition == "(1=0)" {
			continue
		}
		sql.WriteString(" WHEN " + condition + " THEN " + when.result)
		args = append(args, conditionArgs...)
	}
	sql.WriteString(" ELSE " + otherwise + " END AS " + alias)
	return sq.Expr(sql.String(), args...)
}

// failedSearchSQL carries a rendering error to the statement that uses it.
type failedSearchSQL struct{ err error }

func (f failedSearchSQL) ToSql() (string, []any, error) { return "", nil, f.err } //nolint:revive,staticcheck // squirrel.Sqlizer names it

// quoteSearchField quotes a field name the code itself declares; it never
// carries caller input.
func quoteSearchField(name string) string {
	return "'" + name + "'"
}

// searchHitMatch converts a scanned tier and field.
func searchHitMatch(tier int, matched string) store.SearchMatch {
	return store.SearchMatch{Tier: store.SearchTier(tier), Matched: matched}
}
