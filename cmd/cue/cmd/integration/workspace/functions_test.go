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

package workspace

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	I "cuelang.org/go/internal/golangorgx/gopls/test/integration"
)

// TestFunctions checks definitions, references, rename and hover at
// positions within experimental function literals and their calls.
func TestFunctions(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "example.com/fn"
language: version: "v0.18.0"
-- a/a.cue --
@experiment(functions)

package a

factor: 2

scale: func(x: int, by: int = factor) -> int: x * by

y: scale(x: 3)
-- b/b.cue --
@experiment(functions)

package b

by: 0
scale: func(x: int, by~b: int = 2) -> int: x * b
y: scale(x: 3, by: 4)
-- c/c.cue --
@experiment(functions)

package c

// f returns a.
f: func(
	_~v: string = "",
	// a is returned.
	a: int,
) -> int: a
r: f("x", a: 1)
-- d/d.cue --
@experiment(functions)

package d

#Port: int
f: func(p: #Port) -> int: p
-- e/e.cue --
@experiment(functions)

package e

import "strings"

n: strings.ByteAt(b: "abc", i: 0)
-- g/g.cue --
@experiment(functions)

package g

#F: func(a: int) -> int
f: #F & func(a: int) -> int: a + 1
r: f(a: 1)
`

	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()
		for _, filename := range []string{"a/a.cue", "b/b.cue", "c/c.cue", "d/d.cue", "e/e.cue", "g/g.cue"} {
			env.OpenFile(filename)
		}
		env.Await(env.DoneWithOpen())

		mappers := makeMappers(env, files)
		at := func(p position) protocol.Location {
			p.determinePos(mappers)
			return protocol.Location{URI: p.mapper.URI, Range: protocol.Range{Start: p.pos}}
		}
		// where renders each location as file:line:column, both
		// 1-based, in sorted order.
		where := func(locs []protocol.Location) []string {
			strs := []string{}
			for _, loc := range locs {
				filename := strings.TrimPrefix(string(loc.URI), string(rootURI)+"/")
				strs = append(strs, fmt.Sprintf("%s:%d:%d", filename, loc.Range.Start.Line+1, loc.Range.Start.Character+1))
			}
			slices.Sort(strs)
			return strs
		}

		definitions := map[position][]string{
			// The body's by: the parameter.
			fln("a/a.cue", 7, 2, "by"): {"a/a.cue:7:21"},
			// The reference to factor in by's default: the field.
			fln("a/a.cue", 7, 1, "factor"): {"a/a.cue:5:1"},
			// The call label x: the parameter.
			fln("a/a.cue", 9, 1, "x"): {"a/a.cue:7:13"},
			// The call label b of a standard library function: the
			// standard library's files have no location on disk.
			fln("e/e.cue", 7, 1, "b"): {},
		}
		for p, want := range definitions {
			qt.Check(t, qt.DeepEquals(where(env.Definition(at(p))), want), qt.Commentf("definition at %v", p))
		}

		references := map[position][]string{
			// The parameter x: its declaration, the body's x and the
			// call label.
			fln("a/a.cue", 7, 1, "x"): {"a/a.cue:7:13", "a/a.cue:7:47", "a/a.cue:9:10"},
			// The field factor: its declaration and the default's
			// reference.
			fln("a/a.cue", 5, 1, "factor"): {"a/a.cue:5:1", "a/a.cue:7:31"},
			// The call label b of a standard library function: the
			// label itself; the parameter's declaration has no location
			// on disk.
			fln("e/e.cue", 7, 1, "b"): {"e/e.cue:7:19"},
		}
		for p, want := range references {
			qt.Check(t, qt.DeepEquals(where(env.References(at(p))), want), qt.Commentf("references at %v", p))
		}

		// renames reports the edits a rename at p would make, as
		// file:line:column=text, without applying them.
		renames := func(p position, newName string) []string {
			loc := at(p)
			edit, err := env.Editor.Server.Rename(env.Ctx, &protocol.RenameParams{
				TextDocument: protocol.TextDocumentIdentifier{URI: loc.URI},
				Position:     loc.Range.Start,
				NewName:      newName,
			})
			qt.Assert(t, qt.IsNil(err))
			strs := []string{}
			if edit == nil {
				return strs
			}
			for _, change := range edit.DocumentChanges {
				if change.TextDocumentEdit == nil {
					continue
				}
				uri := change.TextDocumentEdit.TextDocument.URI
				for _, e := range protocol.AsTextEdits(change.TextDocumentEdit.Edits) {
					strs = append(strs, fmt.Sprintf("%s=%s", where([]protocol.Location{{URI: uri, Range: e.Range}})[0], e.NewText))
				}
			}
			slices.Sort(strs)
			return strs
		}
		// The body's b is the third b on its line, after the two in
		// the parameter's by~b.
		bodyB := fln("b/b.cue", 6, 3, "b")
		bodyB.determinePos(mappers)
		qt.Assert(t, qt.Equals(string(bodyB.mapper.Content[bodyB.offset-2:bodyB.offset+1]), "* b"))

		type rename struct {
			from    position
			newName string
		}
		renameCases := map[rename][]string{
			// The field factor: the declaration and the default's
			// reference.
			{fln("a/a.cue", 5, 1, "factor"), "k"}: {"a/a.cue:5:1=k", "a/a.cue:7:31=k"},
			// The parameter x, at its declaration: the declaration, the
			// body's x and the call label.
			{fln("a/a.cue", 7, 1, "x"), "n"}: {"a/a.cue:7:13=n", "a/a.cue:7:47=n", "a/a.cue:9:10=n"},
			// The body's b, which aliases the parameter labeled by: the
			// alias and the body change; the label by, and the field
			// by, do not.
			{bodyB, "k"}: {"b/b.cue:6:24=k", "b/b.cue:6:48=k"},
			// The reference to #Port in p's constraint: the definition
			// and the constraint.
			{fln("d/d.cue", 6, 1, "#Port"), "#Number"}: {"d/d.cue:5:1=#Number", "d/d.cue:6:12=#Number"},
			// The parameter a of two unified literals, from #F's
			// declaration and from f's body: both declarations, the
			// body and the call label change, so that the result is
			// still valid CUE.
			{fln("g/g.cue", 5, 1, "a"), "z"}: {"g/g.cue:5:10=z", "g/g.cue:6:14=z", "g/g.cue:6:30=z", "g/g.cue:7:6=z"},
			{fln("g/g.cue", 6, 2, "a"), "z"}: {"g/g.cue:5:10=z", "g/g.cue:6:14=z", "g/g.cue:6:30=z", "g/g.cue:7:6=z"},
		}
		for r, want := range renameCases {
			qt.Check(t, qt.DeepEquals(renames(r.from, r.newName), want), qt.Commentf("rename at %v", r.from))
		}

		hovers := map[position]string{
			// The call label x: the parameter's constraint.
			fln("a/a.cue", 9, 1, "x"): "Unified with: `int`",
			// The call label b of a standard library function: the
			// parameter's constraint.
			fln("e/e.cue", 7, 1, "b"): "Unified with: `bytes | string`",
			// The documented parameter a, at its declaration: its doc
			// comment, as at a field's declaration.
			fln("c/c.cue", 9, 1, "a"): fmt.Sprintf(`
a is returned.
([c.cue line 9](%s/c/c.cue#L9))`[1:], rootURI),
			// The call label a binding the documented parameter: its
			// doc comment and its constraint.
			fln("c/c.cue", 11, 1, "a"): fmt.Sprintf(`
a is returned.
([c.cue line 9](%s/c/c.cue#L9))

Unified with: %s`[1:], rootURI, "`int`"),
		}
		for p, want := range hovers {
			got, _ := env.Hover(at(p))
			gotValue := ""
			if got != nil {
				gotValue = got.Value
			}
			qt.Check(t, qt.Equals(gotValue, want), qt.Commentf("hover at %v", p))
		}
	})
}

// TestFunctionCompletion checks how the name of a function is offered
// as a completion: identical requests must all get the same items, with
// the function's signature.
func TestFunctionCompletion(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "example.com/fn"
language: version: "v0.18.0"
-- a/a.cue --
@experiment(functions)

package a

#Lib: {add: func(a: int, b: int) -> int: a + b}
lib: #Lib & {add: _}
redeclared: lib.add

ref: {sub: #Sub.sub}
#Sub: {sub: func(a: int, b: int) -> int: a - b}
both: #Sub & ref
referenced: both.sub

#Type: {mul: func(a: int, b: int) -> int}
typed: #Type & {mul: func(a: int, b: int) -> int: a * b}
twice: typed.mul

neg: func(a: int) -> int: -a
neg

#Neg: {neg: _}
unsigned: #Neg & {neg}

cond: {inc: func(a: int) -> int: a + 1}
guarded: {if cond{inc: func(a: int) -> int: a + 2}}
`

	testCases := []struct {
		pos   position
		label string
		// want lists the distinct results of many requests. Each has
		// the kind, inserted text and detail of every item with the label.
		want []string
	}{
		{fln("a/a.cue", 7, 1, "add"), "add", []string{`func "add" func(a: int, b: int) -> int: a + b`}},
		{fln("a/a.cue", 12, 1, "sub"), "sub", []string{`func "sub" func(a: int, b: int) -> int: a - b`}},
		{fln("a/a.cue", 16, 1, "mul"), "mul", []string{`func "mul" func(a: int, b: int) -> int`}},
		// A field of the file, and also a name in scope.
		// TODO: the order of the two items must not vary.
		{fln("a/a.cue", 19, 1, "neg"), "neg", []string{
			`func "neg" func(a: int) -> int: -a` + "\n" + `func "neg: " func(a: int) -> int: -a`,
			`func "neg: " func(a: int) -> int: -a` + "\n" + `func "neg" func(a: int) -> int: -a`,
		}},
		// Only the name in scope has a signature.
		// TODO: the field must come first, as for other names.
		{fln("a/a.cue", 22, 1, "neg"), "neg", []string{
			`func "neg" func(a: int) -> int: -a` + "\n" + `field "neg: "`,
		}},
		// A field to replace the condition with, and one to insert after it.
		// TODO: the order of the two items must not vary.
		{fln("a/a.cue", 25, 2, "{"), "inc", []string{
			`func "inc" func(a: int) -> int: a + 2` + "\n" + `func "inc: " func(a: int) -> int: a + 1`,
			`func "inc: " func(a: int) -> int: a + 1` + "\n" + `func "inc" func(a: int) -> int: a + 2`,
		}},
	}

	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		env.OpenFile("a/a.cue")
		env.Await(env.DoneWithOpen())
		mappers := makeMappers(env, files)

		for _, tc := range testCases {
			tc.pos.determinePos(mappers)
			loc := protocol.Location{URI: tc.pos.mapper.URI, Range: protocol.Range{Start: tc.pos.pos}}
			got := make(map[string]struct{})
			// Two outcomes decided by the iteration order of a small map
			// can be as uneven as 7 to 1, so 200 attempts miss the rarer
			// one less than once in a billion runs.
			for range 200 {
				var lines []string
				for _, item := range env.Completion(loc).Items {
					if item.Label == tc.label {
						edit := item.TextEdit
						qt.Assert(t, qt.IsNotNil(edit))
						lines = append(lines, strings.TrimSpace(fmt.Sprintf("%v %q %s", item.Kind, edit.NewText, item.Detail)))
					}
				}
				got[strings.Join(lines, "\n")] = struct{}{}
			}
			qt.Check(t, qt.DeepEquals(slices.Sorted(maps.Keys(got)), tc.want), qt.Commentf("completion at %v", &tc.pos))
		}
	})
}
