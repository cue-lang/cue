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

package goccy_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/internal/encoding/yaml/goccy"
)

func TestExtractLenient(t *testing.T) {
	testCases := []struct {
		name string
		yaml string
		want string
		// errs holds each error as "line:column: message";
		// empty means no error is expected.
		errs []string
	}{{
		name: "valid",
		yaml: "a: 1\nb: two",
		want: `a: 1
b: "two"`,
	}, {
		name: "empty",
		yaml: "",
		want: "*null | _",
	}, {
		// A key still missing its ":", as while it is being typed,
		// becomes an embedded identifier like in a CUE file.
		name: "new key being typed",
		yaml: "a: 1\nnewkey",
		want: "a: 1\nnewkey",
		errs: []string{"2:1: non-map value is specified"},
	}, {
		name: "new key being typed mid-document",
		yaml: "spec:\n  replicas: 3\n  tem\nkind: x",
		want: "spec: {\n\treplicas: 3\n\ttem\n}\nkind: \"x\"",
		errs: []string{"3:3: non-map value is specified"},
	}, {
		// goccy's lexer folds the lines following the first key of a
		// mapping into a plain scalar which is a multi-line key.
		name: "first key being typed",
		yaml: "spec:\n  tem\n  replicas: 3\nkind: x",
		want: "spec: {\n\ttem\n\treplicas: 3\n}\nkind: \"x\"",
		errs: []string{"2:3: unexpected key name"},
	}, {
		name: "key being typed in a sequence entry",
		yaml: "- name: a\n  val # c\n- name: b",
		want: "[{\n\tname: \"a\"\n\tval // c\n}, {\n\tname: \"b\"\n}]",
		errs: []string{"2:3: non-map value is specified"},
	}, {
		name: "keyword being typed as a key",
		yaml: "a: 1\ntrue\nb: 2",
		want: "a: 1\ntrue\nb: 2",
		errs: []string{"2:1: non-map value is specified"},
	}, {
		// A key which is not an identifier cannot be embedded.
		name: "non-identifier key being typed",
		yaml: "a: 1\nruns-\nb: 2",
		want: "a: 1\nb: 2",
		errs: []string{"2:1: non-map value is specified"},
	}, {
		name: "key being typed beside a merge key",
		yaml: "base: &b\n  a: 1\nz:\n  <<: *b\n  te\n  c: 2",
		want: "base: {\n\ta: 1\n}\nz: {\n\ta: 1\n\tte\n\tc: 2\n}",
		errs: []string{"5:3: non-map value is specified"},
	}, {
		name: "broken merge value",
		yaml: "{1,<<: - 1}",
		want: "",
		errs: []string{"1:10: map merge requires map or sequence of maps as the value"},
	}, {
		name: "broken merge value after another",
		yaml: "b: {o,<<: {}}\n<<:\n c:",
		want: "b: {o: null}\nc: null",
	}, {
		// Only the first key is kept.
		name: "two keys being typed",
		yaml: "a: 1\nfoo\nb: 2\nbar\nc: 3",
		want: "a: 1\nfoo\nb: 2",
		errs: []string{"2:1: non-map value is specified"},
	}, {
		// Only a scalar alone on its line is taken to be a key.
		name: "mapping after a sequence",
		yaml: "- a\nb: 1",
		want: "[\"a\"]",
		errs: []string{"2:1: value is not allowed in this context"},
	}, {
		// The dangling key before the broken value survives as null.
		name: "unclosed double quote",
		yaml: "a: 1\nb: \"fo",
		want: "a: 1\nb: null",
		errs: []string{"2:4: could not find end character of double-quoted text"},
	}, {
		name: "unclosed flow sequence",
		yaml: "a: 1\nb: [1, 2",
		want: "a: 1\nb: null",
		errs: []string{"2:4: sequence end token ']' not found"},
	}, {
		name: "dangling anchor",
		yaml: "a: &",
		want: "a: null",
		errs: []string{"1:4: undefined anchor name"},
	}, {
		name: "bad dedent",
		yaml: "a:\n  b: 1\n c: 2\nd: 3",
		want: "a: {\n\tb: 1\n}",
		errs: []string{"3:2: value is not allowed in this context"},
	}, {
		// The documents before and after the broken one still decode.
		name: "broken document in stream",
		yaml: "a: 1\n---\nb: \"x\n---\nc: 3",
		want: "[\n\t{a: 1},\n\t{\n\n\t\tb: null\n\t},\n\t{\n\n\t\tc: 3\n\t},\n]",
		errs: []string{"4:1: found unexpected document separator"},
	}, {
		name: "extraction error skips document",
		yaml: "a: !!binary '!'\n---\nb: 2",
		want: "b: 2",
		errs: []string{"1:4: !!binary value contains invalid base64 data"},
	}, {
		// When no document yields any content, the result matches an
		// empty input, still alongside the error.
		name: "nothing parses",
		yaml: "@",
		want: "*null | _",
		errs: []string{"1:1: '@' is a reserved character"},
	}, {
		name: "CRLF after comment",
		yaml: "a: 1 # c\r\n# d\r\nb: 2\r\n",
		want: "a: 1 // c\n// d\nb: 2",
	}}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			f, err := goccy.ExtractLenient("t.yaml", []byte(tc.yaml))
			if f == nil {
				t.Fatal("ExtractLenient returned a nil file")
			}
			b, ferr := format.Node(f)
			if ferr != nil {
				t.Fatalf("cannot format partial file: %v", ferr)
			}
			if got := strings.TrimSpace(string(b)); got != tc.want {
				t.Errorf("file:\n    got:\n%s\n    want:\n%s", got, tc.want)
			}
			var errs []string
			for _, e := range errors.Errors(err) {
				pos := e.Position()
				errs = append(errs, fmt.Sprintf("%d:%d: %v", pos.Line(), pos.Column(), e))
			}
			if !slices.Equal(errs, tc.errs) {
				t.Errorf("errors:\n    got:  %q\n    want: %q", errs, tc.errs)
			}
		})
	}
}

// TestExtractLenientNoBlockEnd checks a mapping without any line where it
// may end, as the only line before its key was dropped.
func TestExtractLenientNoBlockEnd(t *testing.T) {
	f, err := goccy.ExtractLenient("t.yaml", []byte("d \n:"))
	qt.Assert(t, qt.ErrorMatches(err, "unexpected key name"))
	b, err := format.Node(f)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(b), "d\n"))
}
