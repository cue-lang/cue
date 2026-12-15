// Copyright 2026 CUE Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
package cuetxtar

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
)

// stubError implements cueerrors.Error with a fixed Msg() return.
type stubError struct {
	format string
	args   []any
}

func (s stubError) Position() token.Pos         { return token.NoPos }
func (s stubError) InputPositions() []token.Pos { return nil }
func (s stubError) Error() string               { return fmt.Sprintf(s.format, s.args...) }
func (s stubError) Path() []string              { return nil }
func (s stubError) Msg() (string, []any)        { return s.format, s.args }
func TestCheckMsgArgs(t *testing.T) {
	path := testMakePath("field")
	tests := []struct {
		name     string
		args     []any    // actual Msg() args
		expected []string // expected strings passed to checkMsgArgs
		wantFail bool
	}{
		{
			name:     "exact match passes",
			args:     []any{"list", "int"},
			expected: []string{"list", "int"},
		},
		{
			name:     "subset passes — one of two args",
			args:     []any{"list", "int"},
			expected: []string{"list"},
		},
		{
			name:     "subset passes — other arg",
			args:     []any{"list", "int"},
			expected: []string{"int"},
		},
		{
			name:     "order-independent — reversed",
			args:     []any{"list", "int"},
			expected: []string{"int", "list"},
		},
		{
			name:     "extra actual args are allowed",
			args:     []any{"list", "int", "extra"},
			expected: []string{"list", "int"},
		},
		{
			name:     "missing expected arg fails",
			args:     []any{"list"},
			expected: []string{"list", "int"},
			wantFail: true,
		},
		{
			name:     "empty expected always passes",
			args:     []any{"list", "int"},
			expected: nil,
		},
		{
			name:     "no actual args with non-empty expected fails",
			args:     nil,
			expected: []string{"list"},
			wantFail: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &failCapture{TB: t}
			checkMsgArgs(rec, path, stubError{args: tc.args}, tc.expected, "@test(err, args=...)", "")
			if rec.failed != tc.wantFail {
				if tc.wantFail {
					t.Errorf("expected failure but checkMsgArgs passed")
				} else {
					t.Errorf("unexpected failure:\n%s", rec.msgs.String())
				}
			}
		})
	}
}

// testMakePath creates a CUE path from a dot-separated string for test use.
func testMakePath(s string) cue.Path {
	if s == "" {
		return cue.MakePath()
	}
	parts := strings.Split(s, ".")
	sels := make([]cue.Selector, len(parts))
	for i, p := range parts {
		sels[i] = cue.Str(p)
	}
	return cue.MakePath(sels...)
}
func TestParsePosSpecs(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    []posSpec
		wantErr bool
	}{
		{
			name:  "empty brackets",
			input: "[]",
			want:  nil,
		},
		{
			name:  "single relative",
			input: "[0:5]",
			want:  []posSpec{{deltaLine: 0, col: 5}},
		},
		{
			name:  "multiple relative comma-separated",
			input: "[0:5, 1:13, -2:3]",
			want: []posSpec{
				{deltaLine: 0, col: 5},
				{deltaLine: 1, col: 13},
				{deltaLine: -2, col: 3},
			},
		},
		{
			name:    "multiple relative whitespace-only is rejected",
			input:   "[0:5 1:13 -2:3]",
			wantErr: true,
		},
		{
			name:  "absolute form",
			input: "[fixture.cue:3:5]",
			want:  []posSpec{{fileName: "fixture.cue", absLine: 3, col: 5}},
		},
		{
			name:  "mixed relative and absolute",
			input: "[0:5, fixture.cue:1:13]",
			want: []posSpec{
				{deltaLine: 0, col: 5},
				{fileName: "fixture.cue", absLine: 1, col: 13},
			},
		},
		{
			name:    "mixed relative and absolute whitespace-only is rejected",
			input:   "[0:5 fixture.cue:1:13]",
			wantErr: true,
		},
		{
			name:    "missing brackets",
			input:   "0:5",
			wantErr: true,
		},
		{
			name:    "four parts",
			input:   "[a:b:c:d]",
			wantErr: true,
		},
		{
			name:    "non-integer deltaLine",
			input:   "[x:5]",
			wantErr: true,
		},
		{
			name:    "non-integer col",
			input:   "[0:x]",
			wantErr: true,
		},
		{
			name:  "trailing comma only",
			input: "[0:5,]",
			want:  []posSpec{{deltaLine: 0, col: 5}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePosSpecs(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Errorf("expected error, got nil (result: %v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %d specs, want %d: %v", len(got), len(tt.want), got)
			}
			for i, w := range tt.want {
				g := got[i]
				if g != w {
					t.Errorf("spec[%d]: got %+v, want %+v", i, g, w)
				}
			}
		})
	}
}
func TestPermFieldIndices(t *testing.T) {
	tests := []struct {
		name       string
		src        string
		fieldNames []string // nil means all fields
		wantNames  []string
	}{
		{
			name:      "all fields",
			src:       "{\n\ta: 1\n\t@attr()\n\tb: 2\n\tx\n\tc: 3\n}",
			wantNames: []string{"a", "b", "c"},
		},
		{
			name:       "named subset of fields",
			src:        "{\n\ta: 1\n\tb: 2\n\tc: 3\n}",
			fieldNames: []string{"a", "c"},
			wantNames:  []string{"a", "c"},
		},
		{
			name:       "every declaration of a named field",
			src:        "{\n\ta: 1\n\tb: 2\n\ta: 1\n}",
			fieldNames: []string{"a"},
			wantNames:  []string{"a", "a"},
		},
		{
			name:       "no field of that name",
			src:        "{\n\ta: 1\n}",
			fieldNames: []string{"b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expr, err := parser.ParseExpr("test.cue", tt.src)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			lit := expr.(*ast.StructLit)
			var gotNames []string
			for _, idx := range permFieldIndices(lit, tt.fieldNames) {
				gotNames = append(gotNames, labelKey(lit.Elts[idx].(*ast.Field).Label))
			}
			if !slices.Equal(gotNames, tt.wantNames) {
				t.Errorf("got field names %v, want %v", gotNames, tt.wantNames)
			}
		})
	}
}

// makeRec creates an attrRecord from the body of a @test attribute.
func makeRec(path, body string) attrRecord {
	pa, err := parseTestAttr(&ast.Attribute{Text: "@test(" + body + ")"})
	if err != nil {
		panic(err)
	}
	return attrRecord{path: testMakePath(path), parsed: pa}
}

func TestSelectActiveDirectives(t *testing.T) {
	tests := []struct {
		name     string
		records  []attrRecord
		path     string
		wantDirs []string // directive names in source order, with any version suffix
	}{
		{
			name:     "unversioned applies to all",
			records:  []attrRecord{makeRec("field1", "eq")},
			path:     "field1",
			wantDirs: []string{"eq"},
		},
		{
			name: "versioned overrides unversioned",
			records: []attrRecord{
				makeRec("field1", "eq"),
				makeRec("field1", "eq:v3"),
			},
			path:     "field1",
			wantDirs: []string{"eq:v3"},
		},
		{
			name: "versioned skip applies",
			records: []attrRecord{
				makeRec("field1", "eq"),
				makeRec("field1", "skip:v3"),
			},
			path:     "field1",
			wantDirs: []string{"eq", "skip:v3"},
		},
		{
			name: "todo is kept beside a versioned form",
			records: []attrRecord{
				makeRec("field1", "eq"),
				makeRec("field1", "eq:v3"),
				makeRec("field1", "eq:todo"),
			},
			path:     "field1",
			wantDirs: []string{"eq:v3", "eq:todo"},
		},
		{
			name:     "wrong path excluded",
			records:  []attrRecord{makeRec("field2", "eq")},
			path:     "field1",
			wantDirs: nil,
		},
		{
			name: "multiple directives at same path",
			records: []attrRecord{
				makeRec("field1", "eq"),
				makeRec("field1", "err"),
			},
			path:     "field1",
			wantDirs: []string{"eq", "err"},
		},
		{
			// Two err directives with different at= values must both survive.
			name: "multiple err directives with distinct at= values both survive",
			records: []attrRecord{
				makeRec("field1", "err, at=path.a"),
				makeRec("field1", "err, at=path.b"),
			},
			path:     "field1",
			wantDirs: []string{"err", "err"},
		},
		{
			// Several directives of one kind are all checked.
			name: "err directives with same at= value both survive",
			records: []attrRecord{
				makeRec("field1", "err, at=path.a"),
				makeRec("field1", "err, at=path.a"),
			},
			path:     "field1",
			wantDirs: []string{"err", "err"},
		},
		{
			// Each selector of an allows directive is its own assertion.
			name: "allows directives with distinct selectors both survive",
			records: []attrRecord{
				makeRec("field1", "allows, foo"),
				makeRec("field1", "allows, bar"),
			},
			path:     "field1",
			wantDirs: []string{"allows", "allows"},
		},
		{
			name: "allows directives with the same selector both survive",
			records: []attrRecord{
				makeRec("field1", "allows, foo"),
				makeRec("field1", "allows=false, foo"),
			},
			path:     "field1",
			wantDirs: []string{"allows", "allows"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := selectActiveDirectives(indexRecords(tt.records), testMakePath(tt.path))
			var gotDirs []string
			for _, pa := range got {
				dir := pa.directive
				if pa.version != "" {
					dir += ":" + pa.version
				}
				gotDirs = append(gotDirs, dir)
			}
			if !slices.Equal(gotDirs, tt.wantDirs) {
				t.Errorf("got directives %v, want %v", gotDirs, tt.wantDirs)
			}
		})
	}
}

// TestRunShareIDChecks_Negative verifies that runShareIDChecks correctly
// reports an error when two paths do NOT share the same vertex.
// This cannot be expressed as a txtar inline test (we can't annotate "should
// fail"), so it is tested here by calling runShareIDChecks directly with a
// failCapture that captures errors without propagating to the parent test.
func TestRunShareIDChecks_Negative(t *testing.T) {
	ctx := cuecontext.New()
	r := &inlineRunner{}
	t.Run("shared vertices pass", func(t *testing.T) {
		// b: a creates vertex sharing; both paths should deref to the same node.
		v := ctx.CompileString("a: {x: 1}\nb: a")
		rec := &failCapture{TB: t}
		r.runShareIDChecks(rec, v, map[string][]cue.Path{
			"AB": {cue.MakePath(cue.Str("a")), cue.MakePath(cue.Str("b"))},
		})
		if rec.failed {
			t.Errorf("expected shared vertices to pass, got errors:\n%s", rec.msgs.String())
		}
	})
	t.Run("independent structs fail", func(t *testing.T) {
		// a and b are independently defined; they must not share a vertex.
		v := ctx.CompileString("a: {x: 1}\nb: {x: 1}")
		rec := &failCapture{TB: t}
		r.runShareIDChecks(rec, v, map[string][]cue.Path{
			"AB": {cue.MakePath(cue.Str("a")), cue.MakePath(cue.Str("b"))},
		})
		if !rec.failed {
			t.Errorf("expected independent structs to fail shareID check, but it passed")
		}
	})
	t.Run("list element via at=0 shared passes", func(t *testing.T) {
		// l: [a] makes l[0] the same vertex as a.
		v := ctx.CompileString("a: {x: 1}\nl: [a]")
		rec := &failCapture{TB: t}
		r.runShareIDChecks(rec, v, map[string][]cue.Path{
			"EL": {
				cue.MakePath(cue.Str("l"), cue.Index(0)),
				cue.MakePath(cue.Str("a")),
			},
		})
		if rec.failed {
			t.Errorf("expected l[0] and a to be shared, got errors:\n%s", rec.msgs.String())
		}
	})
	t.Run("list element literal not shared fails", func(t *testing.T) {
		// l: [{x: 1}] is a literal; no sharing with a.
		v := ctx.CompileString("a: {x: 1}\nl: [{x: 1}]")
		rec := &failCapture{TB: t}
		r.runShareIDChecks(rec, v, map[string][]cue.Path{
			"EL": {
				cue.MakePath(cue.Str("l"), cue.Index(0)),
				cue.MakePath(cue.Str("a")),
			},
		})
		if !rec.failed {
			t.Errorf("expected list literal element to fail shareID check, but it passed")
		}
	})
}

// TestShareIDPathAliasing checks that collectShareIDsForRoot records the
// path of each annotated sibling, not that of the last sibling visited,
// when the parent path has spare capacity which appended children could
// share.
func TestShareIDPathAliasing(t *testing.T) {
	// @test(shareID=AB) is on "a" and "b", not on the last field "d".
	src := `p: q: r: {
	a: {x: 1}         @test(shareID=AB)
	b: a               @test(shareID=AB)
	c: {x: 2}
	d: {x: 3}
}`
	f, err := parser.ParseFile("test.cue", src, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	records := extractTestAttrs(f, "test.cue", "_")

	r := &inlineRunner{byPath: indexRecords(records)}
	rootPath := cue.MakePath(cue.Str("p"), cue.Str("q"), cue.Str("r"))
	groups := r.collectShareIDsForRoot(records, rootPath)

	paths, ok := groups["AB"]
	if !ok {
		t.Fatal("shareID group 'AB' not found")
	}
	if len(paths) != 2 {
		t.Fatalf("expected 2 paths in group AB, got %d: %v", len(paths), paths)
	}
	want := []string{"p.q.r.a", "p.q.r.b"}
	got := []string{paths[0].String(), paths[1].String()}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestAtDirective verifies that @test(err, at=<path>, ...) navigates to a
// sub-path before checking the error.
func TestAtDirective(t *testing.T) {
	t.Run("at= navigates to sub-field error", func(t *testing.T) {
		ctx := cuecontext.New()
		parent := ctx.CompileString("a: {b: int & string}")
		if parent.LookupPath(cue.MakePath(cue.Str("a"), cue.Str("b"))).Err() == nil {
			t.Fatal("expected a.b to be an error")
		}
		r := &inlineRunner{}
		rec := &failCapture{TB: t}
		pa := parsedTestAttr{directive: "err", errArgs: &errArgs{at: "a.b"}}
		r.runErrAssertion(rec, cue.MakePath(cue.Str("x")), parent, pa)
		if rec.failed {
			t.Errorf("unexpected failure: %s", rec.msgs.String())
		}
	})
	t.Run("at= missing sub-path fails", func(t *testing.T) {
		ctx := cuecontext.New()
		val := ctx.CompileString("a: 1")
		r := &inlineRunner{}
		rec := &failCapture{TB: t}
		pa := parsedTestAttr{directive: "err", errArgs: &errArgs{at: "a.nonexistent"}}
		r.runErrAssertion(rec, cue.MakePath(cue.Str("x")), val, pa)
		if !rec.failed {
			t.Errorf("expected failure for missing sub-path")
		}
	})
	t.Run("at= sub-path not an error fails", func(t *testing.T) {
		ctx := cuecontext.New()
		val := ctx.CompileString("a: {b: 42}")
		r := &inlineRunner{}
		rec := &failCapture{TB: t}
		pa := parsedTestAttr{directive: "err", errArgs: &errArgs{at: "a.b"}}
		r.runErrAssertion(rec, cue.MakePath(cue.Str("x")), val, pa)
		if !rec.failed {
			t.Errorf("expected failure when sub-path is not an error")
		}
	})

	t.Run("isBareAt true for only-at= errArgs", func(t *testing.T) {
		a := internal.ParseAttr(&ast.Attribute{Text: "@test(err, at=b)"})
		ea, err := parseErrArgs(a)
		if err != nil {
			t.Fatal(err)
		}
		if !ea.isBareAt() {
			t.Error("expected isBareAt() true for @test(err, at=b)")
		}
	})

	t.Run("isBareAt false when other flags present", func(t *testing.T) {
		a := internal.ParseAttr(&ast.Attribute{Text: `@test(err, at=b, contains="foo")`})
		ea, err := parseErrArgs(a)
		if err != nil {
			t.Fatal(err)
		}
		if ea.isBareAt() {
			t.Error("expected isBareAt() false when contains= is also set")
		}
	})

	t.Run("isBareAt false when path= set", func(t *testing.T) {
		a := internal.ParseAttr(&ast.Attribute{Text: `@test(err, at=b, path=b)`})
		ea, err := parseErrArgs(a)
		if err != nil {
			t.Fatal(err)
		}
		if ea.isBareAt() {
			t.Error("expected isBareAt() false when path= is also set")
		}
	})

	t.Run("splitAtSegments keeps dots inside parens", func(t *testing.T) {
		got := splitAtSegments("a._name$(mod.test@v0:foo).c")
		want := []string{"a", "_name$(mod.test@v0:foo)", "c"}
		if !slices.Equal(got, want) {
			t.Errorf("splitAtSegments = %q, want %q", got, want)
		}
	})

	t.Run("atPkgQualifier", func(t *testing.T) {
		cases := []struct {
			in, want string
			wantErr  bool
		}{
			{in: "p", want: ":p"},
			{in: "(mod.test@v0:foo)", want: "mod.test@v0:foo"},
			{in: "(foo", wantErr: true},
			{in: "foo)", wantErr: true},
		}
		for _, tc := range cases {
			got, err := atPkgQualifier(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Errorf("atPkgQualifier(%q): got nil error, want error", tc.in)
				}
				continue
			}
			if err != nil {
				t.Errorf("atPkgQualifier(%q): unexpected error: %v", tc.in, err)
			} else if got != tc.want {
				t.Errorf("atPkgQualifier(%q) = %q, want %q", tc.in, got, tc.want)
			}
		}
	})
}

// makeTestPos creates a token.Pos at the given 1-indexed line and column in
// a fresh file with the given name. Each line is allocated lineWidth bytes.
func makeTestPos(filename string, line, col int) token.Pos {
	const lineWidth = 100
	size := line*lineWidth + col
	f := token.NewFile(filename, 0, size)
	for i := 1; i < line; i++ {
		f.AddLine(i * lineWidth)
	}
	return f.Pos((line-1)*lineWidth+(col-1), token.Blank)
}

// TestPosSpecsMatch verifies that posSpecsMatch is order-independent.
func TestPosSpecsMatch(t *testing.T) {
	identity := func(s string) string { return s }
	// Two positions in "in.cue": line 5 col 3 and line 7 col 1.
	pos5_3 := makeTestPos("in.cue", 5, 3)
	pos7_1 := makeTestPos("in.cue", 7, 1)
	// Absolute specs for the same positions (baseLine is irrelevant for absolute).
	spec5_3 := posSpec{fileName: "in.cue", absLine: 5, col: 3}
	spec7_1 := posSpec{fileName: "in.cue", absLine: 7, col: 1}
	t.Run("same order matches", func(t *testing.T) {
		if !posSpecsMatch([]token.Pos{pos5_3, pos7_1}, []posSpec{spec5_3, spec7_1}, 0, identity) {
			t.Error("expected match in same order")
		}
	})
	t.Run("reversed order matches", func(t *testing.T) {
		if !posSpecsMatch([]token.Pos{pos5_3, pos7_1}, []posSpec{spec7_1, spec5_3}, 0, identity) {
			t.Error("expected match with reversed spec order")
		}
	})
	t.Run("wrong position does not match", func(t *testing.T) {
		pos9_2 := makeTestPos("in.cue", 9, 2)
		if posSpecsMatch([]token.Pos{pos5_3, pos9_2}, []posSpec{spec5_3, spec7_1}, 0, identity) {
			t.Error("expected no match for wrong position")
		}
	})
	t.Run("count mismatch does not match", func(t *testing.T) {
		if posSpecsMatch([]token.Pos{pos5_3}, []posSpec{spec5_3, spec7_1}, 0, identity) {
			t.Error("expected no match for count mismatch")
		}
	})
	t.Run("empty positions and specs match", func(t *testing.T) {
		if !posSpecsMatch(nil, nil, 0, identity) {
			t.Error("expected empty slices to match")
		}
	})
}

// TODO(inline): hints should be shown in error messages when they exist.
//
//	Remove this code and cover it in hint.txtar.
func TestHintFlag(t *testing.T) {
	parseAttr := func(src string) (parsedTestAttr, error) {
		f, err := parser.ParseFile("test.cue", src)
		if err != nil {
			return parsedTestAttr{}, err
		}
		field := f.Decls[0].(*ast.Field)
		return parseTestAttr(field.Attrs[0])
	}

	t.Run("hint= is parsed into pa.hint", func(t *testing.T) {
		pa, err := parseAttr(`x: 1 @test(eq, 42, hint="fix the evaluator")`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pa.hint != "fix the evaluator" {
			t.Errorf("got hint=%q, want %q", pa.hint, "fix the evaluator")
		}
	})

	t.Run("hint= works on err directive", func(t *testing.T) {
		pa, err := parseAttr(`x: 1 @test(err, code=eval, hint="check the cycle")`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pa.hint != "check the cycle" {
			t.Errorf("got hint=%q, want %q", pa.hint, "check the cycle")
		}
	})

	t.Run("unknown flag rejected for eq", func(t *testing.T) {
		_, err := parseAttr(`x: 1 @test(eq, 42, foo="bar")`)
		if err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("expected unknown flag error, got: %v", err)
		}
	})

	t.Run("unknown flag rejected for err", func(t *testing.T) {
		_, err := parseAttr(`x: 1 @test(err, unknownKey=x)`)
		if err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("expected unknown flag error, got: %v", err)
		}
	})

	t.Run("unknown flag rejected for skip, todo, permute and shareID", func(t *testing.T) {
		for _, src := range []string{
			`x: 1 @test(skip, reason="x")`,
			`x: 1 @test(todo, reason="x")`,
			`x: 1 @test(permute, cnt=2)`,
			`x: 1 @test(shareID=A, why="x")`,
		} {
			_, err := parseAttr(src)
			if err == nil || !strings.Contains(err.Error(), "unknown flag") {
				t.Errorf("%s: expected unknown flag error, got: %v", src, err)
			}
		}
	})

	t.Run("unexpected positional arguments rejected", func(t *testing.T) {
		for _, src := range []string{
			`x: 1 @test(err, cycle)`,
			`x: 1 @test(err, =incomplete)`,
			`x: 1 @test(eq, 1, 2)`,
			`x: 1 @test(eq, {a: 1 @test(err, cycle)})`,
			`x: 1 @test(eq:todo, {a: 1 @test(err, cycle)})`,
			`x: 1 @test(eq, {@test(err, cycle)})`,
			`x: 1 @test(closed, true)`,
			`x: 1 @test(allows, a, b)`,
			`x: 1 @test(eq, incorrect, 1, 2)`,
			`x: 1 @test(permute, count=2, x)`,
			`x: 1 @test(shareID=A, x)`,
		} {
			_, err := parseAttr(src)
			if err == nil || !strings.Contains(err.Error(), "unexpected argument") {
				t.Errorf("%s: expected unexpected argument error, got: %v", src, err)
			}
		}
	})

	t.Run("unknown directive and unparsable eq body rejected", func(t *testing.T) {
		for _, tc := range []struct{ src, want string }{
			{`x: 1 @test(foo)`, "unknown @test directive"},
			{`x: 1 @test(eq:todo, {a: 1 b: 2})`, "cannot parse expected expression"},
			{`x: 1 @test(eq, {a: 1 @test(foo)})`, "unknown @test directive"},
		} {
			_, err := parseAttr(tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s: got error %v, want %q", tc.src, err, tc.want)
			}
		}
	})

	t.Run("value is the argument parseTestAttr classified", func(t *testing.T) {
		for _, tc := range []struct{ src, want string }{
			{`x: 1 @test(eq, incorrect, 1)`, "1"},
			{`x: 1 @test(eq, skip:v3, 1)`, "1"},
			{`x: 1 @test(eq, at=a, {})`, "{}"},
			{`x: 1 @test(debugCheck, hint="h")`, ""},
		} {
			pa, err := parseAttr(tc.src)
			if err != nil {
				t.Fatalf("%s: %v", tc.src, err)
			}
			got := ""
			if pa.arg != nil {
				got = strings.TrimSpace(pa.arg.Text())
			}
			if got != tc.want {
				t.Errorf("%s: got value %q, want %q", tc.src, got, tc.want)
			}
		}
	})

	t.Run("eq body attribute without effect rejected", func(t *testing.T) {
		for _, tc := range []struct {
			src     string
			wantErr bool
		}{
			{`x: 1 @test(eq, {a: 1 @test(kind=int)})`, true},
			{`x: 1 @test(eq:todo, {a: 1 @test(kind=int)})`, true},
			{`x: 1 @test(eq, {a: 1, @test(kind=struct)})`, true},
			{`x: 1 @test(eq, {a: 1 @test(checkOrder)})`, true},
			{`x: 1 @test(eq, {a: 1, @test(ignore)})`, true},
			{`x: 1 @test(eq, {a: 1 @test(final:v3)})`, true},
			{`x: 1 @test(eq, {a: 1 @test(shareID:todo=A)})`, true},
			{`x: 1 @test(eq, {a: 1 @test(final), @test(checkOrder)})`, false},
			{`x: 1 @test(eq, {a: 1 @test(ignore), @test(final), @test(err, any)})`, false},
		} {
			_, err := parseAttr(tc.src)
			if got := err != nil && strings.Contains(err.Error(), "has no effect"); got != tc.wantErr {
				t.Errorf("%s: got error %v, want no-effect error: %v", tc.src, err, tc.wantErr)
			}
		}
	})

	t.Run("value of the directive itself", func(t *testing.T) {
		for src, want := range map[string]string{
			`x: 1 @test(eq=1)`:                           "takes no value of its own",
			`x: 1 @test(err=cycle)`:                      "takes no value of its own",
			`x: 1 @test(permute=2)`:                      "takes no value of its own",
			`x: 1 @test(eq, {a: 1 @test(ignore=false)})`: "takes no value of its own",
			`x: 1 @test(closed=0)`:                       "must be true or false",
			`x: 1 @test(allows=no, a)`:                   "must be true or false",
			`x: 1 @test(kind)`:                           "missing value",
			`x: 1 @test(shareID)`:                        "missing value",
			`x: 1 @test(shareID:todo="")`:                "missing value",
			`x: 1 @test(eq, {a: 1 @test(shareID)})`:      "missing value",
		} {
			_, err := parseAttr(src)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: expected error containing %q, got: %v", src, want, err)
			}
		}
	})
	t.Run("documented positional arguments accepted", func(t *testing.T) {
		for _, src := range []string{
			`x: 1 @test(eq, 1, incorrect)`,
			`x: 1 @test(err, any, code=eval, incorrect)`,
			`x: 1 @test(err, code=eval,)`,
			`x: 1 @test(allows=false, a)`,
			`x: 1 @test(closed)`,
			`x: 1 @test(closed=true)`,
			`x: 1 @test(kind=int|string)`,
			`x: 1 @test(shareID:v3=A, at=0)`,
			`x: 1 @test(desc="a description")`,
			`x: 1 @test(debugCheck, "(int){ 1 }")`,
		} {
			if _, err := parseAttr(src); err != nil {
				t.Errorf("%s: unexpected error: %v", src, err)
			}
		}
	})

	t.Run("quoted flag is a value", func(t *testing.T) {
		for _, tc := range []struct {
			src     string
			wantErr bool
		}{
			{`x: "incorrect" @test(eq, "incorrect")`, false},
			{`x: "x" @test(eq, "x", "incorrect")`, true},
		} {
			pa, err := parseAttr(tc.src)
			if pa.isIncorrect {
				t.Errorf("%s: quoted string parsed as the incorrect flag", tc.src)
			}
			if (err != nil) != tc.wantErr {
				t.Errorf("%s: got error %v, want error: %v", tc.src, err, tc.wantErr)
			}
		}
	})

	t.Run("unknown version suffix rejected", func(t *testing.T) {
		for _, src := range []string{
			`x: 1 @test(eq:V3, 1)`,
			`x: 1 @test(eq:v2, 1)`,
			`x: 1 @test(shareID:v4=A)`,
			`x: 1 @test(eq:, 1)`,
			`x: 1 @test(shareID:=A)`,
			`x: 1 @test(eq, 1, skip:V3)`,
			`x: 1 @test(:v3)`,
		} {
			_, err := parseAttr(src)
			if err == nil || !strings.Contains(err.Error(), "version suffix") {
				t.Errorf("%s: expected a version suffix error, got: %v", src, err)
			}
		}
	})

	t.Run("why and hint accepted for skip", func(t *testing.T) {
		for _, src := range []string{
			`x: 1 @test(skip, why="x")`,
			`x: 1 @test(skip, hint="x")`,
		} {
			pa, err := parseAttr(src)
			if err != nil {
				t.Fatalf("%s: unexpected error: %v", src, err)
			}
			if got := skipReason(pa); got != "x" {
				t.Errorf("%s: got skip reason %q, want %q", src, got, "x")
			}
		}
	})

	t.Run("suberr without = is rejected", func(t *testing.T) {
		_, err := parseAttr(`x: 1 @test(err, suberr(code=eval, contains="foo"))`)
		if err == nil || !strings.Contains(err.Error(), "missing '='") {
			t.Errorf("expected missing '=' error, got: %v", err)
		}
	})

	t.Run("no hint= gives empty hint", func(t *testing.T) {
		pa, err := parseAttr(`x: 1 @test(eq, 42)`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pa.hint != "" {
			t.Errorf("expected empty hint, got %q", pa.hint)
		}
	})
}

// TestUnreachableTestAttr verifies that @test directives placed inside struct
// literals that are binary-expression operands (e.g. X & {@test(...)}) are
// detected and reported as errors rather than silently ignored.
//
// TODO(inline): test this in the txtar files so we can better see the errors
// reported to the user. This requires some refactoring.
func TestUnreachableTestAttr(t *testing.T) {
	tests := []struct {
		name        string
		src         string
		wantErrFrag string // non-empty means a parseErr record with this substring is expected
	}{
		{
			name:        "decl attr in conjunction operand",
			src:         "f: X & {\n\t@test(eq, 1)\n}\n",
			wantErrFrag: "not reachable by the test runner",
		},
		{
			name:        "field attr in conjunction operand",
			src:         "f: X & {\n\tv: 1 @test(eq, 1)\n}\n",
			wantErrFrag: "not reachable by the test runner",
		},
		{
			name:        "decl attr in bare embedding conjunction",
			src:         "f: 1\nX & {\n\t@test(eq, 1)\n}\n",
			wantErrFrag: "not reachable by the test runner",
		},
		{
			// @test as a field attr after the full expression must NOT be flagged.
			name: "field attr after conjunction is valid",
			src:  "f: X & {} @test(eq, 1)\n",
		},
		{
			// Decl @test inside a plain struct (not a binary operand) is valid.
			name: "decl attr in plain struct is valid",
			src:  "f: {\n\t@test(eq, {v: 1})\n\tv: 1\n}\n",
		},
		{
			name:        "field attr on pattern constraint",
			src:         "f: {\n\t[string]: 1 @test(eq, 1)\n}\n",
			wantErrFrag: "not reachable by the test runner",
		},
		{
			name:        "field attr on dynamic field",
			src:         "f: {\n\t(s): 1 @test(shareID=A, at=foo)\n}\n",
			wantErrFrag: "not reachable by the test runner",
		},
		{
			name:        "field attr on top-level dynamic field",
			src:         "(s): 1 @test(eq, 1)\n",
			wantErrFrag: "not reachable by the test runner",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := parser.ParseFile("test.cue", tt.src)
			if err != nil {
				t.Fatalf("parse error: %v", err)
			}
			records := extractTestAttrs(f, "test.cue", "_")

			var errMsgs []string
			for _, r := range records {
				if r.parseErr != nil {
					errMsgs = append(errMsgs, r.parseErr.Error())
				}
			}

			if tt.wantErrFrag == "" {
				if len(errMsgs) > 0 {
					t.Errorf("expected no parse errors, got: %v", errMsgs)
				}
				return
			}
			if len(errMsgs) == 0 {
				t.Errorf("expected a parse error containing %q, got none", tt.wantErrFrag)
				return
			}
			for _, msg := range errMsgs {
				if strings.Contains(msg, tt.wantErrFrag) {
					return
				}
			}
			t.Errorf("no error message contains %q; got: %v", tt.wantErrFrag, errMsgs)
		})
	}
}

// TestParseErrArgs verifies that parseErrArgs correctly handles the args=[...]
// directive and the at=[...] list form.
func TestParseErrArgs(t *testing.T) {
	parse := func(body string) (errArgs, error) {
		a := internal.ParseAttr(&ast.Attribute{Text: "@test(" + body + ")"})
		return parseErrArgs(a)
	}

	t.Run("args with two bare tokens", func(t *testing.T) {
		// Bare tokens (no surrounding quotes) are stored as-is and match
		// fmt.Sprint of the corresponding CUE values (e.g. type names, integers).
		ea, err := parse(`err, args=[s, 1]`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(ea.msgArgs) != 2 || ea.msgArgs[0] != "s" || ea.msgArgs[1] != "1" {
			t.Errorf("got msgArgs=%v, want [s 1]", ea.msgArgs)
		}
	})

	t.Run("args with double-quoted tokens retain quotes", func(t *testing.T) {
		// Double-quoted tokens (e.g. CUE string sprint form) are stored with their
		// surrounding quotes intact so they match fmt.Sprint of CUE string values.
		ea, err := parse(`err, args=["s", "1"]`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(ea.msgArgs) != 2 || ea.msgArgs[0] != `"s"` || ea.msgArgs[1] != `"1"` {
			t.Errorf("got msgArgs=%v, want [\"s\" \"1\"]", ea.msgArgs)
		}
	})

	t.Run("args empty list", func(t *testing.T) {
		ea, err := parse(`err, args=[]`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(ea.msgArgs) != 0 {
			t.Errorf("got msgArgs=%v, want empty", ea.msgArgs)
		}
	})

	t.Run("args malformed — missing brackets", func(t *testing.T) {
		_, err := parse(`err, args=foo`)
		if err == nil {
			t.Error("expected error for malformed args, got nil")
		}
	})

	t.Run("at= single path", func(t *testing.T) {
		ea, err := parse(`err, at=a.b`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ea.at != "a.b" {
			t.Errorf("got at=%q, want %q", ea.at, "a.b")
		}
	})

	t.Run("suberr rejects options it does not check", func(t *testing.T) {
		for _, body := range []string{
			`err, suberr=(code=eval, contains="x")`,
			`err, suberr=(at=a, contains="x")`,
			`err, suberr=(code=, contains="x")`,
			`err, suberr=(at=, contains="x")`,
			`err, suberr=(any, contains="x")`,
			`err, suberr=(suberr=(contains="x"))`,
		} {
			_, err := parse(body)
			if err == nil || !strings.Contains(err.Error(), "not supported inside suberr") {
				t.Errorf("%s: expected unsupported suberr option error, got: %v", body, err)
			}
		}
	})

	t.Run("path= single value", func(t *testing.T) {
		ea, err := parse(`err, path=a.b`)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ea.path != "a.b" {
			t.Errorf("got path=%q, want %q", ea.path, "a.b")
		}
	})
}

// TestIsInlineModeParsedError verifies that isInlineMode returns true for an
// archive whose CUE file has a parse error in a @test attribute body. Before
// the AllErrors fix, isInlineMode skipped files with parse errors and returned
// false, producing a misleading "archive has no @test directives" error.
func TestIsInlineModeParsedError(t *testing.T) {
	// A @test attribute whose argument is a multiline string with whitespace
	// mismatch: the blank line has 1 tab but the closing """ has 2 tabs.
	// parser.ParseFile fails on this input, but the partial AST still
	// contains the @test attribute.
	src := "x: 1 @test(eq, \"\"\"\n\t\thello\n\t\n\t\t\"\"\")"
	ar := &txtar.Archive{
		Files: []txtar.File{{Name: "test.cue", Data: []byte(src)}},
	}
	if !isInlineMode(ar) {
		t.Error("isInlineMode returned false for archive with @test in parse-error file; want true")
	}
}

// TestTodoQualifierOnClosedAndAllows checks that the closed and allows
// directives take the :todo qualifier like the other assertions: a mismatch
// is logged rather than reported as a failure.
func TestTodoQualifierOnClosedAndAllows(t *testing.T) {
	val := cuecontext.New().CompileString(`close({a: 1})`)
	r := &inlineRunner{t: t}
	for _, tc := range []struct {
		src   string
		fails bool
	}{
		{`x: 1 @test(closed=false)`, true},
		{`x: 1 @test(closed:todo=false)`, false},
		{`x: 1 @test(closed:todo)`, false},
		{`x: 1 @test(allows, b)`, true},
		{`x: 1 @test(allows:todo, b)`, false},
		{`x: 1 @test(allows:todo, a)`, false},
	} {
		f, err := parser.ParseFile("test.cue", tc.src)
		if err != nil {
			t.Fatal(err)
		}
		pa, err := parseTestAttr(f.Decls[0].(*ast.Field).Attrs[0])
		if err != nil {
			t.Fatalf("%s: %v", tc.src, err)
		}
		pa.isTodo = pa.version == "todo"
		cap := &failCapture{TB: t}
		r.runDirective(cap, cue.ParsePath("x"), val, pa)
		if cap.failed != tc.fails {
			t.Errorf("%s: failed=%v, want %v\n%s", tc.src, cap.failed, tc.fails, cap.msgs.String())
		}
	}
}

// TestFileExperimentPrefix verifies that fileExperimentPrefix reproduces the
// language version and explicitly enabled experiments the parser recorded for
// a file. The prefix is used to compile @test(eq, ...) expected expressions
// with the same experiments as the file under test.
func TestFileExperimentPrefix(t *testing.T) {
	testCases := []struct {
		name    string
		data    string
		version string // language version the file is parsed with; v0.19.0 if empty
		want    string
	}{{
		name: "none",
		data: "a: 1\n",
		want: "",
	}, {
		name: "version without experiments",
		data: "a: 1\n",
		// Without experiments the expression is built at the default version.
		version: "v0.17.0",
		want:    "",
	}, {
		name: "single",
		data: "@experiment(predicates)\n\na: 1\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n",
	}, {
		name:    "configured version",
		data:    "@experiment(try)\n\na: 1\n",
		version: "v0.17.0",
		want:    "@version(v0.17.0)\n@experiment(try)\n",
	}, {
		// The file's own @version takes precedence over the configured one.
		name: "file version",
		data: "@version(v0.18.0)\n@experiment(try)\n\na: 1\n",
		want: "@version(v0.18.0)\n@experiment(try)\n",
	}, {
		name: "after comment",
		data: "// header comment\n@experiment(predicates)\n\na: 1\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n",
	}, {
		name: "multiple",
		data: "@experiment(try)\n@experiment(predicates)\n\na: 1\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n@experiment(try)\n",
	}, {
		name: "list",
		data: "@experiment(try,predicates)\n\na: 1\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n@experiment(try)\n",
	}, {
		name: "after other file attribute",
		data: "@if(x)\n@experiment(predicates)\n\na: 1\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n",
	}, {
		name: "between other file attributes",
		data: "@experiment(predicates)\n@if(x)\n@experiment(try)\n\na: 1\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n@experiment(try)\n",
	}, {
		name: "after package clause before import",
		data: "package p\n\n@experiment(predicates)\n\nimport \"strings\"\n\na: strings.ToUpper(\"a\")\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n",
	}, {
		// An attribute after the first declaration is not a file attribute.
		name: "not after first declaration",
		data: "@experiment(predicates)\nb: 1\n@experiment(try)\n",
		want: "@version(v0.19.0)\n@experiment(predicates)\n",
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			version := cmp.Or(tc.version, "v0.19.0")
			f, err := parser.ParseFile("in.cue", tc.data, parser.Version(version))
			if err != nil {
				t.Fatal(err)
			}
			pos := f.Decls[len(f.Decls)-1].Pos()
			if got := fileExperimentPrefix(pos); got != tc.want {
				t.Errorf("fileExperimentPrefix() = %q, want %q", got, tc.want)
			}
		})
	}

	// A position without a file yields no prefix rather than panicking.
	if got := fileExperimentPrefix(token.NoPos); got != "" {
		t.Errorf("fileExperimentPrefix(NoPos) = %q, want empty", got)
	}
}
