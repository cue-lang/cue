// Copyright 2018 The CUE Authors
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

package parser_test

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cuelang.org/go/cue/ast"
	cueerrors "cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/cueversion"
	"golang.org/x/tools/txtar"
)

// oldAliasVersion is the last language version accepting the prefix alias
// syntax, which is rejected from v0.18.0 on where @experiment(aliasv2) is
// stable.
const oldAliasVersion = "v0.17.0"

// oldEmbedVersion is the last language version with the pre-explicitopen
// embedding semantics, where the postfix ... operator still needs
// @experiment(explicitopen).
const oldEmbedVersion = "v0.17.0"

func TestParse(t *testing.T) {
	type testCase struct {
		desc    string
		version string
		in, out string
	}
	testCases := []testCase{
		{
			desc: "ellipsis in structs",
			in: `#Def: {
			b: "2"
			...
		}
		...

		#Def2: {
			...
			b: "2"
		}
		#Def3: {...
		_}
		...
		`,
			out: `#Def: {b: "2", ...}, ..., #Def2: {..., b: "2"}, #Def3: {..., _}, ...`,
		},
		{
			desc: "empty file",
		},
		{
			desc: "empty struct",
			in:   "{}",
			out:  "{}",
		},
		{
			desc: "empty structs",
			in:   "{},{},",
			out:  "{}, {}",
		},
		{
			desc: "empty structs; elided comma",
			in:   "{}\n{}",
			out:  "{}, {}",
		},
		{
			desc: "basic lits",
			in:   `"a","b", 3,3.4,5,2_3`,
			out:  `"a", "b", 3, 3.4, 5, 2_3`,
		},
		{
			desc: "keyword basic lits",
			in:   `true,false,null,for,in,if,let,if`,
			out:  `true, false, null, for, in, if, let, if`,
		},
		{
			desc: "keyword basic newline",
			in: `
		true
		false
		null
		for
		in
		if
		let
		if
		`,
			out: `true, false, null, for, in, if, let, if`,
		},
		{
			desc: "keywords as labels",
			in: `if: 0, for: 1, in: 2, where: 3, div: 4, quo: 5, func: 6, try: 7, else: 8, fallback: 9, otherwise: 10
		for: if: func: let: try: else: 3
		`,
			out: `if: 0, for: 1, in: 2, where: 3, div: 4, quo: 5, func: 6, try: 7, else: 8, fallback: 9, otherwise: 10, for: {if: {func: {let: {try: {else: 3}}}}}`,
		},
		{
			desc: "keywords as optional labels",
			in: `if?: 0, for?: 1, in?: 2, where?: 3, div?: 4, quo?: 5, func?: 6, try?: 7, else?: 8, fallback?: 9, otherwise?: 10
		for?: if?: func?: let?: try?: else?: 3
		`,
			out: `if?: 0, for?: 1, in?: 2, where?: 3, div?: 4, quo?: 5, func?: 6, try?: 7, else?: 8, fallback?: 9, otherwise?: 10, for?: {if?: {func?: {let?: {try?: {else?: 3}}}}}`,
		},
		{
			desc: "keywords as required labels",
			in: `if!: 0, for!: 1, in!: 2, where!: 3, div!: 4, quo!: 5, func!: 6, try!: 7, else!: 8, fallback!: 9, otherwise!: 10
		for!: if!: func!: let!: try!: else!: 3
		`,
			out: `if!: 0, for!: 1, in!: 2, where!: 3, div!: 4, quo!: 5, func!: 6, try!: 7, else!: 8, fallback!: 9, otherwise!: 10, for!: {if!: {func!: {let!: {try!: {else!: 3}}}}}`,
		},
		{
			desc:    "keywords as alias",
			version: oldAliasVersion,
			in: `if=foo: 0
		for=bar: 2
		let=bar: 3
		func=baz: 4
		try=qux: 5
		else=quux: 6
		fallback=corge: 7
		otherwise=grault: 8
		`,
			out: `if=foo: 0, for=bar: 2, let=bar: 3, func=baz: 4, try=qux: 5, else=quux: 6, fallback=corge: 7, otherwise=grault: 8`,
		},
		{
			desc: "postfix alias simple form",
			in: `@experiment(aliasv2)
		a~X: 1
		b~Y: 2`,
			out: `@experiment(aliasv2), a~X: 1, b~Y: 2`,
		},
		{
			desc: "postfix alias dual form",
			in: `@experiment(aliasv2)
		a~(K,V): 1
		b~(L,W): 2`,
			out: `@experiment(aliasv2), a~(K,V): 1, b~(L,W): 2`,
		},
		{
			desc: "postfix alias with constraints",
			in: `@experiment(aliasv2)
		a~X?: 1
		b~(K,V)!: 2`,
			out: `@experiment(aliasv2), a~X?: 1, b~(K,V)!: 2`,
		},
		{
			desc: "postfix alias in nested fields",
			in: `@experiment(aliasv2)
		a~A: b~B: c~C: 1`,
			out: `@experiment(aliasv2), a~A: {b~B: {c~C: 1}}`,
		},
		{
			desc: "postfix alias with dynamic field",
			in: `@experiment(aliasv2)
		(x)~F: 1
		("y")~G: 2`,
			out: `@experiment(aliasv2), (x)~F: 1, ("y")~G: 2`,
		},
		{
			desc: "postfix alias with pattern constraint",
			in: `@experiment(aliasv2)
		[string]~X: int
		[=~"^a"]~(K,V): string`,
			out: `@experiment(aliasv2), [string]~X: int, [=~"^a"]~(K,V): string`,
		},
		{
			// Top-level pattern constraint marker.
			desc: "pattern constraint with optional marker",
			in:   `[string]?: int`,
			out: `[string]?: int
pattern constraint cannot be marked optional`,
		},
		{
			// Nested pattern constraint marker.
			desc: "pattern constraint with required marker",
			in:   `x: [string]!: string`,
			out: `x: {[string]!: string}
pattern constraint cannot be marked required`,
		},
		{
			desc: "postfix alias with blank identifier",
			in: `@experiment(aliasv2)
		a~_: 1`,
			out: `@experiment(aliasv2), a~_: 1
single postfix alias "_" field cannot be the blank identifier`,
		},
		{
			desc: "keywords as selector",
			in: `a : {
			if: 0
			for: 1
			in: 2
			where: 3
			div: 4
			quo: 5
			func: 6
			float: 7
			try: 8
			else: 9
			fallback: 10
			otherwise: 11
			null: if: func: let: try: else: 3
		}, b: [
			a.if,
			a.for,
			a.in,
			a.where,
			a.div,
			a.quo,
			a.func,
			a.float,
			a.try,
			a.else,
			a.fallback,
			a.otherwise,
			a.null.if.func.let.try.else,
		]`,
			out: `a: {if: 0, for: 1, in: 2, where: 3, div: 4, quo: 5, func: 6, float: 7, try: 8, else: 9, fallback: 10, otherwise: 11, null: {if: {func: {let: {try: {else: 3}}}}}}, b: [a.if, a.for, a.in, a.where, a.div, a.quo, a.func, a.float, a.try, a.else, a.fallback, a.otherwise, a.null.if.func.let.try.else]`,
		},
		{
			desc: "json",
			in: `{
			"a": 1,
			"b": "2",
			"c": 3
		}`,
			out: `{"a": 1, "b": "2", "c": 3}`,
		},
		{
			desc: "json:extra comma",
			in: `{
			"a": 1,
			"b": "2",
			"c": 3,
		}`,
			out: `{"a": 1, "b": "2", "c": 3}`,
		},
		{
			desc: "json:simplified",
			in: `{
			a: 1
			b: "2"
			c: 3
		}`,
			out: `{a: 1, b: "2", c: 3}`,
		},
		{
			desc: "attributes",
			in: `a: 1 @xml(,attr)
		 b: 2 @foo(a,b=4) @go(Foo)
		 c: {
			 d: "x" @go(D) @json(,omitempty)
			 e: "y" @ts(,type=string,"str")
		 }`,
			out: `a: 1 @xml(,attr), b: 2 @foo(a,b=4) @go(Foo), c: {d: "x" @go(D) @json(,omitempty), e: "y" @ts(,type=string,"str")}`,
		},
		{
			desc: "not emitted",
			in: `a: true
		 b?: "2"
		 c?: 3

		 d!: 2
		 e: f!: 3

		 "g\("en")"?: 4
		 "h\("en")"!: 4
		`,
			out: `a: true, b?: "2", c?: 3, d!: 2, e: {f!: 3}, "g\("en")"?: 4, "h\("en")"!: 4`,
		},
		{
			desc: "definition",
			in: `#Def: {
			 b: "2"
			 c: 3

			 embedding
		}
		#Def: {}
		`,
			out: `#Def: {b: "2", c: 3, embedding}, #Def: {}`,
		},
		{
			desc: "one-line embedding",
			in:   `{ V1, V2 }`,
			out:  `{V1, V2}`,
		},
		{
			desc: "selectors",
			in:   `a.b. "str"`,
			out:  `a.b."str"`,
		},
		{
			desc: "selectors (dup)",
			in:   `a.b. "str"`,
			out:  `a.b."str"`,
		},
		{
			desc: "faulty bytes selector",
			in:   `a.b.'str'`,
			out:  "a.b._\nexpected selector, found 'STRING' 'str'",
		},
		{
			desc: "faulty multiline string selector",
			in: `a.b."""
			"""`,
			out: "a.b._\nexpected selector, found 'STRING' \"\"\"\n\t\t\t\"\"\"",
		},
		{
			desc: "missing selector before a closing brace",
			in: `a: {b.}
			c: 1`,
			out: "a: {b._}, c: 1\nexpected selector, found '}'",
		},
		{
			desc: "missing selector before a closing bracket",
			in:   `a: [b.], c: 1`,
			out:  "a: [b._], c: 1\nexpected selector, found ']'",
		},
		{
			desc: "missing selector before a closing parenthesis",
			in:   `a: f(b.), c: 1`,
			out:  "a: f(b._), c: 1\nexpected selector, found ')'",
		},
		{
			desc: "missing selector before a closing function parameter list",
			in:   `a: func(b.): int, c: 1`,
			out:  "a: func(b._) -> int, c: 1\nexpected selector, found ')'",
		},
		{
			desc: "missing selector before a comma",
			in:   `a: b., c: 1`,
			out:  "a: b._, c: 1\nexpected selector, found ','",
		},
		{
			desc: "missing selector before a stray closing brace",
			in: `a: b.}
			c: 1`,
			out: "a: b._, c: 1\nexpected selector, found '}'",
		},
		{
			desc: "missing selector before a stray closing parenthesis",
			in:   `a: {for x in b.) {}}`,
			out:  "a: {for x in b._ {}}\nexpected selector, found ')'",
		},
		{
			desc: "missing selector in an interpolation",
			in:   `a: "\(b.)", c: 1`,
			out:  "a: \"\\(b._)\", c: 1\nexpected selector, found ')'",
		},
		{
			desc: "empty index",
			in: `a: b[]
			c: 1`,
			// The error recovery resumes after the brackets.
			out: "a: b[<*ast.BadExpr>], c: 1\nexpected operand, found ']'",
		},
		{
			desc: "empty index in a binary expression",
			in:   `a: b[] + 1, c: 1`,
			// The error recovery resumes after the brackets.
			out: "a: b[<*ast.BadExpr>]+1, c: 1\nexpected operand, found ']'",
		},
		{
			desc: "empty index in a list",
			in:   `a: [b[]], c: 1`,
			// The error recovery resumes after the brackets.
			out: "a: [b[<*ast.BadExpr>]], c: 1\nexpected operand, found ']'",
		},
		{
			desc: "empty optional index",
			in:   `a: b[]?, c: 1`,
			// The error recovery resumes after the brackets.
			out: "a: b[<*ast.BadExpr>]?, c: 1\nexpected operand, found ']'",
		},
		{
			desc: "expression embedding",
			in: `#Def: {
			a.b.c
			a > b < c
			-1<2

			foo: 2
		}`,
			out: `#Def: {a.b.c, a>b<c, -1<2, foo: 2}`,
		},
		{
			desc: "ellipsis in structs (dup)",
			in: `#Def: {
			b: "2"
			...
		}
		...

		#Def2: {
			...
			b: "2"
		}
		#Def3: {...
		_}
		...
		`,
			out: `#Def: {b: "2", ...}, ..., #Def2: {..., b: "2"}, #Def3: {..., _}, ...`,
		},
		{
			desc: "emitted referencing non-emitted",
			in: `a: 1
		 b: "2"
		 c: 3
		{ name: b, total: a + b }`,
			out: `a: 1, b: "2", c: 3, {name: b, total: a+b}`,
		},
		{
			desc: "package file",
			in: `package k8s
		 {}
		`,
			out: `package k8s, {}`,
		},
		{
			desc: "invalid package identifier: definition",
			in:   `package #x`,
			out: `package #x
invalid package name #x`,
		},
		{
			desc: "invalid package identifier: hidden definition",
			in:   `package _#x`,
			out: `package _#x
invalid package name _#x`,
		},
		{
			desc: "invalid import identifier: definition",
			in:   `import #x "foo"`,
			out: `import #x "foo"
cannot import package as definition identifier`,
		},
		{
			desc: "invalid import identifier: hidden definition",
			in:   `import _#x "foo"`,
			out: `import _#x "foo"
cannot import package as definition identifier`,
		},
		{
			desc: "imports group",
			in: `package k8s

		import (
			a "foo"
			"bar/baz"
		)
		`,
			out: `package k8s, import ( a "foo", "bar/baz" )`,
		},
		{
			desc: "imports single",
			in: `package k8s

		import a "foo"
		import "bar/baz"
			`,
			out: `package k8s, import a "foo", import "bar/baz"`,
		},
		{
			desc: "missing import path",
			in: `import
			a: 1
			b: 2`,
			out: "import , a: 1, b: 2\nexpected import path, found newline",
		},
		{
			desc: "import path not a string",
			in: `import 1
			a: 1
			b: 2`,
			out: "import , a: 1, b: 2\nimport path must be a string",
		},
		{
			desc: "import path as a bytes literal",
			in: `import 'foo'
			a: 1`,
			out: "import 'foo', a: 1\nimport path must be a double-quoted string",
		},
		{
			desc: "import path as a raw string",
			in: `import #"foo"#
			a: 1`,
			out: "import #\"foo\"#, a: 1\nimport path must be a double-quoted string",
		},
		{
			desc: "import path as a multiline string",
			in: `import """
				foo
				"""
			a: 1`,
			out: "import \"\"\"\n\t\t\t\tfoo\n\t\t\t\t\"\"\", a: 1\nimport path must be a double-quoted string",
		},
		{
			desc: "missing import path in a group",
			in: `import (
				foo
				"bar"
			)
			a: 1
			b: 2`,
			out: "import ( foo , \"bar\" ), a: 1, b: 2\nexpected import path, found newline",
		},
		{
			desc: "interpolated import path",
			in: `import "\(x)"
			a: 1`,
			out: "import , a: 1\nimport path must not be interpolated",
		},
		{
			desc: "interpolated import path in a group",
			in: `import (
				"\(x)"
			)
			a: 1`,
			out: "import (  ), a: 1\nimport path must not be interpolated",
		},
		{
			desc: "parentheses within a malformed import spec in a group",
			in: `import (
				foo (b)
			)
			a: 1`,
			out: "import ( foo  ), a: 1\nexpected import path, found '('",
		},
		{
			desc:    "collapsed fields",
			version: oldAliasVersion,
			in: `a: #b: c?: [Name=_]: d: 1
		"g\("en")"?: 4
		 // job foo { bar: 1 } // TODO error after foo
		 job: "foo": [_]: { bar: 1 }
		`,
			out: `a: {#b: {c?: {[Name=_]: {d: 1}}}}, "g\("en")"?: 4, job: {"foo": {[_]: {bar: 1}}}`,
		},
		{
			desc:    "identifiers",
			version: oldAliasVersion,
			in: `// 	$_: 1,
			a: {b: {c: d}}
			c: a
			d: a.b
			// e: a."b" // TODO: is an error
			e: a.b.c
			"f": f,
			[X=_]: X
		`,
			out: "a: {b: {c: d}}, c: a, d: a.b, e: a.b.c, \"f\": f, [X=_]: X",
		},
		{
			desc: "predeclared identifiers",
			in: `a:    __string
		__int: 2`,
			out: "a: __string, __int: 2\nidentifiers starting with '__' are reserved",
		},
		{
			desc: "reserved identifiers in let",
			in: `let __var = 42
		a: __var`,
			out: "let __var=42, a: __var\nidentifiers starting with '__' are reserved",
		},
		{
			desc: "reserved identifiers in comprehension",
			in:   `list: [for __x, y in [1] { __x }]`,
			out:  "list: [for __x: y in [1] {__x}]\nidentifiers starting with '__' are reserved",
		},
		{
			desc: "reserved identifiers in comprehension key-value",
			in:   `list: [for k, __v in {a: 1} { __v }]`,
			out:  "list: [for k: __v in {a: 1} {__v}]\nidentifiers starting with '__' are reserved",
		},
		{
			desc: "reserved identifiers in comprehension let",
			in:   `list: [for x in [1] let __temp = x { __temp }]`,
			out:  "list: [for x in [1] let __temp=x {__temp}]\nidentifiers starting with '__' are reserved",
		},
		{
			desc: "predeclared identifiers in struct embedding",
			in:   `a: { __int }`,
			out:  "a: {__int}",
		},
		{
			desc: "non-predeclared identifiers in struct embedding",
			in:   `a: { __myvar }`,
			out:  "a: {__myvar}",
		},
		{
			desc:    "reserved identifiers in field alias",
			version: oldAliasVersion,
			in:      `foo: __b=bar: {p: __b.baz}`,
			out:     "foo: {__b=bar: {p: __b.baz}}\nidentifiers starting with '__' are reserved",
		},
		{
			desc: "empty fields",
			in: `
		"": 3
		`,
			out: `"": 3`,
		},
		{
			desc: "expressions",
			in: `	a: (2 + 3) * 5
			b: (2 + 3) + 4
			c: 2 + 3 + 4
			d: -1
			e: !foo
			f: _|_
			g: _|1
			h: _||true
		`,
			out: "a: (2+3)*5, b: (2+3)+4, c: 2+3+4, d: -1, e: !foo, f: _|_, g: _|1, h: _||true",
		},
		{
			desc: "ranges",
			in: `	a: >=1 & <=2
			b: >2.0  & <= 40.0
			c: >"a" & <="b"
			v: (>=1 & <=2) & <=(>=5 & <=10)
			w: >1 & <=2 & <=3
			d: >=3T & <=5M
		`,
			out: "a: >=1&<=2, b: >2.0&<=40.0, c: >\"a\"&<=\"b\", v: (>=1&<=2)&<=(>=5&<=10), w: >1&<=2&<=3, d: >=3T&<=5M",
		},
		{
			desc: "trailing digits after SI multiplier",
			in:   `a: 0K0`,
			out: `a: 0K, <*ast.BadExpr>
missing ',' in struct literal (and 1 more errors)`,
		},
		{
			desc: "indices",
			in: `{
			a: b[2]
			b: c[1:2]
			c: "asdf"
			d: c ["a"]
		}`,
			out: `{a: b[2], b: c[1:2], c: "asdf", d: c["a"]}`,
		},
		{
			desc: "calls",
			in: `{
			a: b(a.b, c.d)
			b: a.b(c)
		}`,
			out: `{a: b(a.b, c.d), b: a.b(c)}`,
		},
		{
			desc: "lists",
			in: `{
			a: [ 1, 2, 3, b, c, ... ]
			b: [ 1, 2, 3, ],
			c: [ 1,
			 2,
			 3
			 ],
			d: [ 1+2, 2, 4,]
		}`,
			out: `{a: [1, 2, 3, b, c, ...], b: [1, 2, 3], c: [1, 2, 3], d: [1+2, 2, 4]}`,
		},
		{
			desc:    "lists with optional commas",
			version: oldAliasVersion,
			in: `{
			a: [
				1
				2
				3
			]
			b: [
				"foo"
				"bar"
			]
			c: [1
			2]
		}`,
			out: `{a: [1, 2, 3], b: ["foo", "bar"], c: [1, 2]}`,
		},
		{
			desc:    "list element followed by comprehension on next line",
			version: oldAliasVersion,
			in: `{
			a: [1, 2, 3]
			b: [
				0
				for x in a { x }
			]
		}`,
			out: `{a: [1, 2, 3], b: [0, for x in a {x}]}`,
		},
		{
			desc:    "lists with optional commas not allowed before v0.17.0",
			version: "v0.16.0",
			in: `{
			a: [
				1
				2
			]
		}`,
			out: "{a: [1, <*ast.BadExpr>]}\nmissing ',' before newline in list literal (and 4 more errors)",
		},
		{
			desc: "list types",
			in: `{
			a: 4*[int]
			b: <=5*[{a: 5}]
			c1: [...int]
			c2: [...]
			c3: [1, 2, ...int,]
		}`,
			out: `{a: 4*[int], b: <=5*[{a: 5}], c1: [...int], c2: [...], c3: [1, 2, ...int]}`,
		},
		{
			desc: "list comprehensions",
			in: `{
				y: [1,2,3]
				b: [for x in y if x == 1 { x }],
			}`,
			out: `{y: [1, 2, 3], b: [for x in y if x==1 {x}]}`,
		},
		{
			desc: "field comprehensions",
			in: `{
				y: { a: 1, b: 2}
				a: {
					for k, v in y if v > 2 {
						"\(k)": v
					}
				}
			 }`,
			out: `{y: {a: 1, b: 2}, a: {for k: v in y if v>2 {"\(k)": v}}}`,
		},
		{
			desc: "nested comprehensions",
			in: `{
			y: { a: 1, b: 2}
			a: {
				for k, v in y let x = v+2 if x > 2 {
					"\(k)": v
				}
			}
		}`,
			out: `{y: {a: 1, b: 2}, a: {for k: v in y let x=v+2 if x>2 {"\(k)": v}}}`,
		},
		{
			desc:    "if-else comprehension",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: {
				if true { x: 1 } else { y: 2 }
			}
		}`,
			out: `@experiment(try), {a: {if true {x: 1} else {y: 2}}}`,
		},
		{
			desc:    "for-fallback comprehension",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: {
				for x in [] { "\(x)": x } fallback { empty: true }
			}
		}`,
			out: `@experiment(try), {a: {for x in [] {"\(x)": x} otherwise {empty: true}}}`,
		},
		{
			desc:    "multi-clause comprehension with fallback",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: {
				for x in [1,2] if x > 10 { "\(x)": x } fallback { none: true }
			}
		}`,
			out: `@experiment(try), {a: {for x in [1, 2] if x>10 {"\(x)": x} otherwise {none: true}}}`,
		},
		{
			desc:    "list comprehension with fallback",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: [for x in [] { x } fallback { 0 }]
		}`,
			out: `@experiment(try), {a: [for x in [] {x} otherwise {0}]}`,
		},
		{
			desc:    "try struct form",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try { x: val? } }
		}`,
			out: `@experiment(try), {a: {try {x: val?}}}`,
		},
		{
			desc:    "try struct form in list",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: [ try { val? } ]
		}`,
			out: `@experiment(try), {a: [try {val?}]}`,
		},
		{
			desc:    "try with else",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try { x: val? } else { y: 0 } }
		}`,
			out: `@experiment(try), {a: {try {x: val?} else {y: 0}}}`,
		},
		{
			desc:    "try assignment form",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try v = x? { y: v } }
		}`,
			out: `@experiment(try), {a: {try v = x? {y: v}}}`,
		},
		{
			desc:    "try assignment with else",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try v = x? { y: v } else { z: 0 } }
		}`,
			out: `@experiment(try), {a: {try v = x? {y: v} else {z: 0}}}`,
		},
		{
			desc:    "for with try clause",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { for k, v in obj try { "\(k)": v? } }
		}`,
			out: `@experiment(try), {a: {for k: v in obj try {"\(k)": v?}}}`,
		},
		{
			desc:    "chained try clauses",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try x = a? try y = b? { sum: x + y } }
		}`,
			out: `@experiment(try), {a: {try x = a? try y = b? {sum: x+y}}}`,
		},
		{
			desc:    "optional on selector",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try { x: obj.field? } }
		}`,
			out: `@experiment(try), {a: {try {x: obj.field?}}}`,
		},
		{
			desc:    "optional on index",
			version: "v0.16.0",
			in: `@experiment(try)
		{
			a: { try { x: list[0]? } }
		}`,
			out: `@experiment(try), {a: {try {x: list[0]?}}}`,
		},
		{
			desc: "index expression with trailing comma",
			in:   `a: b["x",]`,
			out:  `a: b["x"]`,
		},
		{
			desc: "index expression with newline before closing bracket",
			in: `a: b[
				"x"
			]`,
			out: `a: b["x"]`,
		},
		{
			desc:    "multiple else clauses error",
			version: "v0.16.0",
			in: `@experiment(try)

			a: {
				if true { x: 1 } else { y: 2 } else { z: 3 }
			}`,
			out: `@experiment(try), a: {if true {x: 1} else {y: 2}, {z: 3}}
missing ',' in struct literal`,
		},
		{
			desc:    "else requires experiment even with latest version",
			version: "v1000.0.0", // Future version that should still require the experiment
			in: `{
			a: {
				if true { x: 1 } else { y: 2 }
			}
		}`,
			out: `{a: {if true {x: 1} else {y: 2}}}
else requires @experiment(try)`,
		},
		{
			desc:    "fallback requires experiment even with latest version",
			version: "v1000.0.0", // Future version that should still require the experiment
			in: `{
			a: {
				for x in [] { "\(x)": x } fallback { empty: true }
			}
		}`,
			out: `{a: {for x in [] {"\(x)": x} otherwise {empty: true}}}
fallback requires @experiment(try)`,
		},
		{
			desc:    "else with multiple if clauses error",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true if false { x: 1 } else { y: 2 }
			}`,
			out: `@experiment(try), a: {if true if false {x: 1} otherwise {y: 2}}
use 'otherwise' for comprehensions with multiple clauses or 'for' clauses`,
		},
		{
			desc:    "else with chained try error",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				try x = val? try y = val2? { result: x } else { fallback: 0 }
			}`,
			out: `@experiment(try), a: {try x = val? try y = val2? {result: x} otherwise {fallback: 0}}
use 'otherwise' for comprehensions with multiple clauses or 'for' clauses`,
		},
		{
			desc:    "else with if and let error",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true let x = 5 { y: x } else { z: 0 }
			}`,
			out: `@experiment(try), a: {if true let x=5 {y: x} otherwise {z: 0}}
use 'otherwise' for comprehensions with multiple clauses or 'for' clauses`,
		},
		{
			desc:    "else with if and try error",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true try { x: val? } else { y: 0 }
			}`,
			out: `@experiment(try), a: {if true try {x: val?} otherwise {y: 0}}
use 'otherwise' for comprehensions with multiple clauses or 'for' clauses`,
		},
		{
			desc:    "else with for clause error",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true for x in [] { y: x } else { empty: true }
			}`,
			out: `@experiment(try), a: {if true for x in [] {y: x} otherwise {empty: true}}
use 'otherwise' for comprehensions with multiple clauses or 'for' clauses`,
		},
		{
			desc:    "fallback without for clause error",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true { x: 1 } fallback { y: 2 }
			}`,
			out: `@experiment(try), a: {if true {x: 1} else {y: 2}}
use 'else' with single 'if' or 'try' clause`,
		},
		{
			desc:    "single if with else allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true { x: 1 } else { y: 2 }
			}`,
			out: `@experiment(try), a: {if true {x: 1} else {y: 2}}`,
		},
		{
			desc:    "single try with else allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				try { x: val? } else { y: 0 }
			}`,
			out: `@experiment(try), a: {try {x: val?} else {y: 0}}`,
		},
		{
			desc:    "for with fallback allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				for x in [] { y: x } fallback { empty: true }
			}`,
			out: `@experiment(try), a: {for x in [] {y: x} otherwise {empty: true}}`,
		},
		{
			desc:    "for with if and fallback allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				for x in list if x > 0 { y: x } fallback { empty: true }
			}`,
			out: `@experiment(try), a: {for x in list if x>0 {y: x} otherwise {empty: true}}`,
		},
		{
			desc:    "if with for and fallback allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if true for x in list { y: x } fallback { empty: true }
			}`,
			out: `@experiment(try), a: {if true for x in list {y: x} otherwise {empty: true}}`,
		},
		{
			desc:    "two if clauses with fallback allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				if cond1 if cond2 { a: 1 } fallback { b: 2 }
			}`,
			out: `@experiment(try), a: {if cond1 if cond2 {a: 1} otherwise {b: 2}}`,
		},
		{
			desc:    "two try clauses with fallback allowed",
			version: "v0.16.0",
			in: `@experiment(try)
			a: {
				try x = a? try y = b? { result: x + y } fallback { default: 0 }
			}`,
			out: `@experiment(try), a: {try x = a? try y = b? {result: x+y} otherwise {default: 0}}`,
		},
		{
			desc: "let declaration",
			in: `{
			let X = 42
			let Y = "42",
			let Z = 10 + 12
		}`,
			out: `{let X=42, let Y="42", let Z=10+12}`,
		},
		{
			desc: "duplicates allowed",
			in: `{
			a: b: 3
			a: { b: 3 }
		}`,
			out: "{a: {b: 3}, a: {b: 3}}",
		},
		{
			desc:    "templates",
			version: oldAliasVersion,
			in: `{
			[foo=_]: { a: int }
			a:     { a: 1 }
		}`,
			out: "{[foo=_]: {a: int}, a: {a: 1}}",
		},
		{
			desc:    "value alias",
			version: oldAliasVersion,
			in: `
		{
			a: X=foo
			b: Y={foo}
			c: d: e: X=5
		}
		`,
			out: `{a: X=foo, b: Y={foo}, c: {d: {e: X=5}}}`,
		},
		{
			desc: "dynamic labels",
			in: `{
			(x): a: int
			x:   "foo"
			a: {
				(a.b)
			}

			(x)?: 1
			y: (x)!: 2
		}`,
			out: `{(x): {a: int}, x: "foo", a: {(a.b)}, (x)?: 1, y: {(x)!: 2}}`,
		},
		{
			desc: "foo",
			in: `[
			[1],
			[1, 2],
			[1, 2, 3],
		]`,
			out: "[[1], [1, 2], [1, 2, 3]]",
		},
		{
			desc: "interpolation",
			in: `a: "foo \(ident)"
		 b: "bar \(bar)  $$$ "
		 c: "nest \(   { a: "\( nest ) "}.a ) \(5)"
		 m1: """
			 multi \(bar)
			 """
		 m2: '''
			 \(bar) multi
			 '''`,
			out: `a: "foo \(ident)", b: "bar \(bar)  $$$ ", c: "nest \({a: "\(nest) "}.a) \(5)", m1: """` + "\n\t\t\t multi \\(bar)\n\t\t\t \"\"\", m2: '''\n\t\t\t \\(bar) multi\n\t\t\t '''",
		},
		{
			desc: "paren after interpolation",
			in:   `"\(1)"()`,
			out:  `"\(1)"()`,
		},
		{
			desc: "interpolation with leading newline and whitespace",
			in: `"\(
				1)"`,
			out: `"\(1)"`,
		},
		{
			desc: "interpolation with inner newline and whitespace",
			in: `"\(1 +
				2)"`,
			out: `"\(1+2)"`,
		},
		{
			desc: "interpolation with trailing whitespace and newline",
			in: `"\(1
				)"`,
			out: `"\(1)"`,
		},
		{
			desc: "interpolation with trailing comma",
			in:   `"\(1,)"`,
			out: `"\(1,)"
expected ')' for string interpolation, found ','`,
		},
		{
			desc: "multi-line interpolation with leading newline and whitespace",
			in: `"""
				\(
				1)
				"""`,
			out: `"""
				\(1)
				"""`,
		},
		{
			desc: "multi-line interpolation with inner newline and whitespace",
			in: `"""
				\(1 +
				2)
				"""`,
			out: `"""
				\(1+2)
				"""`,
		},
		{
			desc: "multi-line interpolation with trailing whitespace and newline",
			in: `"""
				\(1
				)
				"""`,
			out: `"""
				\(1)
				"""`,
		},
		{
			desc: "multi-line interpolation with trailing comma",
			in: `"""
				\(1,)
				"""`,
			out: `"""
				\(1,)
				"""
expected ')' for string interpolation, found ','`,
		},
		{
			desc: "file comments",
			in: `// foo

		// uni
		package foo // uniline

		// file.1
		// file.2

		`,
			out: "<[0// foo] <[d0// uni] [l3// uniline] [3// file.1 // file.2] package foo>>",
		},
		{
			desc: "line comments",
			in: `// doc
		 a: 5 // line
		 b: 6 // lineb
			  // next
			`,
			out: "<[d0// doc] [l5// line] a: 5>, <[l5// lineb] [5// next] b: 6>",
		},
		{
			desc: "alt comments",
			in: `// a ...
		a: 5 // line a

		// about a

		// b ...
		b: // lineb
		  6

		// about b

		c: 7

		// about c

		// about d
		d:
			// about e
			e: 3
		`,
			out: "<[d0// a ...] [l5// line a] [5// about a] a: 5>, " +
				"<[d0// b ...] [l2// lineb] [5// about b] b: 6>, " +
				"<[5// about c] c: 7>, " +
				"<[d0// about d] d: {<[d0// about e] e>: 3}>",
		},
		{
			desc: "expr comments",
			in: `
		a: 2 +  // 2 +
		   3 +  // 3 +
		   4    // 4
		   `,
			out: "<[l5// 4] a: <[l2// 3 +] <[l2// 2 +] 2+3>+4>>",
		},
		{
			desc: "composit comments",
			in: `a : {
			a: 1, b: 2, c: 3, d: 4
			// end
		}
		b: [
			1, 2, 3, 4, 5,
			// end
		]
		c: [ 1, 2, 3, 4, // here
			{ a: 3 }, // here
			5, 6, 7, 8 // and here
		]
		d: {
			a: 1 // Hello
			// Doc
			b: 2
		}
		e1: [
			// comment in list body
		]
		e2: {
			// comment in struct body
		}
		`,
			out: "a: {a: 1, b: 2, c: 3, <[d5// end] d: 4>}, " +
				"b: [1, 2, 3, 4, <[d2// end] 5>], " +
				"c: [1, 2, 3, <[l2// here] 4>, <[l4// here] {a: 3}>, 5, 6, 7, <[l2// and here] 8>], " +
				"d: {<[l5// Hello] a: 1>, <[d0// Doc] b: 2>}, " +
				"e1: <[d1// comment in list body] []>, " +
				"e2: <[d1// comment in struct body] {}>",
		},
		{
			desc: "attribute comments",
			in: `
		a: 1 @a() @b() // d
		`,
			out: `<[l5// d] a: 1 @a() @b()>`,
		},
		{
			desc: "attribute declarations",
			in: `
		@foo()

		package bar

		@bar()

		import "strings"

		@baz()
			`,
			out: `@foo(), package bar, @bar(), import "strings", @baz()`,
		},
		{
			desc: "comprehension comments",
			in: `
		if X {
			// Comment 1
			Field: 2
			// Comment 2
		}
		`,
			out: `if X <[d2// Comment 2] {<[d0// Comment 1] Field: 2>}>`,
		},
		{
			desc: "let comments",
			in:   `let X = foo // Comment 1`,
			// The comment is a line comment even at EOF.
			out: `<[l5// Comment 1] let X=foo>`,
		},
		{
			desc: "line comments at the end of the file",
			in:   "a: 1 // Comment 1\n",
			// The comment is a line comment even at EOF.
			out: `<[l5// Comment 1] a: 1>`,
		},
		{
			desc: "several comments on one node",
			in: `a: 1

		// c1

		// c2

		// c3
		`,
			out: "<[5// c1] [5// c2] [5// c3] a: 1>",
		},
		{
			desc: "emit comments",
			in: `// a comment at the beginning of the file

		// a second comment

		// comment
		a: 5

		{}

		// a comment at the end of the file
		`,
			out: "<[0// a comment at the beginning of the file] [0// a second comment] <[d0// comment] a: 5>, <[2// a comment at the end of the file] {}>>",
		},
		{
			desc: "composite comments 2",
			in: `
	{
// foo

// fooo
foo: 1

bar: 2
	}

[
	{"name": "value"}, // each element has a long
	{"name": "next"}   // optional next element
]
`,
			out: `{<[0// foo] [d0// fooo] foo: 1>, bar: 2}, [<[l4// each element has a long] {"name": "value"}>, <[l4// optional next element] {"name": "next"}>]`,
		},
		{
			desc:    "field aliasing",
			version: oldAliasVersion,
			in: `
		I="\(k)": v
		S="foo-bar": w
		L=foo: x
		X=[0]: {
			foo: X | null
		}
		[Y=string]: { name: Y }
		X1=[X2=<"d"]: { name: X2 }
		Y1=foo: Y2=bar: [Y1, Y2]
		`,
			out: `I="\(k)": v, S="foo-bar": w, L=foo: x, X=[0]: {foo: X|null}, [Y=string]: {name: Y}, X1=[X2=<"d"]: {name: X2}, Y1=foo: {Y2=bar: [Y1, Y2]}`,
		},
		{
			desc: "allow keyword in expression",
			in: `
		foo: in & 2
		`,
			out: "foo: in&2",
		},
		{
			desc: "dot import",
			in: `
		import . "foo"
		`,
			out: "import \nexpected import path, found '.'",
		},
		{
			desc: "attributes (2)",
			in: `
		package name

		@t1(v1)

		{
			@t2(v2)
		}
		a: {
			a: 1
			@t3(v3)
			@t4(v4)
			c: 2
		}
		`,
			out: "package name, @t1(v1), {@t2(v2)}, a: {a: 1, @t3(v3), @t4(v4), c: 2}",
		},
		{
			desc:    "Issue #276",
			version: oldAliasVersion,
			in: `
		a: int=>2
		`,
			out: "a: int=>2",
		},
		{
			desc: "struct comments",
			in: `
		struct: {
			// This is a comment

			// This is a comment

			// Another comment
			something: {
			}

			// extra comment
		}`,
			out: `struct: {<[0// This is a comment] [0// This is a comment] [d0// Another comment] [d5// extra comment] something: {}>}`,
		},
		{
			desc: "list comments",
			in: `
		list: [
			// Comment1

			// Comment2

			// Another comment
			{
			},

			// Comment 3
		]`,
			out: "list: [<[0// Comment1] [0// Comment2] [d0// Another comment] [d3// Comment 3] {}>]",
		},
		{
			desc: "call comments",
			in: `
		funcArg1: foo(
			{},

			// Comment1

			// Comment2
			{}

			// Comment3
		)`,
			out: "funcArg1: foo(<[1// Comment1] {}>, <[d0// Comment2] [d1// Comment3] {}>)",
		},
		{
			desc: "front-style commas",
			in: `
			frontStyle: { "key": "value"
				, "key2": "value2"
				, "foo" : bar
			}
			`,
			out: "frontStyle: {\"key\": \"value\", \"key2\": \"value2\", \"foo\": bar}",
		},
		{
			desc: "function types",
			in: `
			f0: func(): int
			f1: func(int): int
			f2: func(int, string): int
			f3: func({a: int, b: string}): bool
			f4: func(bool, func(int, string): int): string
			f5: func(int, int): func(bool, bool): bool
			f6: func(func(bool, bool): bool, func(string, string): string): func(int, func(int, string): int): func(int, string): int
		`,
			out: "f0: func() -> int, f1: func(int) -> int, f2: func(int, string) -> int, f3: func({a: int, b: string}) -> bool, f4: func(bool, func(int, string) -> int) -> string, f5: func(int, int) -> func(bool, bool) -> bool, f6: func(func(bool, bool) -> bool, func(string, string) -> string) -> func(int, func(int, string) -> int) -> func(int, string) -> int",
		},
		{
			desc: "functions experiment",
			in: `@experiment(functions)
			sum: func(a: int, b: int) -> int: a + b
			add1: func(_~x: int) -> int: x + 1
			pick: func(a: int | *5) -> int: a
			keyword: func(a!: int, b?: int) -> int: a
			pos: sum(1, 2)
			mixed: sum(1, b: 2)
			named: sum(a: 1, b: 2)`,
			out: "@experiment(functions), sum: func(a: int, b: int) -> int: a+b, add1: func(_~x: int) -> int: x+1, pick: func(a: int|*5) -> int: a, keyword: func(a!: int, b?: int) -> int: a, pos: sum(1, 2), mixed: sum(1, b: 2), named: sum(a: 1, b: 2)",
		},
		{
			desc: "open function signatures",
			in: `@experiment(functions)
			t0: func(...) -> int
			t1: func(a: int, ...) -> number
			t2: func(int, ...) -> int`,
			out: "@experiment(functions), t0: func(...) -> int, t1: func(a: int, ...) -> number, t2: func(int, ...) -> int",
		},
		{
			desc: "open function signature with body",
			in: `@experiment(functions)
			f: func(a: int, ...) -> int: a`,
			out: "@experiment(functions), f: func(a: int, ...) -> int: a\nopen function signature cannot have a body",
		},
		{
			desc: "partial application call",
			in: `@experiment(functions)
			a: add(1, ...)
			b: add(x: 1, ...)
			c: add(...)`,
			out: "@experiment(functions), a: add(1, ...), b: add(x: 1, ...), c: add(...)",
		},
		{
			desc: "parameter attributes",
			in: `@experiment(functions)
			f: func(a: int @tag(x), b: int @foo() @bar(), c: int @baz()) -> int: a + b`,
			out: "@experiment(functions), f: func(a: int @tag(x), b: int @foo() @bar(), c: int @baz()) -> int: a+b",
		},
		{
			desc: "function parameter defaults",
			in: `@experiment(functions)
			named: func(a: int = 2) -> int: a
			required: func(a!: int = 2) -> int: a
			alias: func(_~x: int = 2) -> int: x
			blank: func(_: int = 2) -> int: 1
			anon: func(int = 2) -> int: 1
			attr: func(a: int = 2 @tag(x)) -> int: a
			open: func(a: int = 2, ...) -> int
			disj: func(a: int = 1 | 2) -> int: a
			multi: func(a: int = 2, b: string = "x") -> string: b
			nested: func(f: func(int) -> int = func(x: int) -> int: x) -> int: f(1)`,
			out: `@experiment(functions), named: func(a: int = 2) -> int: a, required: func(a!: int = 2) -> int: a, alias: func(_~x: int = 2) -> int: x, blank: func(_: int = 2) -> int: 1, anon: func(int = 2) -> int: 1, attr: func(a: int = 2 @tag(x)) -> int: a, open: func(a: int = 2, ...) -> int, disj: func(a: int = 1|2) -> int: a, multi: func(a: int = 2, b: string = "x") -> string: b, nested: func(f: func(int) -> int = func(x: int) -> int: x) -> int: f(1)`,
		},
		{
			desc: "function parameter default on optional parameter",
			in: `@experiment(functions)
			f: func(a?: int = 1) -> int: a`,
			out: "@experiment(functions), f: func(a?: int = 1) -> int: a\noptional parameter a cannot have a default; declare it as a! instead",
		},
		{
			desc: "variadic parameter",
			in: `@experiment(functions)
			f: func(a: int, ...int) -> int`,
			out: "@experiment(functions), f: func(a: int, ...) -> int\nvariadic parameters are not supported",
		},
		{
			desc: "parameter after ellipsis",
			in: `@experiment(functions)
			f: func(..., a: int) -> int`,
			out: "@experiment(functions), f: func(a: int, ...) -> int\nparameter after ... in parameter list",
		},
		{
			desc: "duplicate ellipsis parameter",
			in: `@experiment(functions)
			t: func(a: int, ..., ...) -> int`,
			out: "@experiment(functions), t: func(a: int, ...) -> int\nduplicate ... in parameter list",
		},
		{
			desc: "attribute after ellipsis parameter",
			in: `@experiment(functions)
			f: func(a: int, ... @x()) -> int`,
			out: "@experiment(functions), f: func(a: int, ...) -> int\nattributes are not allowed after ... in a parameter list",
		},
		{
			desc: "let in parameter list",
			in: `@experiment(functions)
			f: func(let x = 1, a: int) -> int: a`,
			out: "@experiment(functions), f: func(<*ast.BadExpr>, a: int) -> int: a\nlet declarations are not allowed in a parameter list",
		},
		{
			desc: "experiment attribute between package clause and imports",
			in: `package p
			@experiment(functions)
			import "strings"
			f: func(a: int) -> int: a`,
			out: `package p, @experiment(functions), import "strings", f: func(a: int) -> int: a`,
		},
		{
			// Without an import declaration, an attribute after the
			// package clause is a package attribute, not a file attribute.
			desc: "experiment attribute after package clause without imports",
			in: `package p
			@experiment(functions)
			f: func(a: int) -> int: a`,
			out: "package p, @experiment(functions), f: func(a: int) -> int: a\nfunction syntax requires @experiment(functions)",
		},
		{
			desc: "attribute declaration in parameter list",
			in: `@experiment(functions)
			f: func(@tag(x), a: int) -> int: a`,
			out: "@experiment(functions), f: func(<*ast.BadExpr>, a: int) -> int: a\nattribute declarations are not allowed in a parameter list",
		},
		{
			desc: "multi-part label in parameter list",
			in: `@experiment(functions)
			f: func(a: b: int) -> int: 1`,
			out: "@experiment(functions), f: func(a: b) -> int: 1\nmultiple labels are not allowed in a parameter list",
		},
		{
			desc: "pattern constraint in parameter list",
			in: `@experiment(functions)
			f: func([string]: int) -> int: 1`,
			out: "@experiment(functions), f: func([string]) -> int: 1\npattern constraints are not allowed in a parameter list",
		},
		{
			desc: "definition in parameter list",
			in: `@experiment(functions)
			f: func(#a: int) -> int: 1`,
			out: "@experiment(functions), f: func(#a: int) -> int: 1\ndefinitions are not allowed in a parameter list",
		},
		{
			desc: "optional anonymous parameter",
			in: `@experiment(functions)
			f: func(_?: int) -> int: 1`,
			out: "@experiment(functions), f: func(_?: int) -> int: 1\nan anonymous parameter cannot be marked optional or required",
		},
		{
			desc: "quoted label in parameter list",
			in: `@experiment(functions)
			f: func("a-b": int) -> int: 1`,
			out: "@experiment(functions), f: func(\"a-b\") -> int: 1\na parameter name must be an identifier",
		},
		{
			desc: "func literal experiment missing",
			in: `
			sum: func(a: int, b: int) -> int: a + b
			`,
			out: "sum: func(a: int, b: int) -> int: a+b\nfunction syntax requires @experiment(functions)",
		},
		{
			desc: "func identifier call without experiment",
			in: `
			x: func(3)
			y: func()
			`,
			out: "x: func(3), y: func()",
		},
		{
			// The lookahead for the outer "func" decides the nested ones too.
			desc: "nested func identifier calls without experiment",
			in: `
			x: func(func(1))
			y: func(func + 1)
			z: func("\(func(1))")
			`,
			out: `x: func(func(1)), y: func(func+1), z: func("\(func(1))")`,
		},
		{
			desc: "func literal nested in a func identifier call without experiment",
			in: `
			x: func(func(a: int) -> int: a)
			`,
			out: "x: func(func(a: int) -> int: a)\nfunction syntax requires @experiment(functions)",
		},
		{
			desc: "func identifier call with interpolation argument without experiment",
			in: `
			a: 1
			x: func("\(a)")
			`,
			out: `a: 1, x: func("\(a)")`,
		},
		{
			desc: "func identifier call with colon inside interpolation without experiment",
			in: `
			a: 1
			x: func("\(a): 1")
			`,
			out: `a: 1, x: func("\(a): 1")`,
		},
		{
			desc: "arrow scans as subtraction without experiment",
			in: `
			a: 3->2
			`,
			// Parses as the binary expression 3 - (>2).
			out: "a: 3->2",
		},
		{
			desc: "labeled call experiment missing",
			in: `
			x: f(a: 1)
			`,
			out: "x: f(a: 1)\nlabeled arguments require @experiment(functions)",
		},
		{
			desc: "definition as argument label",
			in: `@experiment(functions)
			x: f(#a: 1)
			`,
			out: "@experiment(functions), x: f(#a: 1)\ndefinitions are not allowed as argument labels",
		},
		{
			desc: "blank argument label",
			in: `@experiment(functions)
			x: f(_: 1)
			`,
			out: "@experiment(functions), x: f(_: 1)\n_ is not allowed as an argument label",
		},
		{
			desc: "partial application without experiment",
			in: `
			x: add(1, ...)
			`,
			out: "x: add(1, ...)\npartial application requires @experiment(functions)",
		},
		{
			desc: "positional argument after labeled argument",
			in: `@experiment(functions)
			x: f(a: 1, 2)
			`,
			out: "@experiment(functions), x: f(a: 1, 2)\npositional argument after labeled argument",
		},
		{
			desc: "positional argument after later labeled argument",
			in: `@experiment(functions)
			x: f(1, b: 2, 3)
			`,
			out: "@experiment(functions), x: f(1, b: 2, 3)\npositional argument after labeled argument",
		},
		{
			desc: "positional parameter after named parameter",
			in: `@experiment(functions)
			x: func(a: int, int) -> int: 1
			`,
			out: "@experiment(functions), x: func(a: int, int) -> int: 1\npositional parameter after named parameter",
		},
		{
			desc: "function duplicate parameter",
			in: `@experiment(functions)
			x: func(a: int, a: string) -> int: 1
			`,
			out: "@experiment(functions), x: func(a: int, a: string) -> int: 1\nparameter \"a\" redeclared in same scope",
		},
		{
			desc: "alias-bound positional parameter after named parameter",
			in: `@experiment(functions)
			x: func(a: int, _~x: int) -> int: x
			`,
			out: "@experiment(functions), x: func(a: int, _~x: int) -> int: x\npositional parameter after named parameter",
		},
		{
			desc: "postfix ... operator with experiment",
			in: `@experiment(explicitopen)
		x: y...
		a: foo.bar...
		b: (c & d)...
		e: fn()...`,
			out: "@experiment(explicitopen), x: y..., a: foo.bar..., b: (c&d)..., e: fn()...",
		},
		{
			desc: "postfix ... operator once explicitopen is stable",
			in: `
		x: y...
		`,
			out: "x: y...",
		},
		{
			desc:    "postfix ... operator with experiment missing",
			version: oldEmbedVersion,
			in: `
		x: y...
		`,
			out: "x: <*ast.BadExpr>\npostfix ... operator requires language version v0.18.0 or @experiment(explicitopen)",
		},
		{
			desc:    "postfix ... operator unsupported version",
			version: "v0.14.0",
			in: `@experiment(explicitopen)
		x: y...
		`,
			out: "@experiment(explicitopen)\nparsing experiments for version \"v0.14.0\": cannot set experiment \"explicitopen\" before version v0.15.0",
		},
		{
			// The preamble is kept, so that loaders still see the file's
			// package and imports, and report the error.
			desc:    "unsupported experiment keeps the preamble",
			version: "v0.16.0",
			in: `@experiment(functions)
		package p
		import "strings"
		x: strings.ToUpper("x")
		`,
			out: "@experiment(functions), package p, import \"strings\"\nparsing experiments for version \"v0.16.0\": cannot set experiment \"functions\" before version v0.18.0",
		},
		{
			// Errors in the imports are reported without any experiments.
			desc:    "unsupported experiment with an erroneous import",
			version: "v0.16.0",
			in: `@experiment(functions)
		package p
		import "\(==1)"
		import "\(x...)"
		`,
			out: "@experiment(functions), package p, import \nparsing experiments for version \"v0.16.0\": cannot set experiment \"functions\" before version v0.18.0 (and 6 more errors)",
		},
		{
			// A misplaced @version attribute is not the file's version,
			// which is why the experiment cannot be set.
			desc:    "unsupported experiment before a misplaced version",
			version: "v0.16.0",
			in: `@experiment(functions)
		@version(v0.18.0)
		package p
		`,
			out: "@experiment(functions), @version(v0.18.0), package p\nparsing experiments for version \"v0.16.0\": cannot set experiment \"functions\" before version v0.18.0 (and 1 more errors)",
		},
		{
			// Each attribute which cannot be set is reported on its own.
			desc:    "unsupported experiments in two attributes",
			version: "v0.15.0",
			in: `@experiment(try)
		@experiment(functions)
		package p
		`,
			out: "@experiment(try), @experiment(functions), package p\nparsing experiments for version \"v0.15.0\": cannot set experiment \"try\" before version v0.16.0 (and 1 more errors)",
		},
		{
			desc: "unterminated comprehension at top level",
			in:   `if true {`,
			out:  "if true {}\nexpected '}', found 'EOF' (and 1 more errors)",
		},
		{
			desc: "unterminated comprehension in list",
			in:   `a: [if true {`,
			out:  "a: [if true {}]\nexpected ']', found 'EOF' (and 2 more errors)",
		},
		{
			desc: "unterminated struct in list",
			in:   `a: [{`,
			out:  "a: [{}]\nexpected ']', found 'EOF' (and 2 more errors)",
		},
		{
			desc: "unterminated ellipsis type in list",
			in:   `a: [...{`,
			out:  "a: [...{}]\nexpected ']', found 'EOF' (and 2 more errors)",
		},
		{
			desc: "unterminated struct in call",
			in:   `a: f({`,
			out:  "a: f({})\nexpected ')', found 'EOF' (and 2 more errors)",
		},
		{
			desc:    "unterminated list before v0.17.0",
			version: "v0.16.0",
			in:      `a: [1`,
			out:     "a: [1]\nexpected ']', found 'EOF' (and 1 more errors)",
		},
		{
			desc:    "pre-v0.2 alias at top level",
			version: oldAliasVersion,
			in:      `X=3`,
			out:     "<*ast.BadDecl>\nexpected label or ':', found 'EOF'",
		},
		{
			desc:    "pre-v0.2 alias in struct",
			version: oldAliasVersion,
			in:      `a: { X={} }`,
			out:     "a: {<*ast.BadDecl>}\nexpected label or ':', found '}'",
		},
		{
			desc: "postfix alias with experiment",
			in: `@experiment(aliasv2)
	a~X: {foo: 1}
	b: X.foo`,
			out: "@experiment(aliasv2), a~X: {foo: 1}, b: X.foo",
		},
		{
			desc:    "postfix alias disallows old syntax",
			version: oldAliasVersion,
			in: `@experiment(aliasv2)
	X=a: {foo: 1}`,
			out: "@experiment(aliasv2), X: {foo: 1}\nold-style alias syntax (=) is not allowed with @experiment(aliasv2); use postfix syntax (~X or ~(K,V))",
		},
		{
			desc:    "old alias syntax before aliasv2 is stable",
			version: oldAliasVersion,
			in: `X=a: {foo: 1}
	b: X`,
			out: "X=a: {foo: 1}, b: X",
		},
		{
			desc:    "old alias syntax once aliasv2 is stable",
			version: "v0.18.0",
			in: `X=a: {foo: 1}
	b: X`,
			out: "X: {foo: 1}, b: X\nold-style alias syntax (=) is not allowed as of language version v0.18.0; use postfix syntax (~X or ~(K,V))",
		},
		{
			desc:    "old alias syntax with a redundant aliasv2 attribute",
			version: "v0.18.0",
			in: `@experiment(aliasv2)
	X=a: {foo: 1}`,
			out: "@experiment(aliasv2), X: {foo: 1}\nold-style alias syntax (=) is not allowed as of language version v0.18.0; use postfix syntax (~X or ~(K,V))",
		},
		{
			desc:    "postfix alias without experiment",
			version: oldAliasVersion,
			in: `a~X: {foo: 1}
	b: X.foo`,
			out: "a~X: {foo: 1}, b: X.foo\npostfix alias syntax requires language version v0.18.0 or @experiment(aliasv2)",
		},
		{
			desc: "postfix alias once aliasv2 is stable",
			in: `a~X: {foo: 1}
	b: X.foo`,
			out: "a~X: {foo: 1}, b: X.foo",
		},
		{
			desc: "closed literals",
			in: `@experiment(openlists)
			a: #[1, 2]
			b: #{c: 1}
			c: #[#{d: 1}, #[]]
			e: #{}`,
			out: "@experiment(openlists), a: #[1, 2], b: #{c: 1}, c: #[#{d: 1}, #[]], e: #{}",
		},
		{
			desc: "closed struct literal without the experiment",
			in:   `a: #{b: 1}`,
			out:  "a: #{b: 1}\nclosed literals require @experiment(openlists)",
		},
		{
			desc: "parenthesized index on a definition named #",
			in: `@experiment(openlists)
			#: [1, 2]
			x: (#)[0]
			y: (#)[0:1]`,
			out: "@experiment(openlists), #: [1, 2], x: (#)[0], y: (#)[0:1]",
		},
		{
			desc: "closed literals as call arguments",
			in: `@experiment(openlists)
			#: [1, 2]
			x: f(#[1], #{a: 1}, (#)[0])`,
			out: "@experiment(openlists), #: [1, 2], x: f(#[1], #{a: 1}, (#)[0])",
		},
		{
			desc: "spaced index on a definition named #",
			in: `@experiment(openlists)
			#: [1, 2]
			x: # [0]`,
			out: "@experiment(openlists), #: [1, 2], x: #[0]\nan index on a definition named # must be written (#)[...] with @experiment(openlists)",
		},
		{
			desc: "closed list literal with an ellipsis",
			in: `@experiment(openlists)
			a: #[1, ...int]`,
			out: "@experiment(openlists), a: #[1, ...int]\nclosed list literal cannot end in an ellipsis",
		}}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			mode := []parser.Option{parser.AllErrors}
			if strings.Contains(tc.desc, "comments") {
				mode = append(mode, parser.ParseComments)
			}
			if strings.Contains(tc.desc, "function") {
				mode = append(mode, parser.ParseFuncs)
			}
			if tc.version != "" {
				mode = append(mode, parser.Version(tc.version))
			}
			f, err := parser.ParseFile("input", tc.in, mode...)
			got := astinternal.DebugStr(f)
			if err != nil {
				got += "\n" + err.Error()
			}
			if got != tc.out {
				t.Errorf("\ngot  %q;\nwant %q", got, tc.out)
			}
		})
	}
}

// TestClosedLiterals checks what "#" followed by a bracket parses to, with
// and without the openlists experiment, where the compact rendering of
// TestParse cannot tell a closed list from an index.
func TestClosedLiterals(t *testing.T) {
	const exp = "@experiment(openlists)\n"
	value := func(t *testing.T, src string) ast.Expr {
		t.Helper()
		f, err := parser.ParseFile("input", src)
		if err != nil {
			t.Fatalf("parse %q: %v", src, err)
		}
		return f.Decls[len(f.Decls)-1].(*ast.Field).Value
	}

	t.Run("closed list", func(t *testing.T) {
		l, ok := value(t, exp+"#: [1]\nx: #[0]").(*ast.ListLit)
		if !ok || !l.Hash.IsValid() {
			t.Fatalf("got %#v; want a closed list literal", l)
		}
	})
	t.Run("closed struct", func(t *testing.T) {
		s, ok := value(t, exp+"x: #{a: 1}").(*ast.StructLit)
		if !ok || !s.Hash.IsValid() {
			t.Fatalf("got %#v; want a closed struct literal", s)
		}
	})
	t.Run("open literals", func(t *testing.T) {
		if l := value(t, exp+"x: [0]").(*ast.ListLit); l.Hash.IsValid() {
			t.Errorf("list literal without # is closed")
		}
		if s := value(t, exp+"x: {a: 1}").(*ast.StructLit); s.Hash.IsValid() {
			t.Errorf("struct literal without # is closed")
		}
	})
	t.Run("parenthesized index", func(t *testing.T) {
		x, ok := value(t, exp+"#: [1]\nx: (#)[0]").(*ast.IndexExpr)
		if !ok {
			t.Fatalf("got %T; want an index", x)
		}
		if _, ok := x.X.(*ast.ParenExpr); !ok {
			t.Errorf("got %T; want a parenthesized #", x.X)
		}
	})
	t.Run("index without the experiment", func(t *testing.T) {
		for _, src := range []string{"#: [1]\nx: #[0]", "#: [1]\nx: #[0:1]"} {
			switch x := value(t, src).(type) {
			case *ast.IndexExpr, *ast.SliceExpr:
			default:
				t.Errorf("%q: got %T; want an index or slice", src, x)
			}
		}
	})
	t.Run("label", func(t *testing.T) {
		if _, err := parser.ParseFile("input", exp+"a: {#[string]: int}"); err == nil {
			t.Errorf("a closed list literal as a label parsed without error")
		}
	})
}

func TestStrict(t *testing.T) {
	testCases := []struct{ desc, in string }{
		{"block comments",
			`a: 1 /* a */`},
		{"space separator",
			`a b c: 2`},
		{"reserved identifiers",
			`__foo: 3`},
		{"old-style alias 1",
			`X=3`},
		{"old-style alias 2",
			`X={}`},

		// Not yet supported
		{"additional typed not yet supported",
			`{...int}`},
	}
	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			_, err := parser.ParseFile("input", tc.in, parser.AllErrors, parser.ParseComments)
			if err == nil {
				t.Errorf("unexpected success: %v", tc.in)
			}
		})
	}
}

func TestFunctionOrderingErrors(t *testing.T) {
	filename := filepath.Join("testdata", "functions_order.txtar")
	a, err := txtar.ParseFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	var src []byte
	wantIdx := -1
	for i, f := range a.Files {
		switch f.Name {
		case "in.cue":
			src = f.Data
		case "out/errors":
			wantIdx = i
		}
	}
	if src == nil || wantIdx < 0 {
		t.Fatal("missing in.cue or out/errors")
	}
	file, err := parser.ParseFile("in.cue", src, parser.AllErrors, parser.ParseComments)
	if err == nil {
		t.Fatal("expected ordering errors")
	}
	var buf bytes.Buffer
	printParserErrorsWithPaths(&buf, file, err)
	if got := buf.Bytes(); cuetest.UpdateGolden(t, "out/errors", a.Files[wantIdx].Data, got) {
		a.Files[wantIdx].Data = got
		cuetest.WriteGoldenFile(t, filename, txtar.Format(a))
	}
}

// TestArrowWithoutExperiment verifies that without the functions experiment
// "->" scans as two tokens, so that 3->2 parses as the binary expression
// 3 - (>2), as it did before the experiment was introduced.
func TestArrowWithoutExperiment(t *testing.T) {
	f, err := parser.ParseFile("input", "a: 3->2", parser.AllErrors)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	field, ok := f.Decls[0].(*ast.Field)
	if !ok {
		t.Fatalf("got %T, expected *ast.Field", f.Decls[0])
	}
	bin, ok := field.Value.(*ast.BinaryExpr)
	if !ok {
		t.Fatalf("got %T, expected *ast.BinaryExpr", field.Value)
	}
	if bin.Op != token.SUB {
		t.Errorf("got op %s, expected %s", bin.Op, token.SUB)
	}
	un, ok := bin.Y.(*ast.UnaryExpr)
	if !ok {
		t.Fatalf("got %T, expected *ast.UnaryExpr", bin.Y)
	}
	if un.Op != token.GTR {
		t.Errorf("got op %s, expected %s", un.Op, token.GTR)
	}
}

// TestFuncLookaheadErrors verifies that the speculative scan that
// distinguishes disabled function syntax from a call of a regular field
// named "func" does not report errors of its own: a genuine scan error in
// the argument list must be reported exactly once, by the real parse.
func TestFuncLookaheadErrors(t *testing.T) {
	_, err := parser.ParseFile("input", `x: func("a\q")`, parser.AllErrors)
	var msgs []string
	for _, e := range cueerrors.Errors(err) {
		msgs = append(msgs, e.Error())
	}
	want := []string{"unknown escape sequence"}
	if !slices.Equal(msgs, want) {
		t.Errorf("got errors %q, expected %q", msgs, want)
	}
}

func printParserErrorsWithPaths(buf *bytes.Buffer, file *ast.File, err error) {
	cfg := &cueerrors.Config{
		Cwd:     ".",
		ToSlash: true,
	}
	for _, e := range cueerrors.Errors(err) {
		var single bytes.Buffer
		cueerrors.Print(&single, e, cfg)
		text := single.String()
		if path := parserPathForPos(file, e.Position()); path != "" {
			if i := strings.IndexByte(text, '\n'); i >= 0 {
				text = path + ": " + text[:i] + text[i:]
			} else {
				text = path + ": " + text
			}
		}
		buf.WriteString(text)
	}
}

func parserPathForPos(file *ast.File, pos token.Pos) string {
	if file == nil || !pos.IsValid() {
		return ""
	}
	var (
		stack  []string
		best   string
		pushed = map[*ast.Field]bool{}
	)
	ast.Walk(file, func(n ast.Node) bool {
		f, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		if !nodeContainsPos(f, pos) {
			return false
		}
		name, _, err := ast.LabelName(f.Label)
		if err != nil || name == "" {
			return true
		}
		pushed[f] = true
		stack = append(stack, name)
		best = strings.Join(stack, ".")
		return true
	}, func(n ast.Node) {
		f, ok := n.(*ast.Field)
		if !ok || !pushed[f] {
			return
		}
		stack = stack[:len(stack)-1]
	})
	return best
}

func nodeContainsPos(n ast.Node, pos token.Pos) bool {
	start := n.Pos()
	end := n.End()
	return start.IsValid() && end.IsValid() &&
		start.Compare(pos) <= 0 && pos.Compare(end) <= 0
}

// parseExprString is a convenience function for obtaining the AST of an
// expression x. The position information recorded in the AST is undefined. The
// filename used in error messages is the empty string.
func parseExprString(x string) (ast.Expr, error) {
	return parser.ParseExpr("", []byte(x))
}

func TestParseExpr(t *testing.T) {
	// just kicking the tires:
	// a valid arithmetic expression
	src := "a + b"
	x, err := parseExprString(src)
	if err != nil {
		t.Errorf("ParseExpr(%q): %v", src, err)
	}
	// sanity check
	if _, ok := x.(*ast.BinaryExpr); !ok {
		t.Errorf("ParseExpr(%q): got %T, want *BinaryExpr", src, x)
	}

	// an invalid expression
	src = "a + *"
	x, err = parseExprString(src)
	if err == nil {
		t.Errorf("ParseExpr(%q): got no error", src)
	}
	// The partial result is returned along with the error.
	if got, want := fmt.Sprintf("%T", x), "*ast.BinaryExpr"; got != want {
		t.Errorf("ParseExpr(%q): got %s, want %s", src, got, want)
	}

	// a bare operator must not crash (issue found via fuzzing)
	src = "=="
	if _, err := parseExprString(src); err == nil {
		t.Errorf("ParseExpr(%q): got no error", src)
	}

	// an alias at the top level of an expression must not crash;
	// see https://cuelang.org/issue/4442. The old prefix alias syntax is
	// only accepted below v0.18.0, where aliasv2 is stable;
	// from v0.18.0 on it must report an error rather than crash.
	src = "[A=0]"
	if _, err := parser.ParseExpr("", []byte(src), parser.Version(oldAliasVersion)); err != nil {
		t.Errorf("ParseExpr(%q): %v", src, err)
	}
	if _, err := parseExprString(src); err == nil {
		t.Errorf("ParseExpr(%q): got no error", src)
	}

	// a comma is not permitted unless automatically inserted
	src = "a + b\n"
	if _, err := parseExprString(src); err != nil {
		t.Errorf("ParseExpr(%q): got error %s", src, err)
	}
	src = "a + b;"
	if _, err := parseExprString(src); err == nil {
		t.Errorf("ParseExpr(%q): got no error", src)
	}

	// check resolution
	src = "{ foo: bar, bar: foo }"
	x, err = parseExprString(src)
	if err != nil {
		t.Fatalf("ParseExpr(%q): %v", src, err)
	}
	for _, d := range x.(*ast.StructLit).Elts {
		v := d.(*ast.Field).Value.(*ast.Ident)
		if v.Scope == nil {
			t.Errorf("ParseExpr(%q): scope of field %v not set", src, v.Name)
		}
		if v.Node == nil {
			t.Errorf("ParseExpr(%q): scope of node %v not set", src, v.Name)
		}
	}

	// various other stuff following a valid expression
	const validExpr = "a + b"
	const anything = "dh3*#D)#_"
	for _, c := range "!)]};," {
		src := validExpr + string(c) + anything
		if _, err := parseExprString(src); err == nil {
			t.Errorf("ParseExpr(%q): got no error", src)
		}
	}

	// invalid UTF-8 must be rejected even when there are many errors,
	// triggering the "too many errors" bail-out in the parser.
	src = "(\xfa\x00\x00\xfa%%\"\n0"
	if _, err := parseExprString(src); err == nil {
		t.Errorf("ParseExpr(%q): got no error for invalid UTF-8", src)
	}

	// Scanner errors count towards the same bail-out as parser errors,
	// so a long run of garbage does not collect an error per line.
	src = strings.Repeat("\x01\n", 1000)
	_, err = parseExprString(src)
	if n := len(cueerrors.Errors(err)); n == 0 || n > 11 {
		t.Errorf("ParseExpr(1000 lines of garbage): got %d errors, want 1 to 11", n)
	}
}

// TestNestingDepthLimit checks that input nested far more deeply than any
// realistic document is rejected with an error rather than recursing until
// the Go runtime aborts the program.
func TestNestingDepthLimit(t *testing.T) {
	// The parser's nesting limits for recursive and iteratively built syntax,
	// as reported by its errors.
	const (
		maxNestLevel  = 10_000
		maxChainLevel = 100_000
	)
	for _, tc := range []struct {
		name        string
		open, close string
		depth       int
		wantErr     bool
	}{
		// Just past maxNestLevel in each recursive syntactic form.
		{"lists", "[", "]", maxNestLevel + 1, true},
		{"structs", "{a:", "}", maxNestLevel + 1, true},
		{"parens", "(", ")", maxNestLevel + 1, true},
		{"unary", "!", "", maxNestLevel + 1, true},
		{"calls", "len(", ")", maxNestLevel + 1, true},
		{"calls_within", "len(", ")", maxNestLevel - 100, false},
		{"parens_within", "(", ")", maxNestLevel - 100, false},
		{"func_calls_within", "func(", ")", maxNestLevel - 100, false},

		// Syntax built iteratively may nest further, up to maxChainLevel.
		{"fields_within", "a: ", "", maxNestLevel + 1, false},
		{"binary_within", "1+", "", maxNestLevel + 1, false},
		{"indexes_within", "", "[0]", maxNestLevel + 1, false},
		{"fields_past", "a: ", "", maxChainLevel + 1, true},
		{"binary_past", "1+", "", maxChainLevel + 1, true},
		{"indexes_past", "", "[0]", maxChainLevel + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := strings.Repeat(tc.open, tc.depth) + "1" + strings.Repeat(tc.close, tc.depth)
			_, err := parser.ParseFile("", src)
			if gotErr := err != nil; gotErr != tc.wantErr {
				t.Fatalf("got error %v, want error: %v", err, tc.wantErr)
			}
			if err != nil {
				limit := maxNestLevel
				if tc.depth > maxChainLevel {
					limit = maxChainLevel
				}
				if want := fmt.Sprintf("nesting depth of %d", limit); !strings.Contains(err.Error(), want) {
					t.Fatalf("got %v, want an error containing %q", err, want)
				}
			}
		})
	}
}

func TestImports(t *testing.T) {
	var imports = map[string]bool{
		`"a"`:        true,
		`"a/b"`:      true,
		`"a.b"`:      true,
		`'m\x61th'`:  false,
		`#"a"#`:      false,
		`"greek/αβ"`: true,
		`""`:         false,

		// Invalid characters, spelled out as escape sequences
		// and written directly. For example, `"\x00"` tests
		// an escaped NUL, while "\"\x00\"" tests an actual NUL byte.
		`"\x00"`:       false,
		"\"\x00\"":     false,
		`"\x7f"`:       false,
		"\"\x7f\"":     false,
		`"a!"`:         false,
		`"a b"`:        false,
		`"a\\b"`:       false,
		"\"`a`\"":      false,
		`"\x80\x80"`:   false,
		"\"\x80\x80\"": false,
		`"\xFFFD"`:     false,
		"\"\uFFFD\"":   false,
	}
	for path, isValid := range imports {
		t.Run(path, func(t *testing.T) {
			src := fmt.Sprintf("package p, import %s", path)
			_, err := parser.ParseFile("", src)
			switch {
			case err != nil && isValid:
				t.Errorf("ParseFile(%s): got %v; expected no error", src, err)
			case err == nil && !isValid:
				t.Errorf("ParseFile(%s): got no error; expected one", src)
			}
		})
	}
}

// TestIncompleteSelection ensures that an incomplete selector
// expression is parsed as a (blank) *SelectorExpr, not a
// *BadExpr.
func TestIncompleteSelection(t *testing.T) {
	for _, src := range []string{
		"{ a: fmt. }",         // at end of object
		"{ a: fmt.\n0.0: x }", // not at end of struct
	} {
		t.Run("", func(t *testing.T) {
			f, err := parser.ParseFile("", src)
			if err == nil {
				t.Fatalf("ParseFile(%s) succeeded unexpectedly", src)
			}

			const wantErr = "expected selector"
			if !strings.Contains(err.Error(), wantErr) {
				t.Errorf("ParseFile returned wrong error %q, want %q", err, wantErr)
			}

			var sel *ast.SelectorExpr
			ast.Walk(f, func(n ast.Node) bool {
				if n, ok := n.(*ast.SelectorExpr); ok {
					sel = n
				}
				return true
			}, nil)
			if sel == nil {
				t.Fatalf("found no *SelectorExpr: %#v %s", f.Decls[0], astinternal.DebugStr(f))
			}
			const wantSel = "&{fmt 1:9 _ {<nil> <nil>} {{}}}"
			if fmt.Sprint(sel) != wantSel {
				t.Fatalf("found selector %v, want %s", sel, wantSel)
			}
		})
	}
}

func TestLanguageVersionInPositions(t *testing.T) {
	const src = `package p

a: b: 1
`
	checkAll := func(f *ast.File, want string) {
		t.Helper()
		ast.Walk(f, func(n ast.Node) bool {
			if got := n.Pos().LanguageVersion(); got != want {
				t.Errorf("%T position = %q; want %q", n, got, want)
			}
			return true
		}, nil)
	}

	// The version is recorded in the token.File, so every position in the
	// file reports it, not just the file's own.
	f, err := parser.ParseFile("input", src, parser.Version("v0.17.0"))
	if err != nil {
		t.Fatal(err)
	}
	checkAll(f, "v0.17.0")

	// Parsing without an explicit version resolves to the current one.
	f, err = parser.ParseFile("input", src)
	if err != nil {
		t.Fatal(err)
	}
	checkAll(f, cueversion.LanguageVersion())
}

func TestParseExprExperiments(t *testing.T) {
	// ParseExpr records the experiments implied by the configured language
	// version on the returned positions, as ParseFile does, so that
	// consumers can resolve which experiments apply to the expression.
	x, err := parser.ParseExpr("input", "self")
	if err != nil {
		t.Fatal(err)
	}
	exp := x.Pos().Experiment()
	if got, want := exp.LanguageVersion(), cueversion.LanguageVersion(); got != want {
		t.Errorf("default version = %q; want %q", got, want)
	}
	if !exp.AliasV2 {
		t.Errorf("aliasv2 not enabled at the default version, where it is stable")
	}

	x, err = parser.ParseExpr("input", "self", parser.Version("v0.17.0"))
	if err != nil {
		t.Fatal(err)
	}
	exp = x.Pos().Experiment()
	if got, want := exp.LanguageVersion(), "v0.17.0"; got != want {
		t.Errorf("pinned version = %q; want %q", got, want)
	}
	if exp.AliasV2 {
		t.Errorf("aliasv2 enabled at v0.17.0, where it is not yet stable")
	}
}

func TestVersionOption(t *testing.T) {
	// An empty version selects the current one, so that a caller whose
	// version may be unset can pass it on rather than guarding the call.
	if got := parser.NewConfig(parser.Version("")).Version; got != cueversion.LanguageVersion() {
		t.Errorf("empty version = %q; want %q", got, cueversion.LanguageVersion())
	}
	if got := parser.NewConfig(parser.Version("v0.17.0")).Version; got != "v0.17.0" {
		t.Errorf("pinned version = %q; want %q", got, "v0.17.0")
	}
	// It selects it rather than standing aside, so the options compose in
	// either order, as any other option does.
	if got := parser.NewConfig(parser.Version("v0.17.0"), parser.Version("")).Version; got != cueversion.LanguageVersion() {
		t.Errorf("empty version after a pinned one = %q; want %q", got, cueversion.LanguageVersion())
	}
	// A non-empty version must still be valid semver.
	defer func() {
		if recover() == nil {
			t.Error(`Version("nope") did not panic`)
		}
	}()
	parser.Version("nope")
}

// TestMultilineQuotes checks that three or more unescaped quotes in the
// middle or at the end of a line of a multiline string, which look like its
// closing delimiter, are an error from language version v0.19.0, reported at
// the first quote of each run, and text before it. The literal keeps its
// value either way.
func TestMultilineQuotes(t *testing.T) {
	const (
		msg      = `three quotes in a multiline string: closing quotes need a line of their own; escape a quote (\""") to include them`
		msgBytes = `three quotes in a multiline string: closing quotes need a line of their own; escape a quote (\''') to include them`
		msgRaw   = `three quotes in a multiline string: closing quotes need a line of their own; escape a quote (\#""") to include them`
		notTerm  = "string literal not terminated"
	)
	testCases := []struct {
		name string
		lit  string   // the value of field x; field v follows
		src  string   // the whole file, if not given by lit
		old  []string // the errors at v0.18.0
		new  []string // the errors at v0.19.0
	}{{
		name: "middle of a line", // d07
		lit:  "\"\"\"\n\ta \"\"\" b\n\t\"\"\"",
		new:  []string{"2:4: " + msg},
	}, {
		name: "end of a line", // d08
		lit:  "\"\"\"\n\ta \"\"\"\n\t\"\"\"",
		new:  []string{"2:4: " + msg},
	}, {
		name: "five quotes", // d16
		lit:  "\"\"\"\n\ta \"\"\"\"\" b\n\t\"\"\"",
		new:  []string{"2:4: " + msg},
	}, {
		name: "two runs on a line",
		lit:  "\"\"\"\n\ta \"\"\" b \"\"\"\n\t\"\"\"",
		new:  []string{"2:4: " + msg, "2:10: " + msg},
	}, {
		name: "raw literal", // r07
		lit:  "#\"\"\"\n\ta \"\"\"# b\n\t\"\"\"#",
		new:  []string{"2:4: " + msgRaw},
	}, {
		name: "bytes literal", // b02
		lit:  "'''\n\ta ''' b\n\t'''",
		new:  []string{"2:4: " + msgBytes},
	}, {
		name: "escaped",
		lit:  "\"\"\"\n\ta \\\"\"\" b\n\t\"\"\"",
	}, {
		name: "five quotes escaped",
		lit:  "\"\"\"\n\ta \"\"\\\"\"\" b\n\t\"\"\"",
	}, {
		name: "raw literal escaped",
		lit:  "#\"\"\"\n\ta \\#\"\"\"# b\n\t\"\"\"#",
	}, {
		name: "raw literal without its #s",
		lit:  "#\"\"\"\n\ta \"\"\" b\n\t\"\"\"#",
	}, {
		name: "other quote kind",
		lit:  "\"\"\"\n\ta ''' b\n\t\"\"\"",
	}, {
		name: "before an interpolation",
		lit:  "\"\"\"\n\ta \"\"\" \\(v)\n\t\"\"\"",
		new:  []string{"2:4: " + msg},
	}, {
		name: "between interpolations",
		lit:  "\"\"\"\n\t\\(v) \"\"\" \\(v)\n\t\"\"\"",
		new:  []string{"2:7: " + msg},
	}, {
		name: "after an interpolation",
		lit:  "\"\"\"\n\t\\(v) \"\"\"\n\t\"\"\"",
		new:  []string{"2:7: " + msg},
	}, {
		name: "raw interpolation",
		lit:  "#\"\"\"\n\t\\#(v) \"\"\"# \"\"\"\n\t\"\"\"#",
		new:  []string{"2:8: " + msgRaw},
	}, {
		name: "unterminated",
		lit:  "\"\"\"\n\ta \"\"\" b\n",
		old:  []string{"1:4: " + notTerm},
		new:  []string{"1:4: " + notTerm, "2:4: " + msg},
	}, {
		name: "CRLF line endings",
		lit:  "\"\"\"\r\n\r\n\ta\r\n\tb \"\"\" c\r\n\t\"\"\"",
		new:  []string{"4:4: " + msg},
	}, {
		// The scanner tries the closing delimiter only at the first quote
		// of the line, and reads the run as text.
		name: "raw literal, longer run at the start of a line",
		lit:  "#\"\"\"\n\t\"\"\"\"# b\n\t\"\"\"#",
		new:  []string{"2:2: " + msgRaw},
	}, {
		// The literal is scanned before the parser knows the file's version.
		name: "first declaration of a file",
		src:  "\"\"\"\n\ta \"\"\" b\n\t\"\"\"\n",
		new:  []string{"2:4: " + msg},
	}, {
		name: "first declaration after a package clause",
		src:  "package p\n\n\"\"\"\n\ta \"\"\" b\n\t\"\"\"\n",
		new:  []string{"4:4: " + msg},
	}, {
		name: "version attribute",
		src:  "@version(v0.19.0)\n\npackage p\n\n\"\"\"\n\ta \"\"\" b\n\t\"\"\"\n",
		old:  []string{"6:4: " + msg},
		new:  []string{"6:4: " + msg},
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			src := tc.src
			if src == "" {
				src = "x: " + tc.lit + "\nv: \"V\"\n"
			}
			parse := func(version string, want []string) *ast.File {
				t.Helper()
				f, err := parser.ParseFile("input", src, parser.Version(version), parser.AllErrors)
				var got []string
				for _, e := range cueerrors.Errors(err) {
					pos := e.Position()
					got = append(got, fmt.Sprintf("%d:%d: %v", pos.Line(), pos.Column(), e))
				}
				if !slices.Equal(got, want) {
					t.Errorf("at %s:\ngot  %q\nwant %q", version, got, want)
				}
				return f
			}
			before := parse("v0.18.0", tc.old)
			after := parse("v0.19.0", tc.new)
			if before == nil || after == nil {
				return
			}
			if b, a := astinternal.DebugStr(before), astinternal.DebugStr(after); b != a {
				t.Errorf("the literal changed with the version:\n%s\n%s", b, a)
			}
		})
	}
}

// TestEnd checks the End of the last declaration in each input, and that
// of every literal.
//
// Inputs which are not correctly terminated are adapted from
// https://go-review.googlesource.com/c/go/+/559436 and
// https://go.dev/cl/202581: the last declaration's End must be the end
// of the file, without going past it.
//
// Multiline strings with CRLF line endings are adapted from
// https://go.dev/issue/76031: the scanner strips their carriage returns
// from [ast.BasicLit.Value].
func TestEnd(t *testing.T) {
	for _, tc := range []struct {
		in      string
		wantErr bool
		end     string
		lits    string
	}{
		{"x: {a: int, b: int}\ny: x.", true, "2:6", ""},
		{"a: {", true, "1:5", ""},
		{"a: [1, 2", true, "1:9", "1:6 1:9"},
		{"a: [", true, "1:5", ""},
		{"a: (1", true, "1:6", "1:6"},
		{"a: b[1", true, "1:7", "1:7"},
		{"a: b[1:2", true, "1:9", "1:7 1:9"},
		{"a: f(1", true, "1:7", "1:7"},
		{"a: f(", true, "1:6", ""},
		{"import (\"a\"\n\"b\"", true, "2:4", "1:12 2:4"},

		{"x: \"a\"\ny: 12\nz: null", false, "3:8", "1:7 2:6 3:8"},
		{"x: \"\"\"\n\ta\n\tb\n\t\"\"\"\n", false, "4:5", "4:5"},
		{"x: \"\"\"\r\n\ta\r\n\tb\r\n\t\"\"\"\r\n", false, "4:5", "4:5"},
		{"x: '''\r\n\ta\r\n\t'''\r\n", false, "3:5", "3:5"},
		{"x: \"\"\"\r\n\ta\\(1)\r\n\tb\\(2)\r\n\t\"\"\"\r\n", false, "4:5", "2:5 2:6 3:5 3:6 4:5"},
	} {
		f, err := parser.ParseFile("", tc.in)
		if gotErr := err != nil; gotErr != tc.wantErr {
			t.Errorf("%q: error = %v, want error: %v", tc.in, err, tc.wantErr)
		}
		if len(f.Decls) == 0 {
			t.Errorf("%q: no declarations", tc.in)
			continue
		}
		end := f.Decls[len(f.Decls)-1].End()
		if got := end.String(); got != tc.end {
			t.Errorf("%q: end = %s, want %s", tc.in, got, tc.end)
		}
		var lits []string
		ast.Walk(f, func(n ast.Node) bool {
			if x, ok := n.(*ast.BasicLit); ok {
				lits = append(lits, x.End().String())
			}
			return true
		}, nil)
		if got := strings.Join(lits, " "); got != tc.lits {
			t.Errorf("%q: literal ends = %s, want %s", tc.in, got, tc.lits)
		}
	}
}

// For debugging, do not delete.
func TestX(t *testing.T) {
	t.Skip()

	f, err := parser.ParseFile("input", `
	`, parser.ParseComments)
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	t.Error(astinternal.DebugStr(f))
}

func TestPostfixAlias(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantAlias bool
		wantDual  bool
		wantLabel string
		wantField string
	}{
		{
			name:      "simple form",
			input:     "@experiment(aliasv2)\na~X: 1",
			wantAlias: true,
			wantDual:  false,
			wantField: "X",
		},
		{
			name:      "dual form",
			input:     "@experiment(aliasv2)\na~(K,V): 1",
			wantAlias: true,
			wantDual:  true,
			wantLabel: "K",
			wantField: "V",
		},
		{
			name:      "no alias",
			input:     "a: 1",
			wantAlias: false,
		},
		{
			name:      "with optional",
			input:     "@experiment(aliasv2)\na~X?: 1",
			wantAlias: true,
			wantField: "X",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := parser.ParseFile("test.cue", []byte(tt.input), parser.ParseComments)
			if err != nil {
				t.Fatalf("ParseFile failed: %v", err)
			}

			if len(f.Decls) == 0 {
				t.Fatal("Expected at least one declaration")
			}

			// Find the first field declaration (skip over attributes)
			var field *ast.Field
			for _, decl := range f.Decls {
				if f, ok := decl.(*ast.Field); ok {
					field = f
					break
				}
			}
			if field == nil {
				t.Fatal("Expected at least one *ast.Field")
			}

			if tt.wantAlias {
				if field.Alias == nil {
					t.Fatal("Expected alias to be non-nil")
				}

				if field.Alias.Field == nil {
					t.Fatal("Expected Field identifier to be non-nil")
				}

				if got := field.Alias.Field.Name; got != tt.wantField {
					t.Errorf("Field.Name = %q, want %q", got, tt.wantField)
				}

				if tt.wantDual {
					if field.Alias.Label == nil {
						t.Fatal("Expected Label identifier to be non-nil for dual form")
					}
					if got := field.Alias.Label.Name; got != tt.wantLabel {
						t.Errorf("Label.Name = %q, want %q", got, tt.wantLabel)
					}
					if !field.Alias.Lparen.IsValid() {
						t.Error("Expected Lparen to be valid for dual form")
					}
				} else {
					if field.Alias.Label != nil {
						t.Error("Expected Label to be nil for simple form")
					}
					if field.Alias.Lparen.IsValid() {
						t.Error("Expected Lparen to be invalid for simple form")
					}
				}
			} else {
				if field.Alias != nil {
					t.Errorf("Expected alias to be nil, got %+v", field.Alias)
				}
			}
		})
	}
}
