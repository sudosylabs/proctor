// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtimetest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sudosylabs/proctor/server/model"
)

// RequireEventDataOmits fails when a published payload names or carries a
// forbidden term: in an object key, or inside a string value. Opaque IDs are
// random base32, so a term inside one is coincidence; an ID is matched only
// when the term is that whole ID.
func RequireEventDataOmits(t testing.TB, calls []Call, forbidden ...string) {
	t.Helper()
	for _, call := range calls {
		if len(call.Event.Data) == 0 {
			continue
		}
		var payload any
		if err := json.Unmarshal(call.Event.Data, &payload); err != nil {
			t.Fatalf("%s event data is not JSON: %v", call.Event.Name, err)
		}
		for _, term := range forbidden {
			if path, found := findTerm(payload, strings.ToLower(term), "$"); found {
				t.Fatalf("%s event carries %q at %s: %s", call.Event.Name, term, path, call.Event.Data)
			}
		}
	}
}

func findTerm(value any, term, path string) (string, bool) {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			if strings.Contains(strings.ToLower(key), term) {
				return path + "." + key, true
			}
			if found, ok := findTerm(child, term, path+"."+key); ok {
				return found, true
			}
		}
	case []any:
		for _, child := range typed {
			if found, ok := findTerm(child, term, path+"[]"); ok {
				return found, true
			}
		}
	case string:
		lowered := strings.ToLower(typed)
		if model.IsValidOpaqueID(typed) {
			return path, lowered == term
		}
		return path, strings.Contains(lowered, term)
	}
	return "", false
}
