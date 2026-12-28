// Copyright 2020 CUE Authors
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
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
)

func TestQuote(t *testing.T) {
	testCases := []struct {
		form  Form
		in    string
		out   string
		lossy bool
	}{
		{form: String, in: "\x00", out: `"\u0000"`},
		{form: String, in: "abc\xffdef", out: `"abc�def"`, lossy: true},
		{form: Bytes, in: "abc\xffdef", out: `'abc\xffdef'`},
		{form: String.WithASCIIOnly(),
			in: "abc\xffdef", out: `"abc\ufffddef"`, lossy: true},
		{form: String, in: "\a\b\f\r\n\t\v", out: `"\a\b\f\r\n\t\v"`},
		{form: String, in: "\"", out: `"\""`},
		{form: String, in: "\\", out: `"\\"`},
		{form: String, in: "\u263a", out: `"☺"`},
		{form: String, in: "\U0010ffff", out: `"\U0010ffff"`},
		{form: String, in: "\x04", out: `"\u0004"`},
		{form: Bytes, in: "\x04", out: `'\x04'`},
		// Strings do not allow \x escapes.
		{form: String, in: "\x7f", out: `"\u007f"`},
		{form: Bytes, in: "\x7f", out: `'\x7f'`},
		{form: String.WithASCIIOnly(), in: "\u263a", out: `"\u263a"`},
		{form: String.WithGraphicOnly(), in: "\u263a", out: `"☺"`},
		{
			form: String.WithASCIIOnly(),
			in:   "!\u00a0!\u2000!\u3000!",
			out:  `"!\u00a0!\u2000!\u3000!"`,
		},
		{form: String, in: "a\nb", out: `"a\nb"`},
		{form: String.WithTabIndent(3), in: "a\nb", out: `"""
			a
			b
			"""`},
		{form: String.WithTabIndent(3), in: "a", out: `"""
			a
			"""`},
		{form: String.WithTabIndent(3), in: "a\n", out: `"""
			a

			"""`},
		{form: String.WithTabIndent(3), in: "", out: `"""
			"""`},
		{form: String.WithTabIndent(3), in: "\n", out: `"""


			"""`},
		{form: String.WithTabIndent(3), in: "\n\n", out: `"""



			"""`},
		{form: String.WithOptionalTabIndent(3), in: "a", out: `"a"`},
		{form: String.WithOptionalTabIndent(3), in: "a\n", out: `"""
			a

			"""`},

		// Issue #124
		{form: String.WithOptionalHashes(), in: `plain`, out: `"plain"`},
		{form: String.WithOptionalHashes(), in: `printf "%s" $FOO`, out: `#"printf "%s" $FOO"#`},
		{form: String.WithOptionalHashes(), in: `C:\foo\bar`, out: `#"C:\foo\bar"#`},
		{form: String.WithOptionalHashes(), in: `"`, out: `#"""#`},
		{form: String.WithOptionalHashes(), in: `\`, out: `#"\"#`},
		{form: String.WithOptionalHashes(), in: `x "# y`, out: `##"x "# y"##`},
		{form: String.WithOptionalHashes(), in: `x \# y`, out: `##"x \# y"##`},
		{form: String.WithOptionalHashes(), in: `x \## y`, out: `###"x \## y"###`},
		{form: String.WithOptionalHashes(), in: `x""`, out: `#"x"""#`},
		// A leading "" would open a multi-line string such as #""".
		{form: String.WithOptionalHashes(), in: `""`, out: `"\"\""`},
		{form: String.WithOptionalHashes(), in: `""x`, out: `"\"\"x"`},
		{form: String.WithOptionalHashes(), in: `"""x`, out: `"\"\"\"x"`},
		// Fall back to regular quoting when escapes are needed anyway.
		{form: String.WithOptionalHashes(), in: "a \"b\"\tc", out: `"a \"b\"\tc"`},
		{form: String.WithOptionalHashes(), in: "say \"hi\"\nbye", out: `"say \"hi\"\nbye"`},
		{form: String.WithOptionalHashes(), in: "a\xff\"b", out: `"a�\"b"`, lossy: true},
		{form: String.WithOptionalTabIndent(3).WithOptionalHashes(), in: "say \"hi\"\nbye", out: `"""
			say "hi"
			bye
			"""`},
		{form: Bytes.WithOptionalHashes(), in: `a'b`, out: `#'a'b'#`},
		{form: Bytes.WithOptionalHashes(), in: "a\xff'b", out: `'a\xff\'b'`},
		{form: Bytes.WithOptionalHashes(), in: `''x`, out: `'\'\'x'`},

		// Issue #541
		{form: String.WithTabIndent(3), in: "foo\n\"bar\"", out: `"""
			foo
			"bar"
			"""`},
		{form: String.WithTabIndent(3), in: "foo\n\"\"\"bar\"", out: `#"""
			foo
			"""bar"
			"""#`},
		{form: String.WithTabIndent(3), in: "foo\n\"\"\"\"\"###bar\"", out: `####"""
			foo
			"""""###bar"
			"""####`},
		// The longest run of #s after any triple quote decides, even if the
		// string ends in a triple quote.
		{form: String.WithTabIndent(3), in: "a\"\"\"#b\"\"\"\"##c\"\"\"", out: `###"""
			a"""#b""""##c"""
			"""###`},
		{form: String.WithTabIndent(3), in: "\"\"\"", out: `#"""
			"""
			"""#`},
		// Neither single quotes nor #s after fewer quotes count.
		{form: String.WithTabIndent(3), in: "'''#\"\"##", out: `"""
			'''#""##
			"""`},
		{form: String.WithTabIndent(3), in: "foo\n\"\"\"\r\f\\", out: `#"""
			foo
			"""\#r\#f\#\
			"""#`},
		{form: Bytes.WithTabIndent(3), in: "foo'''\nhello", out: `#'''
			foo'''
			hello
			'''#`},
		{form: Bytes.WithTabIndent(3), in: "foo\n'''\r\f\\", out: `#'''
			foo
			'''\#r\#f\#\
			'''#`},
		{form: Bytes.WithTabIndent(3), in: "a\xc5a", out: `'''
			a\xc5a
			'''`},
		{form: Bytes.WithTabIndent(3), in: "a\xc5'''a", out: `#'''
			a\#xc5'''a
			'''#`},
	}
	for _, tc := range testCases {
		t.Run(fmt.Sprintf("%q", tc.in), func(t *testing.T) {
			got := tc.form.Quote(tc.in)
			qt.Assert(t, qt.Equals(got, tc.out), qt.Commentf("Quote"))

			got = string(tc.form.Append(nil, tc.in))
			qt.Assert(t, qt.Equals(got, tc.out), qt.Commentf("Append"))

			str, err := Unquote(got)
			if err != nil {
				t.Errorf("Roundtrip error: %v", err)
			}

			if !tc.lossy {
				qt.Assert(t, qt.Equals(str, tc.in), qt.Commentf("Roundtrip"))
			}
		})
	}
}

func TestAppendEscaped(t *testing.T) {
	testCases := []struct {
		form Form
		in   string
		out  string
	}{
		{String, "a", "a"},
		{String, "", ""},
		{String.WithTabIndent(2), "", ""},
		{String.WithTabIndent(2), "\n", "\n"},
		{String.WithTabIndent(2), "a\n", "a\n"},
		{String.WithTabIndent(2), "a\nb", "a\n\t\tb"},

		// In a multiline form, the first quote of each group of three in a
		// run of quotes is escaped, counting the groups from the end of the
		// run, so that the text holds no three quotes in a row.
		{String.WithTabIndent(0), `a "" b`, `a "" b`},
		{String.WithTabIndent(0), `a """ b`, `a \""" b`},
		{String.WithTabIndent(0), `a """" b`, `a "\""" b`},
		{String.WithTabIndent(0), `a """"" b`, `a ""\""" b`},
		{String.WithTabIndent(0), `a """""" b`, `a \"""\""" b`},
		{String.WithTabIndent(0), `a """"""" b`, `a "\"""\""" b`},
		{String.WithTabIndent(0), `""" b`, `\""" b`},
		{String.WithTabIndent(0), `a """`, `a \"""`},
		{String.WithTabIndent(0), `"""`, `\"""`},
		{String.WithTabIndent(0), `a \""" b`, `a \\\""" b`},
		{String.WithTabIndent(1), "a\n\"\"\" b\nc \"\"\"", "a\n\t\\\"\"\" b\n\tc \\\"\"\""},
		{String.WithTabIndent(0), `a ''' b`, `a ''' b`},
		{Bytes.WithTabIndent(0), `a ''' b`, `a \''' b`},
		{Bytes.WithTabIndent(0), `a ''''' b`, `a ''\''' b`},
		{Bytes.WithTabIndent(0), `a """ b`, `a """ b`},
		// With #s, only a run followed by at least as many #s is escaped.
		{hashed(String.WithTabIndent(0), 1), `a """ b`, `a """ b`},
		{hashed(String.WithTabIndent(0), 1), `a """# b`, `a \#"""# b`},
		{hashed(String.WithTabIndent(0), 1), `a """"# b`, `a "\#"""# b`},
		{hashed(String.WithTabIndent(0), 1), `a """"""## b`, `a \#"""\#"""## b`},
		{hashed(String.WithTabIndent(0), 2), `a """# b`, `a """# b`},
		{hashed(String.WithTabIndent(0), 2), `a """## b`, `a \##"""## b`},
		// Single-line forms escape every quote of their kind, as before.
		{String, `a """ b`, `a \"\"\" b`},
		{Bytes, `a ''' b`, `a \'\'\' b`},
	}
	for _, tc := range testCases {
		t.Run(tc.in, func(t *testing.T) {
			buf := tc.form.AppendEscaped(nil, tc.in)
			qt.Assert(t, qt.Equals(string(buf), tc.out))
		})
	}
}

// TestAppendEscapedInParts checks that text appended in parts holds no
// closing delimiter either: unescaped quotes at the end of the buffer start
// the next run of quotes. Each case appends a, then b, to an empty buffer.
// The result can differ from appending a and b at once, as the groups of a
// run are counted from its end, but it reads back the same.
func TestAppendEscapedInParts(t *testing.T) {
	testCases := []struct {
		form Form
		a, b string
		out  string
	}{
		{String.WithTabIndent(0), `a ""`, `"" b`, `a ""\"" b`},
		{String.WithTabIndent(0), `a "`, `" b`, `a "" b`},
		{String.WithTabIndent(0), `a "`, `"" b`, `a "\"" b`},
		{String.WithTabIndent(0), `a """`, `""" b`, `a \"""\""" b`},
		// A quote after an escaped backslash starts the run; an escaped
		// quote does not.
		{String.WithTabIndent(0), `a \`, `""" b`, `a \\\""" b`},
		{String.WithTabIndent(0), `a ""\`, `""" b`, `a ""\\\""" b`},
		{String.WithTabIndent(0), `a """`, `" b`, `a \"""\" b`},
		{Bytes.WithTabIndent(0), `a ''`, `' b`, `a ''\' b`},
		{hashed(String.WithTabIndent(0), 1), `a ""`, `"# b`, `a ""\#"# b`},
		{hashed(String.WithTabIndent(0), 1), `a \`, `"""# b`, `a \#\\#"""# b`},
		{hashed(String.WithTabIndent(0), 1), `a "#`, `""# b`, `a "#""# b`},
		// Quotes that end the first part as text, as no #s followed them
		// there, can be completed by the #s that start the second.
		{hashed(String.WithTabIndent(0), 1), `a """`, `"# b`, `a """\#"# b`},
		{hashed(String.WithTabIndent(0), 1), `a """`, `# b`, `a """\#u0023 b`},
		{hashed(String.WithTabIndent(0), 2), `a """#`, `# b`, `a """#\##u0023 b`},
		{hashed(String.WithTabIndent(0), 2), `a """#`, `x# b`, `a """#x# b`},
	}
	for _, tc := range testCases {
		t.Run(tc.a+"+"+tc.b, func(t *testing.T) {
			buf := tc.form.AppendEscaped(nil, tc.a)
			buf = tc.form.AppendEscaped(buf, tc.b)
			qt.Assert(t, qt.Equals(string(buf), tc.out))

			// The result reads back as the whole text.
			hashes := strings.Repeat("#", tc.form.hashCount)
			lit := hashes + tc.form.tripleQuote + "\n" + string(buf) + "\n" + tc.form.tripleQuote + hashes
			got, err := Unquote(lit)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(got, tc.a+tc.b))
		})
	}
}

// hashed returns f with n #s, as a multiline form that Append would choose
// for a text that needs them.
func hashed(f Form, n int) Form {
	f.hashCount = n
	return f
}

func BenchmarkQuote(b *testing.B) {
	inputs := []string{
		"aaaa",
		"aaaaaaa\n\naaaaaa",
		strings.Repeat("aaaaaaaaaaa\n", 1000),
	}

	for _, f := range []Form{
		String,
		Bytes,
		String.WithTabIndent(3),
		String.WithOptionalTabIndent(3),
	} {
		b.Run("", func(b *testing.B) {
			for b.Loop() {
				for _, s := range inputs {
					f.Quote(s)
				}
			}
		})
	}
}
