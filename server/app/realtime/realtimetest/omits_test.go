// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package realtimetest

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sudosylabs/proctor/server/app/realtime"
)

// fatalRecorder keeps a failed check from stopping the test that exercises it.
type fatalRecorder struct {
	testing.TB
	failure string
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	if r.failure == "" {
		r.failure = fmt.Sprintf(format, args...)
	}
}

func omits(t *testing.T, data string, forbidden ...string) string {
	t.Helper()
	recorder := &fatalRecorder{TB: t}
	RequireEventDataOmits(recorder, []Call{{Event: realtime.Event{Name: "example", Data: json.RawMessage(data)}}}, forbidden...)
	return recorder.failure
}

func TestRequireEventDataOmitsIgnoresTermsInsideOpaqueIDs(t *testing.T) {
	t.Parallel()
	// A random ID can spell any forbidden word; this one contains "path".
	if failure := omits(t, `{"exam_attempt_id":"18k39g8y43fedqpathc577wgby"}`, "path"); failure != "" {
		t.Fatalf("an opaque ID was treated as a leak: %s", failure)
	}
}

func TestRequireEventDataOmitsFindsKeysValuesAndWholeIDs(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"key":      `{"entry_path":"x"}`,
		"value":    `{"note":"src/path/main.go"}`,
		"nested":   `{"items":[{"name":"a path"}]}`,
		"whole ID": `{"entry_id":"18k39g8y43fedqpathc577wgby"}`,
	} {
		term := "path"
		if name == "whole ID" {
			term = "18k39g8y43fedqpathc577wgby"
		}
		if failure := omits(t, data, term); failure == "" {
			t.Fatalf("%s: %q was not found in %s", name, term, data)
		}
	}
}
