// Copyright 2026 CUE Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package fix

import (
	"testing"

	"github.com/go-quicktest/qt"
)

func TestMultilineQuoteRuns(t *testing.T) {
	const q3 = `"""`
	testCases := []struct {
		name    string
		lit     string
		quote   byte
		numHash int
		want    []quoteRun
	}{{
		name:  "none",
		lit:   q3 + "\n\ta \"\" b\n\t" + q3,
		quote: '"',
	}, {
		name:  "middle of a line",
		lit:   q3 + "\n\ta \"\"\" b\n\t" + q3,
		quote: '"',
		want:  []quoteRun{{Offset: 7, Len: 3}},
	}, {
		name:  "end of a line",
		lit:   q3 + "\n\ta \"\"\"\n\t" + q3,
		quote: '"',
		want:  []quoteRun{{Offset: 7, Len: 3}},
	}, {
		// The scanner ends the literal at such a run, so a parsed literal
		// never holds one; it is reported all the same.
		name:  "start of a line",
		lit:   q3 + "\n\t\"\"\" b\n\t" + q3,
		quote: '"',
		want:  []quoteRun{{Offset: 5, Len: 3}},
	}, {
		name:  "runs of four to seven",
		lit:   q3 + "\n\t\"\"\"\" \"\"\"\"\" \"\"\"\"\"\" \"\"\"\"\"\"\"\n\t" + q3,
		quote: '"',
		want: []quoteRun{
			{Offset: 5, Len: 4},
			{Offset: 10, Len: 5},
			{Offset: 16, Len: 6},
			{Offset: 23, Len: 7},
		},
	}, {
		name:  "several on a line and on several lines",
		lit:   q3 + "\n\ta \"\"\" b \"\"\"\n\tc \"\"\"\n\t" + q3,
		quote: '"',
		want: []quoteRun{
			{Offset: 7, Len: 3},
			{Offset: 13, Len: 3},
			{Offset: 20, Len: 3},
		},
	}, {
		name:  "escaped quotes are not counted",
		lit:   q3 + "\n\ta \\\"\"\" b \"\\\"\" c \"\"\\\" d \\\"\"\"\" e\n\t" + q3,
		quote: '"',
		want:  []quoteRun{{Offset: 30, Len: 3}},
	}, {
		name:  "an escaped backslash does not escape the quote after it",
		lit:   q3 + "\n\ta \\\\\"\"\" b\n\t" + q3,
		quote: '"',
		want:  []quoteRun{{Offset: 9, Len: 3}},
	}, {
		name:  "quotes of the other kind",
		lit:   q3 + "\n\ta ''' b\n\t" + q3,
		quote: '"',
	}, {
		name:  "bytes",
		lit:   "'''\n\ta ''' b \"\"\" c\n\t'''",
		quote: '\'',
		want:  []quoteRun{{Offset: 7, Len: 3}},
	}, {
		name:    "raw without the #s",
		lit:     "#" + q3 + "\n\ta \"\"\" b\n\t" + q3 + "#",
		quote:   '"',
		numHash: 1,
	}, {
		name:    "raw with the #s",
		lit:     "#" + q3 + "\n\ta \"\"\"# b\n\t" + q3 + "#",
		quote:   '"',
		numHash: 1,
		want:    []quoteRun{{Offset: 8, Len: 3}},
	}, {
		name:    "raw with fewer #s",
		lit:     "##" + q3 + "\n\ta \"\"\"# b\n\t" + q3 + "##",
		quote:   '"',
		numHash: 2,
	}, {
		name:    "raw with more #s",
		lit:     "#" + q3 + "\n\ta \"\"\"\"## b\n\t" + q3 + "#",
		quote:   '"',
		numHash: 1,
		want:    []quoteRun{{Offset: 8, Len: 4}},
	}, {
		// In a raw literal, a backslash without the #s is text and does not
		// escape the quote after it; one with them does.
		name:    "raw escapes",
		lit:     "#" + q3 + "\n\ta \\\"\"\"# b \\#\"\"\"# c\n\t" + q3 + "#",
		quote:   '"',
		numHash: 1,
		want:    []quoteRun{{Offset: 9, Len: 3}},
	}, {
		name:  "first fragment of an interpolation",
		lit:   q3 + "\n\ta \"\"\" \\(",
		quote: '"',
		want:  []quoteRun{{Offset: 7, Len: 3}},
	}, {
		name:  "middle fragment of an interpolation",
		lit:   ") \"\"\" b \\(",
		quote: '"',
		want:  []quoteRun{{Offset: 2, Len: 3}},
	}, {
		name:  "quotes right after an interpolation",
		lit:   ")\"\"\"\n\t" + q3,
		quote: '"',
		want:  []quoteRun{{Offset: 1, Len: 3}},
	}, {
		name:  "quotes right before an interpolation",
		lit:   q3 + "\n\ta \"\"\"\\(",
		quote: '"',
		want:  []quoteRun{{Offset: 7, Len: 3}},
	}, {
		name:    "last fragment of a raw interpolation",
		lit:     ") \"\"\"# b\n\t" + q3 + "#",
		quote:   '"',
		numHash: 1,
		want:    []quoteRun{{Offset: 2, Len: 3}},
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := multilineQuoteRuns(tc.lit, tc.quote, tc.numHash)
			qt.Assert(t, qt.DeepEquals(got, tc.want))
		})
	}
}

func TestMultilineDelimiter(t *testing.T) {
	testCases := []struct {
		lit     string
		quote   byte
		numHash int
		ok      bool
	}{
		{lit: "\"\"\"\n\ta\n\t\"\"\"", quote: '"', ok: true},
		{lit: "'''\n\ta\n\t'''", quote: '\'', ok: true},
		{lit: "##\"\"\"\n\ta\n\t\"\"\"##", quote: '"', numHash: 2, ok: true},
		{lit: "\"\"\"\n\ta \\(", quote: '"', ok: true},
		{lit: `"a"`},
		{lit: `""`},
		{lit: `#""#`},
		{lit: `''`},
		{lit: `) a """`},
	}
	for _, tc := range testCases {
		quote, numHash, ok := multilineDelimiter(tc.lit)
		qt.Check(t, qt.Equals(ok, tc.ok), qt.Commentf("%q", tc.lit))
		qt.Check(t, qt.Equals(quote, tc.quote), qt.Commentf("%q", tc.lit))
		qt.Check(t, qt.Equals(numHash, tc.numHash), qt.Commentf("%q", tc.lit))
	}
}
