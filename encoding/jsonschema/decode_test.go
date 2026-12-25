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

package jsonschema_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/encoding/json"
	"cuelang.org/go/encoding/jsonschema"
	"cuelang.org/go/encoding/yaml"
	"cuelang.org/go/internal/cuetdtest"
	"cuelang.org/go/internal/cuetxtar"
	_ "cuelang.org/go/pkg"
)

// TestDecode reads the testdata/*.txtar files, converts the contained
// JSON schema to CUE and compares it against the output.
//
// Set CUE_UPDATE=1 to update test files with the corresponding output.
//
// Each test extracts the JSON Schema from a schema file (either
// schema.json or schema.yaml) and writes the result to
// out/decode/extract.
//
// If there are any files in the "test" directory in the txtar, each one
// is extracted and validated against the extracted schema. If the file
// name starts with "err-" it is expected to fail, otherwise it is
// expected to succeed.
//
// If the first line of a test file starts with a "#" character,
// it should start with `#schema` followed by a CUE path
// of the schema to test within the extracted schema.
//
// The #noverify tag in the txtar header marks an extracted schema which
// imports external packages: building it must fail with only unresolved
// imports, and instance tests are skipped.
//
// The #version: <version> tag selects the default schema version URI to use.
// As a special case, when this is "openapi", OpenAPI extraction
// mode is enabled.
//
// The #targetLanguageVersion: <version> tag selects the CUE language version
// that the extracted syntax must be valid at, which is also the version it is
// verified at. Note that this is a CUE version, unlike #version.
//
// The #valuePath: <path> tag extracts the value at that CUE path within
// the schema file, rather than the whole file.
func TestDecode(t *testing.T) {
	t.Parallel()
	test := cuetxtar.TxTarTest{
		Root:   "./testdata/txtar",
		Name:   "decode",
		Others: []string{"decodeCRD"},
		Matrix: cuetdtest.FullMatrix,
	}
	test.Run(t, func(t *cuetxtar.Test) {
		t.Parallel()
		ctx := t.CueContext()

		fsys, err := txtar.FS(t.Archive)
		if err != nil {
			t.Fatal(err)
		}
		v, err := readSchema(ctx, fsys)
		if err != nil {
			t.Fatal(err)
		}
		if p, ok := t.Value("valuePath"); ok {
			v = v.LookupPath(cue.ParsePath(p))
		}

		cfg := &jsonschema.Config{}

		if versStr, ok := t.Value("version"); ok {
			// TODO most schemas have neither an explicit $schema or a #version
			// tag, so when we update the default version, they could break.
			// We should probably change most of the tests to use an explicit $schema
			// field apart from when we're explicitly testing the default version logic.
			switch versStr {
			case "openapi":
				cfg.DefaultVersion = jsonschema.VersionOpenAPI
				cfg.Map = func(p token.Pos, a []string) ([]ast.Label, error) {
					// Just for testing: does not validate the path.
					return []ast.Label{ast.NewIdent("#" + a[len(a)-1])}, nil
				}
				cfg.Root = "#/components/schemas/"
				cfg.StrictKeywords = true // encoding/openapi always uses strict keywords
			case "k8sAPI":
				cfg.DefaultVersion = jsonschema.VersionKubernetesAPI
				cfg.Root = "#/components/schemas/"
				cfg.StrictKeywords = true
			case "k8sCRD":
				if v.IncompleteKind() == cue.ListKind {
					t.Skip("regular Extract does not cope with extracting CRDs from arrays")
				}
				cfg.DefaultVersion = jsonschema.VersionKubernetesCRD
				// Default to the first version; can be overridden with #root.
				cfg.Root = "#/spec/versions/0/schema/openAPIV3Schema"
				cfg.StrictKeywords = true // CRDs always use strict keywords
				cfg.SingleRoot = true
			default:
				vers, err := jsonschema.ParseVersion(versStr)
				qt.Assert(t, qt.IsNil(err))
				cfg.DefaultVersion = vers
			}
		}
		if root, ok := t.Value("root"); ok {
			cfg.Root = root
		}
		if id, ok := t.Value("id"); ok {
			cfg.ID = id
		}
		if roots, ok := t.Value("roots"); ok {
			cfg.Roots = strings.Fields(roots)
			// Map each schema to a top-level definition named by the last
			// element of its path.
			cfg.MapRef = func(loc jsonschema.SchemaLoc) (string, cue.Path, error) {
				if !loc.IsLocal {
					return "", cue.Path{}, fmt.Errorf("external reference %v not supported", loc.ID)
				}
				sels := loc.Path.Selectors()
				return "", cue.MakePath(cue.Def(sels[len(sels)-1].Unquoted())), nil
			}
		}
		cfg.Strict = t.HasTag("strict")
		cfg.StrictFeatures = t.HasTag("strictFeatures")
		cfg.StrictKeywords = cfg.StrictKeywords || t.HasTag("strictKeywords")
		cfg.AllowNonExistentRoot = t.HasTag("allowNonExistentRoot")
		cfg.OpenOnlyWhenExplicit = t.HasTag("openOnlyWhenExplicit")
		if t.HasTag("singleRoot") {
			cfg.SingleRoot = true
		}
		cfg.PkgName, _ = t.Value("pkgName")
		cfg.TargetLanguageVersion, _ = t.Value("targetLanguageVersion")

		w := t.Writer("extract")
		expr, err := jsonschema.Extract(v, cfg)
		if err != nil {
			got := "ERROR:\n" + errors.Details(err, nil)
			w.Write([]byte(got))
			return
		}
		if expr == nil {
			t.Fatal("no expression was extracted")
		}

		b := formatExtracted(t, expr)
		b = append(bytes.TrimSpace(b), '\n')
		w.Write(b)
		// Verify that the generated CUE compiles, at the language version it
		// was generated for; syntax the target cannot parse is of no use to it.
		genFile, err := parser.ParseFile("generated.cue", b,
			parser.Version(cfg.TargetLanguageVersion))
		if err != nil {
			t.Fatal(errors.Details(err, nil), qt.Commentf("generated code: %q", b))
		}
		schemav := ctx.BuildFile(genFile)
		err = schemav.Err()
		if t.HasTag("noverify") {
			if err == nil {
				t.Fatal("generated code verifies; remove #noverify")
			}
			for _, e := range errors.Errors(err) {
				switch format, _ := e.Msg(); format {
				case "package %q imported but not defined in %s", "import %q not found":
				default:
					t.Fatal(errors.Details(e, nil), qt.Commentf("generated code: %q", b))
				}
			}
			return
		}
		if err != nil {
			t.Fatal(errors.Details(err, nil), qt.Commentf("generated code: %q", b))
		}
		testEntries, err := fs.ReadDir(fsys, "test")
		if err != nil {
			return
		}
		for _, e := range testEntries {
			file := path.Join("test", e.Name())
			var v cue.Value
			base := ""
			testData, err := fs.ReadFile(fsys, file)
			if err != nil {
				t.Fatal(err)
			}
			var schemaPath cue.Path
			if bytes.HasPrefix(testData, []byte("#")) {
				directiveBytes, rest, _ := bytes.Cut(testData, []byte("\n"))
				// Replace the directive with a newline so the line numbers
				// are correct in any error messages.
				testData = append([]byte("\n"), rest...)
				directive := string(directiveBytes)
				verb, arg, ok := strings.Cut(directive, " ")
				if verb != "#schema" {
					t.Fatalf("unknown directive %q in test file %v", directiveBytes, file)
				}
				if !ok {
					t.Fatalf("no schema path argument to #schema directive in %s", file)
				}
				schemaPath = cue.ParsePath(arg)
				qt.Assert(t, qt.IsNil(schemaPath.Err()))
			}

			switch {
			case strings.HasSuffix(file, ".json"):
				expr, err := json.Extract(file, testData)
				if err != nil {
					t.Fatal(err)
				}
				v = ctx.BuildExpr(expr)
				base = strings.TrimSuffix(e.Name(), ".json")

			case strings.HasSuffix(file, ".yaml"):
				file, err := yaml.Extract(file, testData)
				if err != nil {
					t.Fatal(err)
				}
				v = ctx.BuildFile(file)
				base = strings.TrimSuffix(e.Name(), ".yaml")
			default:
				t.Fatalf("unknown file encoding for test file %v", file)
			}
			if err := v.Err(); err != nil {
				t.Fatalf("error building expression for test %v: %v", file, err)
			}
			subSchema := schemav.LookupPath(schemaPath)
			if !subSchema.Exists() {
				t.Fatalf("path %q does not exist within schema", schemaPath)
			}
			rv := subSchema.Unify(v)
			if strings.HasPrefix(e.Name(), "err-") {
				err := rv.Err()
				if err == nil {
					t.Fatalf("test %v unexpectedly passes", file)
				}
				t.Writer(path.Join("testerr", base)).Write([]byte(errors.Details(err, nil)))
			} else {
				if err := rv.Err(); err != nil {
					t.Fatalf("test %v unexpectedly fails: %v", file, errors.Details(err, nil))
				}
			}
		}
	})
}

func TestDecodeCRD(t *testing.T) {
	t.Parallel()
	test := cuetxtar.TxTarTest{
		Root:   "./testdata/txtar",
		Name:   "decodeCRD",
		Others: []string{"decode"},
		Matrix: cuetdtest.FullMatrix,
	}
	test.Run(t, func(t *cuetxtar.Test) {
		if versStr, ok := t.Value("version"); !ok || versStr != "k8sCRD" {
			t.Skip("test not relevant to CRDs")
		}
		t.Parallel()

		ctx := t.CueContext()

		fsys, err := txtar.FS(t.Archive)
		if err != nil {
			t.Fatal(err)
		}
		v, err := readSchema(ctx, fsys)
		if err != nil {
			t.Fatal(err)
		}
		cfg := &jsonschema.CRDConfig{}
		cfg.TargetLanguageVersion, _ = t.Value("targetLanguageVersion")
		crds, err := jsonschema.ExtractCRDs(v, cfg)
		if err != nil {
			w := t.Writer("extractCRD/error")
			fmt.Fprintf(w, "%v\n", err)
			return
		}
		for i, crd := range crds {
			for _, version := range slices.Sorted(maps.Keys(crd.Versions)) {
				w := t.Writer(fmt.Sprintf("extractCRD/%d/%s", i, version))
				schemaPath := crd.VersionToPath[version]
				// Sanity check that the path does actually resolve and looks plausible.
				qt.Check(t, qt.Matches(schemaPath.String(), `spec\.versions\[\d+\]\.schema\.openAPIV3Schema`))
				schemav := crd.Source.LookupPath(schemaPath)
				qt.Check(t, qt.IsTrue(schemav.Exists()))
				f := crd.Versions[version]
				b := formatExtracted(t, f)
				b = append(bytes.TrimSpace(b), '\n')
				w.Write(b)
				// TODO test that schema actually works.
			}
		}
	})
}

// formatExtracted formats n, checking that it is already in the style
// of [format.Simplify], as the extractors document.
func formatExtracted(t testing.TB, n ast.Node) []byte {
	t.Helper()
	b, err := format.Node(n)
	if err != nil {
		t.Fatal(errors.Details(err, nil))
	}
	simplified, err := format.Node(n, format.Simplify())
	if err != nil {
		t.Fatal(errors.Details(err, nil))
	}
	qt.Check(t, qt.Equals(string(b), string(simplified)))
	return b
}

func readSchema(ctx *cue.Context, fsys fs.FS) (cue.Value, error) {
	jsonData, jsonErr := fs.ReadFile(fsys, "schema.json")
	yamlData, yamlErr := fs.ReadFile(fsys, "schema.yaml")
	var v cue.Value
	switch {
	case jsonErr == nil && yamlErr == nil:
		return cue.Value{}, fmt.Errorf("cannot define both schema.json and schema.yaml")
	case jsonErr == nil:
		expr, err := json.Extract("schema.json", jsonData)
		if err != nil {
			return cue.Value{}, err
		}
		v = ctx.BuildExpr(expr)
	case yamlErr == nil:
		file, err := yaml.Extract("schema.yaml", yamlData)
		if err != nil {
			return cue.Value{}, err
		}
		v = ctx.BuildFile(file)
	default:
		return cue.Value{}, fmt.Errorf("no schema.yaml or schema.json file found for test")
	}
	if err := v.Err(); err != nil {
		return cue.Value{}, err
	}
	return v, nil
}

func TestMapURL(t *testing.T) {
	t.Parallel()
	v := cuecontext.New().CompileString(`
type: "object"
properties: x: $ref: "https://something.test/foo#/definitions/blah"
`)
	var calls []string
	expr, err := jsonschema.Extract(v, &jsonschema.Config{
		MapURL: func(u *url.URL) (string, cue.Path, error) {
			calls = append(calls, u.String())
			return "other.test/something:blah", cue.ParsePath("#Foo.bar"), nil
		},
	})
	qt.Assert(t, qt.IsNil(err))
	b := formatExtracted(t, expr)
	qt.Assert(t, qt.DeepEquals(calls, []string{"https://something.test/foo"}))
	qt.Assert(t, qt.Equals(string(b), `
import "other.test/something:blah"

x?: blah.#Foo.bar.#blah
...
`[1:]))
}

func TestMapURLErrors(t *testing.T) {
	v := cuecontext.New().CompileString(`
type: "object"
properties: {
	x: $ref: "https://something.test/foo#/definitions/x"
	y: $ref: "https://something.test/foo#/definitions/y"
}
`, cue.Filename("foo.cue"))
	_, err := jsonschema.Extract(v, &jsonschema.Config{
		MapURL: func(u *url.URL) (string, cue.Path, error) {
			return "", cue.Path{}, fmt.Errorf("some error")
		},
	})
	qt.Assert(t, qt.Equals(errors.Details(err, nil), `
cannot determine CUE location for JSON Schema location id=https://something.test/foo#/definitions/x: some error:
    foo.cue:4:5
cannot determine CUE location for JSON Schema location id=https://something.test/foo#/definitions/y: some error:
    foo.cue:5:5
`[1:]))
}

func TestMapRef(t *testing.T) {
	t.Parallel()
	v := cuecontext.New().CompileString(`
type: "object"
$id: "https://this.test"
$defs: foo: type: "string"
properties: x: $ref: "https://something.test/foo#/$defs/blah"
`)
	var calls []string
	expr, err := jsonschema.Extract(v, &jsonschema.Config{
		MapRef: func(loc jsonschema.SchemaLoc) (string, cue.Path, error) {
			calls = append(calls, loc.String())
			switch loc.ID.String() {
			case "https://this.test#/$defs/foo":
				return "", cue.ParsePath("#x.#def.#foo"), nil
			case "https://something.test/foo#/$defs/blah":
				return "other.test/something:blah", cue.ParsePath("#Foo.bar"), nil
			case "https://this.test":
				return "", cue.Path{}, nil
			}
			t.Errorf("unexpected ID")
			return "", cue.Path{}, fmt.Errorf("unexpected ID %q passed to MapRef", loc.ID)
		},
	})
	qt.Assert(t, qt.IsNil(err))
	b := formatExtracted(t, expr)
	qt.Assert(t, qt.DeepEquals(calls, []string{
		"id=https://this.test#/$defs/foo localPath=$defs.foo",
		"id=https://something.test/foo#/$defs/blah",
		"id=https://this.test localPath=",
		"id=https://something.test/foo#/$defs/blah",
	}))
	qt.Assert(t, qt.Equals(string(b), `
import "other.test/something:blah"

@jsonschema(id="https://this.test")
x?: blah.#Foo.bar

#x: #def: #foo: string
...
`[1:]))
}

// TestMapRefShadowedTargetLanguageVersion checks that an alias introduced to
// reach a shadowed definition is written in the form which the target
// language version accepts: the postfix one from v0.18.0 on.
func TestMapRefShadowedTargetLanguageVersion(t *testing.T) {
	t.Parallel()
	v := cuecontext.New().CompileString(`
$defs: foo: type: "string"
$defs: bar: {
	type: "object"
	properties: x: $ref: "#/$defs/foo"
}
`)
	extract := func(version string) string {
		expr, err := jsonschema.Extract(v, &jsonschema.Config{
			TargetLanguageVersion: version,
			MapRef: func(loc jsonschema.SchemaLoc) (string, cue.Path, error) {
				switch loc.Path.String() {
				case "$defs.foo":
					return "", cue.ParsePath("#foo"), nil
				case "$defs.bar":
					// The reference to #foo above is shadowed here.
					return "", cue.ParsePath("#nested.#foo"), nil
				}
				return "", cue.Path{}, nil
			},
		})
		qt.Assert(t, qt.IsNil(err))
		return string(formatExtracted(t, expr))
	}
	qt.Check(t, qt.Equals(extract(""), `
_

#foo~(#foo_1): string

#nested: #foo: {
	x?: #foo_1
	...
}
`[1:]))
	qt.Check(t, qt.Equals(extract("v0.17.0"), `
_

#foo_1=#foo: string

#nested: #foo: {
	x?: #foo_1
	...
}
`[1:]))
}

func TestMapRefExternalRefForInternalSchema(t *testing.T) {
	t.Parallel()
	v := cuecontext.New().CompileString(`
$id: "https://this.test"
$defs: foo: {
	description: "foo can be a number or a string"
	type: ["number", "string"]
}
$defs: bar: type: "boolean"
$defs: baz: {
	$id:  "https://other.test"
	$ref: "https://this.test"
}
$ref: "#/$defs/foo"
`)
	var calls []string
	defines := make(map[string]string)
	expr, err := jsonschema.Extract(v, &jsonschema.Config{
		ID: "https://this.test",
		MapRef: func(loc jsonschema.SchemaLoc) (string, cue.Path, error) {
			calls = append(calls, loc.String())
			switch loc.ID.String() {
			case "https://this.test#/$defs/foo":
				return "otherpkg.example/foo", cue.ParsePath("#x"), nil
			case "https://this.test#/$defs/bar":
				return "otherpkg.example/bar", cue.ParsePath("#x"), nil
			case "https://other.test":
				return "otherpkg.example/baz", cue.ParsePath("#x"), nil
			case "https://this.test":
				return "otherpkg.example/root", cue.ParsePath("#x"), nil
			}
			t.Errorf("unexpected ID")
			return "", cue.Path{}, fmt.Errorf("unexpected ID %q passed to MapRef", loc.ID)
		},
		DefineSchema: func(importPath string, path cue.Path, e ast.Expr, c *ast.CommentGroup) {
			if c != nil {
				ast.AddComment(e, c)
			}
			data, err := format.Node(e)
			if err != nil {
				t.Errorf("cannot format: %v", err)
				return
			}
			defines[fmt.Sprintf("%s.%v", importPath, path)] = string(data)
		},
	})
	qt.Assert(t, qt.IsNil(err))
	b := formatExtracted(t, expr)
	qt.Check(t, qt.DeepEquals(calls, []string{
		"id=https://this.test#/$defs/foo localPath=$defs.foo",
		"id=https://this.test#/$defs/bar localPath=$defs.bar",
		"id=https://this.test localPath=",
		"id=https://other.test localPath=$defs.baz",
		"id=https://this.test localPath=",
	}))
	qt.Check(t, qt.Equals(string(b), `
import "otherpkg.example/root"

root.#x
`[1:]))
	qt.Check(t, qt.DeepEquals(defines, map[string]string{
		"otherpkg.example/bar.#x":  "bool",
		"otherpkg.example/baz.#x":  "{\n\t@jsonschema(id=\"https://other.test\")\n\troot.#x\n}",
		"otherpkg.example/foo.#x":  "// foo can be a number or a string\nnumber | string",
		"otherpkg.example/root.#x": "{\n\t@jsonschema(id=\"https://this.test\")\n\tfoo.#x\n}",
	}))
}

// TestExtractTargetLanguageVersionClosedness checks that the syntax the
// decoder emits for closedness does not vary with the target language
// version. Strict embedding, stable as of v0.18.0, changes what an
// embedding and a comprehension conjunct close, but not which spellings
// parse: the decoder writes no postfix ... operator and no hidden closing
// builtin, so one spelling serves every target.
func TestExtractTargetLanguageVersionClosedness(t *testing.T) {
	t.Parallel()
	v := cuecontext.New().CompileString(`
$schema: "https://json-schema.org/draft/2020-12/schema"
type: "object"
properties: {
	"working-directory": type: "string"
	run: type: "string"
	nested: {
		type:                 "object"
		properties: name:     type: "string"
		additionalProperties: false
	}
}

// Note: the dependent key is an identifier, as one needing an alias would
// pick the prefix or the postfix form by target version, which is aliasv2.
dependentSchemas: run: required: ["working-directory"]
allOf: [{properties: run: minLength: 1}]
`)
	extract := func(version string) string {
		expr, err := jsonschema.Extract(v, &jsonschema.Config{
			TargetLanguageVersion: version,
		})
		qt.Assert(t, qt.IsNil(err))
		return string(formatExtracted(t, expr))
	}
	// The empty version means the current one, where explicitopen is stable.
	qt.Assert(t, qt.Equals(extract("v0.17.0"), extract("")))
}

func TestExtractCRDsInvalidTargetLanguageVersion(t *testing.T) {
	t.Parallel()
	// A malformed version is rejected even when the input holds no CRDs.
	v := cuecontext.New().CompileString(`{
		apiVersion: "v1"
		kind:       "ConfigMap"
		metadata: name: "foo"
	}`)
	_, err := jsonschema.ExtractCRDs(v, &jsonschema.CRDConfig{
		TargetLanguageVersion: "0.18.0",
	})
	qt.Assert(t, qt.ErrorMatches(err, `invalid CRDConfig\.TargetLanguageVersion value "0\.18\.0": not a semantic version`))
}

// TestTypeErrorPositions checks that a value of the wrong type is reported
// with the position of the "type" keyword as well as its own.
func TestTypeErrorPositions(t *testing.T) {
	t.Parallel()
	const dataPos, typePos = "data.json:1:7", "schema.json:4:3"
	for _, test := range []struct {
		typ  string
		data string
		want []string
	}{
		{"null", `1.5`, []string{dataPos, typePos}},
		{"boolean", `1.5`, []string{dataPos, typePos}},
		{"string", `1.5`, []string{dataPos, typePos}},
		{"number", `"x"`, []string{dataPos, typePos}},
		{"integer", `1.5`, []string{dataPos, typePos}},
		{"array", `1.5`, []string{dataPos, typePos}},
		{"object", `1.5`, []string{dataPos, typePos}},
	} {
		t.Run(test.typ, func(t *testing.T) {
			t.Parallel()
			ctx := cuecontext.New()
			schema := ctx.CompileString(fmt.Sprintf(`{
	"type": "object",
	"properties": {"a": {
		"type": %q
	}}
}`, test.typ), cue.Filename("schema.json"))
			f, err := jsonschema.Extract(schema, &jsonschema.Config{})
			qt.Assert(t, qt.IsNil(err))

			data := ctx.CompileString(`{"a": `+test.data+`}`, cue.Filename("data.json"))
			err = ctx.BuildFile(f).Unify(data).Validate()
			var got []string
			for _, pos := range errors.Positions(err) {
				got = append(got, pos.String())
			}
			slices.Sort(got)
			qt.Assert(t, qt.DeepEquals(got, test.want))
		})
	}
}
