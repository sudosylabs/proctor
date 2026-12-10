// ---------------------------------------------------------------------------------------------
// Copyright (c) 2026 Sudosy Labs. All rights reserved.
// Licensed under the GNU Affero General Public License, version 3 only.
// See LICENSE in the server module root for license information.
// SPDX-License-Identifier: AGPL-3.0-only
// ---------------------------------------------------------------------------------------------

package safemarkdown

import (
	"strings"
	"testing"
)

func TestSanitizeKeepsDestinationPunctuationInTheURL(t *testing.T) {
	input := "[guide](https://example.test/&#41;notes&#40;1&#41;?a=1&amp;b=2)"
	want := "[guide](https://example.test/%29notes%281%29?a=1&amp;b=2)"
	if got := Sanitize(input); got != want {
		t.Fatalf("Sanitize() = %q, want %q", got, want)
	}
}

func TestSanitizeNeutralizesReferencesAndKeepsTrailingText(t *testing.T) {
	for _, definition := range []string{
		"> [guide]: https://example.test/",
		"- [guide]: https://example.test/",
		"> [study\n> guide]: https://example.test/",
	} {
		got := Sanitize(definition + "\n\n[guide] [study guide] [guide][]")
		if !strings.Contains(got, `\[guide]`) || !strings.Contains(got, `\[study guide]`) {
			t.Fatalf("shortcut labels remain active: %q", got)
		}
	}
	if got := Sanitize("Name <!-- unfinished comment\nKeep this line."); !strings.Contains(got, "Keep this line.") {
		t.Fatalf("trailing text was removed: %q", got)
	}
}

func FuzzSanitizeIdempotent(f *testing.F) {
	for _, input := range []string{
		"**notes** [guide](https://example.test/a&amp;b)",
		"> [label]: /guide\n\n[label]",
		"draft <!-- unfinished",
		"`a [code] sample`",
	} {
		f.Add(input)
	}
	f.Fuzz(func(t *testing.T, input string) {
		first := Sanitize(input)
		if second := Sanitize(first); first != second {
			t.Fatalf("sanitizing twice changed the result: %q -> %q", first, second)
		}
	})
}
