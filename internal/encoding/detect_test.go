// Copyright 2020 CUE Authors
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

package encoding_test

import (
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/internal/encoding"
)

func TestDetect(t *testing.T) {
	testCases := []struct {
		name string
		in   string
		out  build.Interpretation
	}{{
		name: "validOpenAPI",
		in: `
		openapi: "3.0.0"
		info: title: "Foo"
		info: version: "v1alpha1"
		`,
		out: build.OpenAPI,
	}, {
		name: "noOpenAPI",
		in: `
		info: title: "Foo"
		info: version: "v1alpha1"
		`,
	}, {
		name: "noTitle",
		in: `
		openapi: "3.0.0"
		info: version: "v1alpha1"
		`,
	}, {
		name: "noVersion",
		in: `
		openapi: "3.0.0"
		info: title: "Foo"
		`,
	}, {
		name: "validJSONSchema",
		in: `
		$schema: "https://json-schema.org/schema#"
		`,
		out: build.JSONSchema,
	}, {
		name: "validJSONSchemaDraft07",
		in: `
		$schema: "https://json-schema.org/draft-07/schema#"
		`,
		out: build.JSONSchema,
	}, {
		name: "noSchema",
		in: `
		$id: "https://acme.com/schema#"
		`,
	}, {
		name: "wrongHost",
		in: `
		$schema: "https://acme.com/schema#"
		`,
	}, {
		name: "invalidURL",
		in: `
		$schema: "://json-schema.org/draft-07"
		`,
	}, {
		name: "invalidPath",
		in: `
		$schema: "https://json-schema.org/draft-07"
		`,
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := cuecontext.New()
			v := ctx.CompileString(tc.in, cue.Filename(tc.name))
			if err := v.Err(); err != nil {
				t.Fatal(err)
			}
			got := encoding.Detect(v)
			if got != tc.out {
				t.Errorf("got %v; want %v", got, tc.out)
			}

			// Decoding only evaluates some fields, but must agree.
			b, err := v.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			d := encoding.NewDecoder(ctx, &build.File{
				Filename:       tc.name,
				Encoding:       build.JSON,
				Interpretation: build.Auto,
				Source:         b,
			}, nil)
			defer d.Close()
			if got := d.Interpretation(); got != tc.out {
				t.Errorf("decoder got %v; want %v", got, tc.out)
			}
		})
	}
}

// TestDecodeAuto checks the interpretation of each document in a file.
func TestDecodeAuto(t *testing.T) {
	testCases := []struct {
		name string
		enc  build.Encoding
		in   string
		out  []build.Interpretation
	}{{
		name: "data",
		enc:  build.JSON,
		in:   `{"a": [1, -2.5, 1e3, "x\ny", null, true], "b": {"openapi": "3.0.0"}}`,
		out:  []build.Interpretation{""},
	}, {
		// An error in data is left for its user to report.
		name: "conflictingMarkers",
		enc:  build.JSON,
		in:   `{"openapi": "3.0.0", "openapi": "3.1.0", "info": {"title": "T", "version": "v1"}}`,
		out:  []build.Interpretation{""},
	}, {
		name: "otherSchema",
		enc:  build.JSON,
		in:   `{"$schema": "https://json.schemastore.org/sarif-2.1.0.json", "a": 1, "a": 2}`,
		out:  []build.Interpretation{""},
	}, {
		name: "splitOpenAPI",
		enc:  build.JSON,
		in:   `{"info": {"title": "T"}, "openapi": "3.0.0", "info": {"version": "v1"}, "components": {"schemas": {}}}`,
		out:  []build.Interpretation{build.OpenAPI},
	}, {
		name: "stream",
		enc:  build.YAML,
		in:   "$schema: http://json-schema.org/draft-07/schema#\n---\na: 1\n",
		out:  []build.Interpretation{build.JSONSchema, ""},
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			d := encoding.NewDecoder(cuecontext.New(), &build.File{
				Filename:       tc.name,
				Encoding:       tc.enc,
				Interpretation: build.Auto,
				Source:         tc.in,
			}, nil)
			defer d.Close()
			var got []build.Interpretation
			for ; !d.Done(); d.Next() {
				got = append(got, d.Interpretation())
			}
			qt.Assert(t, qt.IsNil(d.Err()))
			qt.Assert(t, qt.DeepEquals(got, tc.out))
		})
	}
}
