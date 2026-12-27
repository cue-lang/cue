// SPDX-License-Identifier: Apache-2.0
// Many test cases in this file were originally ported from
// github.com/go-yaml/yaml, also known as gopkg.in/yaml.v3.
//
// Copyright 2011-2016 Canonical Ltd.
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

package goccy_test

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/encoding/yaml/goccy"
	"cuelang.org/go/internal/encoding/yaml/yamlbase"
)

var unmarshalTests = []struct {
	data string
	want string
}{
	{
		"",
		"*null | _",
	},
	{
		"{}",
		"",
	}, {
		"v: hi",
		`v: "hi"`,
	}, {
		"v: true",
		"v: true",
	}, {
		"v: 10",
		"v: 10",
	}, {
		"v: 0b10",
		"v: 0b10",
	}, {
		"v: 0xA",
		"v: 0xA",
	}, {
		"v: 4294967296",
		"v: 4294967296",
	}, {
		"v: 0.1",
		"v: 0.1",
	}, {
		"v: .1",
		"v: 0.1",
	}, {
		"v: .Inf",
		"v: +Inf",
	}, {
		"v: -.Inf",
		"v: -Inf",
	}, {
		"v: .NaN",
		"v: NaN",
	}, {
		"v: -10",
		"v: -10",
	}, {
		"v: --10",
		`v: "--10"`,
	}, {
		"v: -.1",
		"v: -0.1",
	},

	// Simple values.
	{
		"123",
		"123",
	},

	// Floats from spec
	{
		"canonical: 6.8523e+5",
		"canonical: 6.8523e+5",
	}, {
		"expo: 685.230_15e+03",
		"expo: 685.230_15e+03",
	}, {
		"fixed: 685_230.15",
		"fixed: 685_230.15",
	}, {
		"neginf: -.inf",
		"neginf: -Inf",
	},
	//{"sexa: 190:20:30.15", map[string]interface{}{"sexa": 0}}, // Unsupported
	//{"notanum: .NaN", map[string]interface{}{"notanum": math.NaN()}}, // Equality of NaN fails.

	// Bools from spec
	{
		"canonical: y",
		`canonical: "y"`,
	}, {
		"answer: n",
		`answer: "n"`,
	}, {
		"answer: NO",
		`answer: "NO"`,
	}, {
		"logical: True",
		"logical: true",
	}, {
		"option: on",
		`option: "on"`,
	}, {
		"answer: off",
		`answer: "off"`,
	},
	// Ints from spec
	{
		"canonical: 685230",
		"canonical: 685230",
	}, {
		"decimal: +685_230",
		"decimal: +685_230",
	}, {
		"octal_yaml11: 02472256",
		"octal_yaml11: 0o2472256",
	}, {
		"octal_yaml11_neg: -02472256",
		"octal_yaml11_neg: -0o2472256",
	}, {
		"octal_yaml12: 0o2472256",
		"octal_yaml12: 0o2472256",
	}, {
		"float_leading_zero: 01289.5",
		"float_leading_zero: 01289.5",
	}, {
		"not_octal_yaml11: 0123456789",
		`not_octal_yaml11: "0123456789"`,
	}, {
		"not_octal_yaml12: 0o123456789",
		`not_octal_yaml12: "0o123456789"`,
	}, {
		"float_octal_yaml11: !!float 01234",
		"float_octal_yaml11: number & 0o1234",
	}, {
		"float_octal_yaml12: !!float 0o1234",
		"float_octal_yaml12: number & 0o1234",
	}, {
		"hexa: 0x_0A_74_AE",
		"hexa: 0x_0A_74_AE",
	}, {
		"bin: 0b1010_0111_0100_1010_1110",
		"bin: 0b1010_0111_0100_1010_1110",
	}, {
		"bin: -0b101010",
		"bin: -0b101010",
	}, {
		"bin: -0b1000000000000000000000000000000000000000000000000000000000000000",
		"bin: -0b1000000000000000000000000000000000000000000000000000000000000000",
	},

	//{"sexa: 190:20:30", map[string]interface{}{"sexa": 0}}, // Unsupported

	// Nulls from spec
	{
		"empty:",
		"empty: null",
	}, {
		"canonical: ~",
		"canonical: null",
	}, {
		"english: null",
		"english: null",
	}, {
		"_foo: 1",
		`"_foo": 1`,
	}, {
		`"#foo": 1`,
		`"#foo": 1`,
	}, {
		"_#foo: 1",
		`"_#foo": 1`,
	}, {
		"~: null key",
		`null: "null key"`,
	}, {
		`empty:
apple: "newline"`,
		`empty: null
apple: "newline"`,
	},

	// Flow sequence
	{
		"seq: [A,B]",
		`seq: ["A", "B"]`,
	}, {
		"seq: [A,B,C,]",
		`seq: ["A", "B", "C"]`,
	}, {
		"seq: [A,1,C]",
		`seq: ["A", 1, "C"]`,
	},
	// Block sequence
	{
		"seq:\n - A\n - B",
		`seq: [
	"A",
	"B",
]`,
	}, {
		"seq:\n - A\n - B\n - C",
		`seq: [
	"A",
	"B",
	"C",
]`,
	}, {
		"seq:\n - A\n - 1\n - C",
		`seq: [
	"A",
	1,
	"C",
]`,
	},

	// Literal block scalar
	{
		"scalar: | # Comment\n\n literal\n\n \ttext\n\n",
		`scalar: """

	literal

	\ttext

	""" // Comment`,
	},

	// Folded block scalar
	{
		"scalar: > # Comment\n\n folded\n line\n \n next\n line\n  * one\n  * two\n\n last\n line\n\n",
		`scalar: """

	folded line
	next line
	 * one
	 * two

	last line

	""" // Comment`,
	},

	// Structs
	{
		"a: {b: c}",
		`a: {b: "c"}`,
	},
	{
		"hello: world",
		`hello: "world"`,
	}, {
		"a:",
		"a: null",
	}, {
		"a: 1",
		"a: 1",
	}, {
		"a: 1.0",
		"a: 1.0",
	}, {
		"a: [1, 2]",
		"a: [1, 2]",
	}, {
		"a: y",
		`a: "y"`,
	}, {
		"{ a: 1, b: {c: 1} }",
		`a: 1
b: {c: 1}`,
	}, {
		`
True: 1
Null: 1
.Inf: 2
`,
		`true:   1
null:   1
"+Inf": 2`,
	},

	// Some cross type conversions
	{
		"v: 42",
		"v: 42",
	}, {
		"v: -42",
		"v: -42",
	}, {
		"v: -4294967296",
		"v: -4294967296",
	},

	// int
	{
		"int_max: 2147483647",
		"int_max: 2147483647",
	},
	{
		"int_min: -2147483648",
		"int_min: -2147483648",
	},
	{
		"int_overflow: 9223372036854775808", // math.MaxInt64 + 1
		"int_overflow: 9223372036854775808", // math.MaxInt64 + 1
	},

	// int64
	{
		"int64_max: 9223372036854775807",
		"int64_max: 9223372036854775807",
	},
	{
		"int64_max_base2: 0b111111111111111111111111111111111111111111111111111111111111111",
		"int64_max_base2: 0b111111111111111111111111111111111111111111111111111111111111111",
	},
	{
		"int64_min: -9223372036854775808",
		"int64_min: -9223372036854775808",
	},
	{
		"int64_neg_base2: -0b111111111111111111111111111111111111111111111111111111111111111",
		"int64_neg_base2: -0b111111111111111111111111111111111111111111111111111111111111111",
	},
	{
		"int64_overflow: 9223372036854775808", // math.MaxInt64 + 1
		"int64_overflow: 9223372036854775808", // math.MaxInt64 + 1
	},

	// uint
	{
		"uint_max: 4294967295",
		"uint_max: 4294967295",
	},

	// uint64
	{
		"uint64_max: 18446744073709551615",
		"uint64_max: 18446744073709551615",
	},
	{
		"uint64_max_base2: 0b1111111111111111111111111111111111111111111111111111111111111111",
		"uint64_max_base2: 0b1111111111111111111111111111111111111111111111111111111111111111",
	},
	{
		"uint64_maxint64: 9223372036854775807",
		"uint64_maxint64: 9223372036854775807",
	},

	// float32
	{
		"float32_max: 3.40282346638528859811704183484516925440e+38",
		"float32_max: 3.40282346638528859811704183484516925440e+38",
	},
	{
		"float32_nonzero: 1.401298464324817070923729583289916131280e-45",
		"float32_nonzero: 1.401298464324817070923729583289916131280e-45",
	},
	{
		"float32_maxuint64: 18446744073709551615",
		"float32_maxuint64: 18446744073709551615",
	},
	{
		"float32_maxuint64+1: 18446744073709551616",
		`"float32_maxuint64+1": 18446744073709551616`,
	},

	// float64
	{
		"float64_max: 1.797693134862315708145274237317043567981e+308",
		"float64_max: 1.797693134862315708145274237317043567981e+308",
	},
	{
		"float64_nonzero: 4.940656458412465441765687928682213723651e-324",
		"float64_nonzero: 4.940656458412465441765687928682213723651e-324",
	},
	{
		"float64_maxuint64: 18446744073709551615",
		"float64_maxuint64: 18446744073709551615",
	},
	// Integers are unbounded, like CUE's, with no 64-bit cliff in any
	// base.
	{
		"float64_maxuint64+1: 18446744073709551616",
		`"float64_maxuint64+1": 18446744073709551616`,
	},
	{
		"v: -9223372036854775809",
		"v: -9223372036854775809",
	},
	{
		"v: 36_893_488_147_419_103_232",
		"v: 36_893_488_147_419_103_232",
	},

	// Scalars that are valid CUE numbers but not YAML numbers must stay
	// strings, such as Kubernetes resource quantities with multiplier
	// suffixes.
	{
		"memory: 1Gi",
		`memory: "1Gi"`,
	},
	{
		"memory: 1.5Gi",
		`memory: "1.5Gi"`,
	},
	{
		"cpu: 100m",
		`cpu: "100m"`,
	},
	{
		"disk: 2T",
		`disk: "2T"`,
	},
	{
		"v: 0xFFFFFFFFFFFFFFFFF",
		"v: 0xFFFFFFFFFFFFFFFFF",
	},

	// Overflow cases.
	{
		"v: 4294967297",
		"v: 4294967297",
	}, {
		"v: 128",
		"v: 128",
	},

	// Quoted values.
	{
		"'1': '\"2\"'",
		`"1": #""2""#`,
	}, {
		"v:\n- A\n- 'B\n\n  C'\n",
		`v: [
	"A",
	"""
		B
		C
		""",
]`,
	}, {
		`"\0"`,
		`"\u0000"`,
	},

	// Explicit tags.
	{
		"v: !!float '1.1'",
		"v: 1.1",
	}, {
		"v: !!float 0",
		"v: number & 0",
	}, {
		"v: !!float -1",
		"v: number & -1",
	}, {
		"v: !!null ''",
		"v: null",
	}, {
		"%TAG !y! tag:yaml.org,2002:\n---\nv: !y!int '1'",
		"v: 1",
	},

	// Non-specific tag (Issue #75)
	{
		`v: ! test`,
		`v: "test"`,
	},

	// Anchors and aliases.
	{
		"a: &x 1\nb: &y 2\nc: *x\nd: *y\n",
		`a: 1
b: 2
c: 1
d: 2`,
	}, {
		"a: &a {c: 1}\nb: *a",
		`a: {c: 1}
b: {c: 1}`,
	}, {
		"a: &a [1, 2]\nb: *a",
		"a: [1, 2]\nb: [1, 2]", // TODO: a: [1, 2], b: a
	},
	{
		`a: &a "b"
*a : "c"`,
		`a: "b"
b: "c"`,
	},
	// An alias does not repeat a comment after its anchor.
	{
		"a: &a 1 # anchor\nb: *a",
		"a: 1 // anchor\nb: 1",
	},
	{
		"- &a 1 # anchor\n# doc\n- *a",
		"[\n\t1, // anchor\n\t// doc\n\t1,\n]",
	},
	{
		"a: &a\n  x: 1 # line\n  # foot\nb: *a\nc: 2",
		"a: {\n\tx: 1 // line\n}\n\n// foot\nb: {\n\tx: 1 // line\n}\nc: 2",
	},

	{
		"foo: ''",
		`foo: ""`,
	}, {
		"foo: null",
		"foo: null",
	},

	// Support for ~
	{
		"foo: ~",
		"foo: null",
	},

	// Bug #1191981
	{
		"" +
			"%YAML 1.1\n" +
			"--- !!str\n" +
			`"Generic line break (no glyph)\n\` + "\n" +
			` Generic line break (glyphed)\n\` + "\n" +
			` Line separator\u2028\` + "\n" +
			` Paragraph separator\u2029"` + "\n",
		`"""
	Generic line break (no glyph)
	Generic line break (glyphed)
	Line separator\u2028Paragraph separator\u2029
	"""`,
	},

	// A %YAML 1.2 directive is accepted.
	// Issue 3349
	{
		"%YAML 1.2\n---\na: 1\n",
		"a: 1",
	},

	// bug 1243827
	{
		"a: -b_c",
		`a: "-b_c"`,
	},
	{
		"a: +b_c",
		`a: "+b_c"`,
	},
	{
		"a: 50cent_of_dollar",
		`a: "50cent_of_dollar"`,
	},

	// issue #295 (allow scalars with colons in flow mappings and sequences)
	{
		"a: {b: https://github.com/go-yaml/yaml}",
		`a: {b: "https://github.com/go-yaml/yaml"}`,
	},
	{
		"a: [https://github.com/go-yaml/yaml]",
		`a: ["https://github.com/go-yaml/yaml"]`,
	},

	// Duration
	{
		"a: 3s",
		`a: "3s"`, // for now
	},

	// Issue #24.
	{
		"a: <foo>",
		`a: "<foo>"`,
	},

	// Base 60 floats are obsolete and unsupported.
	{
		"a: 1:1\n",
		`a: "1:1"`,
	},

	// Binary data.
	{
		"a: !!binary gIGC\n",
		`a: '\x80\x81\x82'`,
	}, {
		"a: !!binary |\n  " + strings.Repeat("kJCQ", 17) + "kJ\n  CQ\n",
		"a: '" + strings.Repeat(`\x90`, 54) + "'",
	}, {
		"a: !!binary |\n  " + strings.Repeat("A", 70) + "\n  ==\n",
		"a: '" + strings.Repeat(`\x00`, 52) + "'",
	},

	// Ordered maps.
	{
		"{b: 2, a: 1, d: 4, c: 3, sub: {e: 5}}",
		`b:   2
a:   1
d:   4
c:   3
sub: {e: 5}`,
	},

	// Spacing
	{
		`
a: {}
b: {
}
c: 1
d: [
]
e: []
`,
		// TODO(mvdan): perhaps keep the separated opening and closing tokens.
		`a: {}
b: {}
c: 1
d: []
e: []`,
	},

	{
		`
a:
  - { "a": 1, "b": 2 }
  - { "c": 1, "d": 2 }
`,
		`a: [{a: 1, b: 2}, {c: 1, d: 2}]`,
	},

	{
		"a:\n b:\n  c: d\n  e: f\n",
		`a: {
	b: {
		c: "d"
		e: "f"
	}
}`,
	},

	// Issue #39.
	{
		"a:\n b:\n  c: d\n",
		`a: {
	b: {
		c: "d"
	}
}`,
	},

	// Timestamps
	{
		// Date only.
		"a: 2015-01-01\n",
		`a: "2015-01-01"`,
	},
	{
		// RFC3339
		"a: 2015-02-24T18:19:39.12Z\n",
		`a: "2015-02-24T18:19:39.12Z"`,
	},
	{
		// RFC3339 with short dates.
		"a: 2015-2-3T3:4:5Z",
		`a: "2015-2-3T3:4:5Z"`,
	},
	{
		// ISO8601 lower case t
		"a: 2015-02-24t18:19:39Z\n",
		`a: "2015-02-24t18:19:39Z"`,
	},
	{
		// space separate, no time zone
		"a: 2015-02-24 18:19:39\n",
		`a: "2015-02-24 18:19:39"`,
	},
	// Some cases not currently handled. Uncomment these when
	// the code is fixed.
	//	{
	//		// space separated with time zone
	//		"a: 2001-12-14 21:59:43.10 -5",
	//		map[string]interface{}{"a": time.Date(2001, 12, 14, 21, 59, 43, .1e9, time.UTC)},
	//	},
	//	{
	//		// arbitrary whitespace between fields
	//		"a: 2001-12-14 \t\t \t21:59:43.10 \t Z",
	//		map[string]interface{}{"a": time.Date(2001, 12, 14, 21, 59, 43, .1e9, time.UTC)},
	//	},
	{
		// explicit string tag
		"a: !!str 2015-01-01",
		`a: "2015-01-01"`,
	},
	{
		// explicit timestamp tag on quoted string
		"a: !!timestamp \"2015-01-01\"",
		`a: "2015-01-01"`,
	},
	{
		// explicit timestamp tag on unquoted string
		"a: !!timestamp 2015-01-01",
		`a: "2015-01-01"`,
	},
	{
		// quoted string that's a valid timestamp
		"a: \"2015-01-01\"",
		"a: \"2015-01-01\"",
	},

	// Empty list
	{
		"a: []",
		"a: []",
	},

	// Floating comments.
	// TODO(mvdan): all empty lines separating comments should stay in place.
	// TODO(mvdan): avoid losing comments in empty lists and objects.
	{
		"# Start\n\na: 123\n\n# Middle\n\nb: 456\n\n# End",
		"// Start\na: 123\n\n// Middle\nb: 456\n\n// End",
	},
	{
		"a: [\n\t# Comment\n]",
		"a: []",
	},
	{
		"a: {\n\t# Comment\n}",
		"a: {}",
	},

	// Attached comments.
	{
		"start: 100\n\n# Before\na: 123 # Inline\n# After\n\nend: 200",
		"start: 100\n\n// Before\n// After\na:   123 // Inline\nend: 200",
	},
	{
		"# One\none: null\n\n# Two\ntwo: [2, 2]\n\n# Three\nthree: {val: 3}",
		"// One\none: null\n\n// Two\ntwo: [2, 2]\n\n// Three\nthree: {val: 3}",
	},

	// This *is* in fact a float number, per the spec. #171 was a mistake.
	{
		"a: 123456e1\n",
		`a: 123456e1`,
	}, {
		"a: 123456E1\n",
		`a: 123456e1`,
	},
	// Other float formats:
	{
		"x: .1",
		"x: 0.1",
	},
	{
		"x: .1e-3",
		"x: 0.1e-3",
	},
	{
		"x: 1.2E4",
		"x: 1.2e4",
	},
	{
		"x: 1.2E+4",
		"x: 1.2e+4",
	},
	// yaml-test-suite 3GZX: Spec Example 7.1. Alias Nodes
	{
		"First occurrence: &anchor Foo\nSecond occurrence: *anchor\nOverride anchor: &anchor Bar\nReuse anchor: *anchor\n",
		`"First occurrence":  "Foo"
"Second occurrence": "Foo"
"Override anchor":   "Bar"
"Reuse anchor":      "Bar"`,
	},

	// String keys beginning with a dash are not negative numbers.
	{
		"-foo: 1",
		`"-foo": 1`,
	},
	{
		`"--flag": true`,
		`"--flag": true`,
	},
	// Explicit key syntax.
	{
		"? explicit\n: 1",
		"explicit:\n\t1",
	},
	// An anchored key: the anchor names the key scalar.
	{
		"&x foo: 1\nbar: *x",
		"foo: 1\nbar: \"foo\"",
	},
	// Tagged keys and tagged anchors.
	{
		"!!str 123: v",
		`"123": "v"`,
	},
	{
		"v: !!str &x hi\nw: *x",
		"v: \"hi\"\nw: \"hi\"",
	},
	// %TAG directives declare tag shorthands, including the primary
	// handle "!"; a merge key may be spelled via such a shorthand.
	{
		"%TAG ! tag:yaml.org,2002:\n---\nv: !str 123",
		`v: "123"`,
	},
	{
		"%TAG !m! tag:yaml.org,2002:\n---\nbase: &b\n  x: 1\nout:\n  !m!merge \"<<\": *b",
		"base: {\n\tx: 1\n}\nout: {x: 1}",
	},

	// A string may end in a later line, right before a comment.
	{
		"a: \"x\n  y\n  z\"\n# c\nb: 1",
		"a: \"x y z\"\n// c\nb: 1",
	},
	// CRLF line breaks.
	{
		"a: 1\r\n# c\r\nb: 2\r\n",
		"a: 1\n// c\nb: 2",
	},
	{
		"a: 1 # c\r\n# d\r\nb: 2\r\n",
		"a: 1 // c\n// d\nb: 2",
	},
	{
		"? a # c\r\n: b\r\n\r\n# d\r\nx: 1\r\n",
		"a:\n\t\"b\"\n\n// d\nx: 1",
	},
	{
		"a: \"x\r\n  y\"\r\n",
		`a: "x y"`,
	},
	{
		"{a: \"x\r\n\r\n y\"}",
		"a: \"\"\"\n\tx\n\ty\n\t\"\"\"",
	},
	// A mapping's own keys take precedence over merged ones in any order.
	{
		"base: &b {x: 1, y: 2}\nout: {x: 3, <<: *b}",
		"base: {x: 1, y: 2}\nout:  {x: 3, y: 2}",
	},
	{
		"base: &b {x: 1, y: 2}\nout: {x: 3, <<: [*b, {x: 4, z: 5}]}",
		"base: {x: 1, y: 2}\nout:  {x: 3, z: 5, y: 2}",
	},
	// The same applies to a merged mapping which has a merge key itself.
	{
		"base: &b {x: 1, y: 2}\nout: {<<: {x: 3, <<: *b}}",
		"base: {x: 1, y: 2}\nout:  {x: 3, y: 2}",
	},
	// A merged mapping may have a tag.
	{
		"out: {<<: !!map {x: 1}}",
		"out: {x: 1}",
	},
	// Duplicate keys are kept with or without a merge key.
	{
		"out: {<<: {x: 1}, x: 2, x: 2}",
		"out: {x: 2, x: 2}",
	},
	// A comment on a merged field which is left out does not move to another.
	{
		"base: &b\n  y: 1\n  # doc\n  x: 1\nout:\n  x: 2\n  <<: *b\n  z: 3",
		"base: {\n\ty: 1\n\t// doc\n\tx: 1\n}\nout: {\n\tx: 2\n\ty: 1\n\tz: 3\n}",
	},
	// A field which overrides a merged one keeps its own comments only,
	// besides those of the merge key.
	// TODO: some comments are lost.
	{
		"base: &b\n  # base\n  x: 1 # base\n  y: 2\nout:\n  # head\n  <<: *b\n  # doc\n  x: 3 # line",
		"base: {\n\t// base\n\tx: 1 // base\n\ty: 2\n}\nout: {\n\t// head\n\t// base\n\tx: 3 // line\n\ty: 2\n}",
	},
	// The comments of a merge key go before the first field it adds,
	// TODO: some comments are lost.
	{
		"base: &b {x: 1}\nout:\n  <<: *b # line\n  # foot\n\n  y: 2",
		"base: {x: 1}\nout: {\n\t// foot\n\tx: 1\n\ty: 2\n}",
	},
	{
		"out:\n  <<: &b {x: 1} # line\n  y: 2",
		"out: {\n\tx: 1\n\ty: 2\n}",
	},
	{
		"base: &b {x: 1}\nout:\n  <<:\n  - *b # one\n  - {y: 2} # two",
		"base: {x: 1}\nout: {\n\ty: 2\n\tx: 1\n}",
	},
	// or before the next field if it adds none.
	// TODO: some comments are lost.
	{
		"base: &b {x: 1}\nout:\n  x: 2\n  <<: *b # line\n  y: 3",
		"base: {x: 1}\nout: {\n\tx: 2\n\ty: 3\n}",
	},
	{
		"a: 1\nx: 2\n<<: {}\n# foot\n\nb: 3",
		"a: 1\nx: 2\n// foot\nb: 3",
	},
	// A comment may follow an alias.
	// TODO: some comments are lost.
	{
		"a: &a 1\nb: *a # line\nc: 2",
		"a: 1\nb: 1\nc: 2",
	},
	// Aliases do not affect whether an empty line comes before a comment.
	{
		"x: &x 1\nl:\n- *x\n- *x\n- *x\n# c\n- 2",
		"x: 1\nl: [\n\t1,\n\t1,\n\t1,\n\t// c\n\t2,\n]",
	},
	// A comment at the end of a merged mapping is not repeated.
	{
		"base: &b\n  x: 1\n  # foot\nout:\n  <<: *b",
		"base: {\n\tx: 1\n}\n\n// foot\nout: {x: 1}",
	},
	// A comment at the end of an inline merged mapping stays with its last field.
	{
		"out:\n  <<:\n    x: 1\n    # foot\n  y: 2",
		"out: {\n\t// foot\n\tx: 1\n\ty: 2\n}",
	},
	{
		"out:\n  <<:\n  - x: 1\n    # foot\n  y: 2",
		"out: {\n\t// foot\n\tx: 1\n\ty: 2\n}",
	},
	// Where the merged fields come from does not affect the layout.
	{
		"base: &b\n  x: 1\nout: {<<: *b, y: 2}",
		"base: {\n\tx: 1\n}\nout: {x: 1, y: 2}",
	},
	{
		"base: &b\n  x: 1\nout:\n  <<: *b\n  # doc\n  y: 2",
		"base: {\n\tx: 1\n}\nout: {\n\tx: 1\n\t// doc\n\ty: 2\n}",
	},
	{
		"base: &b\n  x: 1\n\n  z: 2\nout: {y: 3, <<: *b}",
		"base: {\n\tx: 1\n\tz: 2\n}\nout: {y: 3, x: 1, z: 2}",
	},
	{
		"base: &b\n  x: 1\n\n  z: 2\nout:\n  <<: *b",
		"base: {\n\tx: 1\n\tz: 2\n}\nout: {\n\tx: 1\n\tz: 2\n}",
	},
	{
		"p: &p {p: 1}\nq: &q {q: 1}\nout:\n  <<:\n    - *p\n    - *q\n  # doc\n  y: 2",
		"p: {p: 1}\nq: {q: 1}\nout: {\n\tq: 1\n\tp: 1\n\t// doc\n\ty: 2\n}",
	},
	{
		"b: &b\n  x: 1\n  <<: {}\nout: {k: {<<: *b}, y: 2}",
		"b: {\n\tx: 1\n}\nout: {k: {x: 1}, y: 2}",
	},
	{
		"out:\n  <<:\n    x: 1\n    z: 2\n  # doc\n  y: 3",
		"out: {\n\tx: 1\n\tz: 2\n\t// doc\n\ty: 3\n}",
	},
	{
		"base: &b {x: 1, y: 2}\nout:\n  <<: *b",
		"base: {x: 1, y: 2}\nout: {\n\tx: 1\n\ty: 2\n}",
	},
	// Merged fields which need multiple lines are not squeezed into one.
	{
		"base: &b\n  x:\n    - 1\n    - 2\nout: {<<: *b, y: 2}",
		"base: {\n\tx: [\n\t\t1,\n\t\t2,\n\t]\n}\nout: {\n\tx: [\n\t\t1,\n\t\t2,\n\t]\n\ty: 2\n}",
	},
	{
		"base: &b\n  x: |-\n    a\n    b\nout: {w: 0, <<: *b, y: 2}",
		"base: {\n\tx: \"\"\"\n\t\ta\n\t\tb\n\t\t\"\"\"\n}\nout: {\n\tw: 0\n\tx: \"\"\"\n\t\ta\n\t\tb\n\t\t\"\"\"\n\ty: 2\n}",
	},
	// The same applies to any other fields in a single line.
	{
		`p: {q: "x\ny", r: 1}`,
		"p: {\n\tq: \"\"\"\n\t\tx\n\t\ty\n\t\t\"\"\"\n\tr: 1\n}",
	},
	// A single field which needs multiple lines starts its own.
	{
		"- run: |-\n    x\n    y",
		"[{\n\trun: \"\"\"\n\t\tx\n\t\ty\n\t\t\"\"\"\n}]",
	},
	{
		"- a: 1 # line",
		"[{\n\ta: 1 // line\n}]",
	},
	{
		"base: &b [\n1]\nout: {x: *b, y: 2}",
		"base: [\n\t1,\n]\nout: {\n\tx: [\n\t\t1,\n\t]\n\ty: 2\n}",
	},
	// An alias in a list starts a new line like any other element.
	{
		"- &x 1\n- *x\n- 2",
		"[\n\t1,\n\t1,\n\t2,\n]",
	},
	// An empty flow mapping does not affect the layout of what follows it.
	{
		"a: &a {<<: {}}\nb: *a",
		"a: {}\nb: {}",
	},
	{
		"- {}\n- 1\n- {<<: {}}\n- 2",
		"[{},\n\t1, {},\n\t2,\n]",
	},
}

type M map[interface{}]interface{}

func cueStr(node ast.Node) string {
	if node == nil {
		return ""
	}
	b, _ := format.Node(internal.ToFile(node, false))
	return strings.TrimSpace(string(b))
}

func newDecoder(t *testing.T, data string) yamlbase.Decoder {
	t.Helper()
	t.Logf("  yaml:\n%s", data)
	return goccy.NewDecoder("test.yaml", []byte(data))
}

func callUnmarshal(t *testing.T, data string) (ast.Expr, error) {
	t.Helper()
	t.Logf("  yaml:\n%s", data)
	return goccy.Unmarshal("test.yaml", []byte(data))
}

// knownInvalidCompile records unmarshalTests inputs whose decoded CUE
// currently fails to compile, keyed by the input with the expected error
// as the value. YAML infinities and NaN decode to `+Inf`, `-Inf`, and
// `NaN`, which format as intended but are not valid CUE; see the TODO
// in decode.go about the decoder always producing valid CUE.
var knownInvalidCompile = map[string]string{
	"v: .Inf":       `illegal number start "+Inf"`,
	"v: -.Inf":      `illegal number start "Inf"`,
	"v: .NaN":       `illegal number start "NaN"`,
	"neginf: -.inf": `illegal number start "Inf"`,
}

func TestUnmarshal(t *testing.T) {
	ctx := cuecontext.New()
	for i, item := range unmarshalTests {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			t.Logf("test %d: %q", i, item.data)
			expr, err := callUnmarshal(t, item.data)
			if err != nil {
				t.Fatalf("expected error to be nil: %v", err)
			}
			if got := cueStr(expr); got != item.want {
				t.Errorf("\n    got:\n%v\n    want:\n%v", got, item.want)
			}
			// The decoder must produce valid CUE that can be compiled and
			// evaluated directly, without formatting and re-parsing it first,
			// which is how commands like `cue export` consume it.
			err = ctx.BuildExpr(expr).Validate()
			if wantErr := knownInvalidCompile[item.data]; wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), wantErr) {
					t.Errorf("expected compile error containing %q, got: %v", wantErr, err)
				}
			} else if err != nil {
				t.Errorf("decoded CUE does not compile: %v", err)
			}
		})
	}
}

// TestPositions checks that decoding attaches a valid source position
// to every CUE node, including comments and fields expanded from merge
// keys, whose anchor content sits earlier in the source.
func TestPositions(t *testing.T) {
	data := `# doc
base: &b
  p: 1
out:
  <<: *b
é: "x"
after: 2
list:
  - one # line
base2: &b2
  q: 2
seq:
  <<: [*b, *b2]
`
	expr, err := callUnmarshal(t, data)
	if err != nil {
		t.Fatal(err)
	}
	positions := make(map[string]string)
	ast.Walk(expr, func(n ast.Node) bool {
		if !n.Pos().IsValid() {
			t.Errorf("invalid position for %T node", n)
		}
		switch x := n.(type) {
		case *ast.Ident:
			positions[x.Name] = x.NamePos.String()
		case *ast.BasicLit:
			positions[x.Value] = x.ValuePos.String()
		case *ast.Comment:
			positions[x.Text] = x.Slash.String()
		}
		return true
	}, nil)
	for name, want := range map[string]string{
		"base":    "test.yaml:2:1",
		"p":       "test.yaml:3:3",
		"out":     "test.yaml:4:1",
		`"x"`:     "test.yaml:6:5",
		"after":   "test.yaml:7:1",
		"// doc":  "test.yaml:1:1",
		"// line": "test.yaml:9:9",
	} {
		if got := positions[name]; got != want {
			t.Errorf("position of %q: got %v, want %v", name, got, want)
		}
	}
}

// For debug purposes: do not delete.
func TestX(t *testing.T) {
	y := `
`
	y = strings.TrimSpace(y)
	if len(y) == 0 {
		t.Skip()
	}

	expr, err := callUnmarshal(t, y)
	if err != nil {
		t.Fatal(err)
	}
	t.Error(cueStr(expr))
}

func TestDecoderSingleDocument(t *testing.T) {
	// Test that Decoder.Decode works as expected on
	// all the unmarshal tests.
	for i, item := range unmarshalTests {
		t.Run(fmt.Sprintf("test %d: %q", i, item.data), func(t *testing.T) {
			if item.data == "" {
				// Behaviour differs when there's no YAML.
				return
			}
			expr, err := newDecoder(t, item.data).Decode()
			if err != nil {
				t.Errorf("err should be nil, was %v", err)
			}
			if got := cueStr(expr); got != item.want {
				t.Errorf("\n    got:\n%v\n    want:\n%v", got, item.want)
			}
		})
	}
}

var decoderTests = []struct {
	data string
	want string
}{{
	"",
	"*null | _",
}, {
	"a: b",
	`a: "b"`,
}, {
	"---\na: b\n...\n",
	`a: "b"`,
}, {
	"---\na: b\n---\n---\n",
	"a: \"b\"\nnull\nnull",
}, {
	"---\n---\n---\na: b\n",
	"null\nnull\na: \"b\"",
}, {
	"---\n'hello'\n...\n---\ngoodbye\n...\n",
	`"hello"` + "\n" + `"goodbye"`,
}, {
	// TODO: a document holding only comments is dropped;
	// see https://github.com/goccy/go-yaml/issues/870.
	"---\n# c\n---\na: b\n",
	"// c\na: \"b\"",
}, {
	"a: b\n---\n# c\n",
	`a: "b"`,
}}

func TestDecoder(t *testing.T) {
	for i, item := range decoderTests {
		t.Run(fmt.Sprintf("test %d: %q", i, item.data), func(t *testing.T) {
			var values []string
			dec := newDecoder(t, item.data)
			for {
				expr, err := dec.Decode()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("err should be nil, was %v", err)
				}
				values = append(values, cueStr(expr))
			}
			got := strings.Join(values, "\n")
			if got != item.want {
				t.Errorf("\n    got:\n%v\n    want:\n%v", got, item.want)
			}
		})
	}
}

func TestUnmarshalNaN(t *testing.T) {
	expr, err := callUnmarshal(t, "notanum: .NaN")
	if err != nil {
		t.Fatal("unexpected error", err)
	}
	got := cueStr(expr)
	want := "notanum: NaN"
	if got != want {
		t.Errorf("got %v; want %v", got, want)
	}
}

// TestTagDirectiveScope checks that a %TAG directive applies only to the
// single document that follows it: the same shorthand used in a later
// document of the stream is an error.
func TestTagDirectiveScope(t *testing.T) {
	dec := newDecoder(t, "%TAG !e! tag:yaml.org,2002:\n---\nv: !e!int '1'\n---\nw: !e!int '2'")
	expr, err := dec.Decode()
	if err != nil {
		t.Fatalf("first document: unexpected error %v", err)
	}
	if got, want := cueStr(expr), "v: 1"; got != want {
		t.Errorf("first document: got %v; want %v", got, want)
	}
	wantErr := `test.yaml:5: cannot unmarshal tag "!e!int"`
	if _, err = dec.Decode(); err == nil || err.Error() != wantErr {
		t.Errorf("second document: got error %v; want %q", err, wantErr)
	}
}

// TestAnchorScope checks that anchors are scoped to the document that
// defines them: an alias in a later document of the stream cannot
// reference an anchor from an earlier one.
func TestAnchorScope(t *testing.T) {
	dec := newDecoder(t, "a: &x 1\n---\nb: *x")
	expr, err := dec.Decode()
	if err != nil {
		t.Fatalf("first document: unexpected error %v", err)
	}
	if got, want := cueStr(expr), "a: 1"; got != want {
		t.Errorf("first document: got %v; want %v", got, want)
	}
	wantErr := `test.yaml:3: unknown anchor 'x' referenced`
	if _, err = dec.Decode(); err == nil || err.Error() != wantErr {
		t.Errorf("second document: got error %v; want %q", err, wantErr)
	}
}

var unmarshalErrorTests = []struct {
	data, error string
}{
	{"a: 1\r\nb: 'x\r\n  y\r\n  z' oops\r\n", "test.yaml:4: value is not allowed in this context. map key-value is pre-defined"},
	{"\nv: !!float 'error'", `test.yaml:2: cannot decode "error" as !!float: illegal number start "error"`},
	{"\nv: !!int 'error'", `test.yaml:2: cannot decode "error" as !!int: illegal number start "error"`},
	{"\nv: !!int 123.456", `test.yaml:2: cannot decode "123.456" as !!int: not a literal number`},
	{"v: [A,", "test.yaml:1: sequence end token ']' not found"},
	{"v:\n- [A,", "test.yaml:2: sequence end token ']' not found"},
	{"a:\n- b: *,", "test.yaml:2: unknown anchor ',' referenced"},
	{"a: *b\n", "test.yaml:1: unknown anchor 'b' referenced"},
	{"a: &a\n  b: *a\n", `test.yaml:2: anchor "a" value contains itself`},
	{"a: &a\n  <<: *a\n", `test.yaml:2: anchor "a" value contains itself`},
	{"a: &a { b: c }\n*a : foo", "test.yaml:2: invalid map key: !!map"},
	{"a: &a [b]\n*a : foo", "test.yaml:2: invalid map key: !!seq"},
	{"value: -", "test.yaml:1: block sequence entries are not allowed in this context"},
	{"a: !!binary ==", "test.yaml:1: !!binary value contains invalid base64 data"},
	{"{[.]}", `test.yaml:1: could not find flow map content`},
	{"{{.}}", `test.yaml:1: could not find flow map content`},
	{"b: *a\na: &a {c: 1}", `test.yaml:1: unknown anchor 'a' referenced`},
	{"%TAG !%79! tag:yaml.org,2002:\n---\nv: !%79!int '1'", `test.yaml:1: invalid tag directive handle "!%79!"`},
	// An alias node cannot carry a tag.
	{"a: &x hi\nv: !!str *x", `test.yaml:2: cannot unmarshal tag "!!str" on alias node`},
	// TODO: a custom tag on a scalar is an error, and one on a mapping
	// or sequence is dropped, so the output of the encoder for a
	// @yaml(,tag=) attribute cannot be read back.
	{"a: !Env x", `test.yaml:1: cannot unmarshal tag "!Env"`},
}

func TestUnmarshalErrors(t *testing.T) {
	for i, item := range unmarshalErrorTests {
		t.Run(fmt.Sprintf("test %d: %q", i, item.data), func(t *testing.T) {
			expr, err := callUnmarshal(t, item.data)
			val := ""
			if expr != nil {
				val = cueStr(expr)
			}
			if err == nil || err.Error() != item.error {
				t.Errorf("got %v; want %v; (value %v)", err, item.error, val)
			}
		})
	}
}

// TestWideAliasFanout checks that aliases which fan out widely, expanding
// into a huge syntax tree, are rejected once the total number of expanded
// nodes is exceeded.
func TestWideAliasFanout(t *testing.T) {
	// Seven levels of ten-way fan-out expand to ~10^7 nodes.
	const src = `
a: &a [x,x,x,x,x,x,x,x,x,x]
b: &b [*a,*a,*a,*a,*a,*a,*a,*a,*a,*a]
c: &c [*b,*b,*b,*b,*b,*b,*b,*b,*b,*b]
d: &d [*c,*c,*c,*c,*c,*c,*c,*c,*c,*c]
e: &e [*d,*d,*d,*d,*d,*d,*d,*d,*d,*d]
f: &f [*e,*e,*e,*e,*e,*e,*e,*e,*e,*e]
g: &g [*f,*f,*f,*f,*f,*f,*f,*f,*f,*f]
`
	_, err := callUnmarshal(t, src)
	qt.Assert(t, qt.IsNotNil(err))
	qt.Assert(t, qt.StringContains(err.Error(), "aliases expand to more than"))
}

// TestLineAfterCRLF checks the position of a node after comments and a quoted
// scalar with CRLF line breaks.
func TestLineAfterCRLF(t *testing.T) {
	expr, err := callUnmarshal(t, "# c\r\na: 'x\r\n\r\n  y'\r\nb: 1\r\n")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(cueStr(expr), "// c\na: \"\"\"\n\tx\n\ty\n\t\"\"\"\nb: 1"))
	pos := expr.(*ast.StructLit).Elts[1].Pos()
	qt.Assert(t, qt.Equals(pos.String(), "test.yaml:5:1"))
	qt.Assert(t, qt.Equals(pos.Offset(), 20))
}

func TestMergeAliasExpansionLimit(t *testing.T) {
	// A merge key referencing an alias must count towards the same
	// expansion budget as a value alias; otherwise `<<: [*a, *a, ...]`
	// nested many levels deep expands exponentially without bound.
	var b strings.Builder
	b.WriteString("l0: &l0 {v: 1}\n")
	for i := 1; i <= 11; i++ {
		fmt.Fprintf(&b, "l%d: &l%d {<<: [", i, i)
		for j := 0; j < 8; j++ {
			if j > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, "*l%d", i-1)
		}
		b.WriteString("]}\n")
	}
	b.WriteString("top: {<<: *l11}\n")

	done := make(chan error, 1)
	go func() {
		_, err := goccy.Unmarshal("bomb.yaml", []byte(b.String()))
		done <- err
	}()
	select {
	case err := <-done:
		qt.Assert(t, qt.IsNotNil(err))
		qt.Assert(t, qt.StringContains(err.Error(), "aliases expand to more than"))
	case <-time.After(10 * time.Second):
		t.Fatal("merge alias expansion did not terminate: budget not enforced on merge keys")
	}
}

func TestMergeKeyOwnKeyPrecedence(t *testing.T) {
	// A mapping's own keys take precedence over keys brought in by a
	// merge, whether the own key precedes or follows the merge key.
	const src = `
base: &base {a: 1, b: 2}
before: {a: 10, <<: *base}
after: {<<: *base, a: 10}
`
	expr, err := callUnmarshal(t, src)
	qt.Assert(t, qt.IsNil(err))
	got := cueStr(expr)
	const want = `base:   {a: 1, b: 2}
before: {a: 10, b: 2}
after:  {a: 10, b: 2}`
	qt.Assert(t, qt.Equals(got, want))
}

func TestDecoderErrors(t *testing.T) {
	for i, item := range unmarshalErrorTests {
		t.Run(fmt.Sprintf("test %d: %q", i, item.data), func(t *testing.T) {
			_, err := newDecoder(t, item.data).Decode()
			if err == nil || err.Error() != item.error {
				t.Errorf("got %v; want %v", err, item.error)
			}
		})
	}
}

func TestFiles(t *testing.T) {
	files := []string{"merge"}
	for _, test := range files {
		t.Run(test, func(t *testing.T) {
			testname := fmt.Sprintf("testdata/%s.test", test)
			filename := fmt.Sprintf("testdata/%s.out", test)
			mergeTests, err := os.ReadFile(testname)
			if err != nil {
				t.Fatal(err)
			}
			expr, err := goccy.Unmarshal("test.yaml", mergeTests)
			if err != nil {
				t.Fatal(err)
			}
			cuetest.WriteGoldenFile(t, filename, []byte(cueStr(expr)))
		})
	}
}

func TestMappingBracePositions(t *testing.T) {
	type structInfo struct {
		LbraceOffset int
		RbraceOffset int
	}
	collectStructs := func(node ast.Node) []structInfo {
		var infos []structInfo
		ast.Walk(node, func(n ast.Node) bool {
			if s, ok := n.(*ast.StructLit); ok {
				infos = append(infos, structInfo{
					LbraceOffset: s.Lbrace.Offset(),
					RbraceOffset: s.Rbrace.Offset(),
				})
			}
			return true
		}, nil)
		return infos
	}

	tests := []struct {
		name string
		yaml string
		// lenient decodes with [goccy.ExtractLenient], whose top-level
		// mapping is the file itself, without braces.
		lenient bool
		want    []structInfo
	}{
		{
			name: "BlankLinesBetweenSiblings",
			yaml: `
x:
  a: 1
  b: 2


y:
  c: 3
  d: 4
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 35},  // top-level: last \n in file
				{LbraceOffset: 5, RbraceOffset: 18},  // x's struct: \n of last blank line before y
				{LbraceOffset: 24, RbraceOffset: 35}, // y's struct: last \n in file
			},
		},
		{
			name: "NoBlankLinesBetweenSiblings",
			yaml: `
x:
  a: 1
  b: 2
y:
  c: 3
  d: 4
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 33},  // top-level: last \n in file
				{LbraceOffset: 5, RbraceOffset: 16},  // x's struct: \n ending "  b: 2"
				{LbraceOffset: 22, RbraceOffset: 33}, // y's struct: last \n in file
			},
		},
		{
			name: "SequenceOfMappingsWithBlankLines",
			yaml: `
- a: 1
  b: 2

- c: 3
  d: 4
`[1:],
			want: []structInfo{
				{LbraceOffset: 2, RbraceOffset: 14},  // first mapping: \n of blank line before "- c: 3"
				{LbraceOffset: 17, RbraceOffset: 28}, // second mapping: last \n in file
			},
		},
		{
			name: "DeeplyNested",
			yaml: `
x:
  y:
    a: 1
    b: 2

  z:
    c: 3
    d: 4
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 49},  // top-level: last \n in file
				{LbraceOffset: 5, RbraceOffset: 49},  // x's struct: last \n in file
				{LbraceOffset: 12, RbraceOffset: 26}, // y's struct: \n of blank line before z
				{LbraceOffset: 36, RbraceOffset: 49}, // z's struct: last \n in file
			},
		},
		{
			name: "MergedMapping",
			yaml: `
a: 1
<<:
  x:
    y: 1
b: 2
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 27},  // top-level: last \n in file
				{LbraceOffset: 18, RbraceOffset: 22}, // x's struct: \n before b
			},
		},
		{
			name: "FlowMapping",
			yaml: `{a: 1, b: 2}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 11},
			},
		},
		{
			name: "EmptyFlowMapping",
			yaml: `{}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 1},
			},
		},
		{
			name: "NestedFlowMapping",
			yaml: `{a: {b: 1}}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 10}, // outer
				{LbraceOffset: 4, RbraceOffset: 9},  // inner
			},
		},
		{
			name: "BlockStyleWithComments",
			yaml: `
a:
  b: 1


# comment

c: 2
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 27}, // top-level: last \n in file
				{LbraceOffset: 5, RbraceOffset: 11}, // a's struct: \n at end of line 4 (before # comment)
			},
		},
		{
			name: "SequenceWithComments",
			yaml: `
- a: 1
  b: 2

# comment
- c: 3
  d: 4
`[1:],
			want: []structInfo{
				{LbraceOffset: 2, RbraceOffset: 14},  // first mapping: \n of blank line before comment
				{LbraceOffset: 27, RbraceOffset: 38}, // second mapping: last \n in file
			},
		},
		{
			name: "FlowStyleWithComment",
			// The Rbrace should be at the actual '}', not affected by the comment.
			yaml: `
{a: 1, b: 2} # comment
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 11},
			},
		},
		{
			name: "FlowStyleMultilineWithComments",
			yaml: `
{a: 3, # comment
b: {c: 4}, # comment

d: 5
}`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 44},  // outer: } on line 5
				{LbraceOffset: 20, RbraceOffset: 25}, // inner {c: 4}: } at offset 25
			},
		},
		{
			name: "FlowAliasMapping",
			// Alias to a flow mapping: the anchor's Lbrace should be at '{'
			// (skipping '&x '), and the alias's braces should reflect the
			// *x reference site.
			yaml: `{a: &x {b: 1}, c: *x, d: 2}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 26},  // outer
				{LbraceOffset: 7, RbraceOffset: 12},  // anchor {b: 1}: Lbrace at '{' past anchor
				{LbraceOffset: 18, RbraceOffset: 19}, // alias *x: spans the alias reference
			},
		},
		{
			name: "BlockAliasMapping",
			// Alias to a block mapping: the anchor's Lbrace is just after
			// the newline following '&x', keeping the range greedy, and
			// the alias's braces reflect the *x reference site.
			yaml: `
a: &x
  b: 1
  c: 2
d: *x
e: 3
`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 30},  // top-level: last \n
				{LbraceOffset: 6, RbraceOffset: 19},  // anchor: Lbrace after "&x\n", Rbrace at \n ending "  c: 2"
				{LbraceOffset: 23, RbraceOffset: 24}, // alias *x: spans the alias reference
			},
		},
		{
			name: "FlowStyleSinglePair",
			// A mapping without braces ends at its last value.
			yaml: `{x: [a: 1, b]}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 13},
				{LbraceOffset: 5, RbraceOffset: 8},
			},
		},
		{
			name: "FlowStyleSinglePairLast",
			yaml: "x: [b, a: 1]\n",
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 12},
				{LbraceOffset: 7, RbraceOffset: 10},
			},
		},
		{
			name: "FlowStyleLastValueAlias",
			// The value before an alias may be a string.
			yaml: `{x: &x 1, y: {z: ["]}", *x]}}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 28},
				{LbraceOffset: 13, RbraceOffset: 27},
			},
		},
		{
			name: "FlowStyleMergedMapping",
			// The brace closing a merged mapping is not that of its parent.
			yaml: `{a: {<<: {r: it's, s: 5}}, end: 4}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 33},
				{LbraceOffset: 4, RbraceOffset: 24},
			},
		},
		{
			name: "FlowStyleLastValueContainsClosingBrace",
			// The last value is a quoted string containing '}', which
			// findClosing must skip over to find the real '}'.
			yaml: `{a: {b: {c: "contains }"}}}`,
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 26}, // outer
				{LbraceOffset: 4, RbraceOffset: 25}, // a's value
				{LbraceOffset: 8, RbraceOffset: 24}, // b's value
			},
		},
		{
			name: "NoTrailingNewline",
			yaml: `
x:
  a: 1
  b: 2`[1:],
			want: []structInfo{
				{LbraceOffset: 0, RbraceOffset: 15}, // top-level: last char in file
				{LbraceOffset: 5, RbraceOffset: 15}, // x's struct: last char in file
			},
		},
		{
			name:    "LenientBlankLinesBetweenSiblings",
			lenient: true,
			yaml:    "x:\n  a: 1\n  \n\ny:\n  c: 3\n\n",
			want: []structInfo{
				{LbraceOffset: 5, RbraceOffset: 12},  // x's struct: \n of "  ", indented like a
				{LbraceOffset: 19, RbraceOffset: 22}, // y's struct: last char of "  c: 3"
			},
		},
		{
			name:    "LenientDeeplyNested",
			lenient: true,
			yaml:    "x:\n  y:\n    a: 1\n  \nz: 2\n",
			want: []structInfo{
				{LbraceOffset: 5, RbraceOffset: 19},  // x's struct: \n of "  "
				{LbraceOffset: 12, RbraceOffset: 15}, // y's struct: last char of "    a: 1"
			},
		},
		{
			name:    "LenientNoTrailingNewline",
			lenient: true,
			yaml:    "x:\n  a: 1\n  ",
			want: []structInfo{
				{LbraceOffset: 5, RbraceOffset: 12}, // x's struct: end of file
			},
		},
		{
			name:    "LenientDroppedLine",
			lenient: true,
			yaml:    "x:\n  y:\n    a: 1\n  - z\nc: 2\n",
			want: []structInfo{
				{LbraceOffset: 5, RbraceOffset: 22},  // x's struct: \n of the dropped "  - z"
				{LbraceOffset: 12, RbraceOffset: 15}, // y's struct: last char of "    a: 1"
			},
		},
		{
			name:    "LenientHalfKey",
			lenient: true,
			yaml:    "x:\n  y:\n    a: 1\n  b\nc: 2\n",
			want: []structInfo{
				{LbraceOffset: 5, RbraceOffset: 20},  // x's struct: \n of the key "  b"
				{LbraceOffset: 12, RbraceOffset: 15}, // y's struct: last char of "    a: 1"
			},
		},
		{
			name:    "LenientNothingLeft",
			lenient: true,
			yaml:    "a: \nb \n:",
			want: []structInfo{
				{LbraceOffset: 5, RbraceOffset: 5}, // a's struct: ends where it starts
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var node ast.Node
			var err error
			if tt.lenient {
				// The errors of the recovery are tested elsewhere.
				node, _ = goccy.ExtractLenient("test.yaml", []byte(tt.yaml))
			} else {
				node, err = goccy.Unmarshal("test.yaml", []byte(tt.yaml))
			}
			qt.Assert(t, qt.IsNil(err))
			got := collectStructs(node)
			qt.Assert(t, qt.DeepEquals(got, tt.want))
		})
	}
}

func TestSequenceBracketPositions(t *testing.T) {
	type listInfo struct {
		LbrackOffset int
		RbrackOffset int
	}
	collectLists := func(node ast.Node) []listInfo {
		var infos []listInfo
		ast.Walk(node, func(n ast.Node) bool {
			if l, ok := n.(*ast.ListLit); ok {
				infos = append(infos, listInfo{
					LbrackOffset: l.Lbrack.Offset(),
					RbrackOffset: l.Rbrack.Offset(),
				})
			}
			return true
		}, nil)
		return infos
	}

	tests := []struct {
		name string
		yaml string
		want []listInfo
	}{
		{
			name: "FlowSequence",
			yaml: `[1, 2, 3]`,
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 8},
			},
		},
		{
			name: "EmptyFlowSequence",
			yaml: `[]`,
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 1},
			},
		},
		{
			name: "NestedFlowSequence",
			yaml: `[[1, 2], [3, 4]]`,
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 15}, // outer
				{LbrackOffset: 1, RbrackOffset: 6},  // inner [1, 2]
				{LbrackOffset: 9, RbrackOffset: 14}, // inner [3, 4]
			},
		},
		{
			name: "BlockSequence",
			yaml: `
- 1
- 2
- 3
`[1:],
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 11}, // last \n in file
			},
		},
		{
			name: "BlockSequenceWithBlankLines",
			yaml: `
- 1

- 2
`[1:],
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 8}, // last \n in file
			},
		},
		{
			name: "BlockSequenceWithComments",
			yaml: `
- 1

# comment
- 2
`[1:],
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 18}, // last \n in file
			},
		},
		{
			name: "FlowAliasSequence",
			// Alias to a flow sequence: the anchor's Lbrack should be at '['
			// (skipping '&y '), and the alias's brackets should reflect the
			// *y reference site.
			yaml: `[&y [1, 2], *y, 3]`,
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 17},  // outer
				{LbrackOffset: 4, RbrackOffset: 9},   // anchor [1, 2]: Lbrack at '[' past anchor
				{LbrackOffset: 12, RbrackOffset: 13}, // alias *y: spans the alias reference
			},
		},
		{
			name: "FlowSequenceWithComment",
			yaml: `
[1, 2] # comment
`[1:],
			want: []listInfo{
				{LbrackOffset: 0, RbrackOffset: 5},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := goccy.Unmarshal("test.yaml", []byte(tt.yaml))
			qt.Assert(t, qt.IsNil(err))
			got := collectLists(expr)
			qt.Assert(t, qt.DeepEquals(got, tt.want))
		})
	}
}

func TestTrailingInput(t *testing.T) {
	for _, input := range []string{
		"---\nfirst\n...\n}invalid yaml",
		"---\nfirst\n---\nsecond\n",
	} {
		t.Run("", func(t *testing.T) {
			// Unmarshal should fail as it expects one value.
			wantErr := ".*expected a single YAML document.*"
			_, err := callUnmarshal(t, input)
			qt.Assert(t, qt.ErrorMatches(err, wantErr))

			// A single Decode call should succeed, no matter whether there is any valid or invalid trailing input.
			wantFirst := `"first"`
			dec := newDecoder(t, input)
			expr, err := dec.Decode()
			qt.Assert(t, qt.IsNil(err))
			gotFirst := cueStr(expr)
			qt.Assert(t, qt.Equals(gotFirst, wantFirst))
		})
	}

}
