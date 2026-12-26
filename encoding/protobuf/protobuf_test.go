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

package protobuf_test

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/encoding/protobuf"
	"cuelang.org/go/internal/cuetest"
)

func TestExtractDefinitions(t *testing.T) {
	testCases := []string{
		"networking/v1alpha3/gateway.proto",
		"mixer/v1/attributes.proto",
		"mixer/v1/config/client/client_config.proto",
		"other/trailcomment.proto",
		"other/google_enum.proto",
		"other/full_references.proto",
		"other/package_less_import.proto",
		"other/labels.proto",
		"other/well_known_types.proto",
		"other/struct_no_wrappers.proto",
		"other/no_number_value.proto",
		"other/predeclared_names.proto",
		"other/option_quoting.proto",
		"other/single_quoted_package.proto",
	}
	for _, file := range testCases {
		t.Run(file, func(t *testing.T) {
			root := "testdata/istio.io/api"
			// Keep forward slashes so that error positions
			// are the same on every OS.
			filename := path.Join(root, file)
			c := &protobuf.Config{
				Paths: []string{"testdata", root},
			}

			out := &bytes.Buffer{}

			if f, err := protobuf.Extract(filename, nil, c); err != nil {
				fmt.Fprintln(out, err)
			} else {
				b, err := format.Node(f)
				qt.Assert(t, qt.IsNil(err))
				// Extract documents that its result is already
				// in the style of format.Simplify.
				simplified, err := format.Node(f, format.Simplify())
				qt.Assert(t, qt.IsNil(err))
				qt.Check(t, qt.Equals(string(b), string(simplified)))
				out.Write(b)
			}

			wantFile := filepath.Join("testdata", filepath.Base(file)+".out.cue")
			cuetest.WriteGoldenFile(t, wantFile, out.Bytes())
		})
	}
}

func TestBuild(t *testing.T) {
	cwd, _ := os.Getwd()
	root := filepath.Join(cwd, "testdata/istio.io/api")
	c := &protobuf.Config{
		Root:   root,
		Module: "istio.io/api@v0",
		Paths: []string{
			root,
			filepath.Join(cwd, "testdata"),
		},
	}

	b := protobuf.NewExtractor(c)
	_ = b.AddFile("networking/v1alpha3/gateway.proto", nil)
	_ = b.AddFile("mixer/v1/attributes.proto", nil)
	_ = b.AddFile("mixer/v1/mixer.proto", nil)
	_ = b.AddFile("mixer/v1/config/client/client_config.proto", nil)

	files, err := b.Files()
	if err != nil {
		t.Fatal(errors.Details(err, nil))
	}

	produced := map[string]bool{}
	for _, f := range files {
		rel, err := filepath.Rel(cwd, f.Filename)
		if err != nil {
			t.Fatal(err)
		}
		produced[rel] = true
		b, err := format.Node(f)
		if err != nil {
			t.Fatal(err)
		}
		cuetest.WriteGoldenFile(t, rel, b)
	}

	_ = filepath.WalkDir("testdata/istio.io/api", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".cue") {
			return err
		}
		if !produced[path] {
			t.Errorf("did not produce file %q", path)
		}
		return nil
	})
}

func TestExtractErrorPath(t *testing.T) {
	tests := []struct {
		name     string
		src      string
		wantErr  string
		wantPath []string
	}{{
		name: "unknown name",
		src: `syntax = "proto3";
message Foo {
	message Bar {
		Baz baz = 1;
	}
}
`,
		wantErr:  `protobuf: x.proto:4:3:Foo.Bar.baz: name "Baz" not found`,
		wantPath: []string{"Foo", "Bar", "baz"},
	}, {
		name: "empty enum",
		src: `syntax = "proto3";
enum E {}
`,
		wantErr: `protobuf: x.proto:2:1: empty enum`,
	}, {
		// An enum without any values is empty, whatever else it holds.
		name: "enum with only an option",
		src: `syntax = "proto3";
enum E { option allow_alias = true; }
`,
		wantErr: `protobuf: x.proto:2:1: empty enum`,
	}, {
		name: "enum with only a reserved range",
		src: `syntax = "proto3";
enum E { reserved 1; }
`,
		wantErr: `protobuf: x.proto:2:1: empty enum`,
	}, {
		name: "enum with only a comment",
		src: `syntax = "proto3";
enum E {
	// No values.
}
`,
		wantErr: `protobuf: x.proto:2:1: empty enum`,
	}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := protobuf.Extract("x.proto", test.src, nil)
			qt.Assert(t, qt.ErrorMatches(err, test.wantErr))
			qt.Assert(t, qt.DeepEquals(errors.Path(err), test.wantPath))
		})
	}
}
