// Copyright 2023 CUE Authors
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

package modfile

import (
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
	"github.com/google/go-cmp/cmp/cmpopts"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/cueversion"
	"cuelang.org/go/mod/module"
)

var parseTests = []struct {
	testName             string
	parse                func(modfile []byte, filename string) (*File, error)
	data                 string
	wantError            string
	want                 *File
	wantVersions         []module.Version
	wantDefaults         map[string]string
	wantModVersionForPkg map[string]string
}{{
	testName: "NoDeps",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.8.0-alpha.0"
`,
	want: &File{
		Module: "foo.com/bar@v0",
		Language: &Language{
			Version: "v0.8.0-alpha.0",
		},
	},
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
	wantModVersionForPkg: map[string]string{
		"foo.com/bar":              "foo.com/bar@v0",
		"foo.com/bar@v0":           "foo.com/bar@v0",
		"foo.com/bar/baz@v0":       "foo.com/bar@v0",
		"foo.com/bar@v1":           "",
		"foo.com/bar:hello":        "foo.com/bar@v0",
		"foo.com/bar/baz:hello":    "foo.com/bar@v0",
		"foo.com/bar/baz@v0:hello": "foo.com/bar@v0",
	},
}, {
	testName: "WithDeps",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.8.1"
deps: "example.com@v1": {
	default: true
	v: "v1.2.3"
}
deps: "example.com/other@v1": v: "v1.9.10"
deps: "example.com/other/more/nested@v2": {
	v: "v2.9.20"
	default: true
}
deps: "other.com/something@v0": v: "v0.2.3"
`,
	want: &File{
		Language: &Language{
			Version: "v0.8.1",
		},
		Module: "foo.com/bar@v0",
		Deps: map[string]*Dep{
			"example.com@v1": {
				Default: true,
				Version: "v1.2.3",
			},
			"other.com/something@v0": {
				Version: "v0.2.3",
			},
			"example.com/other@v1": {
				Version: "v1.9.10",
			},
			"example.com/other/more/nested@v2": {
				Version: "v2.9.20",
				Default: true,
			},
		},
	},
	wantVersions: parseVersions(
		"example.com/other/more/nested@v2.9.20",
		"example.com/other@v1.9.10",
		"example.com@v1.2.3",
		"other.com/something@v0.2.3",
	),
	wantDefaults: map[string]string{
		"example.com/other/more/nested": "v2",
		"foo.com/bar":                   "v0",
		"example.com":                   "v1",
	},
	wantModVersionForPkg: map[string]string{
		"example.com":                       "example.com@v1.2.3",
		"example.com/x/y@v1":                "example.com@v1.2.3",
		"example.com/x/y@v1:x":              "example.com@v1.2.3",
		"example.com/other@v1":              "example.com/other@v1.9.10",
		"example.com/other/p@v1":            "example.com/other@v1.9.10",
		"example.com/other/more":            "example.com@v1.2.3",
		"example.com/other/more@v1":         "example.com/other@v1.9.10",
		"example.com/other/more/nested":     "example.com/other/more/nested@v2.9.20",
		"example.com/other/more/nested/x:p": "example.com/other/more/nested@v2.9.20",
	},
}, {
	testName: "WithSource",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.9.0-alpha.0"
source: kind: "git"
`,
	want: &File{
		Language: &Language{
			Version: "v0.9.0-alpha.0",
		},
		Module: "foo.com/bar@v0",
		Source: &Source{
			Kind: "git",
		},
	},
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
}, {
	testName: "WithExplicitSource",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.9.0-alpha.0"
source: kind: "self"
`,
	want: &File{
		Language: &Language{
			Version: "v0.9.0-alpha.0",
		},
		Module: "foo.com/bar@v0",
		Source: &Source{
			Kind: "self",
		},
	},
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
}, {
	testName: "WithUnknownSourceKind",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.9.0-alpha.0"
source: kind: "bad"
`,
	wantError: `source.kind: 2 errors in empty disjunction:(.|\n)+`,
}, {
	testName: "WithEarlierVersionAndSource",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.8.6"
source: kind: "git"
`,
	wantError: `invalid module file: source: not allowed at this language version; need at least v0.9.0-alpha.0`,
}, {
	testName: "WithEarlierVersionAndReplace",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.16.0"
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "./local_dep"
}
`,
	wantError: `invalid module file: deps."example.com/dep@v0".replaceWith: not allowed at this language version; need at least v0.17.0`,
}, {
	testName: "AmbiguousDefaults",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.8.0"
deps: "example.com@v1": {
	default: true
	v: "v1.2.3"
}
deps: "example.com@v2": {
	default: true
	v: "v2.0.0"
}
`,
	wantError: `invalid module file module.cue: multiple default major versions found for example.com`,
}, {
	testName: "AmbiguousDefaultsWithMainModule",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.8.0"
deps: "foo.com/bar@v1": {
	default: true
	v: "v1.2.3"
}
`,
	wantError: `invalid module file module.cue: multiple default major versions found for foo.com/bar`,
}, {
	testName: "MisspelledLanguageVersionField",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
langugage: version: "v0.4.3"
`,
	wantError: `no language version declared in module.cue`,
}, {
	testName: "MissingLanguageVersionField",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
`,
	wantError: `no language version declared in module.cue`,
}, {
	testName: "InvalidLanguageVersion",
	parse:    Parse,
	data: `
language: version: "vblah"
module: "foo.com/bar@v0"`,
	wantError: `language version "vblah" in module.cue is not valid semantic version`,
}, {
	testName: "EmptyLanguageVersion",
	parse:    Parse,
	data: `
language: {}
module: "foo.com/bar@v0"`,
	wantError: `no language version declared in module.cue`,
}, {
	testName: "NonCanonicalLanguageVersion",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.8"
`,
	wantError: `invalid module file module.cue: language version v0.8 is not canonical`,
}, {
	testName: "InvalidDepVersion",
	parse:    Parse,
	data: `
module: "foo.com/bar@v1"
language: version: "v0.8.0"
deps: "example.com@v1": v: "1.2.3"
`,
	wantError: `invalid module file module.cue: cannot make version from module "example.com@v1", version "1.2.3": version "1.2.3" \(of module "example.com@v1"\) is not well formed`,
}, {
	testName: "NonCanonicalVersion",
	parse:    Parse,
	data: `
module: "foo.com/bar@v1"
language: version: "v0.8.0"
deps: "example.com@v1": v: "v1.2"
`,
	wantError: `invalid module file module.cue: cannot make version from module "example.com@v1", version "v1.2": version "v1.2" \(of module "example.com@v1"\) is not canonical`,
}, {
	testName: "NonCanonicalModule",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0.1.2"
language: version: "v0.8.0"
`,
	wantError: `invalid module file module.cue: module path foo.com/bar@v0.1.2 should contain the major version only`,
}, {
	testName: "NonCanonicalDep",
	parse:    Parse,
	data: `
module: "foo.com/bar@v1"
language: version: "v0.8.0"
deps: "example.com": v: "v1.2.3"
`,
	wantError: `invalid module file module.cue: no major version in "example.com"`,
}, {
	testName: "MismatchedMajorVersion",
	parse:    Parse,
	data: `
module: "foo.com/bar@v1"
language: version: "v0.8.0"
deps: "example.com@v1": v: "v0.1.2"
`,
	wantError: `invalid module file module.cue: cannot make version from module "example.com@v1", version "v0.1.2": mismatched major version suffix in "example.com@v1" \(version v0.1.2\)`,
}, {
	testName: "NonStrictNoMajorVersions",
	parse:    ParseNonStrict,
	data: `
module: "foo.com/bar"
language: version: "v0.8.0"
deps: "example.com": v: "v1.2.3"
`,
	want: &File{
		Module:   "foo.com/bar",
		Language: &Language{Version: "v0.8.0"},
		Deps: map[string]*Dep{
			"example.com": {
				Version: "v1.2.3",
			},
		},
	},
	wantVersions: parseVersions("example.com@v1.2.3"),
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
	wantModVersionForPkg: map[string]string{
		"example.com":          "", // No default major version.
		"example.com@v1":       "example.com@v1.2.3",
		"example.com/x/y@v1":   "example.com@v1.2.3",
		"example.com/x/y@v1:x": "example.com@v1.2.3",
	},
}, {
	testName: "LegacyWithExtraFields",
	parse:    ParseLegacy,
	data: `
module: "foo.com/bar"
something: 4
language: version: "xxx"
`,
	want: &File{
		Module: "foo.com/bar",
	},
}, {
	testName: "LegacyReferencesNotAllowed",
	parse:    ParseLegacy,
	data: `
module: _foo
_foo: "blah.example"
`,
	wantError: `invalid module file syntax: references not allowed in data mode:
    module.cue:2:9`,
}, {
	testName: "LegacyNoModule",
	parse:    ParseLegacy,
	data:     "",
	want:     &File{},
}, {
	testName: "LegacyEmptyModule",
	parse:    ParseLegacy,
	data:     `module: ""`,
	want:     &File{},
}, {
	testName:  "NonLegacyEmptyModule",
	parse:     Parse,
	data:      `module: "", language: version: "v0.8.0"`,
	wantError: `invalid module file module.cue: empty module path`,
}, {
	testName: "ReferencesNotAllowed#1",
	parse:    Parse,
	data: `
module: "foo.com/bar"
_foo: "v0.9.0"
language: version: _foo
`,
	wantError: `invalid module file syntax: references not allowed in data mode:
    module.cue:4:20`,
}, {
	testName: "ReferencesNotAllowed#2",
	parse:    Parse,
	data: `
module: "foo.com/bar"
let foo = "v0.9.0"
language: version: foo
`,
	wantError: `invalid module file syntax: references not allowed in data mode:
    module.cue:3:1
invalid module file syntax: references not allowed in data mode:
    module.cue:4:20`,
}, {
	testName: "DefinitionsNotAllowed",
	parse:    Parse,
	data: `
module: "foo.com/bar"
#x: "v0.9.0"
language: version: "v0.9.0"
`,
	wantError: `invalid module file syntax: definitions not allowed in data mode:
    module.cue:3:1`,
}, {
	// The fields which mark a schema are not special in module files.
	testName: "SchemaFieldsNotAllowed",
	parse:    Parse,
	data: `
$schema: "http://json-schema.org/draft-07/schema#"
module: "foo.com/bar@v0"
language: version: "v0.8.0-alpha.0"
`,
	wantError: `\$schema: field not allowed:
    module.cue:2:1`,
}, {
	testName: "CustomData",
	parse:    Parse,
	data: `
module: "foo.com/bar@v0"
language: version: "v0.9.0"
custom: "somewhere.com": foo: true
`,
	want: &File{
		Module:   "foo.com/bar@v0",
		Language: &Language{Version: "v0.9.0"},
		Custom: map[string]map[string]any{
			"somewhere.com": {
				"foo": true,
			},
		},
	},
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
}, {
	testName: "FixLegacyWithModulePath",
	parse:    FixLegacy,
	data: `
module: "foo.com/bar"
`,
	want: &File{
		Module:   "foo.com/bar",
		Language: &Language{Version: "v0.9.0"},
	},
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
}, {
	testName: "FixLegacyWithoutModulePath",
	parse:    FixLegacy,
	data: `
`,
	want: &File{
		Module:   "test.example",
		Language: &Language{Version: "v0.9.0"},
	},
	wantDefaults: map[string]string{
		"test.example": "v0",
	},
}, {
	testName: "FixLegacyWithEmptyModulePath",
	parse:    FixLegacy,
	data: `
module: ""
`,
	want: &File{
		Module:   "test.example",
		Language: &Language{Version: "v0.9.0"},
	},
	wantDefaults: map[string]string{
		"test.example": "v0",
	},
}, {
	testName: "FixLegacyWithSchemaFields",
	parse:    FixLegacy,
	data: `
$schema: "http://json-schema.org/draft-07/schema#"
type: "object"
module: "foo.com/bar"
`,
	want: &File{
		Module:   "foo.com/bar",
		Language: &Language{Version: "v0.9.0"},
		Custom: map[string]map[string]any{
			"legacy": {
				"$schema": "http://json-schema.org/draft-07/schema#",
				"type":    "object",
			},
		},
	},
	wantDefaults: map[string]string{
		"foo.com/bar": "v0",
	},
}, {
	testName: "FixLegacyWithCustomFields",
	parse:    FixLegacy,
	data: `
module: "foo.com"
some: true
other: field: 123
`,
	want: &File{
		Module:   "foo.com",
		Language: &Language{Version: "v0.9.0"},
		Custom: map[string]map[string]any{
			"legacy": {
				"some":  true,
				"other": map[string]any{"field": int64(123)},
			},
		},
	},
	wantDefaults: map[string]string{
		"foo.com": "v0",
	},
}}

func TestParse(t *testing.T) {
	for _, test := range parseTests {
		t.Run(test.testName, func(t *testing.T) {
			f, err := test.parse([]byte(test.data), "module.cue")
			if test.wantError != "" {
				gotErr := strings.TrimSuffix(errors.Details(err, nil), "\n")
				qt.Assert(t, qt.Matches(gotErr, test.wantError), qt.Commentf("error %v", err))
				return
			}
			qt.Assert(t, qt.IsNil(err), qt.Commentf("details: %v", strings.TrimSuffix(errors.Details(err, nil), "\n")))
			qt.Assert(t, fileEquals(f, test.want))
			qt.Assert(t, qt.DeepEquals(f.DepVersions(), test.wantVersions))
			qt.Assert(t, qt.DeepEquals(f.DefaultMajorVersions(), test.wantDefaults))
			path, vers, ok := strings.Cut(f.Module, "@")
			if ok {
				qt.Assert(t, qt.Equals(f.QualifiedModule(), f.Module))
				qt.Assert(t, qt.Equals(f.ModuleRootPath(), path))
				qt.Assert(t, qt.Equals(f.MajorVersion(), vers))
			} else if f.Module == "" {
				qt.Assert(t, qt.Equals(f.QualifiedModule(), ""))
				qt.Assert(t, qt.Equals(f.ModuleRootPath(), ""))
				qt.Assert(t, qt.Equals(f.MajorVersion(), ""))
			} else {
				qt.Assert(t, qt.Equals(f.QualifiedModule(), f.Module+"@v0"))
				qt.Assert(t, qt.Equals(f.ModuleRootPath(), f.Module))
				qt.Assert(t, qt.Equals(f.MajorVersion(), "v0"))
			}
			for p, m := range test.wantModVersionForPkg {
				t.Run("package-"+p, func(t *testing.T) {
					mv, ok := f.ModuleForImportPath(p)
					if m == "" {
						qt.Assert(t, qt.IsFalse(ok), qt.Commentf("got version %v", mv))
						return
					}
					qt.Check(t, qt.IsTrue(ok))
					qt.Check(t, qt.Equals(mv.String(), m))
				})
			}
		})
	}
}

func TestFormat(t *testing.T) {
	type formatTest struct {
		name      string
		file      *File
		wantError string
		want      string
	}
	tests := []formatTest{{
		name: "WithLanguage",
		file: &File{
			Language: &Language{
				Version: "v0.8.0",
			},
			Module: "foo.com/bar@v0",
			Deps: map[string]*Dep{
				"example.com@v1": {
					Version: "v1.2.3",
				},
				"other.com/something@v0": {
					Version: "v0.2.3",
				},
			},
		},
		want: `module: "foo.com/bar@v0"
language: version: "v0.8.0"
deps: {
	"example.com@v1": v:         "v1.2.3"
	"other.com/something@v0": v: "v0.2.3"
}
`,
	}, {
		name: "WithoutDeps",
		file: &File{
			Module: "foo.com/bar@v0",
			Language: &Language{
				Version: "v0.8.0",
			},
		},
		want: `module: "foo.com/bar@v0"
language: version: "v0.8.0"
`,
	}, {
		name: "WithoutLanguage",
		file: &File{
			Module: "foo.com/bar@v0",
		},
		wantError: `no language version declared in module.cue`,
	}, {
		name: "WithVersionTooEarly",
		file: &File{
			Module: "foo.com/bar@v0",
			Language: &Language{
				Version: "v0.4.3",
			},
		},
		wantError: `cannot find schema suitable for reading module file with language version "v0.4.3"`,
	}, {
		name: "WithInvalidLanguageVersion",
		file: &File{
			Module: "foo.com/bar@v0",
			Language: &Language{
				Version: "badversion--",
			},
		},
		wantError: `language version "badversion--" in module.cue is not valid semantic version`,
	}, {
		name: "WithNonNilEmptyDeps",
		file: &File{
			Module: "foo.com/bar@v0",
			Language: &Language{
				Version: "v0.8.0",
			},
			Deps: map[string]*Dep{},
		},
		want: `module: "foo.com/bar@v0"
language: version: "v0.8.0"
`,
	}}
	cuetest.Run(t, tests, func(t *cuetest.T, test *formatTest) {
		data, err := Format(test.file)
		if test.wantError != "" {
			qt.Assert(t, qt.ErrorMatches(err, test.wantError))
			return
		}
		qt.Assert(t, qt.IsNil(err))
		t.Equal(string(data), test.want)

		// Check that it round-trips.
		f, err := Parse(data, "")
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, fileEquals(f, test.file))
	})
}

func TestEarliestClosedSchemaVersion(t *testing.T) {
	qt.Assert(t, qt.Equals(EarliestClosedSchemaVersion(), "v0.8.0-alpha.0"))
	// The parser checks @version attributes against a copy of this bound.
	qt.Assert(t, qt.Equals(EarliestClosedSchemaVersion(), cueversion.EarliestLanguageVersion))
}

func TestParseLocal(t *testing.T) {
	base, err := Parse([]byte(`
module: "example.com/main@v0"
language: version: "v0.17.0"
`), "module.cue")
	qt.Assert(t, qt.IsNil(err))

	t.Run("InheritsIdentityFromBase", func(t *testing.T) {
		// local-module.cue declares neither module nor language version;
		// both are inherited from module.cue.
		f, err := ParseLocal([]byte(`
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "./local_dep"
}
`), "local-module.cue", base)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(f.QualifiedModule(), "example.com/main@v0"))
		qt.Assert(t, qt.Equals(f.Language.Version, "v0.17.0"))
		qt.Assert(t, qt.Equals(f.Deps["example.com/dep@v0"].Version, "v0.1.0"))
		qt.Assert(t, qt.Equals(f.Deps["example.com/dep@v0"].ReplaceWith, "./local_dep"))
		// Dependencies are initialized so that resolved versions are available.
		qt.Assert(t, qt.DeepEquals(f.DepVersions(), parseVersions("example.com/dep@v0.1.0")))
	})

	t.Run("AcceptsMatchingModulePath", func(t *testing.T) {
		f, err := ParseLocal([]byte(`
module: "example.com/main@v0"
deps: "example.com/dep@v0": v: "v0.1.0"
`), "local-module.cue", base)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(f.QualifiedModule(), "example.com/main@v0"))
	})

	t.Run("RejectsMismatchedModulePath", func(t *testing.T) {
		_, err := ParseLocal([]byte(`
module: "example.com/other@v0"
deps: "example.com/dep@v0": v: "v0.1.0"
`), "local-module.cue", base)
		qt.Assert(t, qt.ErrorMatches(err, `module path "example.com/other@v0" in local-module.cue does not match module path "example.com/main@v0" in module.cue`))
	})

	t.Run("OmitsVersionFilledFromBase", func(t *testing.T) {
		// A dep that omits its version inherits it from the matching
		// dependency in module.cue.
		base, err := Parse([]byte(`
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": v: "v0.1.0"
`), "module.cue")
		qt.Assert(t, qt.IsNil(err))
		f, err := ParseLocal([]byte(`
deps: "example.com/dep@v0": replaceWith: "./local_dep"
`), "local-module.cue", base)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(f.Deps["example.com/dep@v0"].Version, "v0.1.0"))
		qt.Assert(t, qt.Equals(f.Deps["example.com/dep@v0"].ReplaceWith, "./local_dep"))
		qt.Assert(t, qt.DeepEquals(f.DepVersions(), parseVersions("example.com/dep@v0.1.0")))
	})

	t.Run("InheritsDefaultFromBase", func(t *testing.T) {
		// A dep that omits the default field inherits it from the matching
		// dependency in module.cue.
		base, err := Parse([]byte(`
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v:       "v0.1.0"
	default: true
}
`), "module.cue")
		qt.Assert(t, qt.IsNil(err))
		f, err := ParseLocal([]byte(`
deps: "example.com/dep@v0": replaceWith: "./local_dep"
`), "local-module.cue", base)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.IsTrue(f.Deps["example.com/dep@v0"].Default))
		qt.Assert(t, qt.DeepEquals(f.DefaultMajorVersions(), map[string]string{
			"example.com/main": "v0",
			"example.com/dep":  "v0",
		}))
	})

	t.Run("OmitsVersionReplaceOnly", func(t *testing.T) {
		// A dep that omits its version and is not in module.cue is allowed
		// when it is a replace-only placeholder.
		f, err := ParseLocal([]byte(`
deps: "example.com/dep@v0": replaceWith: "./local_dep"
`), "local-module.cue", base)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(f.Deps["example.com/dep@v0"].Version, ""))
		qt.Assert(t, qt.Equals(f.Deps["example.com/dep@v0"].ReplaceWith, "./local_dep"))
	})

	t.Run("RejectsOmittedVersionWithoutReplace", func(t *testing.T) {
		// A dep that omits its version, is not in module.cue and has no
		// replaceWith field cannot be resolved.
		_, err := ParseLocal([]byte(`
deps: "example.com/dep@v0": {}
`), "local-module.cue", base)
		qt.Assert(t, qt.ErrorMatches(err, `dependency "example.com/dep@v0" in local-module.cue has no version and is not present in module.cue`))
	})
}

func TestFormatLocal(t *testing.T) {
	base, err := Parse([]byte(`
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: {
	"example.com/dep@v0": v:   "v0.1.0"
	"example.com/other@v0": v: "v0.2.0"
}
`), "module.cue")
	qt.Assert(t, qt.IsNil(err))

	// dep is replaced and other is not; both share their versions with
	// module.cue, so both versions are omitted. local has its own higher
	// version of a third module, which is kept.
	f := &File{
		Module:   base.Module,
		Language: base.Language,
		Deps: map[string]*Dep{
			"example.com/dep@v0":   {Version: "v0.1.0", ReplaceWith: "./local_dep"},
			"example.com/other@v0": {Version: "v0.2.0"},
			"example.com/extra@v0": {Version: "v0.3.0"},
		},
	}
	data, err := FormatLocal(f, base)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(data), `deps: {
	"example.com/dep@v0": replaceWith: "./local_dep"
	"example.com/extra@v0": v:         "v0.3.0"
	"example.com/other@v0": {}
}
`))

	// Reading the result back against module.cue restores the omitted
	// versions.
	got, err := ParseLocal(data, "local-module.cue", base)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got.Deps["example.com/dep@v0"].Version, "v0.1.0"))
	qt.Assert(t, qt.Equals(got.Deps["example.com/other@v0"].Version, "v0.2.0"))
	qt.Assert(t, qt.Equals(got.Deps["example.com/extra@v0"].Version, "v0.3.0"))
}

func TestFormatLocalOmitsDefault(t *testing.T) {
	base, err := Parse([]byte(`
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v:       "v0.1.0"
	default: true
}
`), "module.cue")
	qt.Assert(t, qt.IsNil(err))

	// dep is the default in module.cue, so local-module.cue omits both its
	// version and its default field. extra is the default only in the local
	// view, so its default field is kept.
	f := &File{
		Module:   base.Module,
		Language: base.Language,
		Deps: map[string]*Dep{
			"example.com/dep@v0":   {Version: "v0.1.0", Default: true, ReplaceWith: "./local_dep"},
			"example.com/extra@v0": {Version: "v0.3.0", Default: true},
		},
	}
	data, err := FormatLocal(f, base)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(data), `deps: {
	"example.com/dep@v0": replaceWith: "./local_dep"
	"example.com/extra@v0": {
		v:       "v0.3.0"
		default: true
	}
}
`))

	// Reading the result back against module.cue restores the omitted
	// default for dep, while extra keeps its own.
	got, err := ParseLocal(data, "local-module.cue", base)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(got.Deps["example.com/dep@v0"].Default))
	qt.Assert(t, qt.IsTrue(got.Deps["example.com/extra@v0"].Default))
}

func parseVersions(vs ...string) []module.Version {
	vvs := make([]module.Version, 0, len(vs))
	for _, v := range vs {
		vvs = append(vvs, module.MustParseVersion(v))
	}
	return vvs
}

// fileEquals returns a checker that checks whether two File instances
// are equal.
func fileEquals(got, want *File) qt.Checker {
	return qt.CmpEquals(got, want,
		cmpopts.IgnoreUnexported(File{}),
		cmpopts.EquateEmpty(),
	)
}
