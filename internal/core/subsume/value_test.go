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

package subsume_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/compile"
	"cuelang.org/go/internal/core/subsume"
	"cuelang.org/go/internal/cuetdtest"
)

const (
	subNone = iota
	subFinal
	subNoOptional
	subSchema
	subDefaults
	subSimplify
)

// ring returns a test input comparing two rings of definitions with the bodies
// a and b, where NEXT refers to the next definition in the same ring.
func ring(a, b string) string {
	const n = 30
	var buf strings.Builder
	buf.WriteString("a: #A0, b: #B0\n")
	for i := range n {
		next := fmt.Sprint((i + 1) % n)
		fmt.Fprintf(&buf, "#A%d: %s\n", i, strings.ReplaceAll(a, "NEXT", "#A"+next))
		fmt.Fprintf(&buf, "#B%d: %s\n", i, strings.ReplaceAll(b, "NEXT", "#B"+next))
	}
	return buf.String()
}

func TestValues(t *testing.T) {
	type subsumeTest struct {
		// the result of b ⊑ a, where a and b are defined in "in"
		err  string
		in   string
		mode int
		// sharing is set for inputs which, without structure sharing, take
		// exponential time to evaluate or give an equivalent error.
		sharing bool
	}
	const openlists = "@experiment(openlists)\n"
	testCases := []subsumeTest{
		// Top subsumes everything
		{
			in:  `a: _, b: _ `,
			err: "",
		},
		{
			in:  `a: _, b: null `,
			err: "",
		},
		{
			in:  `a: _, b: int `,
			err: "",
		},
		{
			in:  `a: _, b: 1 `,
			err: "",
		},
		{
			in:  `a: _, b: float `,
			err: "",
		},
		{
			in:  `a: _, b: "s" `,
			err: "",
		},
		{
			in:  `a: _, b: {} `,
			err: "",
		},
		{
			in:  `a: _, b: []`,
			err: "",
		},
		{
			in:  `a: _, b: _|_ `,
			err: "",
		},

		// Nothing besides top subsumed top
		{
			in:  `a: null,    b: _`,
			err: "value not an instance",
		},
		{
			in:  `a: int, b: _`,
			err: "value not an instance",
		},
		{
			in:  `a: 1,       b: _`,
			err: "value not an instance",
		},
		{
			in:  `a: float, b: _`,
			err: "value not an instance",
		},
		{
			in:  `a: "s",     b: _`,
			err: "value not an instance",
		},
		{
			in:  `a: {},      b: _`,
			err: "value not an instance",
		},
		{
			in: `a: [],      b: _`,
			err: `
				list does not subsume _ (type _):
				    subsume:1:16
				value not an instance`,
		},
		{
			in:  `a: _|_ ,      b: _`,
			err: "value not an instance",
		},

		// Bottom subsumes nothing except bottom itself.
		{
			in:  `a: _|_, b: null `,
			err: "value not an instance",
		},
		{
			in:  `a: _|_, b: int `,
			err: "value not an instance",
		},
		{
			in:  `a: _|_, b: 1 `,
			err: "value not an instance",
		},
		{
			in:  `a: _|_, b: float `,
			err: "value not an instance",
		},
		{
			in:  `a: _|_, b: "s" `,
			err: "value not an instance",
		},
		{
			in:  `a: _|_, b: {} `,
			err: "value not an instance",
		},
		{
			in:  `a: _|_, b: [] `,
			err: "value not an instance",
		},
		{
			in:  ` a: _|_, b: _|_ `,
			err: "",
		},

		// All values subsume bottom
		{
			in:  `a: null,    b: _|_`,
			err: "",
		},
		{
			in:  `a: int, b: _|_`,
			err: "",
		},
		{
			in:  `a: 1,       b: _|_`,
			err: "",
		},
		{
			in:  `a: float, b: _|_`,
			err: "",
		},
		{
			in:  `a: "s",     b: _|_`,
			err: "",
		},
		{
			in:  `a: {},      b: _|_`,
			err: "",
		},
		{
			in:  `a: [],      b: _|_`,
			err: "",
		},
		{
			in:  `a: true,    b: _|_`,
			err: "",
		},

		// null subsumes only null
		{
			in:  ` a: null, b: null `,
			err: "",
		},
		{
			in:  `a: null, b: 1 `,
			err: "value not an instance",
		},
		{
			in:  `a: 1,    b: null `,
			err: "value not an instance",
		},

		{
			in:  ` a: true, b: true `,
			err: "",
		},
		{
			in:  `a: true, b: false `,
			err: "value not an instance",
		},

		{
			in:  ` a: "a",    b: "a" `,
			err: "",
		},
		{
			in:  `a: "a",    b: "b" `,
			err: "value not an instance",
		},
		{
			in:  ` a: string, b: "a" `,
			err: "",
		},
		{
			in:  `a: "a",    b: string `,
			err: "value not an instance",
		},

		// Number typing (TODO)
		//
		// In principle, an "int" cannot assume an untyped "1", as "1" may
		// still by typed as a float. They are two different type aspects. When
		// considering, keep in mind that:
		//   Key requirement: if A subsumes B, it must not be possible to
		//   specialize B further such that A does not subsume B. HOWEVER,
		//   The type conversion rules for conversion are INDEPENDENT of the
		//   rules for subsumption!
		// Consider:
		// - only having number, but allowing user-defined types.
		//   Subsumption would still work the same, but it may be somewhat
		//   less weird.
		// - making 1 always an int and 1.0 always a float.
		//   - the int type would subsume any derived type from int.
		//   - arithmetic would allow implicit conversions, but maybe not for
		//     types.
		//
		// TODO: irrational numbers: allow untyped, but require explicit
		//       trunking when assigning to float.
		//
		// a: number; cue.IsInteger(a) && a > 0
		// t: (x) -> number; cue.IsInteger(a) && a > 0
		// type x number: cue.IsInteger(x) && x > 0
		// x: typeOf(number); cue.IsInteger(x) && x > 0
		{
			in:  `a: 1, b: 1 `,
			err: "",
		},
		{
			in:  `a: 1.0, b: 1.0 `,
			err: "",
		},
		{
			in:  `a: 3.0, b: 3.0 `,
			err: "",
		},
		{
			in:  `a: 1.0, b: 1 `,
			err: "value not an instance",
		},
		{
			in:  `a: 1, b: 1.0 `,
			err: "value not an instance",
		},
		{
			in:  `a: 3, b: 3.0`,
			err: "value not an instance",
		},
		{
			in:  `a: int, b: 1`,
			err: "",
		},
		{
			in:  `a: int, b: int & 1`,
			err: "",
		},
		{
			in:  `a: float, b: 1.0`,
			err: "",
		},
		{
			in:  `a: float, b: 1`,
			err: "value not an instance",
		},
		{
			in:  `a: int, b: 1.0`,
			err: "value not an instance",
		},
		{
			in:  `a: int, b: int`,
			err: "",
		},
		{
			in:  `a: number, b: int`,
			err: "",
		},

		// Structs
		{
			in:  `a: {}, b: {}`,
			err: "",
		},
		{
			in:  `a: {}, b: {a: 1}`,
			err: "",
		},
		{
			in:  `a: {a:1}, b: {a:1, b:1}`,
			err: "",
		},
		{
			in:  `a: {s: { a:1} }, b: { s: { a:1, b:2 }}`,
			err: "",
		},
		// TODO: allow subsumption of unevaluated values?
		// ref not yet evaluated and not structurally equivalent
		{
			in:  `a: {}, b: {} & c, c: {}`,
			err: "",
		},

		{
			in: `a: {a:1}, b: {}`,
			err: `
				regular field is constraint in subsumed value: a
				value not an instance`,
		},
		{
			in: `a: {a:1, b:1}, b: {a:1}`,
			err: `
				regular field is constraint in subsumed value: b
				value not an instance`,
		},
		{
			in: `a: {s: { a:1} }, b: { s: {}}`,
			err: `
				field s not present in {s:{}}:
				    subsume:1:21
				missing field "s"
				regular field is constraint in subsumed value: a`,
		},

		{
			in:  `a: 1 | 2, b: 2 | 1`,
			err: "",
		},
		{
			in:  `a: 1 | 2, b: 1 | 2`,
			err: "",
		},

		{
			in:  `a: number, b: 2 | 1`,
			err: "",
		},
		{
			in:  `a: int, b: 1 | 2 | 3.1`,
			err: "value not an instance",
		},

		{
			in:  `a: float | number, b: 1 | 2 | 3.1`,
			err: "",
		},

		{
			in:  `a: 1 | 2, b: 1`,
			err: "",
		},
		{
			in:  `a: 1 | 2, b: 2`,
			err: "",
		},
		{
			in:  `a: 1 | 2, b: 3`,
			err: "value not an instance",
		},

		// 147: {subsumes: true, in: ` a: 7080, b: *7080 | int`, mode: subChoose},

		// Defaults
		{
			in:  `a: number | *1, b: number | *2`,
			err: "value not an instance",
		},
		{
			in:  `a: number | *2, b: number | *2`,
			err: "",
		},
		{
			in:  `a: int | *float, b: int | *2.0`,
			err: "",
		},
		{
			in:  `a: int | *2, b: int | *2.0`,
			err: "value not an instance",
		},
		{
			in:  `a: number | *2 | *3, b: number | *2`,
			err: "",
		},
		{
			in:  `a: number, b: number | *2`,
			err: "",
		},

		// Bounds
		{
			in:  `a: >=2, b: >=2`,
			err: "",
		},
		{
			in:  `a: >=1, b: >=2`,
			err: "",
		},
		{
			in:  `a: >0, b: >=2`,
			err: "",
		},
		{
			in:  `a: >1, b: >1`,
			err: "",
		},
		{
			in:  `a: >=1, b: >1`,
			err: "",
		},
		{
			in:  `a: >1, b: >=1`,
			err: "value not an instance",
		},
		{
			in:  `a: >=1, b: >=1`,
			err: "",
		},
		{
			in:  `a: <1, b: <1`,
			err: "",
		},
		{
			in:  `a: <=1, b: <1`,
			err: "",
		},
		{
			in:  `a: <1, b: <=1`,
			err: "value not an instance",
		},
		{
			in:  `a: <=1, b: <=1`,
			err: "",
		},

		{
			in:  `a: !=1, b: !=1`,
			err: "",
		},
		{
			in:  `a: !=1, b: !=2`,
			err: "value not an instance",
		},

		{
			in:  `a: !=1, b: <=1`,
			err: "value not an instance",
		},
		{
			in:  `a: !=1, b: <1`,
			err: "",
		},
		{
			in:  `a: !=1, b: >=1`,
			err: "value not an instance",
		},

		{
			in:  `a: !=1, b: <=0`,
			err: "",
		},
		{
			in:  `a: !=1, b: >=2`,
			err: "",
		},
		{
			in:  `a: !=1, b: >1`,
			err: "",
		},

		{
			in:  `a: >=2, b: !=2`,
			err: "value not an instance",
		},
		{
			in:  `a: >2, b: !=2`,
			err: "value not an instance",
		},
		{
			in:  `a: <2, b: !=2`,
			err: "value not an instance",
		},
		{
			in:  `a: <=2, b: !=2`,
			err: "value not an instance",
		},

		// == bounds on either side.
		{
			in:  `a: ==1, b: ==1`,
			err: "",
		},
		{
			in:  `a: ==1, b: ==1.0`,
			err: "",
		},
		{
			in:  `a: ==1, b: ==2`,
			err: "value not an instance",
		},
		{
			in:  `a: ==1, b: <=1`,
			err: "value not an instance",
		},
		{
			in:  `a: ==1, b: !=2`,
			err: "value not an instance",
		},
		{
			in:  `a: ==1, b: ==1 & <2`,
			err: "",
		},
		{
			in:  `a: ==1, b: 1`,
			err: "",
		},
		{
			in:  `a: ==1, b: 2`,
			err: "value not an instance",
		},
		{
			in:  `a: >=1, b: ==1`,
			err: "",
		},
		{
			in:  `a: >1, b: ==1`,
			err: "value not an instance",
		},
		{
			in:  `a: !=1, b: ==2`,
			err: "",
		},
		{
			in:  `a: !=1, b: ==1`,
			err: "value not an instance",
		},
		{
			in:  `a: <2, b: ==1 & <2`,
			err: "",
		},
		{
			in:  `a: =~"a", b: =="abc"`,
			err: "",
		},
		{
			in:  `a: =~"a", b: =="xyz"`,
			err: "value not an instance",
		},
		{
			in:  `a: =~"a", b: ==1`,
			err: "value not an instance",
		},
		{
			in:  `a: !="a", b: ==1`,
			err: "value not an instance",
		},
		{
			in:  `a: !=null, b: ==1`,
			err: "",
		},
		{
			in:  `a: ==1, b: !=null`,
			err: "value not an instance",
		},

		{
			in:  `a: =~"foo", b: =~"foo"`,
			err: "",
		},
		{
			in:  `a: =~"foo", b: =~"bar"`,
			err: "value not an instance",
		},
		{
			in:  `a: =~"foo1", b: =~"foo"`,
			err: "value not an instance",
		},

		{
			in:  `a: !~"foo", b: !~"foo"`,
			err: "",
		},
		{
			in:  `a: !~"foo", b: !~"bar"`,
			err: "value not an instance",
		},
		{
			in:  `a: !~"foo", b: !~"foo1"`,
			err: "value not an instance",
		},

		// The following is could be true, but we will not go down the rabbit
		// hold of trying to prove subsumption of regular expressions.
		{
			in:  `a: =~"foo", b: =~"foo1"`,
			err: "value not an instance",
		},
		{
			in:  `a: !~"foo1", b: !~"foo"`,
			err: "value not an instance",
		},

		{
			in:  `a: <5, b: 4`,
			err: "",
		},
		{
			in:  `a: <5, b: 5`,
			err: "value not an instance",
		},
		{
			in:  `a: <=5, b: 5`,
			err: "",
		},
		{
			in:  `a: <=5.0, b: 5.00000001`,
			err: "value not an instance",
		},
		{
			in:  `a: >5, b: 6`,
			err: "",
		},
		{
			in:  `a: >5, b: 5`,
			err: "value not an instance",
		},
		{
			in:  `a: >=5, b: 5`,
			err: "",
		},
		{
			in:  `a: >=5, b: 4`,
			err: "value not an instance",
		},
		{
			in:  `a: !=5, b: 6`,
			err: "",
		},
		{
			in:  `a: !=5, b: 5`,
			err: "value not an instance",
		},
		{
			in:  `a: !=5.0, b: 5.0`,
			err: "value not an instance",
		},
		{
			in:  `a: !=5.0, b: 5`,
			err: "value not an instance",
		},

		{
			in:  `a: =~ #"^\d{3}$"#, b: "123"`,
			err: "",
		},
		{
			in:  `a: =~ #"^\d{3}$"#, b: "1234"`,
			err: "value not an instance",
		},
		{
			in:  `a: !~ #"^\d{3}$"#, b: "1234"`,
			err: "",
		},
		{
			in:  `a: !~ #"^\d{3}$"#, b: "123"`,
			err: "value not an instance",
		},

		// Conjunctions
		{
			in:  `a: >0, b: >=2 & <=100`,
			err: "",
		},
		{
			in:  `a: >0, b: >=0 & <=100`,
			err: "value not an instance",
		},

		{
			in:  `a: >=0 & <=100, b: 10`,
			err: "",
		},
		{
			in:  `a: >=0 & <=100, b: >=0 & <=100`,
			err: "",
		},
		{
			in:  `a: !=2 & !=4, b: >3`,
			err: "value not an instance",
		},
		{
			in:  `a: !=2 & !=4, b: >5`,
			err: "",
		},

		{
			in:  `a: >=0 & <=100, b: >=0 & <=150`,
			err: "value not an instance",
		},
		{
			in:  `a: >=0 & <=150, b: >=0 & <=100`,
			err: "",
		},

		// Disjunctions
		{
			in:  `a: >5, b: >10 | 8`,
			err: "",
		},
		{
			in:  `a: >8, b: >10 | 8`,
			err: "value not an instance",
		},

		// Optional fields
		// Optional fields defined constraints on fields that are not yet
		// defined. So even if such a field is not part of the output, it
		// influences the lattice structure.
		// For a given A and B, where A and B unify and where A has an optional
		// field that is not defined in B, the addition of an incompatible
		// value of that field in B can cause A and B to no longer unify.
		//
		{
			in: `a: {foo: 1}, b: {}`,
			err: `
				regular field is constraint in subsumed value: foo
				value not an instance`,
		},
		{
			in: `a: {foo?: 1}, b: {}`,
			err: `
				field foo not present in {}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in:  `a: {}, b: {foo: 1}`,
			err: "",
		},
		{
			in:  `a: {}, b: {foo?: 1}`,
			err: "",
		},

		{
			in:  `a: {foo: 1}, b: {foo: 1}`,
			err: "",
		},
		{
			in:  `a: {foo?: 1}, b: {foo: 1}`,
			err: "",
		},
		{
			in:  `a: {foo?: 1}, b: {foo?: 1}`,
			err: "",
		},
		{
			in: `a: {foo: 1}, b: {foo?: 1}`,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:17
				missing field "foo"`,
		},

		{
			in: `a: {foo: 1}, b: {foo: 2}`,
			err: `
				field foo not present in {foo:2}:
				    subsume:1:17
				missing field "foo"`,
		},
		{
			in: `a: {foo?: 1}, b: {foo: 2}`,
			err: `
				field foo not present in {foo:2}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in: `a: {foo?: 1}, b: {foo?: 2}`,
			err: `
				field foo not present in {foo?:2}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in: `a: {foo: 1}, b: {foo?: 2}`,
			err: `
				field foo not present in {foo?:2}:
				    subsume:1:17
				missing field "foo"`,
		},

		{
			in:  `a: {foo: number}, b: {foo: 2}`,
			err: "",
		},
		{
			in:  `a: {foo?: number}, b: {foo: 2}`,
			err: "",
		},
		{
			in:  `a: {foo?: number}, b: {foo?: 2}`,
			err: "",
		},
		{
			in: `a: {foo: number}, b: {foo?: 2}`,
			err: `
				field foo not present in {foo?:2}:
				    subsume:1:22
				missing field "foo"`,
		},

		{
			in: `a: {foo: 1}, b: {foo: number}`,
			err: `
				field foo not present in {foo:number}:
				    subsume:1:17
				missing field "foo"`,
		},
		{
			in: `a: {foo?: 1}, b: {foo: number}`,
			err: `
				field foo not present in {foo:number}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in: `a: {foo?: 1}, b: {foo?: number}`,
			err: `
				field foo not present in {foo?:number}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in: `a: {foo: 1}, b: {foo?: number}`,
			err: `
				field foo not present in {foo?:number}:
				    subsume:1:17
				missing field "foo"`,
		},

		// The one exception of the rule: there is no value of foo that can be
		// added to b which would cause the unification of a and b to fail.
		// So an optional field with a value of top is equivalent to not
		// defining one at all.
		{
			in:  `a: {foo?: _}, b: {}`,
			err: "",
		},

		// Required fields sit between regular and optional ones:
		// {foo: x} ⊑ {foo!: x} ⊑ {foo?: x}.
		{
			in:  `a: {foo!: 1}, b: {foo!: 1}`,
			err: "",
		},
		{
			in:  `a: {foo!: 1}, b: {foo: 1}`,
			err: "",
		},
		{
			in:  `a: {foo?: 1}, b: {foo!: 1}`,
			err: "",
		},
		{
			in: `a: {foo: 1}, b: {foo!: 1}`,
			err: `
				field foo not present in {foo!:1}:
				    subsume:1:17
				missing field "foo"`,
		},
		{
			in: `a: {foo!: _}, b: {foo?: 1}`,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in: `a: {foo!: 1}, b: {foo?: 1}`,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			// A required field with a top value only asks for foo to be
			// present, so it subsumes one whose value is incomplete.
			in:  `a: {foo!: _}, b: {foo: c + 1}, c: int`,
			err: "",
		},
		{
			in:  `a: {foo!: _}, b: {foo!: c + 1}, c: int`,
			err: "",
		},

		// Unlike an optional field, a required one is not subsumed by its
		// absence, whatever its value and whether b is open, closed, or data.
		{
			in: `a: {foo!: 1}, b: {}`,
			err: `
				missing field "foo"
				required field foo not present in {}:
				    subsume:1:18`,
		},
		{
			in: `a: {foo!: _}, b: {}`,
			err: `
				missing field "foo"
				required field foo not present in {}:
				    subsume:1:18`,
		},
		{
			in: `a: {foo!: 1}, b: close({})`,
			err: `
				missing field "foo"
				required field foo not present in {}:
				    subsume:1:18`,
		},
		{
			in: `a: {foo!: 1}, b: close({bar: 1})`,
			err: `
				missing field "foo"
				required field foo not present in {bar:1}:
				    subsume:1:18`,
		},
		{
			// A pattern only constrains foo; it does not make b have it.
			in: `a: {foo!: 1}, b: close({[string]: 1})`,
			err: `
				missing field "foo"
				required field foo not present in {}:
				    subsume:1:18`,
		},
		{
			in: `a: {x: {foo!: 1}}, b: {x: {}}`,
			err: `
				field x not present in {x:{}}:
				    subsume:1:23
				missing field "x"
				required field foo not present in {}:
				    subsume:1:27`,
		},
		{
			in:   `a: {foo!: 1}, b: {}`,
			mode: subFinal,
			err: `
				missing field "foo"
				required field foo not present in {}:
				    subsume:1:18`,
		},
		{
			in:   `a: {foo!: 1}, b: {foo: 1}`,
			mode: subFinal,
			err:  "",
		},

		{
			in:  `a: {[_]: 4}, b: {[_]: int}`,
			err: "value not an instance",
		},
		{
			in:  `a: {[_]: int}, b: {[_]: 2}`,
			err: "",
		},
		{
			in:  `a: {[string]: int, [<"m"]: 3}, b: {[string]: 2, [<"m"]: 3}`,
			err: "",
		},
		{
			in:  `a: {[<"m"]: 3, [string]: int}, b: {[string]: 2, [<"m"]: 3}`,
			err: "",
		},
		{
			in:  `a: {[<"n"]: 3, [string]: int}, b: {[string]: 2, [<"m"]: 3}`,
			err: "value not an instance: inexact subsumption",
		},
		{
			// both sides unify to a single string pattern.
			in:  `a: {[string]: <5, [string]: int}, b: {[string]: <=3, [string]: 3}`,
			err: "",
		},
		{
			// matches because bottom is subsumed by >5
			in:  `a: {[string]: >5}, b: {[string]: 1, [string]: 2}`,
			err: "",
		},
		{
			// subsumption gives up if a has more pattern constraints than b.
			// TODO: support this?
			in:  `a: {[_]: >5, [>"b"]: int}, b: {[_]: 6}`,
			err: "value not an instance: inexact subsumption",
		},
		{
			in:  `a: {}, b: {[_]: 6}`,
			err: "",
		},
		{
			// Pattern constraint subsumes closed struct without pattern constraints.
			in:  `a: {[string]: int}, b: close({foo: 1})`,
			err: "",
		},
		{
			// A pattern of a constrains a field of b as an optional field
			// would, so it subsumes b's field whether regular, required, or
			// optional.
			in:  `a: {[string]: int}, b: close({foo!: int})`,
			err: "",
		},
		{
			in:  `a: {[string]: int}, b: close({foo?: int})`,
			err: "",
		},
		{
			in:  `a: {[string]: int}, b: close({foo?: string})`,
			err: "value not an instance",
		},
		{
			// Likewise when either value is a reference.
			in:  `a: {[string]: c}, b: close({foo!: {x: 1}}), c: {x: int}`,
			err: "",
		},
		{
			in:  `a: {[string]: {x: int}}, b: close({foo?: c}), c: {x: 1}`,
			err: "",
		},
		{
			in:  `a: {[string]: c}, b: close({foo!: 1}), c: string`,
			err: "value not an instance",
		},
		{
			// Pattern constraint subsumes itself.
			in:  `a: {[string]: int}, b: {[string]: int}`,
			err: "",
		},
		{
			// The patterns of b admit labels that the closed a does not.
			in:  `a: close({}), b: close({[string]: int})`,
			err: "value not an instance: inexact subsumption",
		},
		{
			in:  `a: close({a: 1}), b: close({a: 1, [string]: int})`,
			err: "value not an instance: inexact subsumption",
		},
		{
			// A pattern of b without an equal one in the closed a may admit
			// labels that a does not.
			in:  `a: close({[=~"a"]: int}), b: close({[=~"a"]: int, [=~"b"]: int})`,
			err: "value not an instance: inexact subsumption",
		},
		{
			// Defaults play no part in which labels a pattern matches, so the
			// patterns differ, and b admits a field b with any value.
			in:  `a: {[*"a" | "b"]: int}, b: {[*"a" | "c"]: 2}`,
			err: "value not an instance: inexact subsumption",
		},
		{
			// A struct opened by an ellipsis admits labels that a closed one
			// does not.
			in:  `a: close({}), b: #B & {}, #B: {...}`,
			err: "value not an instance",
		},
		{
			in:  `a: #A, b: close({}), #A: {...}`,
			err: "",
		},
		{
			// The element constraints of open lists are compared.
			in:  `a: [...int], b: [...string]`,
			err: "value not an instance",
		},
		{
			in:  `a: [1, ...int], b: [1, ...string]`,
			err: "value not an instance",
		},
		{
			in:  `a: [1, ...], b: [1, ...int]`,
			err: "",
		},
		{
			in:  `a: [1, ...int], b: [1, ...]`,
			err: "value not an instance",
		},
		{
			// A closed list admits no elements beyond those compared.
			in:  `a: [...int], b: close([1])`,
			err: "",
		},

		// TODO: the subNoOptional mode used to be used by the equality check.
		// Now this has its own implementation it is no longer necessary. Keep
		// around for now in case we still need the more permissive equality
		// check that can be created by using subsumption.
		//
		// 440: {subsumes: true, in: `a: {foo?: 1}, b: {}`, mode: subNoOptional},
		// 441: {subsumes: true, in: `a: {}, b: {foo?: 1}`, mode: subNoOptional},
		// 442: {subsumes: true, in: `a: {foo?: 1}, b: {foo: 1}`, mode: subNoOptional},
		// 443: {subsumes: true, in: `a: {foo?: 1}, b: {foo?: 1}`, mode: subNoOptional},
		// 444: {subsumes: false, in: `a: {foo: 1}, b: {foo?: 1}`, mode: subNoOptional},
		// 445: {subsumes: true, in: `a: close({}), b: {foo?: 1}`, mode: subNoOptional},
		// 446: {subsumes: true, in: `a: close({}), b: close({foo?: 1})`, mode: subNoOptional},
		// 447: {subsumes: true, in: `a: {}, b: close({})`, mode: subNoOptional},
		// 448: {subsumes: true, in: `a: {}, b: close({foo?: 1})`, mode: subNoOptional},

		// embedded scalars
		{
			in:  `a: {1, #foo: number}, b: {1, #foo: 1}`,
			err: "",
		},
		{
			in:  `a: {1, #foo?: number}, b: {1, #foo: 1}`,
			err: "",
		},
		{
			in:  `a: {1, #foo?: number}, b: {1, #foo?: 1}`,
			err: "",
		},
		{
			in: `a: {1, #foo: number}, b: {1, #foo?: 1}`,
			err: `
				field #foo not present in 1:
				    subsume:1:26
				    subsume:1:27
				missing field "#foo"`,
		},

		{
			in:  `a: {int, #foo: number}, b: {1, #foo: 1}`,
			err: "",
		},
		{
			in: `a: {int, #foo: 1}, b: {1, #foo: number}`,
			err: `
				field #foo not present in 1:
				    subsume:1:23
				    subsume:1:24
				missing field "#foo"`,
		},
		{
			in:  `a: {1, #foo: number}, b: {int, #foo: 1}`,
			err: "value not an instance",
		},
		{
			in:  `a: {1, #foo: 1}, b: {int, #foo: number}`,
			err: "value not an instance",
		},

		// Lists
		{
			in:  `a: [], b: [] `,
			err: "",
		},
		{
			in:  `a: [1], b: [1] `,
			err: "",
		},
		{
			in:  `a: [1], b: [2] `,
			err: "value not an instance",
		},
		{
			in:  `a: [1], b: [2, 3] `,
			err: "value not an instance",
		},
		{
			in:  `a: [{b: string}], b: [{b: "foo"}] `,
			err: "",
		},
		{
			in:  `a: [...{b: string}], b: [{b: "foo"}] `,
			err: "",
		},
		{
			in: `a: [{b: "foo"}], b: [{b: string}] `,
			err: `
				field b not present in {b:string}:
				    subsume:1:22
				missing field "b"`,
		},
		{
			in:  `a: [{b: string}], b: [{b: "foo"}, ...{b: "foo"}] `,
			err: "value not an instance",
		},
		{
			in:  `a: [_, int, ...], b: [int, string, ...string] `,
			err: "value not an instance",
		},

		// Closed structs.
		{
			in:  `a: close({}), b: {a: 1}`,
			err: "value not an instance",
		},
		{
			in:  `a: close({a: 1}), b: {a: 1}`,
			err: "value not an instance",
		},
		{
			in:  `a: close({a: 1, b: 1}), b: {a: 1}`,
			err: "value not an instance",
		},
		{
			in: `a: {a: 1}, b: close({})`,
			err: `
				regular field is constraint in subsumed value: a
				value not an instance`,
		},
		{
			in:  `a: {a: 1}, b: close({a: 1})`,
			err: "",
		},
		{
			in:  `a: {a: 1}, b: close({a: 1, b: 1})`,
			err: "",
		},
		{
			in:  `a: close({b?: 1}), b: close({b: 1})`,
			err: "",
		},
		{
			in: `a: close({b: 1}), b: close({b?: 1})`,
			err: `
				field b not present in {b?:1}:
				    subsume:1:22
				missing field "b"`,
		},
		{
			in:  `a: {}, b: close({})`,
			err: "",
		},
		{
			in:  `a: {}, b: close({foo?: 1})`,
			err: "",
		},
		{
			in:  `a: {foo?:1}, b: close({})`,
			err: "",
		},

		// New in new evaluator.
		{
			in: `a: close({foo?:1}), b: close({bar?: 1})`,
			err: `
				field not allowed in closed struct: bar
				value not an instance`,
		},
		{
			in:  `a: {foo?:1}, b: close({bar?: 1})`,
			err: "",
		},
		{
			in:  `a: {foo?:1}, b: close({bar: 1})`,
			err: "",
		},

		// A definition whose value is not a struct is not a closed struct.
		// https://cuelang.org/issue/4156
		{
			in:  `#V: "car" | "bike", a: #V, b: "car"`,
			err: "",
		},
		{
			in:  `#V: "car" | "bike", a: [...#V], b: ["car"]`,
			err: "",
		},
		{
			// Closedness still applies to the struct disjuncts.
			in:  `#V: {a: int} | string, a: #V, b: {a: 1, b: 2}`,
			err: "value not an instance",
		},

		// Definitions are not regular fields.
		{
			in: `a: {#a: 1}, b: {a: 1}`,
			err: `
				regular field is constraint in subsumed value: #a
				value not an instance`,
		},
		{
			in: `a: {a: 1}, b: {#a: 1}`,
			err: `
				regular field is constraint in subsumed value: a
				value not an instance`,
		},

		// Subsuming final values.
		{
			in:   `a: [string]: 1, b: {foo: 1}`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: [string]: int, b: {foo: 1}`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: {["foo"]: int}, b: {foo: 1}`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: close({["foo"]: 1}), b: {bar: 1}`,
			mode: subFinal,
			err: `
				field not allowed in closed struct: bar
				value not an instance`,
		},
		{
			in:   `a: {foo: 1}, b: {foo?: 1}`,
			mode: subFinal,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:17
				missing field "foo"`,
		},
		{
			in:   `a: close({}), b: {foo?: 1}`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: close({}), b: close({foo?: 1})`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: {}, b: close({})`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: {[string]: 1}, b: {foo: 2}`,
			mode: subFinal,
			err:  "value not an instance",
		},
		{
			in:   `a: {}, b: close({foo?: 1})`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: {foo: [...string]}, b: {}`,
			mode: subFinal,
			err: `
				regular field is constraint in subsumed value: foo
				value not an instance`,
		},

		// Schema values
		{
			in:   `a: close({}), b: {foo: 1}`,
			mode: subSchema,
			err:  "",
		},
		// TODO(eval): FIX
		// 801: {subsumes: true, in: `a: {[string]: int}, b: {foo: 1}`, mode: subSchema},
		{
			in:   `a: {foo: 1}, b: {foo?: 1}`,
			mode: subSchema,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:17
				missing field "foo"`,
		},
		{
			in:   `a: close({}), b: {foo?: 1}`,
			mode: subSchema,
			err:  "",
		},
		{
			in:   `a: close({}), b: close({foo?: 1})`,
			mode: subSchema,
			err:  "",
		},
		{
			in:   `a: {}, b: close({})`,
			mode: subSchema,
			err:  "",
		},
		{
			in:   `a: {[string]: 1}, b: {foo: 2}`,
			mode: subSchema,
			err:  "value not an instance",
		},
		{
			in:   `a: {}, b: close({foo?: 1})`,
			mode: subSchema,
			err:  "",
		},

		// Lists
		{
			in:  `a: [...], b: []`,
			err: "",
		},
		{
			in:  `a: [...], b: [...]`,
			err: "",
		},
		{
			in:  `a: [], b: [...]`,
			err: "value not an instance",
		},

		{
			in:  `a: [2], b: [2]`,
			err: "",
		},
		{
			in:  `a: [int], b: [2]`,
			err: "",
		},
		{
			in:  `a: [2], b: [int]`,
			err: "value not an instance",
		},
		{
			in:  `a: [int], b: [int]`,
			err: "",
		},

		{
			in:  `a: [...2], b: [2]`,
			err: "",
		},
		{
			in:  `a: [...int], b: [2]`,
			err: "",
		},
		{
			in:  `a: [...2], b: [int]`,
			err: "value not an instance",
		},
		{
			in:  `a: [...int], b: [int]`,
			err: "",
		},

		{
			in:  `a: [2], b: [...2]`,
			err: "value not an instance",
		},
		{
			in:  `a: [int], b: [...2]`,
			err: "value not an instance",
		},
		{
			in:  `a: [2], b: [...int]`,
			err: "value not an instance",
		},
		{
			in:  `a: [int], b: [...int]`,
			err: "value not an instance",
		},

		{
			in:  `a: [...int], b: ["foo"]`,
			err: "value not an instance",
		},
		{
			in:  `a: ["foo"], b: [...int]`,
			err: "value not an instance",
		},

		// Recursive definitions reach the same list tails or pattern
		// constraints again.
		{
			in:  `a: #A, b: #B, #A: [...#A], #B: [...#B]`,
			err: "",
		},
		{
			in:   `a: #A, b: #B, #A: [...#A], #B: [...#B]`,
			mode: subDefaults,
			err:  "",
		},
		{
			in: `a: #A, b: #B, #A: [...#A], #B: [...#B | int]`,
			err: `
				list does not subsume int (type int):
				    subsume:1:41
				value not an instance`,
		},
		{
			in:  `a: #A, b: #B, #A: [...{x: #A}], #B: [...{x: #B}]`,
			err: "",
		},
		{
			in:   `a: #A, b: #B, #A: [...{x: #A}], #B: [...{x: #B}]`,
			mode: subDefaults,
			err:  "",
		},
		{
			in:  `a: #A, b: #B, #A: [...{x: #A}], #B: [...{x: #B} | int]`,
			err: "value not an instance",
		},
		{
			in:  `a: #A, b: #B, #A: *[...{x: #A}] | int, #B: *[...{x: #B}] | int`,
			err: "",
		},
		{
			in:   `a: #A, b: #B, #A: *[...{x: #A}] | int, #B: *[...{x: #B}] | int`,
			mode: subDefaults,
			err:  "",
		},
		{
			in:  `a: #A, b: #B, #A: {[string]: #A}, #B: {[string]: #B}`,
			err: "",
		},
		{
			in:   `a: #A, b: #B, #A: *{[string]: #A} | int, #B: *{[string]: #B} | int`,
			mode: subDefaults,
			err:  "",
		},
		{
			in:  `a: #A, b: #B, #A: {[string]: #A}, #B: {[string]: #B | int}`,
			err: "value not an instance",
		},

		// Definitions reachable along exponentially many paths are each
		// compared once.
		{
			in: ring(
				`{[=~"^a"]: NEXT, [=~"^b"]: NEXT, [=~"^c"]: NEXT}`,
				`{[=~"^a"]: NEXT, [=~"^b"]: NEXT, [=~"^c"]: NEXT}`),
			err:     "",
			sharing: true,
		},
		{
			in: ring(
				`{[=~"^a"]: NEXT, [=~"^b"]: NEXT, [=~"^c"]: NEXT}`,
				`{a?: NEXT, b?: NEXT, c?: NEXT}`),
			err:     "",
			sharing: true,
		},
		{
			in: ring(
				`{a?: NEXT, b?: NEXT, c?: NEXT}`,
				`{a?: NEXT, b?: NEXT, c?: NEXT}`),
			err:     "",
			sharing: true,
		},
		{
			in: ring(
				`{a?: [...NEXT], b?: [...NEXT], c?: [...NEXT]}`,
				`{a?: [...NEXT], b?: [...NEXT], c?: [...NEXT]}`),
			err:     "",
			sharing: true,
		},
		{
			in: ring(
				`{a?: NEXT} | {b?: NEXT} | {c?: NEXT}`,
				`{a?: NEXT} | {b?: NEXT} | {c?: NEXT}`),
			err:     "",
			sharing: true,
		},
		// Opening a reference opens the vertex found, not the one it shares.
		{
			in: ring(
				`{[=~"^a"]: NEXT..., [=~"^b"]: NEXT..., [=~"^c"]: NEXT...}`,
				`{a?: NEXT, b?: NEXT, c?: NEXT}`),
			err:     "",
			sharing: true,
		},
		// The disjuncts only differ after the field leading to the next ones.
		{
			in: ring(
				`{a?: NEXT, b: 3} | {a?: NEXT, b: 2} | {a?: NEXT, b: 1}`,
				`{a?: NEXT, b: 1} | {a?: NEXT, b: 2} | {a?: NEXT, b: 3}`),
			err:     "",
			sharing: true,
		},
		{
			in: ring(
				`{a?: [...NEXT], b: 3} | {a?: [...NEXT], b: 2} | {a?: [...NEXT], b: 1}`,
				`{a?: [...NEXT], b: 1} | {a?: [...NEXT], b: 2} | {a?: [...NEXT], b: 3}`),
			err:     "",
			sharing: true,
		},
		// Comparing #P with #Q holds while comparing #X with #Y, which then
		// fails, so it must not be taken to hold for q.
		{
			in: `a: {p?: {r?: #X} | {...}, q?: #P}, b: {p?: {r?: #Y}, q?: #Q}, #X: {[=~"a"]: #P, [=~"b"]: 1}, #Y: {[=~"a"]: #Q, [=~"b"]: 2}, #P: {[string]: #X}, #Q: {[string]: #Y}`,
			err: `
				field q not present in {p?:{r?:{}},q?:{}}:
				    subsume:1:39
				field r not present in {r?:{}}:
				    subsume:1:44
				missing field "q"`,
		},

		// Both disjuncts fail on comparing #P with #Q, and report the same
		// missing field.
		{
			in: `a: {k: #P} | {[string]: #P}, b: {[string]: #Q, k: #Q}, #P: m: 2, #Q: m: 1`,
			err: `
				field k not present in {k:~(#Q)}:
				    subsume:1:33
				field m not present in {m:1}:
				    subsume:1:70
				missing field "m"`,
			sharing: true,
		},
		// As above, where #P and #Q do not match as a whole, so the field k of
		// the first disjunct remains the one reported.
		{
			in: `a: {k: #P} | {[string]: #P}, b: {[string]: #Q, k: #Q}, #P: 2, #Q: 1`,
			err: `
				field k not present in {k:1}:
				    subsume:1:33
				missing field "k"`,
		},
		// The last two disjuncts fail on the same required field.
		{
			in: `a: {[=~"^k"]: {r!: 1}} | {k: #P} | {[string]: #P}, b: {[=~"^k"]: #Q, [string]: #Q, k: #Q}, #P: {r!: 1}, #Q: {}`,
			err: `
				field k not present in {k:{}}:
				    subsume:1:55
				missing field "r"
				required field r not present in {}:
				    subsume:1:109`,
			sharing: true,
		},
		// Comparing #P with #Q holds after a disjunct misses m. The field m does
		// so again, so that is reported rather than the z missed in between.
		{
			in: `a: {k: #P, l: {z: 1} | {z: 2}, m: #P, [=~"^y"]: 3}, b: {k: #Q, l: {z: 2}, m: #Q, [=~"^y"]: 4}, #P: n: {m: 2} | {m: 1}, #Q: n: m: 1`,
			err: `
				field m not present in {m:1}:
				    subsume:1:127
				field z not present in {z:2}:
				    subsume:1:67
				missing field "m"`,
		},

		// The value of an ellipsis is part of the list value.
		// See https://cuelang.org/issue/1654.
		{
			in:  `a: [...int], b: [...2]`,
			err: "",
		},
		{
			in:  `a: [...2], b: [...int]`,
			err: "value not an instance",
		},
		{
			in:  `a: [...int], b: [2, ...int]`,
			err: "",
		},
		{
			in:  `a: [...int], b: [2, ...string]`,
			err: "value not an instance",
		},
		{
			in:  `a: [...string] | [...int], b: [...int]`,
			err: "",
		},
		{
			in:   `a: [...string], b: [...int]`,
			mode: subDefaults,
			err:  "value not an instance",
		},

		// Defaults:
		{
			in:   `a: [], b: [...int]`,
			mode: subDefaults,
			err:  "value not an instance",
		},
		{
			in:   `a: [2], b: [2, ...int]`,
			mode: subDefaults,
			err:  "value not an instance",
		},
		{
			in:   `a: [...int], b: c, c: [1, ...string]`,
			mode: subDefaults,
			err:  "value not an instance",
		},
		{
			in:   `a: [...int], b: *[1, ...string] | [...int]`,
			mode: subDefaults,
			err:  "value not an instance",
		},
		{
			in:   `a: [], b: *[...int] | [...string]`,
			mode: subDefaults,
			err:  "value not an instance",
		},
		{
			in:   `a: [...int], b: *[...int] | [...string]`,
			mode: subDefaults,
			err:  "",
		},

		// Simplify takes the default of the subsuming value, leaving an
		// open list open.
		{
			in:   `a: *[...int] | [...string], b: [1]`,
			mode: subSimplify,
			err:  "",
		},
		{
			in:   `a: *[1, ...int] | [...string], b: [1, 2]`,
			mode: subSimplify,
			err:  "",
		},
		{
			in:   `a: *[...int] | [...string], b: *[1] | [2]`,
			mode: subSimplify,
			err:  "",
		},
		{
			in:   `a: *[...int] | [...string], b: ["x"]`,
			mode: subSimplify,
			err:  "value not an instance",
		},

		// Final
		{
			in:   `a: [], b: [...int]`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   `a: [2], b: [2, ...int]`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   openlists + `a: [...string], b: []`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   openlists + `a: [...string], b: ["a"]`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   openlists + `a: #["a"], b: ["a"]`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   openlists + `a: {l: [...string]}, b: {l: ["a"]}`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   openlists + `a: {l: #["a"]}, b: {l: ["a"]}`,
			mode: subFinal,
			err:  "",
		},
		{
			in:   openlists + `a: [...string], b: ["a", 1]`,
			mode: subFinal,
			err:  "value not an instance",
		},
		// Outside Final mode, a list without an ellipsis is not data, so it
		// still admits further elements under openlists and is not an
		// instance of a list that does not.
		{
			in:  openlists + `a: [...string], b: []`,
			err: "value not an instance",
		},
		{
			in:  openlists + `a: [...string], b: ["a"]`,
			err: "value not an instance",
		},
		{
			in:  openlists + `a: #["a"], b: ["a"]`,
			err: "value not an instance",
		},
		{
			in: openlists + `a: {l: [...string]}, b: {l: ["a"]}`,
			err: `
				field l not present in {l:["a"]}:
				    subsume:2:25
				missing field "l"`,
		},
		{
			in: openlists + `a: {l: #["a"]}, b: {l: ["a"]}`,
			err: `
				field l not present in {l:["a"]}:
				    subsume:2:20
				missing field "l"`,
		},
		{
			in:  openlists + `a: [...string], b: ["a", 1]`,
			err: "value not an instance",
		},
		{
			in:   `a: [], b: *[...int] | [...string]`,
			mode: subFinal,
			err:  "",
		},

		// Structural
		{
			in:  `a: !int, b: !int`,
			err: "",
		},
		{
			in:  `a: !number, b: !int`,
			err: "",
		},
		{
			in:  `a: !int, b: !number`,
			err: "",
		},

		{
			in:  `a: !bool, b: bool`,
			err: `value not an instance`,
		},
		{
			in:  `a: !bool, b: !bool`,
			err: "",
		},

		// Call
		// TODO: should subsume; incomplete values are not compared structurally.
		{
			in: `
			a: fn()
			b: fn()
			fn: _`,
			err: `value not an instance`,
		},
		{
			in: `
			a: fn(),
			b: fn(1)
			fn: _`,
			err: `value not an instance`,
		},
		// TODO: should subsume; incomplete values are not compared structurally.
		{
			in: `
			a: fn(2)
			b: fn(2)
			fn: _`,
			err: `value not an instance`,
		},
		// TODO: should subsume; incomplete values are not compared structurally.
		{
			in: `
			a: fn(number)
			b: fn(2)
			fn: _`,
			err: `value not an instance`,
		},
		{
			in: `
			a: fn(2)
			b: fn(number)
			fn: _`,
			err: `value not an instance`,
		},

		{
			in:  `a: c + d, b: int, c: int, d: int`,
			err: `value not an instance`,
		},
		{
			in:  `a: {}, b: c & {}, c: {}`,
			err: "",
		},

		// references
		{
			in:  `a: c, b: c, c: {}`,
			err: "",
		},
		{
			in:  `a: c, b: d, c: {}, d: {}`,
			err: "",
		},
		{
			in: `a: c, b: d, c: {a:1}, d: {}`,
			err: `
				regular field is constraint in subsumed value: a
				value not an instance`},
		{
			in:  `a: c, b: d, c: {a:1}, d: c & {b:1}`,
			err: "",
		},
		{
			in: `a: d, b: c, c: {a:1}, d: c & {b:1}`,
			err: `
				regular field is constraint in subsumed value: b
				value not an instance`},
		{
			in:  `a: c.c, b: c, c: { d: number}`,
			err: `value not an instance`,
		},

		// type unification catches a reference error.
		{
			in:  `a: c, b: d, c: 1, d: 2`,
			err: `value not an instance`,
		},

		{
			in:  ` a: [1][1], b: [1][1]`,
			err: "",
		},
		{
			in:  ` a: [1][number], b: [1][1]`,
			err: "",
		},
		{
			in:  ` a: [number][1], b: [1][1]`,
			err: "",
		},
		{
			in:  ` a: [number][number], b: [1][1]`,
			err: "",
		},
		{
			in:  ` a: [1][0], b: [1][number]`,
			err: `value not an instance`,
		},
		{
			in:  ` a: [1][0], b: [number][0]`,
			err: `value not an instance`,
		},
		// TODO: should subsume; incomplete values are not compared structurally.
		{
			in:  ` a: [number][number], b: [1][number]`,
			err: `value not an instance`,
		},
		{
			in:  ` a: [number][number], b: [number][1]`,
			err: "",
		},
		// purely structural:
		{
			in:  ` a: [number][number], b: number`,
			err: `value not an instance`,
		},

		// interpolations
		// TODO: should subsume; incomplete values are not compared structurally.
		{
			in:  ` a: "\(d)", b: "\(d)", d: _`,
			err: `value not an instance`,
		},
		{
			in:  ` a: "\(d)", b: "\(e)", d: _, e: _`,
			err: `value not an instance`,
		},
		{
			in:  ` a: "\(string)", b: "\("foo")"`,
			err: `value not an instance`,
		},
		{
			in:  ` a: "\(string)", b: "\(d)", d: "foo"`,
			err: `value not an instance`,
		},
		{
			in:  ` a: "\("foo")", b: "\("foo")"`,
			err: "",
		},
		{
			in:  ` a: "\("foo")", b: "\(1) \(2)"`,
			err: `value not an instance`,
		},

		{
			in:  ` a: "s \(d) e", b: "s a e", d: _`,
			err: `value not an instance`,
		},
		{
			in:  ` a: "s \(d)m\(d) e", b: "s a e", d: _`,
			err: `value not an instance`,
		},

		// A field whose value is a reference may share the vertex referred
		// to. It is compared by its own arc type and closedness, and its
		// value as if it were written out.
		{
			in: `a: {foo!: int}, b: {foo?: c}, c: 1`,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:20
				missing field "foo"`,
		},
		{
			in:   `a: {foo!: int}, b: {foo?: c}, c: 1`,
			mode: subDefaults,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:20
				missing field "foo"`,
		},
		{
			in: `a: {foo: c}, b: {foo?: c}, c: 1`,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:17
				missing field "foo"`,
		},
		{
			in: `a: {foo: int}, b: {foo!: c}, c: 1`,
			err: `
				field foo not present in {foo!:1}:
				    subsume:1:19
				missing field "foo"`,
		},
		{
			in:  `a: {foo?: c}, b: {foo?: {x: 1}}, c: {x: int}`,
			err: "",
		},
		{
			in:  `a: {foo!: c}, b: {foo!: {x: 1}}, c: {x: int}`,
			err: "",
		},
		{
			in: `a: {foo?: c}, b: {foo?: d}, c: string, d: 1`,
			err: `
				field foo not present in {foo?:1}:
				    subsume:1:18
				missing field "foo"`,
		},
		{
			in:  `a: {x: int}, b: c, c: {x: 1}`,
			err: "",
		},
		{
			in:  `a: {foo: [...c]}, b: {foo: [d]}, c: {x: int}, d: {x: 1}`,
			err: "",
		},
		{
			in:  `a: {[string]: {x: int}}, b: close({foo: c}), c: {x: 1}`,
			err: "",
		},
		{
			in:  `a: {foo: #C}, b: {foo: #C}, #C: {[string]: int}`,
			err: "",
		},
		{
			in:   `a: #A, b: #B, #A: {[string]: #C}, #B: {[string]: #C}, #C: {[string]: int}`,
			mode: subDefaults,
			err:  "",
		},
		{
			// close closes the reference, not the struct referred to.
			in:  `a: close(c), b: c, c: {x: 1}`,
			err: "value not an instance",
		},
		{
			in:  `a: c, b: close(c), c: {x: 1}`,
			err: "",
		},
		{
			in:  `a: {[string]: int}, b: close(c), c: {}`,
			err: "",
		},

		// A reference opened with the postfix ... operator opens the struct
		// it shares at every level, unless the reference is within a
		// definition, which closes the struct again.
		{
			in:  `a: close({}), b: #B..., #B: {}`,
			err: "value not an instance",
		},
		{
			in:  `a: #B, b: #B..., #B: {x: 1}`,
			err: "value not an instance",
		},
		{
			in:  `a: #B..., b: #B..., #B: {x: int}`,
			err: "",
		},
		{
			in:  `a: [close({})], b: #L..., #L: [{}]`,
			err: "value not an instance",
		},
		{
			in:  `a: [close({})], b: #L, #L: [{}]`,
			err: "",
		},
		{
			in: `a: [{foo: close({})}], b: #L..., #L: [{foo: {}}]`,
			err: `
				field foo not present in {foo:{}}:
				    subsume:1:39
				missing field "foo"`,
		},
		{
			in:   `a: [{x?: int}], b: #L..., #L: [{}]`,
			mode: subDefaults,
			err: `
				field x not present in {}:
				    subsume:1:32
				missing field "x"`,
		},
		{
			in:  `a: #B..., b: {foo: {x: 1, y: 2}}, #B: {foo: {x: int}}`,
			err: "",
		},
		{
			in:  `a: close({foo: close({x: int})}), b: #D, #D: {foo: #B...}, #B: {x: 1}`,
			err: "",
		},
		{
			in:  `a: #D, b: {foo: {x: 1, y: 2}}, #D: {foo: #B...}, #B: {x: int}`,
			err: "value not an instance",
		},
	}

	re := regexp.MustCompile(`a: (.*).*b: ([^\n]*)`)

	cuetdtest.Run(t, testCases, func(t *cuetdtest.T, tc *subsumeTest) {
		if tc.in == "" {
			t.Skip("empty test case")
		}
		if tc.sharing && !t.M.Flags.Sharing {
			t.Skip("requires structure sharing")
		}

		m := re.FindStringSubmatch(strings.Join(strings.Split(tc.in, "\n"), ""))
		const cutset = "\n ,"
		key := strings.Trim(m[1], cutset) + " ⊑ " + strings.Trim(m[2], cutset)
		// Log descriptive name for debugging
		t.Log(key)

		r := t.M.Runtime()

		file, err := parser.ParseFile("subsume", tc.in)
		if err != nil {
			t.Fatal(err)
		}

		root, errs := compile.Files(nil, r, "", file)
		if errs != nil {
			t.Fatal(errs)
		}

		ctx := adt.NewContext(r, root)
		root.Finalize(ctx)

		// Use low-level lookup to avoid evaluation.
		var a, b adt.Value
		for _, arc := range root.Arcs {
			switch arc.Label {
			case ctx.StringLabel("a"):
				a = arc
			case ctx.StringLabel("b"):
				b = arc
			}
		}

		switch tc.mode {
		case subNone:
			err = subsume.Value(ctx, a, b)
		case subSchema:
			err = subsume.API.Value(ctx, a, b)
		// TODO: see comments above.
		// case subNoOptional:
		// 	err = IgnoreOptional.Value(ctx, a, b)
		case subDefaults:
			p := subsume.Profile{Defaults: true}
			err = p.Value(ctx, a, b)
		case subFinal:
			err = subsume.Final.Value(ctx, a, b)
		case subSimplify:
			err = subsume.Simplify.Value(ctx, a, b)
		}

		var gotErr string
		if err != nil {
			gotErr = strings.TrimSpace(errors.Details(err, nil))
			if strings.Contains(gotErr, "\n") {
				gotErr = "\n" + gotErr
				gotErr = strings.Replace(gotErr, "\n", "\n\t\t\t\t", -1)
			}
		}

		t.Equal(gotErr, tc.err)
	})
}
