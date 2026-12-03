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

package pkg_test

import (
	"fmt"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/pkg"
)

// seen holds the path and position of each argument given to pkgtest.Arg,
// followed by its field #f if it has one.
var seen []string

func init() {
	pkg.Register("pkgtest", &pkg.Package{
		Native: []*pkg.Builtin{{
			Name:   "Arg",
			Params: []pkg.Param{{Kind: adt.TopKind}},
			Result: adt.BoolKind,
			Func: func(c pkg.CallCtxt) (any, error) {
				v := c.Value(0)
				if !c.Do() {
					return nil, c.Err
				}
				pos := v.Pos()
				s := fmt.Sprintf("%v@%d:%d", v.Path(), pos.Line(), pos.Column())
				if f := v.LookupPath(cue.MakePath(cue.Def("#f"))); f.Exists() {
					s += fmt.Sprintf(" #f=%v", f)
				}
				seen = append(seen, s)
				return true, nil
			},
		}},
	}, "")
}

// TestCallCtxtValue checks the path and position of a builtin's [cue.Value]
// argument: a validator sees the field it checks, and a call the field its
// argument refers to, or no path for a scalar.
func TestCallCtxtValue(t *testing.T) {
	tests := []struct {
		name string
		in   string // follows an import declaration on line 1
		want []string
	}{{
		name: "ValidatorLiteral",
		in:   `x: pkgtest.Arg & "a"`,
		want: []string{"x@2:1"},
	}, {
		name: "ValidatorReference",
		in: `x: pkgtest.Arg & y
y: "a"`,
		want: []string{"x@2:1"},
	}, {
		name: "ValidatorNested",
		in:   `a: b: pkgtest.Arg & 1`,
		want: []string{"a.b@2:4"},
	}, {
		name: "ValidatorSplit",
		in: `x: pkgtest.Arg
x: "a"`,
		want: []string{"x@3:4"},
	}, {
		name: "ValidatorEmbedded",
		in: `x: {
	pkgtest.Arg
	"a"
}`,
		want: []string{"x@2:1"},
	}, {
		// Each disjunct is checked.
		name: "ValidatorDefault",
		in:   `x: pkgtest.Arg & (*"a" | "b")`,
		want: []string{"x@2:1", "x@2:1"},
	}, {
		name: "ValidatorListElem",
		in:   `x: [...pkgtest.Arg] & ["a", 'b']`,
		want: []string{"x[0]@2:24", "x[1]@2:29"},
	}, {
		name: "ValidatorPattern",
		in: `x: [string]: pkgtest.Arg
x: a:        true`,
		want: []string{"x.a@3:14"},
	}, {
		name: "ValidatorScalarWithField",
		in:   `x: pkgtest.Arg & {"a", #f: 1}`,
		want: []string{"x@2:1 #f=1"},
	}, {
		name: "ValidatorStruct",
		in:   `x: pkgtest.Arg & {a: 1}`,
		want: []string{"x@2:1"},
	}, {
		name: "CallLiteral",
		in:   `x: pkgtest.Arg("a")`,
		want: []string{"@2:16"},
	}, {
		name: "CallReference",
		in: `x: pkgtest.Arg(y)
y: "a"`,
		want: []string{"@3:4"},
	}, {
		name: "CallStruct",
		in: `x: pkgtest.Arg(y)
y: a: 1`,
		want: []string{"y@3:1"},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seen = nil
			v := cuecontext.New().CompileString("import \"pkgtest\"\n" + tt.in)
			qt.Assert(t, qt.IsNil(v.Validate()))
			qt.Assert(t, qt.DeepEquals(seen, tt.want))
		})
	}
}
