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

package ast_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/tdtest"
)

func TestCommentText(t *testing.T) {
	testCases := []struct {
		list []string
		text string
	}{
		{[]string{"//"}, ""},
		{[]string{"//   "}, ""},
		{[]string{"//", "//", "//   "}, ""},
		{[]string{"// foo   "}, "foo\n"},
		{[]string{"//", "//", "// foo"}, "foo\n"},
		{[]string{"// foo  bar  "}, "foo  bar\n"},
		{[]string{"// foo", "// bar"}, "foo\nbar\n"},
		{[]string{"// foo", "//", "//", "//", "// bar"}, "foo\n\nbar\n"},
		{[]string{"//", "//", "//", "// foo", "//", "//", "//"}, "foo\n"},
	}

	for i, c := range testCases {
		list := make([]*ast.Comment, len(c.list))
		for i, s := range c.list {
			list[i] = &ast.Comment{Text: s}
		}

		text := (&ast.CommentGroup{List: list}).Text()
		if text != c.text {
			t.Errorf("case %d: got %q; expected %q", i, text, c.text)
		}
	}
}

// TestClosedLiteralPos checks that a closed literal starts at its "#" when
// the position of the "#" is known, and at its bracket otherwise.
func TestClosedLiteralPos(t *testing.T) {
	f, err := parser.ParseFile("in", "@experiment(openlists)\nx: #[1]\ny: #{a: 1}\n")
	qt.Assert(t, qt.IsNil(err))
	l := f.Decls[1].(*ast.Field).Value.(*ast.ListLit)
	s := f.Decls[2].(*ast.Field).Value.(*ast.StructLit)
	qt.Check(t, qt.Equals(l.Pos(), l.Hash))
	qt.Check(t, qt.Equals(s.Pos(), s.Hash))

	// Without a position for its "#" the literal is open, and starts at
	// its bracket.
	l.Hash, s.Hash = token.NoPos, token.NoPos
	qt.Check(t, qt.Equals(l.Pos(), l.Lbrack))
	qt.Check(t, qt.Equals(s.Pos(), s.Lbrace))
}

func TestPackageName(t *testing.T) {
	testCases := []struct {
		input string
		pkg   string
	}{{
		input: `
		package foo
		`,
		pkg: "foo",
	}, {
		input: `
		a: 2
		`,
	}, {
		input: `
		// Comment

		// Package foo ...
		package foo
		`,
		pkg: "foo",
	}}
	for _, tc := range testCases {
		t.Run("", func(t *testing.T) {
			f, err := parser.ParseFile("test", tc.input)
			if err != nil {
				t.Fatal(err)
			}
			qt.Assert(t, qt.Equals(f.PackageName(), tc.pkg))
		})
	}
}

func TestNewStruct(t *testing.T) {
	type testCase struct {
		input []any
		want  string
	}
	testCases := []testCase{{
		input: []any{
			internal.NewComment(true, "foo"),
			&ast.Ellipsis{},
		},
		want: `{
	// foo

	...
}`,
	}, {
		input: []any{
			&ast.LetClause{Ident: ast.NewIdent("foo"), Expr: ast.NewIdent("bar")},
			ast.Label(ast.NewString("bar")), ast.NewString("baz"),
			&ast.Field{
				Label: ast.NewString("a"),
				Value: ast.NewString("b"),
			},
		},
		want: `{
	let foo = bar
	"bar": "baz"
	"a":   "b"
}`,
	}, {
		input: []any{
			ast.NewIdent("opt"), token.OPTION, ast.NewString("foo"),
			ast.NewIdent("req"), token.NOT, ast.NewString("bar"),
		},
		want: `{
	opt?: "foo"
	req!: "bar"
}`,
	}, {
		input: []any{ast.Embed(ast.NewBool(true))},
		want:  `{true}`,
	}}
	// TODO(tdtest): use cuetest.Run when supported.
	tdtest.Run(t, testCases, func(t *cuetest.T, tc *testCase) {
		s := ast.NewStruct(tc.input...)
		b, err := format.Node(s)
		if err != nil {
			t.Fatal(err)
		}
		t.Equal(string(b), tc.want)
	})
}

func TestFuncParamType(t *testing.T) {
	var _ ast.Decl = (*ast.Field)(nil)

	p := ast.FuncParam(ast.Field{}) // Requires identical underlying types.
	var n ast.Node = &p
	if _, ok := n.(*ast.Field); ok {
		t.Fatal("FuncParam is not a distinct node type")
	}
	if _, ok := n.(ast.Decl); ok {
		t.Fatal("FuncParam implements ast.Decl")
	}
}

// TestFuncEndMissingRparen checks where a function literal ends when
// its parameter list is missing the closing ")".
func TestFuncEndMissingRparen(t *testing.T) {
	funcOf := func(src string) *ast.Func {
		t.Helper()
		f, _ := parser.ParseFile("in", src)
		qt.Assert(t, qt.IsNotNil(f))
		return f.Decls[1].(*ast.Field).Value.(*ast.Func)
	}

	// The literal extends to its last parameter.
	fn := funcOf("@experiment(functions)\nf: func(a: int,\n")
	qt.Assert(t, qt.HasLen(fn.Params, 1))
	qt.Check(t, qt.Equals(fn.End(), fn.Params[0].End()))

	// Or to its "...".
	fn = funcOf("@experiment(functions)\nf: func(...\n")
	qt.Assert(t, qt.IsTrue(fn.Ellipsis.IsValid()))
	qt.Check(t, qt.Equals(fn.End(), fn.Ellipsis.Add(len("..."))))
}

func TestFileExperiments(t *testing.T) {
	forVersion := func(t *testing.T, version string) *cueexperiment.File {
		t.Helper()
		exp, err := cueexperiment.NewFile(version)
		qt.Assert(t, qt.IsNil(err))
		return exp
	}
	// version is the language version f reports through its experiments.
	version := func(f *ast.File) string {
		exp := f.Experiment()
		return exp.LanguageVersion()
	}
	newFile := func() *ast.File {
		return &ast.File{Decls: []ast.Decl{
			&ast.Field{Label: ast.NewIdent("a"), Value: ast.NewString("b")},
		}}
	}

	// A file assembled rather than parsed has no source to resolve
	// experiments from, so it carries them once told which apply.
	f := newFile()
	qt.Assert(t, qt.Equals(version(f), ""))
	f.SetExperiments(forVersion(t, "v0.14.0"))
	qt.Assert(t, qt.Equals(version(f), "v0.14.0"))

	// Recording a second set replaces the first.
	f.SetExperiments(forVersion(t, "v0.15.0"))
	qt.Assert(t, qt.Equals(version(f), "v0.15.0"))

	// A parsed file resolves them from its position instead.
	parsed, err := parser.ParseFile("p.cue", "a: 1\n", parser.Version("v0.17.0"))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(version(parsed), "v0.17.0"))

	// It keeps them when its declarations are rewritten, even when the first
	// one no longer has a position, or comes from another source.
	other, err := parser.ParseFile("o.cue", "b: 2\n", parser.Version("v0.15.0"))
	qt.Assert(t, qt.IsNil(err))
	rewritten, err := parser.ParseFile("r.cue", "a: 1\n", parser.Version("v0.17.0"))
	qt.Assert(t, qt.IsNil(err))
	rewritten.Decls = slices.Insert(rewritten.Decls, 0, ast.Decl(&ast.Package{Name: ast.NewIdent("p")}))
	qt.Assert(t, qt.Equals(version(rewritten), "v0.17.0"))
	rewritten.Decls = other.Decls
	qt.Assert(t, qt.Equals(version(rewritten), "v0.17.0"))

	// Declarations assembled from elsewhere keep the positions they were
	// parsed with, which report the version of the file they came from. What
	// the file itself carries wins, being what it is assembled for.
	built := &ast.File{Decls: parsed.Decls}
	qt.Assert(t, qt.Equals(version(built), "v0.17.0"))
	built.SetExperiments(forVersion(t, "v0.14.0"))
	qt.Assert(t, qt.Equals(version(built), "v0.14.0"))

	// Setting them leaves the file's position alone: it is the experiments
	// that are carried, not a source location the file does not have.
	qt.Assert(t, qt.Equals(built.Pos(), parsed.Decls[0].Pos()))

	// Experiments a source enabled by attribute travel with the set, which a
	// language version on its own could not express.
	attr, err := parser.ParseFile("attr.cue", "@experiment(aliasv2)\na: 1\n",
		parser.Version("v0.17.0"))
	qt.Assert(t, qt.IsNil(err))
	carried := attr.Experiment()
	qt.Assert(t, qt.IsTrue(carried.AliasV2))
	g := newFile()
	g.SetExperiments(&carried)
	qt.Assert(t, qt.Equals(version(g), "v0.17.0"))
	exp := g.Experiment()
	qt.Assert(t, qt.IsTrue(exp.AliasV2))
}

func TestFilePosWithoutDecls(t *testing.T) {
	for _, test := range []struct {
		src string
		opt parser.Option
	}{
		{src: ""},
		{src: "// only a comment\n"},
		{src: "a: 1\n", opt: parser.PackageClauseOnly},
	} {
		opts := []parser.Option{parser.ParseComments, parser.Version("v0.17.0")}
		if test.opt != nil {
			opts = append(opts, test.opt)
		}
		f, err := parser.ParseFile("p.cue", test.src, opts...)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.HasLen(f.Decls, 0))
		qt.Assert(t, qt.HasLen(ast.Comments(f), strings.Count(test.src, "//")))

		// The position is in the parser's token file, which records the
		// experiments.
		pos := f.Pos()
		qt.Assert(t, qt.IsTrue(pos == f.Pos()))
		qt.Assert(t, qt.Equals(pos.String(), "p.cue:1:1"))
		exp := f.Experiment()
		qt.Assert(t, qt.Equals(exp.LanguageVersion(), "v0.17.0"))
		for _, cg := range ast.Comments(f) {
			qt.Assert(t, qt.IsTrue(cg.Pos().File() == pos.File()))
		}
	}

	// An assembled file without declarations still reports its name.
	f := &ast.File{Filename: "a.cue"}
	qt.Assert(t, qt.Equals(f.Pos().String(), "a.cue:1:1"))

	// An unnamed source has no position, but keeps its experiments.
	f, err := parser.ParseFile("", "", parser.Version("v0.17.0"))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(f.Pos().IsValid()))
	exp := f.Experiment()
	qt.Assert(t, qt.Equals(exp.LanguageVersion(), "v0.17.0"))
}
