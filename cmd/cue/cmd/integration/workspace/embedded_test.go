package workspace

import (
	"fmt"
	"strings"
	"testing"

	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	I "cuelang.org/go/internal/golangorgx/gopls/test/integration"
	"cuelang.org/go/internal/lsp/rangeset"
	"github.com/go-quicktest/qt"
)

func TestEmbedSimple(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(file=data/data.json)
-- data/data.json --
{"field": true}
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
		)
	})
}

func TestEmbedMissingExtern(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
package a

out: _ @embed(file=data/data.json)
-- data/data.json --
{"field": true}
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
		)
	})
}

func TestEmbedMissingFile(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(file=data/missing.json)
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
		)
	})
}

// TestEmbedTOMLFileOpened tests that opening an embedded file whose
// encoding the workspace does not decode into a package (TOML here),
// and then reloading the embedding package, leaves the package intact.
// The open file is held as a standalone file, which the package cannot
// link to.
func TestEmbedTOMLFileOpened(t *testing.T) {
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(file=data/data.toml)
-- data/data.toml --
field = true
`
	edited := `
@extern(embed)
package a

out: _ @embed(file=data/data.toml)
more: 1
`[1:]
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
		)

		env.OpenFile("data/data.toml")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "StandaloneFile %v/data/data.toml Created", rootURI),
		)

		// Editing the package while the TOML file is open reloads the
		// package and links it with its embedded files.
		env.SetBufferContent("a.cue", edited)
		env.Await(
			env.DoneWithChange(),
			I.LogExactf(protocol.Debug, 2, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoDiagnostics(I.ForFile("a.cue")),
		)
	})
}

func TestEmbedLateFile(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(file=data/late.json)
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
		)
		env.CreateBuffer("data/late.json", `{"field": 5}`)
		// embeds are "upstream", so we do reload the downstream a.cue -
		// it's the same as if one of its imports had changed.
		env.Await(
			env.DoneWithOpen(),
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
			I.LogExactf(protocol.Debug, 2, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)
	})
}

func TestEmbedDeleteFile(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(file=data/data.json)
-- data/data.json --
{"field": true}
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
		)
		err := env.Sandbox.Workdir.RemoveFile(env.Ctx, "data/data.json")
		qt.Assert(t, qt.IsNil(err))
		env.CheckForFileChanges()
		// We should see a delete of the embed pkg, and a reload of the x@v0:a
		env.Await(
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Deleted`, rootURI),
			I.LogExactf(protocol.Debug, 2, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)
	})
}

func TestEmbedMissingGlob(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(glob=data/*.json)
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
		)
	})
}

func TestEmbedLateGlob(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(glob=data/*.json)
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
		)
		env.CreateBuffer("data/late1.json", `{"field": 5}`)
		// embeds are "upstream", so we do reload the downstream a.cue -
		// it's the same as if one of its imports had changed.
		env.Await(
			env.DoneWithOpen(),
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
			I.LogExactf(protocol.Debug, 2, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)

		env.CreateBuffer("data/late2.json", `{"field": 6}`)
		// We will create+load the late2.json package, and reload a.cue, but we won't reload late1.json.
		env.Await(
			env.DoneWithOpen(),
			I.LogMatching(protocol.Debug, 2, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
			I.LogExactf(protocol.Debug, 3, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)
	})
}

func TestEmbedDeleteGlob(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: _ @embed(glob=data/*.json)
-- data/data1.json --
{"field": true}
-- data/data2.json --
{"field": true}
`
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Module dir=%v module=mod.example/x@v0 Loading packages [mod.example/x@v0:a]", rootURI),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
			// Both embedded files/packages get loaded
			I.LogMatching(protocol.Debug, 2, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
			I.LogMatching(protocol.Debug, 2, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
		)
		err := env.Sandbox.Workdir.RemoveFile(env.Ctx, "data/data1.json")
		qt.Assert(t, qt.IsNil(err))
		env.CheckForFileChanges()
		env.Await(
			// One embedded file gets deleted.
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Deleted`, rootURI),
			// The survivor does *not* get reloaded (no need).
			I.LogMatching(protocol.Debug, 2, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
			// And the downstream will get reloaded.
			I.LogExactf(protocol.Debug, 2, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)
	})
}

const filesHoverComplete = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: s @embed(file=data/file.json)

out: field: {
  // does the field contain cows?
  cows: bool
}

glob: {"data/d1.json": s, "data/d3.json": s} @embed(glob=data/d*.json)
-- b.cue --
package a

s: {
  // how many fields do we have?
  fieldCount: int
}

s: field: {
  // does the field contain sheep?
  sheep: bool
  horses: bool
}
-- data/file.json --
{
  "field": {
    "sheep": true,
    "cows": false
  },
  "fieldCount": "wrong"
}
-- data/d1.json --
{
  "field": {
    "sheep": false,
    "cows": true
  },
  "fieldCount": 6
}
-- data/d2.json --
{
  "field": {
    "cows": false
  },
  "fieldCount": -1
}
-- data/d3.json --
{
}
`

func TestEmbedHover(t *testing.T) {
	t.Parallel()
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, filesHoverComplete, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("data/file.json")
		env.OpenFile("data/d1.json")
		env.OpenFile("data/d2.json")
		env.Await(
			env.DoneWithOpen(),
			I.LogMatching(protocol.Debug, 3, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
			I.LogMatching(protocol.Debug, 3, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
		)

		mappers := makeMappers(env, filesHoverComplete)

		testCases := map[position]string{
			fln("data/file.json", 3, 1, `sheep`): fmt.Sprintf(`
does the field contain sheep?
([b.cue line 10](%s/b.cue#L10))`[1:],
				rootURI),
			fln("data/file.json", 4, 1, `cows`): fmt.Sprintf(`
does the field contain cows?
([a.cue line 8](%s/a.cue#L8))`[1:],
				rootURI),
			fln("data/file.json", 6, 1, `fieldCount`): fmt.Sprintf(`
how many fields do we have?
([b.cue line 5](%s/b.cue#L5))`[1:],
				rootURI),

			fln("data/d1.json", 3, 1, `sheep`): fmt.Sprintf(`
does the field contain sheep?
([b.cue line 10](%s/b.cue#L10))`[1:],
				rootURI),
			fln("data/d1.json", 6, 1, `fieldCount`): fmt.Sprintf(`
how many fields do we have?
([b.cue line 5](%s/b.cue#L5))`[1:],
				rootURI),
		}

		ranges := rangeset.NewFilenameRangeSet()

		for p, expectation := range testCases {
			p.determinePos(mappers)
			// it's len(p.str)+1 because we want to go from the cursor
			// before the start of the str up to cursor after the end of
			// str. So |str to str|
			strLen := len(p.str) + 1
			ranges.Add(p.filename, p.offset, p.offset+strLen)
			for i := range strLen {
				pos := p.pos
				pos.Character += uint32(i)
				got, _ := env.Hover(protocol.Location{
					URI:   p.mapper.URI,
					Range: protocol.Range{Start: pos},
				})
				qt.Assert(t, qt.IsNotNil(got), qt.Commentf("%v(+%d)", p, i))
				// This test is only concerned with doc-comment hovers:
				// hover appends an "Unified with:" section showing the
				// unified value at the position, which [TestHoverValue]
				// tests.
				qt.Assert(t, qt.Equals(stripUnification(got.Value), expectation), qt.Commentf("%v(+%d)", p, i))
			}
		}

		// Calling Hover should have caused package x:a to be loaded
		// because that's the package which embeds the json files.
		env.Await(
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v\] importPath=mod\.example/x@v0:a Created`, rootURI),
		)

		// Test that all offsets not explicitly mentioned in
		// expectations, have no hovers (for the open files only).
		for filename, mapper := range mappers {
			if !env.Editor.HasBuffer(filename) {
				continue
			}
			for i := range len(mapper.Content) {
				if ranges.Contains(filename, i) {
					continue
				}
				pos, err := mapper.OffsetPosition(i)
				if err != nil {
					t.Fatal(err)
				}
				got, _ := env.Hover(protocol.Location{
					URI: mapper.URI,
					Range: protocol.Range{
						Start: pos,
					},
				})
				if got != nil {
					qt.Assert(t, qt.Equals(stripUnification(got.Value), ""), qt.Commentf("%v:%v (0-based)", filename, pos))
				}
			}
		}
	})
}

func TestEmbedCompletion(t *testing.T) {
	t.Parallel()
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, filesHoverComplete, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("data/file.json")
		env.OpenFile("data/d3.json")
		env.Await(
			env.DoneWithOpen(),
			I.LogMatching(protocol.Debug, 2, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Created`, rootURI),
			I.LogMatching(protocol.Debug, 2, false, `Package dirs=\[%v/data\] importPath=mod\.example/x/data@v0:_.+ Reloaded`, rootURI),
			I.NoLogMatching(protocol.Debug, `Package dirs=\[%v\] importPath=mod\.example/x@v0:a Created`, rootURI),
		)

		mappers := makeMappers(env, filesHoverComplete)

		testCases := map[position][]string{
			fln("data/file.json", 3, 1, `"`): {`"sheep"`, `"cows"`, `"horses"`},
			fln("data/file.json", 6, 1, `"`): {`"field"`, `"fieldCount"`},
			fln("data/d3.json", 2, 1, `}`):   {`"field"`, `"fieldCount"`},
		}

		for p, expectedLabels := range testCases {
			p.determinePos(mappers)
			completions := env.Completion(protocol.Location{
				URI:   p.mapper.URI,
				Range: protocol.Range{Start: p.pos},
			})
			qt.Assert(t, qt.IsNotNil(completions))
			items := completions.Items
			gotLabels := make([]string, len(items))
			for i, item := range items {
				gotLabels[i] = item.Label
			}
			qt.Assert(t, qt.ContentEquals(gotLabels, expectedLabels))
		}

		// Calling Completion should have caused package x:a to be
		// loaded because that's the package which embeds the json
		// files.
		env.Await(
			I.LogMatching(protocol.Debug, 1, false, `Package dirs=\[%v\] importPath=mod\.example/x@v0:a Created`, rootURI),
		)
	})
}

func TestEmbedDefinitions(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: s @embed(file=data/file.json)

out: field: {
  // does the field contain cows?
  cows: bool
}

glob: {"data/d1.json": s} @embed(glob=data/d*.json)

x1: out.field
x2: glob."data/d2.json".field
-- b.cue --
package a

s: {
  // how many fields do we have?
  fieldCount: int
}

s: field: {
  // does the field contain sheep?
  sheep: bool
}
-- data/file.json --
{
  "field": {
    "sheep": true,
    "cows": false
  },
  "fieldCount": "wrong"
}
-- data/d1.json --
{
  "field": {
    "sheep": false,
    "cows": true
  },
  "fieldCount": 6
}
-- data/d2.json --
{
  "field": {
    "cows": false
  },
  "fieldCount": -1
}
`

	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)

		mappers := makeMappers(env, files)

		testCases := definitionsTestCases{
			fln("a.cue", 13, 1, "field"): {
				fln("a.cue", 6, 1, "field"),
				fln("b.cue", 8, 1, "field"),
				fln("data/file.json", 2, 1, "field"),
			},

			fln("a.cue", 14, 1, "field"): {
				fln("data/d2.json", 2, 1, "field"),
			},

			fln("a.cue", 4, 1, "@embed(file=data/file.json)"): {
				fln("data/file.json", 1, 1, ""),
			},

			fln("a.cue", 11, 1, "@embed(glob=data/d*.json)"): {
				fln("data/d1.json", 1, 1, ""),
				fln("data/d2.json", 1, 1, ""),
			},
		}
		testCases.run(t, env, mappers)
	})
}

func TestEmbedDefinitionsTopLevel(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

@embed(file=data/file.json)
field: _
-- data/file.json --
{
  "field": {
    "sheep": true,
    "cows": false
  },
  "fieldCount": "wrong"
}
`

	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)

		mappers := makeMappers(env, files)

		testCases := definitionsTestCases{
			fln("a.cue", 5, 1, "field"): {
				fln("a.cue", 5, 1, "field"),
				fln("data/file.json", 2, 1, "field"),
			},
		}
		testCases.run(t, env, mappers)
	})
}

func TestEmbedDefinitionsExpr(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

a: {
    fieldCount: *0 | int
    @embed(file=data/file.json)
}.fieldCount

-- data/file.json --
{
  "field": {
    "sheep": true,
    "cows": false
  },
  "fieldCount": "wrong"
}
`

	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		rootURI := env.Sandbox.Workdir.RootURI()

		env.OpenFile("a.cue")
		env.Await(
			env.DoneWithOpen(),
			I.LogExactf(protocol.Debug, 1, false, "Package dirs=[%v] importPath=mod.example/x@v0:a Reloaded", rootURI),
		)

		mappers := makeMappers(env, files)

		testCases := definitionsTestCases{
			fln("a.cue", 7, 1, "fieldCount"): {
				fln("a.cue", 5, 1, "fieldCount"),
				fln("data/file.json", 6, 1, "fieldCount"),
			},
		}
		testCases.run(t, env, mappers)
	})
}

type definitionsTestCases map[position][]position

func (tcs definitionsTestCases) run(t *testing.T, env *I.Env, mappers map[string]*protocol.Mapper) {
	t.Helper()
	for posFrom, posWants := range tcs {
		posFrom.determinePos(mappers)
		for i := range posWants {
			posWant := &posWants[i]
			posWant.determinePos(mappers)
		}

		strLen := len(posFrom.str) + 1
		for i := range strLen {
			pos := posFrom.pos
			pos.Character += uint32(i)

			posGots := env.Definition(protocol.Location{
				URI:   posFrom.mapper.URI,
				Range: protocol.Range{Start: pos},
			})
			qt.Assert(t, qt.Equals(len(posGots), len(posWants)), qt.Commentf("%v(+%d)", &posFrom, i))

			for j, posWant := range posWants {
				posGot := posGots[j]
				posWantLoc := protocol.Location{
					URI: posWant.mapper.URI,
					Range: protocol.Range{
						Start: posWant.pos,
						End:   posWant.pos,
					},
				}
				posWantLoc.Range.End.Character += uint32(len(posWant.str))
				qt.Assert(t, qt.Equals(posGot, posWantLoc), qt.Commentf("%v(+%d)", &posFrom, i))
			}
		}
	}
}

// TestEmbedYAMLCompletion tests completions in an embedded YAML file,
// including content which is not valid YAML, as when a key is being
// typed.
func TestEmbedYAMLCompletion(t *testing.T) {
	t.Parallel()
	const files = `
-- cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.16.0"

-- a.cue --
@extern(embed)
package a

out: s @embed(file=data/d.yaml)

s: {
	kind: string
	"runs-on": string
	spec: {
		replicas: int
		template: {metadata: _, spec: _}
		selector: _
	}
	items: [...{name: string, value: string}]
}
-- data/d.yaml --
kind: x
`
	topLevel := []string{`"runs-on"`, "items", "kind", "spec"}
	spec := []string{"replicas", "selector", "template"}
	item := []string{"name", "value"}
	testCases := []struct {
		name string
		// yaml is the content of data/d.yaml, with "|" marking the cursor.
		yaml string
		// labels are the completions offered at the cursor.
		labels []string
		// accept is the completion to apply, if any,
		// and want is the resulting content.
		accept, want string
	}{{
		name:   "blank line",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  |\n",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template\n",
	}, {
		name:   "key with a value",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  templ|: {}\n",
		labels: []string{"replicas", "selector", "templ", "template"},
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template: {}\n",
	}, {
		name:   "half-typed key",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  templ|\n",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template: \n",
	}, {
		name:   "half-typed key before a sibling of its parent",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  templ|\nitems: []\n",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template: \nitems: []\n",
	}, {
		name:   "half-typed key at the top level",
		yaml:   "kind: x\nite|\n",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nitems: \n",
	}, {
		name:   "half-typed key before a sibling",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  templ|\n  selector: 1\n",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template: \n  selector: 1\n",
	}, {
		// TODO: the fields of spec should be offered.
		name:   "half-typed first key of a mapping",
		yaml:   "kind: x\nspec:\n  templ|\n  replicas: 3\n",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nspec:\n  items: \n  replicas: 3\n",
	}, {
		name:   "half-typed key at the top level after a nested mapping",
		yaml:   "kind: x\nspec:\n  replicas: 3\nite|\n",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nspec:\n  replicas: 3\nitems: \n",
	}, {
		name:   "half-typed key which is not an identifier",
		yaml:   "kind: x\nruns-|\nspec: {}\n",
		labels: topLevel,
		accept: `"runs-on"`,
		want:   "kind: x\n\"runs-on\": \nspec: {}\n",
	}, {
		name:   "half-typed key which is not an identifier in a nested mapping",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  runs-|\n",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template: \n",
	}, {
		name:   "half-typed key in a sequence entry",
		yaml:   "items:\n  - name: a\n    val|\n",
		labels: item,
		accept: "value",
		want:   "items:\n  - name: a\n    value: \n",
	}, {
		name:   "blank line at the end of the file",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  |",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template",
	}, {
		name:   "half-typed key at the end of the file",
		yaml:   "kind: x\nspec:\n  replicas: 3\n  templ|",
		labels: spec,
		accept: "template",
		want:   "kind: x\nspec:\n  replicas: 3\n  template: ",
	}, {
		name:   "half-typed key at the top level and the end of the file",
		yaml:   "kind: x\nite|",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nitems: ",
	}, {
		name: "value at the end of the file",
		yaml: "kind: x\nspec:\n  replicas: 3|",
	}, {
		name:   "empty last line after a nested mapping",
		yaml:   "kind: x\nspec:\n  replicas: 3\n|",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nspec:\n  replicas: 3\nitems",
	}, {
		name:   "half-typed key at the end of the file after a nested mapping",
		yaml:   "kind: x\nspec:\n  replicas: 3\nite|",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nspec:\n  replicas: 3\nitems: ",
	}, {
		name:   "empty line after a nested mapping",
		yaml:   "kind: x\nspec:\n  replicas: 3\n|\nitems: []\n",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nspec:\n  replicas: 3\nitems\nitems: []\n",
	}, {
		name:   "half-typed key after a nested mapping",
		yaml:   "kind: x\nspec:\n  replicas: 3\nite|\nitems: []\n",
		labels: topLevel,
		accept: "items",
		want:   "kind: x\nspec:\n  replicas: 3\nitems: \nitems: []\n",
	}, {
		name:   "blank line after a doubly nested mapping",
		yaml:   "spec:\n  template:\n    metadata: {}\n  |\nkind: x\n",
		labels: spec,
		accept: "selector",
		want:   "spec:\n  template:\n    metadata: {}\n  selector\nkind: x\n",
	}, {
		name:   "half-typed key after a doubly nested mapping at the end of the file",
		yaml:   "spec:\n  template:\n    metadata: {}\n  sel|",
		labels: spec,
		accept: "selector",
		want:   "spec:\n  template:\n    metadata: {}\n  selector: ",
	}, {
		name:   "half-typed key after a sequence at the end of the file",
		yaml:   "items:\n  - name: a\nki|",
		labels: topLevel,
		accept: "kind",
		want:   "items:\n  - name: a\nkind: ",
	}, {
		// TODO: the top-level fields should be offered.
		name: "empty line after a sequence which is not indented",
		yaml: "items:\n- name: a\n|\nkind: x\n",
	}, {
		name:   "half-typed key in a sequence entry at the end of the file",
		yaml:   "items:\n  - name: a\n    val|",
		labels: item,
		accept: "value",
		want:   "items:\n  - name: a\n    value: ",
	}}
	I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
		env.OpenFile("data/d.yaml")
		env.Await(env.DoneWithOpen())
		uri := env.Sandbox.Workdir.URI("data/d.yaml")
		for _, tc := range testCases {
			comment := qt.Commentf("%s", tc.name)
			offset := strings.Index(tc.yaml, "|")
			content := tc.yaml[:offset] + tc.yaml[offset+1:]
			env.SetBufferContent("data/d.yaml", content)
			env.Await(env.DoneWithChange())
			pos, err := protocol.NewMapper(uri, []byte(content)).OffsetPosition(offset)
			qt.Assert(t, qt.IsNil(err), comment)

			completions := env.Completion(protocol.Location{
				URI:   uri,
				Range: protocol.Range{Start: pos},
			})
			qt.Assert(t, qt.IsNotNil(completions), comment)
			var labels []string
			var accepted *protocol.CompletionItem
			for _, item := range completions.Items {
				labels = append(labels, item.Label)
				if item.Label == tc.accept {
					accepted = &item
				}
			}
			qt.Check(t, qt.DeepEquals(labels, tc.labels), comment)
			if tc.accept == "" || !qt.Check(t, qt.IsNotNil(accepted), comment) {
				continue
			}
			env.EditBuffer("data/d.yaml", *accepted.TextEdit)
			qt.Check(t, qt.Equals(env.BufferText("data/d.yaml"), tc.want), comment)
		}
	})
}
