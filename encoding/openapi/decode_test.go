// Copyright 2019 CUE Authors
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

package openapi_test

import (
	"path"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/encoding/json"
	"cuelang.org/go/encoding/openapi"
	"cuelang.org/go/encoding/yaml"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/cuetest"
)

// TestDecode reads the testdata/script/*.txtar files, converts the
// contained JSON or YAML schema to CUE via [openapi.Extract], and compares
// the result to the golden section.
//
// The first file in the archive is the input. A "#targetLanguageVersion:
// <version>" line in the archive comment selects the CUE language version to
// extract for and to verify the output at. The "#extract" tag keeps the
// generator tests, which share the archives, from reading them.
//
// Set CUE_UPDATE=1 to update test files with the corresponding output.
func TestDecode(t *testing.T) {
	t.Parallel()
	test := cuetest.TxtarTest{
		Root: "./testdata/script",
		Name: t.Name(),
	}
	test.Run(t, func(t *cuetest.Txtar) {
		t.Parallel()
		cfg := &openapi.Config{PkgName: "foo"}
		cfg.TargetLanguageVersion, _ = t.Value("targetLanguageVersion")

		in := t.Archive.Files[0]
		var inFile *ast.File
		var err error
		switch path.Ext(in.Name) {
		case ".json":
			var inExpr ast.Expr
			inExpr, err = json.Extract(in.Name, in.Data)
			inFile = internal.ToFile(inExpr, false)
		case ".yaml":
			inFile, err = yaml.Extract(in.Name, in.Data)
		default:
			t.Fatalf("unexpected input file %s", in.Name)
		}
		if err != nil {
			t.Fatal(err)
		}
		ctx := cuecontext.New()
		v := ctx.BuildFile(inFile)
		if err := v.Err(); err != nil {
			t.Fatal(err)
		}

		f, err := openapi.Extract(v, cfg)
		if err != nil {
			t.Fatal(errors.Details(err, nil))
		}
		if err := ctx.BuildFile(f, cue.Filename("out.cue")).Err(); err != nil {
			t.Fatal(errors.Details(err, nil))
		}
		b, err := format.Node(f)
		if err != nil {
			t.Fatal(err)
		}
		// The syntax must parse at the language version it targets.
		_, err = parser.ParseFile("out.cue", b, parser.Version(cfg.TargetLanguageVersion))
		if err != nil {
			t.Fatal(errors.Details(err, nil))
		}
		t.Writer("out.cue").Write(b)
	})
}

// TestExtractNilConfig checks that [openapi.Extract] accepts a nil config,
// as [openapi.ExtractV2] and [openapi.Generate] do.
func TestExtractNilConfig(t *testing.T) {
	t.Parallel()
	v := cuecontext.New().CompileString(`
openapi: "3.0.0"
info: {title: "t", version: "1"}
components: schemas: Foo: type: "string"
`)
	_, err := openapi.Extract(v, nil)
	qt.Assert(t, qt.IsNil(err))
}
