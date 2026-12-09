// Copyright 2019 CUE Authors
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

package literal

import (
	"fmt"
	"testing"
)

func TestUnquote(t *testing.T) {
	testCases := []struct {
		in, out string
		err     error
	}{
		{``, "", errSyntax},
		{`"Hello"`, "Hello", nil},
		// Carriage returns are discarded from the string value.
		{"\"\r\"", "", nil},
		{"\"a\rb\"", "ab", nil},
		{"'a\rb'", "ab", nil},
		{"\"a\rb\\n\"", "ab\n", nil},
		{"#\"a\rb\"#", "ab", nil},
		{`'Hello'`, "Hello", nil},
		{`'Hellø'`, "Hellø", nil},
		{`"""` + "\n\t\tHello\n\t\t" + `"""`, "Hello", nil},
		{`"""` + "\r\n\tHello\r\n\n\t" + `"""`, "Hello\n", nil},
		{"'''\n\t\tHello\n\t\t'''", "Hello", nil},
		{`"""` + "\n\tHello \\\n\tworld\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\r\n\tHello \\\r\n\tworld\r\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\none \\\ntwo \\\nthree\n" + `"""`, "one two three", nil},
		{`"""` + "\nHello\\\n" + `"""`, "", errEscapedLastNewline},
		{`"""` + "\n\tHello\\\n\t" + `"""`, "", errEscapedLastNewline},
		{`"""` + "\r\n\tHello\\\r\n\t" + `"""`, "", errEscapedLastNewline},
		// Spaces and tabs between the backslash and the line terminator are
		// left out with the line terminator and the next line's indentation.
		{`"""` + "\n\tHello \\ \n\tworld\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\n\tHello \\  \n\tworld\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\n\tHello \\\t\n\tworld\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\n\tHello \\ \t\n\tworld\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\r\n\tHello \\ \r\n\tworld\r\n\t" + `"""`, "Hello world", nil},
		{`"""` + "\r\n\tHello \\\t \r\n\tworld\r\n\t" + `"""`, "Hello world", nil},
		{"'''\n\tHello \\ \n\tworld\n\t'''", "Hello world", nil},
		{`#"""` + "\n\tHello \\# \n\tworld\n\t" + `"""#`, "Hello world", nil},
		{`"""` + "\n\tHello \\ \n\n\tworld\n\t" + `"""`, "Hello \nworld", nil},
		{`"""` + "\n\tHello\\ \n\t" + `"""`, "", errEscapedLastNewline},
		{`"""` + "\r\n\tHello\\\t\r\n\t" + `"""`, "", errEscapedLastNewline},
		// They are not an escape when anything else follows them, and an
		// escaped backslash followed by spaces keeps both.
		{`"""` + "\n\tHello \\ world\n\t" + `"""`, "", errSyntax},
		{`"""` + "\n\tHello \\ \rworld\n\t" + `"""`, "", errSyntax},
		{`"Hello \ "`, "", errSyntax},
		{`'Hello \	'`, "", errSyntax},
		{`"""` + "\n\tHello \\\\  \n\tworld\n\t" + `"""`, "Hello \\  \nworld", nil},
		// In a raw string, a backslash without the #s is text.
		{`#"""` + "\n\tHello \\ \n\tworld\n\t" + `"""#`, "Hello \\ \nworld", nil},
		{"'''\n\t\tHello\n\n\t\t'''", "Hello\n", nil},
		{"'''\n\n\t\tHello\n\t\t'''", "\nHello", nil},
		{"'''\n\n\n\n\t\t'''", "\n\n", nil},
		{"'''\n\t\t'''", "", nil},
		{`"""` + "\n\raaa\n\rbbb\n\r" + `"""`, "aaa\nbbb", nil},
		// A carriage return that is not part of a CRLF pair is not a line
		// break in the middle of a line either.
		{`"""` + "\n\ta\rb\n\t" + `"""`, "ab", nil},
		// Three quotes in the middle or at the end of a line are text for
		// a literal on its own, which has no language version; from v0.19.0
		// the parser rejects them in a file.
		{`"""` + "\n\ta \"\"\" b\n\t" + `"""`, `a """ b`, nil},
		{`"""` + "\n\ta \"\"\"\n\t" + `"""`, `a """`, nil},
		{`#"""` + "\n\ta \"\"\"# b\n\t" + `"""#`, `a """# b`, nil},
		{"'''\n\ta ''' b\n\t'''", "a ''' b", nil},
		{`'\a\b\f\n\r\t\v\'\\\/'`, "\a\b\f\n\r\t\v'\\/", nil},
		{`"\a\b\f\n\r\t\v\"\\\/"`, "\a\b\f\n\r\t\v\"\\/", nil},
		{`#"The sequence "\U0001F604" renders as \#U0001F604."#`,
			`The sequence "\U0001F604" renders as 😄.`,
			nil},
		{`"  \U00010FfF"`, "  \U00010fff", nil},
		{`"\u0061 "`, "a ", nil},
		{`'\x61\x55'`, "\x61\x55", nil},
		{`'\061\055'`, "\061\055", nil},
		{`'\377 '`, "\377 ", nil},
		{"'e\u0300\\n'", "e\u0300\n", nil},
		{`'\06\055'`, "", errSyntax},
		{`'\0'`, "", errSyntax},
		{`"\06\055"`, "", errSyntax},    // too short
		{`'\777 '`, "", errSyntax},      // overflow
		{`'\U012301'`, "", errSyntax},   // too short
		{`'\U0123012G'`, "", errSyntax}, // invalid digit G
		{`"\x04"`, "", errSyntax},       // not allowed in strings
		{`'\U01230123'`, "", errSyntax}, // too large

		// Surrogate pairs
		{`"\uD834\uDD1E"`, "𝄞", nil},
		{`"\uDD1E\uD834"`, "", errSurrogate},
		{`"\uD834\uD834"`, "", errSurrogate},

		// Literal NUL bytes in the source are rejected, matching the scanner.
		{"\"\x00\"", "", errSyntax},
		{"'\x00'", "", errSyntax},

		// Invalid UTF-8 bytes in the source are rejected, matching the scanner.
		{"\"\xb0\"", "", errInvalidUTF8},
		{"'\xb0'", "", errInvalidUTF8},
		{"\"\xff\"", "", errInvalidUTF8},

		{`"\\"`, "\\", nil},
		// The escapes are JSON's, with fixed-width Unicode escapes; the
		// variable-width form and \0 are not escapes, and neither is \' in
		// a double-quoted string.
		{`"\u00e9"`, "é", nil},
		{`"\u{e9}"`, "", errSyntax},
		{`"\0"`, "", errSyntax},
		{`"\'"`, "", errSyntax},
		{`"\q"`, "", errSyntax},
		{"'\n'", "", errSyntax},
		{"'---\n---'", "", errSyntax},
		{"'''\r'''", "", errMissingOpeningNewline},

		{`#"Hello"#`, "Hello", nil},
		{`#"Hello\v"#`, "Hello\\v", nil},
		{`#"Hello\#v\r"#`, "Hello\v\\r", nil},
		{`##"Hello\##v\r"##`, "Hello\v\\r", nil},
		{`##"Hello\##v"##`, "Hello\v", nil},
		{"#'''\n\t\tHello\\#v\n\t\t'''#", "Hello\v", nil},
		{"##'''\n\t\tHello\\#v\n\t\t'''##", "Hello\\#v", nil},
		{`#"""` + "\n\t\t\\#r\n\t\t" + `"""#`, "\r", nil},
		{`#""#`, "", nil},
		{`#"""#`, `"`, nil},
		{`##"""##`, `"`, nil},
		{`###"""###`, `"`, nil},
		{`#" ""#`, ` "`, nil},
		{`#" """#`, ` ""`, nil},
		{`##" """# "##`, ` """# `, nil},
		{`#"This is a "dog""#`, `This is a "dog"`, nil},
		{"#\"\"\"\n\"\n\"\"\"#", `"`, nil},
		{"#\"\"\"\n\"\"\"\n\"\"\"#", `"""`, nil},
		{"\"\"\"\n0\"\"\"\n\"\"\"", `0"""`, nil},
		{"'''\n0'''\n'''", `0'''`, nil},
		// Closing delimiter at line start followed by more content.
		{"\"\"\"\n\t\"\"\"0\n\t\"\"\"", ``, errSyntax},
		{"'''\n\t'''0\n\t'''", ``, errSyntax},
		{"#\"\"\"\n\na\n\n\"\"\"#", "\na\n", nil},
		// Gobble extra \r
		{"#\"\"\"\n\ra\n\r\"\"\"#", `a`, nil},
		{"#\"\"\"\n\r\n\ra\n\r\n\r\"\"\"#", "\na\n", nil},
		// Make sure this works for Windows.
		{"#\"\"\"\r\n\r\na\r\n\r\n\"\"\"#", "\na\n", nil},
		{"#\"\"\"\r\n \r\n a\r\n \r\n \"\"\"#", "\na\n", nil},
		{"#\"\"\"\r\na\r\n\"\"\"#", `a`, nil},
		{"#\"\"\"\r\n\ra\r\n\r\"\"\"#", `a`, nil},
		// A first line that holds only its CRLF terminator is blank, also
		// in an indented literal.
		{`"""` + "\r\n\r\n\tHello\r\n\t" + `"""`, "\nHello", nil},
		{"'''\r\n\r\n\r\n\tHello\r\n\r\n\tworld\r\n\r\n\t'''", "\n\nHello\n\nworld\n", nil},
		{"'''\r\n \r\n\t'''", "", invalidWhitespaceError("\t", " ")},
		{`####"   \"####`, `   \`, nil},

		{"```", "", errSyntax},
		{"Hello", "", errSyntax},
		{`"Hello`, "", errUnmatchedQuote},
		{`"""Hello"""`, "", errMissingOpeningNewline},
		{`"""` + "Hello\n" + `"""`, "", errMissingOpeningNewline},
		{`"""` + "\nHello" + `"""`, "", errMissingClosingNewline},
		{"'''\n  Hello\n   '''", "", invalidWhitespaceError("   ", "  ")},
		{"'''\n   a\n  b\n   '''", "", invalidWhitespaceError("   ", "  ")},
		// Tabs expected, spaces found (issue #4278).
		{`"""` + "\n\t\tHello World\n    " + `"""`, "", invalidWhitespaceError("    ", "\t\t")},
		// Spaces expected, tabs found.
		{"'''\n    Hello\n\t\t'''", "", invalidWhitespaceError("\t\t", "    ")},
		{"'''Hello\n'''", "", errMissingOpeningNewline},
		{"'''\nHello'''", "", errMissingClosingNewline},
		{`"Hello""`, "", errSyntax},
		{`#"Hello"`, "", errUnmatchedQuote},
		{`#"Hello'#`, "", errUnmatchedQuote},
		{`#""" """#`, "", errMissingOpeningNewline},
		{`"""` + "\r\n\tHello \\\r", "", errUnmatchedQuote},
	}
	for i, tc := range testCases {
		t.Run(fmt.Sprintf("%d/%s", i, tc.in), func(t *testing.T) {
			if got, err := Unquote(tc.in); fmt.Sprint(err) != fmt.Sprint(tc.err) {
				t.Errorf("error: got %#v; want %#v", err, tc.err)
			} else if got != tc.out {
				t.Errorf("value: got %q; want %q", got, tc.out)
			}
		})
	}
}

func TestInterpolation(t *testing.T) {
	testCases := []struct {
		quotes string
		in     string
		out    string
		err    error
	}{
		{`""`, `foo\(`, "foo", nil},
		{`"""` + "\n" + `"""`, `foo`, "", errUnmatchedQuote},
		{`#""#`, `foo\#(`, "foo", nil},
		{`#""#`, `foo\(`, "", errUnmatchedQuote},
		{`""`, `foo\(bar`, "", errSyntax},
		{`""`, ``, "", errUnmatchedQuote},
		{`#""#`, `"`, "", errUnmatchedQuote},
		{`#""#`, `\`, "", errUnmatchedQuote},
		{`##""##`, `\'`, "", errUnmatchedQuote},
		// A high surrogate escape with no low surrogate after it.
		{`""`, `\uD800`, "", errSurrogate},
	}
	for i, tc := range testCases {
		t.Run(fmt.Sprintf("%d/%s/%s", i, tc.quotes, tc.in), func(t *testing.T) {
			info, _, _, _ := ParseQuotes(tc.quotes, tc.quotes)
			if got, err := info.Unquote(tc.in); err != tc.err {
				t.Errorf("error: got %q; want %q", err, tc.err)
			} else if got != tc.out {
				t.Errorf("value: got %q; want %q", got, tc.out)
			}
		})
	}
}

func TestParseQuotes(t *testing.T) {
	testCases := []struct {
		in     string
		nStart int
	}{
		// The opening quotes and line terminator, then the indentation of
		// the first line, unless that line is blank.
		{`"""` + "\n\tHello\n\t" + `"""`, 5},
		{`"""` + "\r\n\tHello\r\n\t" + `"""`, 6},
		{`"""` + "\n\n\tHello\n\t" + `"""`, 4},
		{`"""` + "\r\n\r\n\tHello\r\n\t" + `"""`, 5},
		{`#'''` + "\r\n\r\n\tHello\r\n\t" + `'''#`, 6},
	}
	for i, tc := range testCases {
		t.Run(fmt.Sprintf("%d/%s", i, tc.in), func(t *testing.T) {
			_, nStart, _, err := ParseQuotes(tc.in, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if nStart != tc.nStart {
				t.Errorf("nStart: got %d; want %d", nStart, tc.nStart)
			}
		})
	}
}

func TestIsDouble(t *testing.T) {
	testCases := []struct {
		quotes string
		double bool
	}{
		{`""`, true},
		{`"""` + "\n" + `"""`, true},
		{`#""#`, true},
		{`''`, false},
		{`'''` + "\n" + `'''`, false},
		{`#''#`, false},
	}
	for i, tc := range testCases {
		t.Run(fmt.Sprintf("%d/%s", i, tc.quotes), func(t *testing.T) {
			info, _, _, err := ParseQuotes(tc.quotes, tc.quotes)
			if err != nil {
				t.Fatal(err)
			}
			if got := info.IsDouble(); got != tc.double {
				t.Errorf("got %v; want %v", got, tc.double)
			}
		})
	}
}
