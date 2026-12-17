// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package route

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sudosylabs/proctor/server/app/apperror"
)

type shapeNote struct {
	Text string `json:"text"`
}

type shapeEmbedded struct {
	Source string `json:"source"`
}

type ShapeOptionalEmbedded struct {
	Origin string `json:"origin"`
}

type shapeRequest struct {
	shapeEmbedded
	*ShapeOptionalEmbedded
	Revision int64             `json:"expected_revision"`
	Notes    string            `json:"manager_notes"`
	Label    string            `json:"label,omitempty"`
	Limit    *int              `json:"limit"`
	Title    Optional[string]  `json:"title"`
	Raw      json.RawMessage   `json:"raw"`
	Items    []shapeNote       `json:"items"`
	Lookup   map[string]string `json:"lookup"`
}

func TestDecodeJSONObjectHoldsBodiesToTheirType(t *testing.T) {
	t.Parallel()
	const complete = `{"source":"s","expected_revision":1,"manager_notes":"n","raw":{},"items":[{"text":"a"}],"lookup":{"k":"v"}`
	for _, test := range []struct {
		name string
		body string
		path string // empty when the body is accepted
	}{
		{name: "complete", body: complete + `}`},
		{name: "optional members present", body: complete + `,"label":"l","limit":null,"title":null,"origin":"o"}`},
		{name: "raw member null", body: `{"source":"s","expected_revision":1,"manager_notes":"n","raw":null,"items":[],"lookup":{}}`},
		{name: "required member missing", body: `{"source":"s","expected_revision":1,"raw":{},"items":[],"lookup":{}}`, path: "manager_notes"},
		{name: "promoted member missing", body: `{"expected_revision":1,"manager_notes":"n","raw":{},"items":[],"lookup":{}}`, path: "source"},
		{name: "plain member null", body: complete + `,"label":null}`, path: "label"},
		{name: "slice null", body: `{"source":"s","expected_revision":1,"manager_notes":"n","raw":{},"items":null,"lookup":{}}`, path: "items"},
		{name: "member name in another case", body: complete + `,"Label":"l"}`, path: "Label"},
		{name: "nested member missing", body: `{"source":"s","expected_revision":1,"manager_notes":"n","raw":{},"items":[{}],"lookup":{}}`, path: "items[].text"},
		{name: "map value null", body: `{"source":"s","expected_revision":1,"manager_notes":"n","raw":{},"items":[],"lookup":{"k":null}}`, path: "lookup.k"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var decoded shapeRequest
			err := DecodeJSONObject([]byte(test.body), &decoded)
			if test.path == "" {
				require.NoError(t, err)
				return
			}
			var member *MemberError
			require.ErrorAs(t, err, &member)
			require.Equal(t, test.path, member.Path, "error=%v", err)
			// encoding/json alone accepts every one of these bodies, as
			// zero values, except where it refuses a member's name.
			if test.name != "member name in another case" {
				require.NoError(t, json.Unmarshal([]byte(test.body), new(shapeRequest)), "control: plain decoding accepts the body")
			}
		})
	}
}

func TestDecodeJSONObjectChecksOptionalContents(t *testing.T) {
	t.Parallel()
	var decoded struct {
		Note Optional[shapeNote] `json:"note"`
	}
	err := DecodeJSONObject([]byte(`{"note":{}}`), &decoded)
	var member *MemberError
	require.ErrorAs(t, err, &member)
	require.Equal(t, "note.text", member.Path, "the path names the member from the body down")
	require.Equal(t, "note.text is required", member.Error())
}

func TestDecodeJSONObjectNamesAMemberInsideAnOptionalElement(t *testing.T) {
	t.Parallel()
	var decoded struct {
		Notes []Optional[shapeNote] `json:"notes"`
	}
	err := DecodeJSONObject([]byte(`{"notes":[{"text":"a"},{"text":"b","extra":1}]}`), &decoded)
	var member *MemberError
	require.ErrorAs(t, err, &member)
	require.Equal(t, "notes[].extra", member.Path)
	require.Equal(t, "is not a member", member.Problem)
}

func TestDecodeJSONRefusesANullBody(t *testing.T) {
	t.Parallel()
	var member *MemberError
	require.ErrorAs(t, decodeJSONValue([]byte(`null`), new(shapeNote)), &member)
	require.Equal(t, "request body must not be null", member.Error())
}

func TestInvalidRequestNamesTheMember(t *testing.T) {
	t.Parallel()
	err := InvalidRequest(&MemberError{Path: "manager_notes", Problem: "is required"})
	var appErr *apperror.Error
	require.ErrorAs(t, err, &appErr)
	require.True(t, apperror.Is(err, "request.invalid"))
	require.Equal(t, "manager_notes", appErr.Fields()["field"])
}

// The decoder keeps the last of two members with one name, so a duplicate is
// refused wherever it sits, even inside a value whose type decodes itself.
func TestDecodeJSONObjectRefusesADuplicateInsideAnOwnedValue(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"raw document":  `{"raw":{"a":1,"a":2}}`,
		"optional":      `{"note":{"text":"a","text":"b"}}`,
		"inside a list": `{"raw":[{"a":1},{"b":1,"b":2}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var decoded struct {
				Raw  json.RawMessage     `json:"raw,omitempty"`
				Note Optional[shapeNote] `json:"note"`
			}
			err := DecodeJSONObject([]byte(body), &decoded)
			require.ErrorContains(t, err, "duplicate member")
		})
	}
}

// A list member reports its elements' paths the same way whether or not it
// is wrapped in Optional, so a client matching on the field sees one form.
func TestDecodeJSONObjectNamesListElementsAlikeInsideOptional(t *testing.T) {
	t.Parallel()
	var plain struct {
		Notes []shapeNote `json:"notes"`
	}
	var optional struct {
		Notes Optional[[]shapeNote] `json:"notes"`
	}
	for name, target := range map[string]any{"plain": &plain, "optional": &optional} {
		var member *MemberError
		require.ErrorAs(t, DecodeJSONObject([]byte(`{"notes":[{}]}`), target), &member, name)
		require.Equal(t, "notes[].text", member.Path, name)
	}
}
