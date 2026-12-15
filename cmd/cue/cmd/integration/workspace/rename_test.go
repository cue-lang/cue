package workspace

import (
	"strings"
	"testing"

	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	I "cuelang.org/go/internal/golangorgx/gopls/test/integration"

	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"
)

func TestRename(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "example.com/bar"
language: version: "v0.14.0"
-- a/a.cue --
package a

_x: {
  outer="out": 3
  a1: a2: _x.out
  a3: outer
}
_x
-- b/b1.cue --
package b

import "example.com/bar/a"

b1: a.out
-- b/b2.cue --
package b

import "example.com/bar/a:a"

b2: a.out
-- b/b3.cue --
package b

import mya "example.com/bar/a"

b3: mya.out
-- c/c.cue --
package c

import p1 "example.com/bar/a"
import p2 "example.com/bar/a"
import p3 "example.com/bar/a"

c1: p1.out
c2: p2.out
c3: p3.out
-- d/d1.cue --
package d

X="x": 3
y: X
-- d/d2.cue --
package d

zzzzzzzzzz: x
l: [1]
m: l[0]
-- want/a/a.cue --
package a

_x: {
  outer="result": 3
  a1: a2: _x.result
  a3: outer
}
_x
-- want/b/b1.cue --
package b

import "example.com/bar/a"

b1: a.result
-- want/b/b2.cue --
package b

import "example.com/bar/a:a"

b2: a.result
-- want/b/b3.cue --
package b

import mya "example.com/bar/a"

b3: mya.result
-- want/c/c.cue --
package c

import p1 "example.com/bar/a"
import p2 "example.com/bar/a"
import p3 "example.com/bar/a"

c1: p1.result
c2: p2.result
c3: p3.result
-- want/d/d1.cue --
package d

X="result": 3
y: X
-- want/d/d2.cue --
package d

zzzzzzzzzz: result
l: [1]
m: l[0]
`

	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()
		env.OpenFile("c/c.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v/a] importPath=example.com/bar/a@v0 Reloaded", rootURI),
		)

		result, err := env.Editor.Server.PrepareRename(env.Ctx, &protocol.PrepareRenameParams{
			TextDocumentPositionParams: protocol.TextDocumentPositionParams{
				TextDocument: protocol.TextDocumentIdentifier{
					URI: rootURI + "/c/c.cue",
				},
				Position: protocol.Position{Line: 6, Character: 8}, // the u of out
			},
		})
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.IsNotNil(result))
		// PrepareRename should return the range which is the whole of out
		qt.Assert(t, qt.DeepEquals(result.Range, protocol.Range{
			Start: protocol.Position{Line: 6, Character: 7},
			End:   protocol.Position{Line: 6, Character: 10},
		}))
		qt.Assert(t, qt.Equals(result.Placeholder, "out"))

		// Now do the rename for real
		env.Rename(protocol.Location{
			URI:   rootURI + "/c/c.cue",
			Range: protocol.Range{Start: protocol.Position{Line: 6, Character: 8}}, // the u of out
		}, "result")

		// This x is at the same offset as the alias X in d1.cue,
		// which must not be renamed instead of the field.
		env.OpenFile("d/d2.cue")
		env.Await(env.DoneWithOpen())
		env.Rename(protocol.Location{
			URI:   rootURI + "/d/d2.cue",
			Range: protocol.Range{Start: protocol.Position{Line: 2, Character: 12}},
		}, "result")

		// The 0 in l[0] is a use, but not a name.
		result, err = env.Editor.Server.PrepareRename(env.Ctx, &protocol.PrepareRenameParams{
			TextDocumentPositionParams: protocol.TextDocumentPositionParams{
				TextDocument: protocol.TextDocumentIdentifier{
					URI: rootURI + "/d/d2.cue",
				},
				Position: protocol.Position{Line: 4, Character: 5},
			},
		})
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.IsNil(result))

		for _, file := range txtar.Parse([]byte(files)).Files {
			if filename, ok := strings.CutPrefix(file.Name, "want/"); ok {
				content, _ := env.Editor.BufferText(filename)
				qt.Check(t, qt.Equals(content, string(file.Data)), qt.Commentf("%s", filename))
			}
		}
	})
}
