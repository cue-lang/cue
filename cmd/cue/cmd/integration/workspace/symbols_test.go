package workspace

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	I "cuelang.org/go/internal/golangorgx/gopls/test/integration"
	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"
)

func TestDocumentSymbols(t *testing.T) {
	t.Parallel()
	// The syntax errors leave field b without an end position,
	// so b has no symbol, and the fields around it are unaffected.
	// In data.yaml, the string y is longer in the syntax tree than in
	// the file, where it is not quoted, so it ends past the end of the file.
	// The symbol of the field ends with the file.
	const files = `
-- m/cue.mod/module.cue --
module: "mod.example/x"
language: version: "v0.11.0"

-- m/a/a.cue --
package a

x: int
x: 6
y: z: {
  int
}
-- m/a/a.cue.golden --
x: range:2:0-2:6 selectionRange:2:0-2:1
x: range:3:0-3:4 selectionRange:3:0-3:1
y: range:4:0-6:1 selectionRange:4:0-4:1
y.z: range:4:3-6:1 selectionRange:4:3-4:4
-- standalone/a.cue --
b: {
  cat: int
}
a: int
b: dog: _
-- standalone/a.cue.golden --
b: range:0:0-2:1 selectionRange:0:0-0:1
b.cat: range:1:2-1:10 selectionRange:1:2-1:5
a: range:3:0-3:6 selectionRange:3:0-3:1
b: range:4:0-4:9 selectionRange:4:0-4:1
b.dog: range:4:3-4:9 selectionRange:4:3-4:6
-- standalone/syntaxerr.cue --
a: {
  b: (1
}
c: 2
-- standalone/syntaxerr.cue.golden --
a: range:0:0-2:1 selectionRange:0:0-0:1
a.b: range:1:2-1:7 selectionRange:1:2-1:3
c: range:3:0-3:4 selectionRange:3:0-3:1
-- standalone/syntaxerrstart.cue --
b: (1
-- standalone/syntaxerrstart.cue.golden --
b: range:0:0-0:5 selectionRange:0:0-0:1
-- standalone/data.yaml --
kind: x
spec:
  replicas: 3
name: y
-- standalone/data.yaml.golden --
kind: range:0:0-1:1 selectionRange:0:0-0:4
spec: range:1:0-2:13 selectionRange:1:0-1:4
spec.replicas: range:2:2-2:13 selectionRange:2:2-2:10
name: range:3:0-4:0 selectionRange:3:0-3:4
`

	archive := make(map[string][]byte)
	for _, file := range txtar.Parse([]byte(files)).Files {
		archive[file.Name] = file.Data
	}

	for name := range archive {
		name, ok := strings.CutSuffix(name, ".golden")
		if !ok {
			continue
		}

		t.Run(name, func(t *testing.T) {
			I.WithOptions(I.RootURIAsDefaultFolder()).Run(t, files, func(t *testing.T, env *I.Env) {
				rootURI := env.Sandbox.Workdir.RootURI()

				env.OpenFile(name)
				env.Await(env.DoneWithOpen())
				symbols, err := env.Editor.Server.DocumentSymbol(env.Ctx, &protocol.DocumentSymbolParams{
					TextDocument: protocol.TextDocumentIdentifier{URI: rootURI + "/" + protocol.DocumentURI(name)},
				})
				qt.Assert(t, qt.IsNil(err))
				text, err := symbolsToLines(symbols)
				qt.Assert(t, qt.IsNil(err))
				qt.Assert(t, qt.Equals(text, string(archive[name+".golden"])))
			})
		})
	}
}

func symbolsToLines(symbols []any) (string, error) {
	var out strings.Builder
	// Print each symbol in the response tree.
	var visit func(sym protocol.DocumentSymbol, prefix []string)
	visit = func(sym protocol.DocumentSymbol, prefix []string) {
		fmt.Fprintf(&out, "%s: range:%v selectionRange:%v\n",
			strings.Join(prefix, "."), sym.Range, sym.SelectionRange)

		for _, child := range sym.Children {
			visit(child, append(prefix, child.Name))
		}
	}

	for _, symbol := range symbols {
		symMap := symbol.(map[string]any)
		bites, err := json.Marshal(symMap)
		if err != nil {
			return "", err
		}
		var sym protocol.DocumentSymbol
		err = json.Unmarshal(bites, &sym)
		if err != nil {
			return "", err
		}
		visit(sym, []string{sym.Name})
	}

	return out.String(), nil
}
