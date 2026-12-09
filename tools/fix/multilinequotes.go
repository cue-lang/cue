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

import "strings"

// quoteRun is a run of adjacent unescaped quotes in the text of a multiline
// string or bytes literal.
type quoteRun struct {
	// Offset is the byte offset of the run's first quote.
	Offset int
	// Len is the number of quotes in the run.
	Len int
}

// multilineDelimiter reports the quote character and the number of #s of the
// opening delimiter of lit, if lit is the source of a multiline string or
// bytes literal, or of the first fragment of an interpolation in one.
func multilineDelimiter(lit string) (quote byte, numHash int, ok bool) {
	s := strings.TrimLeft(lit, "#")
	if len(s) < 3 || (s[0] != '"' && s[0] != '\'') || s[1] != s[0] || s[2] != s[0] {
		return 0, 0, false
	}
	return s[0], len(lit) - len(s), true
}

// multilineQuoteRuns returns the runs of three or more unescaped quotes in
// the text of lit that are directly followed by at least numHash #s, the
// runs that the closing delimiter of the literal would match. lit is the
// source of a multiline string or bytes literal whose quote character is
// quote and that has numHash #s, or of one fragment of such an
// interpolation. Offsets are relative to lit.
//
// The opening and closing delimiters are not text and are skipped when lit
// holds them; a fragment after an interpolation starts with its `)`, and
// one before an interpolation ends with its `\(`. An escape is a backslash
// followed by numHash #s, and the character after it is not counted.
//
// A run at the start of a line, after indentation only, ends the literal
// where it is scanned, so the text of a parsed literal never holds one;
// such a run in lit is reported all the same.
func multilineQuoteRuns(lit string, quote byte, numHash int) []quoteRun {
	hashes := strings.Repeat("#", numHash)
	delim := strings.Repeat(string(quote), 3)
	start, end := 0, len(lit)
	switch {
	case strings.HasPrefix(lit, ")"):
		start = 1
	case strings.HasPrefix(lit, hashes+delim):
		start = numHash + 3
	}
	if closing := delim + hashes; strings.HasSuffix(lit, closing) {
		// The closing delimiter follows a line break and indentation.
		i := len(lit) - len(closing)
		j := len(strings.TrimRight(lit[:i], " \t"))
		if j > start && lit[j-1] == '\n' {
			end = i
		}
	}

	var runs []quoteRun
	for i := start; i < end; {
		switch {
		case lit[i] == '\\' && hasHashes(lit[i+1:end], numHash):
			// Skip the escape and the character it escapes.
			i += 2 + numHash
		case lit[i] == quote:
			n := 1
			for i+n < end && lit[i+n] == quote {
				n++
			}
			if n >= 3 && hasHashes(lit[i+n:end], numHash) {
				runs = append(runs, quoteRun{Offset: i, Len: n})
			}
			i += n
		default:
			i++
		}
	}
	return runs
}

// hasHashes reports whether s starts with n #s.
func hasHashes(s string, n int) bool {
	if len(s) < n {
		return false
	}
	for i := range n {
		if s[i] != '#' {
			return false
		}
	}
	return true
}
