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

package yaml

import (
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
	"go.yaml.in/yaml/v3"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
)

func TestEncodeFile(t *testing.T) {
	testCases := []struct {
		name string
		in   string
		out  string
	}{{
		name: "foo",
		in: `
		package test

		seq: [
			1, 2, 3, {
				a: 1
				b: 2
			}
		]
		a: b: c: 3
		b: {
			x: 0
			y: 1
			z: 2
		}
		`,
		out: `
seq:
  - 1
  - 2
  - 3
  - a: 1
    b: 2
a:
  b:
    c: 3
b:
  x: 0
  "y": 1
  z: 2
		`,
	}, {
		name: "oneLineFields",
		in: `
		seq: [1, 2, 3]
		map: {a: 3}
		str: "str"
		int: 1K
		bin: 0b11
		hex: 0x11
		dec: .3
		dat: '\x80'
		nil: null
		yes: true
		non: false
		`,
		out: `
seq: [1, 2, 3]
map: {a: 3}
str: str
int: 1000
bin: 0b11
hex: 0x11
dec: .3
dat: !!binary gA==
nil: null
"yes": true
non: false
`,
	}, {
		// Numbers are kept as written where Go's math/big parses them,
		// and normalized otherwise.
		name: "numberForms",
		in: `
		a: 1_000
		b: 0o17
		c: 0XFF
		d: 0b1_01
		e: 0x1_F
		f: 1e10
		g: 1.5E3
		h: 1_000.5
		i: 2e-3
		j: .5e3
		k: 1.
		l: 1Ki
		m: 1.5M
		n: 1_0Ki
		o: 123456789012345678901234567890
		`,
		out: `
a: 1_000
b: 0o17
c: 0XFF
d: 0b1_01
e: 0x1_F
"f": 1e10
g: 1.5E3
h: 1_000.5
i: 2e-3
j: .5e3
k: 1.
l: 1024
m: 1500000
"n": 10240
o: 123456789012345678901234567890
`,
	}, {
		// Scalars inside single-line flow collections need quoting for
		// characters which are special in flow context, such as commas,
		// braces, and colons. Scalars beginning with the "?" indicator
		// and keys containing newlines need quoting in any context.
		name: "quoting",
		in: `
		v: {a: "x,y", b: 2}
		w: ["x,y", "z"]
		u: {a: "x}y"}
		fk: {"x,y": 1}
		c: {a: "a:b", u: "http://x/y"}
		"k\nl": 3
		q: "?"
		r: "? q"
		s: "?x"
		`,
		out: `
v: {a: 'x,y', b: 2}
w: ['x,y', z]
u: {a: 'x}y'}
fk: {'x,y': 1}
c: {a: 'a:b', u: 'http://x/y'}
? |-
  k
  l
: 3
q: '?'
r: '? q'
s: ?x
`,
	}, {
		// Strings that YAML 1.1 decoders resolve as numbers or values:
		// its integers and floats allow underscores, including in
		// sexagesimal numbers, and "=" is the default value key.
		name: "yaml11Values",
		in: `
		a: "1_:0"
		b: "190_0:20"
		c: "0x_"
		d: "0b_"
		e: "="
		"0x_": 1
		`,
		out: `
a: "1_:0"
b: "190_0:20"
c: "0x_"
d: "0b_"
e: "="
"0x_": 1
`,
	}, {
		name: "comments",
		in: `
// Document

// head 1
f1: 1
// foot 1

// head 2
f2: 2 // line 2

// intermezzo f2
//
// with multiline

// head 3
f3:
	// struct doc
	{
		a: 1
	}

f4: {
} // line 4

// Trailing
`,
		out: `
# Document

# head 1
f1: 1
# foot 1

# head 2
f2: 2 # line 2

# intermezzo f2
#
# with multiline

# head 3
f3:
  # struct doc
  a: 1
f4: {} # line 4

# Trailing
`,
	}, {
		name: "embed",
		in: `
	// hex
	0xabc // line
	// trail
	`,
		out: `
# hex
0xabc # line
# trail
`,
	}, {
		// TODO: support this at some point
		name: "anchors",
		in: `
		a: b
		b: 3
		`,
		out: "yaml: unsupported node b (*ast.Ident)",
	}, {
		name: "errors",
		in: `
			m: {
				a: 1
				b: 3
			}
			c: [1, [for x in m {x}]]
			`,
		out: "yaml: unsupported node for x in m {x} (*ast.Comprehension)",
	}, {
		name: "disallowMultipleEmbeddings",
		in: `
		1
		1
		`,
		out: "yaml: multiple embedded values",
	}, {
		// An unsupported node next to an embedding is reported as such.
		name: "disallowEllipsis",
		in: `
		a: {"x", ...}
		`,
		out: "yaml: unsupported node ... (*ast.Ellipsis)",
	}, {
		name: "disallowDefinitions",
		in:   `#a: 2 `,
		out:  "yaml: definition or hidden fields not allowed",
	}, {
		name: "disallowHidden",
		in:   `_a: 2 `,
		out:  "yaml: definition or hidden fields not allowed",
	}, {
		name: "disallowOptionals",
		in:   `a?: 2`,
		out:  "yaml: optional fields not allowed",
	}, {
		name: "disallowBulkOptionals",
		in:   `[string]: 2`,
		out:  "yaml: only literal labels allowed",
	}, {
		name: "noImports",
		in: `
		import "foo"

		a: 1
		`,
		out: `yaml: unsupported node import "foo" (*ast.ImportDecl)`,
	}, {
		name: "disallowEmbeddingWithFields",
		in: `
		1
		a: 2
		`,
		out: "yaml: embedding mixed with fields",
	}, {
		name: "prometheus",
		in: `
		{
			receivers: [{
				name: "pager"
				slack_configs: [{
					text: """
						{{ range .Alerts }}{{ .Annotations.description }}
						{{ end }}
						"""
					channel:       "#cloudmon"
					send_resolved: true
				}]
			}]
			route: {
				receiver: "pager"
				group_by: ["alertname", "cluster"]
			}
		}`,
		out: `
receivers:
  - name: pager
    slack_configs:
      - text: |-
          {{ range .Alerts }}{{ .Annotations.description }}
          {{ end }}
        channel: '#cloudmon'
        send_resolved: true
route:
  receiver: pager
  group_by: [alertname, cluster]
		`,
	}, {
		name: "yaml_tag_scalar",
		in: `
		key: "value" @yaml(,tag="!Custom")
		env: "VAR_NAME" @yaml(,tag="!Env")
		`,
		out: `
key: !Custom value
env: !Env VAR_NAME
		`,
	}, {
		name: "yaml_tag_sequence",
		in: `
		lookup: ["table", ["key", "value"]] @yaml(,tag="!Find")
		items: [1, 2, 3] @yaml(,tag="!Seq")
		`,
		out: `
lookup: !Find [table, [key, value]]
items: !Seq [1, 2, 3]
		`,
	}, {
		name: "yaml_tag_mapping",
		in: `
		config: {
			key: "value"
			count: 42
		} @yaml(,tag="!Map")
		`,
		out: `
config: !Map
  key: value
  count: 42
		`,
	}, {
		name: "yaml_tag_mixed",
		in: `
		plain: "no-tag"
		tagged: "has-tag" @yaml(,tag="!Custom")
		nested: {
			field: "value" @yaml(,tag="!Nested")
		}
		`,
		out: `
plain: no-tag
tagged: !Custom has-tag
nested:
  field: !Nested value
		`,
	}, {
		// TODO: the verbatim tag is wrongly written as a local tag with
		// "<" and ">" escaped, which decodes as a different tag.
		name: "yaml_tag_verbatim",
		in: `
		custom: "value" @yaml(,tag="!<tag:example.com,2000:app/foo>")
		`,
		out: `
custom: !%3Ctag:example.com,2000:app/foo%3E value
		`,
	}, {
		// TODO: as above, the verbatim tag is wrongly escaped.
		name: "yaml_tag_url",
		in: `
		item: "value" @yaml(,tag="!<https://example.com/schema/v1>")
		`,
		out: `
item: !%3Chttps://example.com/schema/v1%3E value
		`,
	}, {
		// A URI is written as a verbatim tag.
		name: "yaml_tag_uri",
		in: `
		b: "v" @yaml(,tag="tag:example.com,2000:app/B")
		`,
		out: `
b: !<tag:example.com,2000:app/B> v
		`,
	}, {
		// Characters a tag cannot carry are percent-escaped.
		// TODO: as above, the verbatim tags are wrongly escaped, and an
		// existing escape is wrongly escaped again.
		// TODO: "," ends a tag in a flow collection, so escape it too.
		name: "yaml_tag_escape",
		in: `
		a: "x" @yaml(,tag="!a!b,c")
		b: ["y"] @yaml(,tag="!!my type")
		c: "z" @yaml(,tag="!<!a b>")
		d: "w" @yaml(,tag="!a%21b")
		e: "v" @yaml(,tag="!<tag:example.com,2000:a%20b%zz%C3%A9>")
		g: "u" @yaml(,tag="!<%21f>")
		h: "t" @yaml(,tag="!!%21g")
		i: "s" @yaml(,tag="!h%20%C3")
		`,
		out: `
a: !a%21b,c x
b: !!my%20type ["y"]
c: !%3C%21a%20b%3E z
d: !a%2521b w
e: !%3Ctag:example.com,2000:a%2520b%25zz%25C3%25A9%3E v
g: !%3C%2521f%3E u
h: !!%2521g "t"
i: !h%2520%25C3 s
		`,
	}, {
		// The core tags are abbreviated with "!!", and omitted where the
		// value resolves to them anyway.
		// TODO: as above, the verbatim tags of b and c are wrongly escaped.
		name: "yaml_tag_core_uri",
		in: `
		a: "v" @yaml(,tag="tag:yaml.org,2002:str")
		b: "w" @yaml(,tag="!<tag:yaml.org,2002:str>")
		c: "w" @yaml(,tag="!<tag:yaml.org,2002:int>")
		`,
		out: `
a: v
b: !%3Ctag:yaml.org,2002:str%3E w
c: !%3Ctag:yaml.org,2002:int%3E w
		`,
	}, {
		// A verbatim tag whose body yaml.v3 would read as the
		// non-specific or a core tag is written as a local tag.
		// TODO: write "!<!!foo>" as a verbatim tag, and reject "!<!>",
		// as the goccy encoder does.
		name: "yaml_tag_verbatim_handle",
		in: `
		a: "v" @yaml(,tag="!<!!foo>")
		b: "v" @yaml(,tag="!<!>")
		`,
		out: `
a: !%3C%21%21foo%3E v
b: !%3C%21%3E v
		`,
	}, {
		// An untagged embedding keeps the tag of its value.
		name: "yaml_tag_embed_untagged",
		in: `
		{'\x80'}
		`,
		out: `
!!binary gA==
		`,
	}, {
		// Declaration attributes tag the enclosing value, and a field
		// attribute on that value takes precedence over them.
		name: "yaml_tag_decl",
		in: `
		a: {
			@yaml(,tag="!A")
			b: 1
		}
		c: {"x", @yaml(,tag="!C")} @yaml(,tag="!D")
		`,
		out: `
a: !A
  b: 1
c: !D x
		`,
	}, {
		// Tagged collections and block strings as sequence elements.
		name: "yaml_tag_decl_elements",
		in: `
		l: [{
			@yaml(,tag="!Ref")
			a: 1
			b: 2
		}, {
			[
				"x",
				{"z", @yaml(,tag="!Env")},
			]
			@yaml(,tag="!Join")
		}, {
			"""
			line1
			line2

			"""
			@yaml(,tag="!Text")
		}, [[{
			@yaml(,tag="!Deep")
			c: 1
			d: 2
		}]]] @yaml(,tag="!Format")
		`,
		out: `
l: !Format
  - !Ref
    a: 1
    b: 2
  - !Join
    - x
    - !Env z
  - !Text |
    line1
    line2
  - - - !Deep
        c: 1
        d: 2
		`,
	}, {
		// A declaration attribute in a file tags the document.
		name: "yaml_tag_decl_file",
		in: `
		@yaml(,tag="!Doc")
		a: 1
		`,
		out: `
!Doc
a: 1
		`,
	}, {
		name: "yaml_tag_conflict_field",
		in: `
		a: "x" @yaml(,tag="!A") @yaml(,tag="!B")
		`,
		out: `yaml: conflicting tags "!A" and "!B"`,
	}, {
		name: "yaml_tag_conflict_decl",
		in: `
		a: {"x", @yaml(,tag="!A"), @yaml(,tag="!B")}
		`,
		out: `yaml: conflicting tags "!A" and "!B"`,
	}, {
		name: "yaml_attribute_without_tag",
		in: `
		field: "value" @yaml(,other="ignored")
		`,
		out: `
field: value
		`,
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := parser.ParseFile(tc.name, tc.in, parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			b, err := Encode(f)
			var got string
			if err != nil {
				got = err.Error()
			} else {
				got = strings.TrimSpace(string(b))
			}
			want := strings.TrimSpace(tc.out)
			qt.Assert(t, qt.Equals(got, want))
		})
	}
}

func TestEncodeAST(t *testing.T) {
	comment := func(s string) *ast.CommentGroup {
		return &ast.CommentGroup{List: []*ast.Comment{
			{Text: "// " + s},
		}}
	}
	testCases := []struct {
		name string
		in   ast.Expr
		out  string
	}{{
		in: ast.NewStruct(
			comment("foo"),
			comment("bar"),
			"field", ast.NewString("value"),
			"field2", ast.NewString("value"),
			comment("trail1"),
			comment("trail2"),
		),
		out: `
# foo

# bar

field: value
field2: value

# trail1

# trail2
		`,
	}, {
		in: &ast.StructLit{Elts: []ast.Decl{
			comment("bar"),
			&ast.EmbedDecl{Expr: ast.NewBool(true)},
		}},
		out: `
# bar

true
		`,
	}, {
		// [cue.Value.Syntax] emits embedded expressions bare.
		in: ast.NewList(
			ast.NewString("first"),
			&ast.StructLit{Elts: []ast.Decl{
				ast.NewString("second"),
				&ast.Attribute{Text: `@yaml(,tag="!Env")`},
			}},
		),
		out: `
- first
- !Env second
		`,
	}, {
		// A hand-built AST can hold a number literal which the parser rejects.
		in: &ast.UnaryExpr{
			Op: token.SUB,
			X:  &ast.BasicLit{Kind: token.INT, Value: "1__0"},
		},
		out: `illegal '_' in number`,
	}, {
		// A hand-built AST can hold a string literal which the parser rejects.
		in:  &ast.BasicLit{Kind: token.STRING, Value: `"\z"`},
		out: `invalid string literal "\"\\z\"": invalid syntax`,
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			n, err := encode(tc.in)
			var got string
			if err != nil {
				got = err.Error()
			} else {
				b, err := yaml.Marshal(n)
				if err != nil {
					t.Fatal(err)
				}
				got = strings.TrimSpace(string(b))
			}
			want := strings.TrimSpace(tc.out)
			qt.Assert(t, qt.Equals(got, want))
		})
	}
}
