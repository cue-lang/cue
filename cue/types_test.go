// Copyright 2018 The CUE Authors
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

package cue_test

import (
	"cmp"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"weak"

	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	cueload "cuelang.org/go/cue/load"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/debug"
	"cuelang.org/go/internal/cuetdtest"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/cuetxtar"
	"cuelang.org/go/internal/tdtest"
	"cuelang.org/go/internal/value"
)

func getValue(m *cuetdtest.M, body string) cue.Value {
	return m.CueContext().CompileString(body, cue.Filename("test"))
}

// loadFiles builds the package held by the txtar archive files.
func loadFiles(t *testing.T, m *cuetdtest.M, files string) cue.Value {
	t.Helper()
	inst := cuetxtar.Load(txtar.Parse([]byte(files)), t.TempDir())[0]
	if inst.Err != nil {
		t.Fatal(inst.Err)
	}
	v := m.CueContext().BuildInstance(inst)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	return v
}

func mustCompile(t testing.TB, ctx *cue.Context, body string) cue.Value {
	t.Helper()

	val := ctx.CompileString(body, cue.Filename("test"))
	if err := val.Err(); err != nil {
		t.Fatal(err)
	}
	return val
}

func TestAPI(t *testing.T) {
	testCases := []struct {
		input string
		fun   func(i cue.Value) cue.Value
		want  string
	}{{
		// Issue #567
		input: `
		#runSpec: {action: int}

		v: {ction: 1}
				`,
		fun: func(i cue.Value) cue.Value {
			runSpec := i.LookupDef("#runSpec")
			v := i.Lookup("v")

			res := runSpec.Unify(v)
			return res
		},
		want: "_|_ // #runSpec.ction: field not allowed",
	}, {
		// Issue #567
		input: `
		#runSpec: {action: foo: int}

		v: {ction: foo: 1}
				`,
		fun: func(i cue.Value) cue.Value {
			runSpec := i.LookupDef("#runSpec")
			v := i.Lookup("v")
			res := runSpec.Unify(v)
			return res
		},
		want: "_|_ // #runSpec.ction: field not allowed",
	}, {
		// Issue #567
		input: `
		#runSpec: {action: foo: int}

		v: {action: Foo: 1}
				`,
		fun: func(i cue.Value) cue.Value {
			runSpec := i.LookupDef("#runSpec")
			v := i.Lookup("v")
			res := runSpec.Unify(v)
			return res
		},
		want: "_|_ // #runSpec.action.Foo: field not allowed",
	}, {
		input: `
		#runSpec: v: {action: foo: int}

		w: {ction: foo: 1}
					`,
		fun: func(i cue.Value) cue.Value {
			runSpec := i.LookupDef("#runSpec")
			v := runSpec.Lookup("v")
			w := i.Lookup("w")
			res := w.Unify(v)
			return res
		},
		want: "_|_ // w.ction: field not allowed",
	}, {
		// Issue #1879
		input: `
		#Steps: {
			...
		}

		test: #Steps & {
			if true {
				test1: "test1"
			}
			if false {
				test2: "test2"
			}
		}
		`,

		fun: func(v cue.Value) (val cue.Value) {
			sub := v.LookupPath(cue.ParsePath("test"))
			st, err := sub.Struct()
			if err != nil {
				panic(err)
			}

			for i := 0; i < st.Len(); i++ {
				val = st.Field(i).Value
			}

			return val
		},
		want: `"test1"`,
	}}
	for i, tc := range testCases {
		_ = i // for debugging purposes
		m := cuetdtest.FullMatrix
		m.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()

			valIn := mustCompile(t, ctx, tc.input)
			valOut := tc.fun(valIn)
			got := fmt.Sprintf("%+v", valOut)
			if got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestValueType(t *testing.T) {
	testCases := []struct {
		value          string
		kind           cue.Kind
		incompleteKind cue.Kind
		json           string
		valid          bool
		concrete       bool
		closed         bool
		// pos            token.Pos
	}{{ // Not a concrete value.
		value:          `v: _`,
		kind:           cue.BottomKind,
		incompleteKind: cue.TopKind,
	}, {
		value:          `v: _|_`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BottomKind,
		concrete:       true,
	}, {
		value:          `v: 1&2`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BottomKind,
		concrete:       true,
	}, {
		value:          `v: b, b: 1&2`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BottomKind,
		concrete:       true,
	}, {
		value:          `v: (b[a]), b: 1, a: 1`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BottomKind,
		concrete:       true,
	}, { // TODO: should be error{
		value: `v: (b)
			b: bool`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BoolKind,
	}, {
		value:          `v: ([][b]), b: "d"`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BottomKind,
		concrete:       true,
	}, {
		value:          `v: null`,
		kind:           cue.NullKind,
		incompleteKind: cue.NullKind,
		concrete:       true,
	}, {
		value:          `v: true`,
		kind:           cue.BoolKind,
		incompleteKind: cue.BoolKind,
		concrete:       true,
	}, {
		value:          `v: false`,
		kind:           cue.BoolKind,
		incompleteKind: cue.BoolKind,
		concrete:       true,
	}, {
		value:          `v: bool`,
		kind:           cue.BottomKind,
		incompleteKind: cue.BoolKind,
	}, {
		value:          `v: 2`,
		kind:           cue.IntKind,
		incompleteKind: cue.IntKind,
		concrete:       true,
	}, {
		value:          `v: 2.0`,
		kind:           cue.FloatKind,
		incompleteKind: cue.FloatKind,
		concrete:       true,
	}, {
		value:          `v: 2.0Mi`,
		kind:           cue.IntKind,
		incompleteKind: cue.IntKind,
		concrete:       true,
	}, {
		value:          `v: 14_000`,
		kind:           cue.IntKind,
		incompleteKind: cue.IntKind,
		concrete:       true,
	}, {
		value:          `v: >=0 & <5`,
		kind:           cue.BottomKind,
		incompleteKind: cue.NumberKind,
	}, {
		value:          `v: float`,
		kind:           cue.BottomKind,
		incompleteKind: cue.FloatKind,
	}, {
		value:          `v: "str"`,
		kind:           cue.StringKind,
		incompleteKind: cue.StringKind,
		concrete:       true,
	}, {
		value:          "v: '''\n'''",
		kind:           cue.BytesKind,
		incompleteKind: cue.BytesKind,
		concrete:       true,
	}, {
		value:          "v: string",
		kind:           cue.BottomKind,
		incompleteKind: cue.StringKind,
	}, {
		value:          `v: {}`,
		kind:           cue.StructKind,
		incompleteKind: cue.StructKind,
		concrete:       true,
	}, {
		value:          `v: close({})`,
		kind:           cue.StructKind,
		incompleteKind: cue.StructKind,
		concrete:       true,
	}, {
		value:          `v: []`,
		kind:           cue.ListKind,
		incompleteKind: cue.ListKind,
		concrete:       true,
	}, {
		value:          `v: [...int]`,
		kind:           cue.ListKind,
		incompleteKind: cue.ListKind,
		concrete:       true,
	}, {
		value:    `v: {a: int, b: [1][a]}.b`,
		kind:     cue.BottomKind,
		concrete: false,
	}, {
		value: `import "time"
		v: time.Time`,
		kind:           cue.BottomKind,
		incompleteKind: cue.StringKind,
		concrete:       false,
	}, {
		value: `import "time"
		v: {a: time.Time}.a`,
		kind:           cue.BottomKind,
		incompleteKind: cue.StringKind,
		concrete:       false,
	}, {
		value: `import "time"
			v: {a: time.Time & string}.a`,
		kind:           cue.BottomKind,
		incompleteKind: cue.StringKind,
		concrete:       false,
	}, {
		value: `import "strings"
			v: {a: strings.ContainsAny("D")}.a`,
		kind:           cue.BottomKind,
		incompleteKind: cue.StringKind,
		concrete:       false,
	}, {
		value: `import "struct"
		v: {a: struct.MaxFields(2) & {}}.a`,
		kind:           cue.StructKind, // Can determine a valid struct already.
		incompleteKind: cue.StructKind,
		concrete:       true,
	}, {
		value: `v: #Foo
		#Foo: {
			name: string,
			...
		}`,
		kind:           cue.StructKind,
		incompleteKind: cue.StructKind,
		concrete:       true,
	}, {
		value: `v: #Foo
			#Foo: {
				name: string,
			}`,
		kind:           cue.StructKind,
		incompleteKind: cue.StructKind,
		concrete:       true,
	}, {
		value: `v: #Foo | int
		#Foo: {
			name: string,
			}`,
		incompleteKind: cue.StructKind | cue.IntKind,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			val := getValue(m, tc.value)
			v := val.Lookup("v")
			if got := v.Kind(); got != tc.kind {
				t.Errorf("Kind: got %x; want %x", int(got), int(tc.kind))
			}
			want := tc.incompleteKind | cue.BottomKind
			if got := v.IncompleteKind(); got != want {
				t.Errorf("IncompleteKind: got %x; want %x", int(got), int(want))
			}
			if got := v.IsConcrete(); got != tc.concrete {
				t.Errorf("IsConcrete: got %v; want %v", got, tc.concrete)
			}
		})
	}
}

func TestInt(t *testing.T) {
	testCases := []struct {
		value  string
		int    int64
		uint   uint64
		base   int
		err    string
		errU   string
		notInt bool
	}{{
		value: "1",
		int:   1,
		uint:  1,
	}, {
		value: "-1",
		int:   -1,
		uint:  0,
		errU:  cue.ErrAbove.Error(),
	}, {
		value: "-111222333444555666777888999000",
		int:   math.MinInt64,
		uint:  0,
		err:   cue.ErrAbove.Error(),
		errU:  cue.ErrAbove.Error(),
	}, {
		value: "-9223372036854775808",
		int:   math.MinInt64,
		uint:  0,
		errU:  cue.ErrAbove.Error(),
	}, {
		value: "9223372036854775807",
		int:   math.MaxInt64,
		uint:  math.MaxInt64,
	}, {
		value: "111222333444555666777888999000",
		int:   math.MaxInt64,
		uint:  math.MaxUint64,
		err:   cue.ErrBelow.Error(),
		errU:  cue.ErrBelow.Error(),
	}, {
		value:  "1.0",
		err:    "cannot use value 1.0 (type float) as int",
		errU:   "cannot use value 1.0 (type float) as int",
		notInt: true,
	}, {
		value:  "int",
		err:    "non-concrete value int",
		errU:   "non-concrete value int",
		notInt: true,
	}, {
		value:  "_|_",
		err:    "explicit error (_|_ literal) in source",
		errU:   "explicit error (_|_ literal) in source",
		notInt: true,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			n := getValue(m, tc.value)
			base := 10
			if tc.base > 0 {
				base = tc.base
			}
			b, err := n.AppendInt(nil, base)
			if checkFailed(t, err, tc.err, "append") {
				want := tc.value
				if got := string(b); got != want {
					t.Errorf("append: got %v; want %v", got, want)
				}
			}

			vi, err := n.Int64()
			checkErr(t, err, tc.err, "Int64")
			if vi != tc.int {
				t.Errorf("Int64: got %v; want %v", vi, tc.int)
			}

			vu, err := n.Uint64()
			checkErr(t, err, tc.errU, "Uint64")
			if vu != tc.uint {
				t.Errorf("Uint64: got %v; want %v", vu, tc.uint)
			}
		})
	}
}

func TestFloat(t *testing.T) {
	testCases := []struct {
		value   string
		float   string
		float64 float64
		mant    string
		exp     int
		fmt     byte
		prec    int
		kind    cue.Kind
		err     string
	}{{
		value:   "1",
		float:   "1",
		mant:    "1",
		exp:     0,
		float64: 1,
		fmt:     'g',
		kind:    cue.IntKind,
	}, {
		value:   "-1",
		float:   "-1",
		mant:    "-1",
		exp:     0,
		float64: -1,
		fmt:     'g',
		kind:    cue.IntKind,
	}, {
		value:   "0.0",
		float:   "0.0",
		mant:    "0",
		exp:     -1,
		float64: 0.0,
		fmt:     'g',
		kind:    cue.FloatKind,
	}, {
		value:   "1.0",
		float:   "1.0",
		mant:    "10",
		exp:     -1,
		float64: 1.0,
		fmt:     'g',
		kind:    cue.FloatKind,
	}, {
		value:   "2.6",
		float:   "2.6",
		mant:    "26",
		exp:     -1,
		float64: 2.6,
		fmt:     'g',
		kind:    cue.FloatKind,
	}, {
		value:   "20.600",
		float:   "20.60",
		mant:    "20600",
		exp:     -3,
		float64: 20.60,
		prec:    2,
		fmt:     'f',
		kind:    cue.FloatKind,
	}, {
		value:   "1/0",
		float:   "",
		float64: 0,
		prec:    2,
		fmt:     'f',
		err:     "division by zero",
		kind:    cue.BottomKind,
	}, {
		value:   "1.797693134862315708145274237317043567982e+308",
		float:   "1.8e+308",
		mant:    "1797693134862315708145274237317043567982",
		exp:     269,
		float64: math.Inf(1),
		prec:    2,
		fmt:     'g',
		err:     cue.ErrAbove.Error(),
		kind:    cue.FloatKind,
	}, {
		value:   "-1.797693134862315708145274237317043567982e+308",
		float:   "-1.8e+308",
		mant:    "-1797693134862315708145274237317043567982",
		exp:     269,
		float64: math.Inf(-1),
		prec:    2,
		fmt:     'g',
		kind:    cue.FloatKind,
		err:     cue.ErrBelow.Error(),
	}, {
		value:   "4.940656458412465441765687928682213723650e-324",
		float:   "4.941e-324",
		mant:    "4940656458412465441765687928682213723650",
		exp:     -363,
		float64: 0,
		prec:    4,
		fmt:     'g',
		kind:    cue.FloatKind,
		err:     cue.ErrBelow.Error(),
	}, {
		value:   "-4.940656458412465441765687928682213723650e-324",
		float:   "-4.940656458412465441765687928682213723650e-324",
		mant:    "-4940656458412465441765687928682213723650",
		exp:     -363,
		float64: math.Copysign(0, -1),
		prec:    -1,
		fmt:     'g',
		kind:    cue.FloatKind,
		err:     cue.ErrAbove.Error(),
	}, {
		// Zero has no digits to pad to its exponent.
		value:   "0E+5",
		float:   "0",
		mant:    "0",
		exp:     5,
		float64: 0,
		prec:    2,
		fmt:     'f',
		kind:    cue.FloatKind,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			n := getValue(m, tc.value)
			if n.Kind() != tc.kind {
				t.Fatal("Not a number")
			}

			var mant big.Int
			exp, err := n.MantExp(&mant)
			mstr := ""
			if err == nil {
				mstr = mant.String()
			}
			if exp != tc.exp || mstr != tc.mant {
				t.Errorf("mantExp: got %s %d; want %s %d", mstr, exp, tc.mant, tc.exp)
			}

			b, _ := n.AppendFloat(nil, tc.fmt, tc.prec)
			want := tc.float
			if got := string(b); got != want {
				t.Errorf("append: got %v; want %v", got, want)
			}

			f, err := n.Float64()
			checkErr(t, err, tc.err, "Float64")
			if f != tc.float64 || math.Signbit(f) != math.Signbit(tc.float64) {
				t.Errorf("Float64: got %v; want %v", f, tc.float64)
			}
		})
	}
}

func TestBigFloat(t *testing.T) {
	testCases := []struct {
		value    string
		bigFloat *big.Float
		kind     cue.Kind
		err      string
	}{{
		value:    "1",
		bigFloat: bigFloat("1"),
		kind:     cue.IntKind,
	}, {
		value:    "-1",
		bigFloat: bigFloat("-1"),
		kind:     cue.IntKind,
	}, {
		value:    "0.0",
		bigFloat: bigFloat("0.0"),
		kind:     cue.FloatKind,
	}, {
		value:    "1.0",
		bigFloat: bigFloat("1.0"),
		kind:     cue.FloatKind,
	}, {
		value:    "2.6",
		bigFloat: bigFloat("2.6"),
		kind:     cue.FloatKind,
	}, {
		value:    "20.600",
		bigFloat: bigFloat("20.600"),
		kind:     cue.FloatKind,
	}, {
		value:    "1/0",
		bigFloat: nil,
		err:      "division by zero",
		kind:     cue.BottomKind,
	}, {
		value:    "1.797693134862315708145274237317043567982e+308",
		bigFloat: bigFloat("1.797693134862315708145274237317043567982e+308"),
		kind:     cue.FloatKind,
	}, {
		value:    "-1.797693134862315708145274237317043567982e+308",
		bigFloat: bigFloat("-1.797693134862315708145274237317043567982e+308"),
		kind:     cue.FloatKind,
	}, {
		value:    "4.940656458412465441765687928682213723650e-324",
		bigFloat: bigFloat("4.940656458412465441765687928682213723650e-324"),
		kind:     cue.FloatKind,
	}, {
		value:    "-4.940656458412465441765687928682213723650e-324",
		bigFloat: bigFloat("-4.940656458412465441765687928682213723650e-324"),
		kind:     cue.FloatKind,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			n := getValue(m, tc.value)
			if n.Kind() != tc.kind {
				t.Fatal("Not a number")
			}

			bf, err := n.Float(nil)
			checkErr(t, err, tc.err, "Float")
			if bf != nil && bf.Cmp(tc.bigFloat) != 0 {
				t.Errorf("Float: got %v; want %v", bf, tc.bigFloat)
			}
		})
	}
}

func TestString(t *testing.T) {
	testCases := []struct {
		value string
		str   string
		err   string
	}{{
		value: `""`,
		str:   ``,
	}, {
		value: `"Hello world!"`,
		str:   `Hello world!`,
	}, {
		value: `"Hello \(#world)!"
		#world: "world"`,
		str: `Hello world!`,
	}, {
		value: `string`,
		err:   "non-concrete value string",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			str, err := getValue(m, tc.value).String()
			if !checkErr(t, err, tc.err, "String") {
				return
			}
			if str != tc.str {
				t.Errorf("String: got %q; want %q", str, tc.str)
			}

			b, err := getValue(m, tc.value).Bytes()
			if !checkErr(t, err, tc.err, "Bytes") {
				return
			}
			if got := string(b); got != tc.str {
				t.Errorf("Bytes: got %q; want %q", got, tc.str)
			}

			r, err := getValue(m, tc.value).Reader()
			if !checkErr(t, err, tc.err, "Reader") {
				return
			}
			b, _ = io.ReadAll(r)
			if got := string(b); got != tc.str {
				t.Errorf("Reader: got %q; want %q", got, tc.str)
			}
		})
	}
}

func TestError(t *testing.T) {
	testCases := []struct {
		value string
		err   string
	}{{
		value: `v: _|_`,
		err:   "explicit error (_|_ literal) in source",
	}, {
		value: `v: "Hello world!"`,
	}, {
		value: `v: string`,
		err:   "",
	}, {
		// v shares the structure of x; its error is x's.
		value: `v: x, x: 1 & 2`,
		err:   "conflicting values 2 and 1",
	}, {
		value: `v: x, x: {a: 1 & 2}`,
		err:   "a: conflicting values 2 and 1",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.value).Lookup("v")
			err := v.Err()
			checkErr(t, err, tc.err, "Err")
			// A value without an error needs no evaluation context.
			if err == nil {
				if n := testing.AllocsPerRun(10, func() { v.Err() }); n != 0 {
					t.Errorf("Err allocated %v times, want 0", n)
				}
			}
		})
	}
}

func TestNull(t *testing.T) {
	testCases := []struct {
		value string
		err   string
	}{{
		value: `v: _|_`,
		err:   "explicit error (_|_ literal) in source",
	}, {
		value: `v: "str"`,
		err:   "cannot use value \"str\" (type string) as null",
	}, {
		value: `v: null`,
	}, {
		value: `v: _`,
		err:   "non-concrete value _",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.value).Lookup("v")
			err := v.Null()
			checkErr(t, err, tc.err, "Null")
			wantBool := err == nil
			gotBool := v.IsNull()
			if wantBool != gotBool {
				t.Fatalf("IsNull reported %v, but Null reported: %v", gotBool, err)
			}
			// A value which is done needs no evaluation context.
			if n := testing.AllocsPerRun(10, func() { v.IsNull() }); n != 0 {
				t.Errorf("IsNull allocated %v times, want 0", n)
			}
		})
	}
}

func TestBool(t *testing.T) {
	testCases := []struct {
		value string
		bool  bool
		err   string
	}{{
		value: `_|_`,
		err:   "explicit error (_|_ literal) in source",
	}, {
		value: `"str"`,
		err:   "cannot use value \"str\" (type string) as bool",
	}, {
		value: `true`,
		bool:  true,
	}, {
		value: `false`,
	}, {
		value: `bool`,
		err:   "non-concrete value bool",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			got, err := getValue(m, tc.value).Bool()
			if checkErr(t, err, tc.err, "Bool") {
				if got != tc.bool {
					t.Errorf("got %v; want %v", got, tc.bool)
				}
			}
		})
	}
}

func TestList(t *testing.T) {
	testCases := []struct {
		value string
		res   string
		err   string
	}{{
		value: `_|_`,
		err:   "explicit error (_|_ literal) in source",
	}, {
		value: `"str"`,
		err:   "cannot use value \"str\" (type string) as list",
	}, {
		value: `[]`,
		res:   "[]",
	}, {
		value: `[1,2,3]`,
		res:   "[1,2,3,]",
	}, {
		value: `[for x in #y if x > 1 { x }]
		#y: [1,2,3]`,
		res: "[2,3,]",
	}, {
		value: `[int]`,
		err:   "cannot convert incomplete value",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			l, err := getValue(m, tc.value).List()
			if !checkFailed(t, err, tc.err, "init") {
				return
			}

			buf := []byte{'['}
			for wantIdx := 0; l.Next(); wantIdx++ {
				// Ensure that we can get each index as well.
				if got := l.Selector().Index(); got != wantIdx {
					t.Errorf("Index got %v; want %v", got, wantIdx)
				}
				b, err := l.Value().MarshalJSON()
				if !checkFailed(t, err, tc.err, "list.Value") {
					return
				}
				buf = append(buf, b...)
				buf = append(buf, ',')
			}
			buf = append(buf, ']')
			if got := string(buf); got != tc.res {
				t.Errorf("got %v; want %v", got, tc.res)
			}
		})
	}
}

func TestFields(t *testing.T) {
	testCases := []struct {
		value string
		res   string
		err   string
		opts  []cue.Option
		path  string
	}{{
		value: `{ #def: 1, _hidden: 2, opt?: 3, reg: 4 }`,
		res:   "{reg:4,}",
	}, {
		value: `_|_`,
		err:   "explicit error (_|_ literal) in source",
	}, {
		value: `"str"`,
		err:   "cannot use value \"str\" (type string) as struct",
	}, {
		value: `{}`,
		res:   "{}",
	}, {
		value: `{a:1,b:2,c:3}`,
		res:   "{a:1,b:2,c:3,}",
	}, {
		value: `{a:1,"_b":2,c:3,_d:4}`,
		res:   `{a:1,"_b":2,c:3,}`,
	}, {
		value: `{_a:"a"}`,
		res:   "{}",
	}, {
		value: `{ for k, v in #y if v > 1 {"\(k)": v} }
				#y: {a:1,b:2,c:3}`,
		res: "{b:2,c:3,}",
	}, {
		value: `{a:1,b:2,c:int}`,
		res:   "{a:1,b:2,c:int,}",
	}, {
		value: `
			step1: {}
			step2: {prefix: 3}
			if step2.value > 100 {
			   step3: {prefix: step2.value}
			}
			_hidden: 3`,
		res: `{step1:,step2:prefix: 3,}`,
	}, {
		opts: []cue.Option{cue.Final()},
		value: `
			step1: {}
			if step1.value > 100 {
			}`,
		err: "undefined field: value",
	}, {
		opts: []cue.Option{cue.Concrete(true)},
		value: `
			step1: {}
			if step1.value > 100 {
			}`,
		err: "undefined field: value",
	}, {
		value: `{a!: 1, b?: 2, c: 3}`,
		err:   "a: field is required but not present",
	}, {
		opts:  []cue.Option{cue.Hidden(true)},
		value: `1, _a: 2`,
		res:   `{_a:2,}`,
	}, {
		opts:  []cue.Option{cue.Definitions(true)},
		value: `1, #a: 2`,
		res:   `{#a:2,}`,
	}, {
		opts:  []cue.Option{cue.Optional(true)},
		value: `1, a?: 2`,
		err:   "cannot use value 1 (type int) as struct",
	}, {
		value: `a: x, x: y, y: b: 1`,
		path:  "a",
		res:   `{b:1,}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `[=~"^a"]: 1`,
		res:   `{[=~"^a"]:1,}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `[=~"^a"]: 1, [string]: 2`,
		res:   `{[=~"^a"]:1,[string]:2,}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `[=~"^a"]: >1, a: 2`,
		res:   `{[=~"^a"]:>1,a:2,}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `{[_]: 1}`,
		res:   `{[_]:1,}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `{...}`,
		res:   `{}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `{[1, 2, ...int], [string]: int}`,
		res:   `{[>=2]:int,[string]:int,0:1,1:2,}`,
	}, {
		// An incomplete label is listed as a pattern, whether the label is
		// a plain reference or a unification.
		opts:  []cue.Option{cue.Patterns(true)},
		value: `s: {}, p: {[s.foo]: int, a: "x"}`,
		path:  "p",
		res:   `{[_|_ // p: undefined field: foo]:int,a:"x",}`,
	}, {
		opts:  []cue.Option{cue.Patterns(true)},
		value: `s: {}, p: {[(s.foo & =~"a")]: int, a: "x"}`,
		path:  "p",
		res:   `{[_|_ // p: invalid pattern label: undefined field: foo]:int,a:"x",}`,
	}, {
		// The constraint refers back to itself through a disjunction.
		opts:  []cue.Option{cue.Patterns(true)},
		value: `#A: [string]: {x: #A} | {x: #B}, #B: [string]: {x: #A} | {x: #B}`,
		path:  "#A",
		res:   `{[string]:{x: #A} | {x: #B},}`,
	}, {
		// Unification distributes over disjunction, so a struct embedding
		// a disjunction is a disjunction of structs. Iterating over it,
		// much like a for comprehension, needs it to resolve to one struct.
		//
		// TODO: report an incomplete "unresolved disjunction" error,
		// as the evaluator does for a for comprehension.
		value: `{a: 1, {b: 2} | {c: 3}}`,
		err:   "non-concrete value struct",
	}, {
		// TODO: report an incomplete "unresolved disjunction" error.
		value: `{b: 2} | {c: 3}`,
		err:   "non-concrete value struct",
	}, {
		// TODO: report an incomplete "unresolved disjunction" error.
		opts:  []cue.Option{cue.Optional(true)},
		value: `{a?: 1, {b: 2} | {c: 3}}`,
		err:   "non-concrete value struct",
	}, {
		// TODO: report an incomplete "unresolved disjunction" error.
		opts:  []cue.Option{cue.Final()},
		value: `{a: 1, {b: 2} | {c: 3}}`,
		err:   "non-concrete value struct",
	}, {
		// TODO: report an incomplete "unresolved disjunction" error
		// rather than no fields at all.
		opts:  []cue.Option{cue.Definitions(true)},
		value: `{a: 1, #d: 4, {b: 2} | {c: 3}}`,
		res:   `{}`,
	}, {
		// TODO: report an incomplete "unresolved disjunction" error
		// rather than no fields at all.
		opts:  []cue.Option{cue.Hidden(true)},
		value: `{a: 1, _h: 4, {b: 2} | {c: 3}}`,
		res:   `{}`,
	}, {
		// TODO: report an incomplete "unresolved disjunction" error
		// rather than the pattern constraint without any fields.
		opts:  []cue.Option{cue.Patterns(true)},
		value: `{a: 1, [=~"^x"]: 4, {b: 2} | {c: 3}}`,
		res:   `{[=~"^x"]:4,}`,
	}, {
		// Like a selector, iteration uses the default of a disjunction.
		value: `{a: 1, *{b: 2} | {c: 3}}`,
		res:   `{a:1,b:2,}`,
	}, {
		opts:  []cue.Option{cue.Definitions(true)},
		value: `{a: 1, #d: 4, *{b: 2} | {c: 3}}`,
		res:   `{a:1,#d:4,b:2,}`,
	}, {
		value: `*{b: 2} | {c: 3}`,
		res:   `{b:2,}`,
	}, {
		// Each disjunct is the same struct, so the disjunction resolves.
		value: `{a: 1, {b: 2} | {b: 2}}`,
		res:   `{a:1,b:2,}`,
	}}
	for _, tc := range testCases {
		cuetdtest.SmallMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			f := getValue(m, tc.value)

			obj := f.LookupPath(cue.ParsePath(tc.path))

			iter, err := obj.Fields(tc.opts...)
			if !checkFailed(t, err, tc.err, "init") {
				return
			}

			buf := []byte{'{'}
			for iter.Next() {
				sel := iter.Selector()
				if sel.ConstraintType() == cue.PatternConstraint {
					qt.Check(t, qt.Equals(
						sel.String(),
						fmt.Sprintf("[%#v]", sel.Pattern()),
					))
					wantType := cue.StringLabel | cue.PatternConstraint
					if obj.Kind() == cue.ListKind {
						wantType = cue.IndexLabel | cue.PatternConstraint
					}
					qt.Check(t, qt.Equals(sel.Type(), wantType))
				}
				buf = append(buf, sel.String()...)
				buf = append(buf, ':')
				v := iter.Value()
				if !checkFailed(t, v.Err(), tc.err, "Obj.At") {
					return
				}
				buf = fmt.Appendf(buf, "%#v", v)
				buf = append(buf, ',')
			}
			buf = append(buf, '}')
			if got := string(buf); got != tc.res {
				t.Errorf("got %v; want %v", got, tc.res)
			}

			iter, _ = obj.Fields(tc.opts...)
			// TODO: look up from obj directly once LookupPath uses defaults,
			// like a selector does; see TestLookupPath.
			def, _ := obj.Default()
			for iter.Next() {
				v := iter.Value()
				if !checkFailed(t, v.Err(), tc.err, "Obj.At2") {
					return
				}
				want := fmt.Sprintf("%#v", v)

				got := def.LookupPath(cue.MakePath(iter.Selector()))
				if iter.FieldType().ConstraintType() == cue.PatternConstraint {
					// Can't look up iterated pattern constraints.
					qt.Assert(t, qt.ErrorMatches(
						got.Err(),
						`.*cannot look up pattern constraints.*`,
					))
				} else {
					qt.Assert(t, qt.Equals(fmt.Sprintf("%#v", got), want))
				}
			}
			v := obj.LookupPath(cue.MakePath(cue.Str("non-existing")))
			checkErr(t, v.Err(), "not found", "non-existing")
		})
	}
}

func TestAllFields(t *testing.T) {
	testCases := []struct {
		value string
		res   string
		err   string
	}{{
		value: `{a:1,"_b":2,c:3,_d:4}`,
		res:   `{a:1,"_b":2,c:3,_d:4,}`,
	}, {
		value: `{_a:"a"}`,
		res:   `{_a:"a",}`,
	}, {
		value: `{_a:"a", b?: "b", #c: 3}`,
		res:   `{_a:"a",b?:"b",#c:3,}`,
	}, {
		// Issue #1879
		value: `{a: 1, if false { b: 2 }}`,
		res:   `{a:1,}`,
	}, {
		value: `{a!:1,b?:2,c:3}`,
		res:   `{a!:1,b?:2,c:3,}`,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			obj := getValue(m, tc.value)

			var iter *cue.Iterator // Verify that the returned iterator is a pointer.
			iter, err := obj.Fields(cue.All())
			if !checkFailed(t, err, tc.err, "init") {
				return
			}

			buf := []byte{'{'}
			for iter.Next() {
				buf = append(buf, iter.Selector().String()...)
				buf = append(buf, ':')
				b, err := iter.Value().MarshalJSON()
				if !checkFailed(t, err, tc.err, "Obj.At") {
					return
				}
				buf = append(buf, b...)
				buf = append(buf, ',')
			}
			buf = append(buf, '}')
			if got := string(buf); got != tc.res {
				t.Errorf("got %v; want %v", got, tc.res)
			}
		})
	}
}

func TestFieldType(t *testing.T) {
	testCases := []struct {
		value string
		want  string
	}{{
		value: `{a:1,"_b":2,c:3,_d:4,#def: 1}`,
		want: `
		StringLabel
		StringLabel
		StringLabel
		HiddenLabel
		DefinitionLabel`,
	}, {
		value: `{a!:1,b?:2,c:3}`,
		want: `
		StringLabel|RequiredConstraint
		StringLabel|OptionalConstraint
		StringLabel`,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			obj := getValue(m, tc.value)

			iter, err := obj.Fields(cue.All())
			if err != nil {
				t.Fatal(err)
			}

			b := &strings.Builder{}
			for iter.Next() {
				fmt.Fprint(b, "\n\t\t", iter.FieldType())
			}
			if got := b.String(); got != tc.want {
				t.Errorf("got:%v\nwant:%v", got, tc.want)
			}
		})
	}
}

func TestLookup(t *testing.T) {
	cuetdtest.FullMatrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		ctx := m.CueContext()
		val := mustCompile(t, ctx, `
#V: {
	x: int
}
#X: {
	[string]: int64
} & #V
v: #X

a: {
	b!: 1
	c: 2
}
pkg: x, x: y: "hello"`)
		// expr, err := parser.ParseExpr("lookup.cue", `v`, parser.DeclarationErrors, parser.AllErrors)
		// if err != nil {
		// 	log.Fatalf("parseExpr: %v", err)
		// }
		// v := inst.Eval(expr)

		type testCase struct {
			ref    []string
			result string
			syntax string
		}
		testCases := []testCase{{
			ref: []string{"a"},
			result: `{
	b!: 1
	c:  2
}`,
			syntax: "{b!: 1, c: 2}",
		}, {
			// Allow descending into structs even if it has a required field error.
			ref:    []string{"a", "c"},
			result: "2",
			syntax: "2",
		}, {
			ref:    []string{"a", "b"},
			result: "_|_ // a.b: field is required but not present",
			syntax: "1",
		}, {
			ref:    []string{"v", "x"},
			result: "int64",
			syntax: "int64",
		}, {
			// Issue 3577
			ref:    []string{"pkg", "y"},
			result: `"hello"`,
			syntax: `"hello"`,
		}}
		for _, tc := range testCases {
			t.Run("", func(t *testing.T) {
				v := val.Lookup(tc.ref...)

				if got := fmt.Sprintf("%+v", v); got != tc.result {
					t.Errorf("got %v; want %v", got, tc.result)
				}

				got := fmt.Sprint(astinternal.DebugStr(v.Eval().Syntax()))
				if got != tc.syntax {
					t.Errorf("got %v; want %v", got, tc.syntax)
				}

				v = val.Lookup()
				for _, ref := range tc.ref {
					s, err := v.Struct()
					if err != nil {
						t.Fatal(err)
					}
					fi, err := s.FieldByName(ref, false)
					if err != nil {
						t.Fatal(err)
					}
					v = fi.Value

					// Struct gets all fields. Skip tests with optional fields,
					// as the result will differ.
					if value.Vertex(v).ArcType != adt.ArcMember {
						return
					}
				}

				if got := fmt.Sprintf("%+v", v); got != tc.result {
					t.Errorf("got %v; want %v", got, tc.result)
				}

				got = fmt.Sprint(astinternal.DebugStr(v.Eval().Syntax()))
				if got != tc.syntax {
					t.Errorf("got %v; want %v", got, tc.syntax)
				}
			})
		}
	})
}

func goValue(v cue.Value) interface{} {
	var x interface{}
	err := v.Decode(&x)
	if err != nil {
		return err
	}
	return x
}

// TODO: Exporting of Vertex as Conjunct
func TestFill(t *testing.T) {
	// TODO: run with matrix.

	ctx := cuecontext.New()

	val := ctx.BuildExpr(ast.NewStruct("bar", ast.NewString("baz")))
	if err := val.Err(); err != nil {
		t.Fatal(err)
	}

	testCases := []struct {
		in   string
		x    interface{}
		path string // comma-separated path
		out  string
	}{{
		in: `
		foo: int
		bar: foo
		`,
		x:    3,
		path: "foo",
		out: `
		foo: 3
		bar: 3
		`,
	}, {
		in: `
		string
		`,
		x:    "foo",
		path: "",
		out: `
		"foo"
		`,
	}, {
		in: `
		foo: _
		`,
		x:    val,
		path: "foo",
		out: `
		{foo: {bar: "baz"}}
		`,
	}}

	for _, tc := range testCases {
		var path []string
		if tc.path != "" {
			path = strings.Split(tc.path, ",")
		}

		v := mustCompile(t, ctx, tc.in)
		v = v.Fill(tc.x, path...)

		w := mustCompile(t, ctx, tc.out)

		qt.Assert(t, qt.DeepEquals(goValue(v), goValue(w)),
			qt.Commentf("got:  %s\nwant: %s", v, w))
	}
}

func TestFill2(t *testing.T) {
	// TODO: run with matrix.

	ctx := cuecontext.New()

	root := mustCompile(t, ctx, `
	#Provider: {
		ID: string
		notConcrete: bool
		a: int
		b: int
	}
	`)

	spec := root.LookupDef("#Provider")
	providerInstance := spec.Fill("12345", "ID")
	root = root.Fill(providerInstance, "providers", "myprovider")

	got := fmt.Sprintf("%#v", root)
	want := `#Provider: {
	ID:          string
	notConcrete: bool
	a:           int
	b:           int
}
providers: myprovider: {
	ID:          "12345"
	notConcrete: bool
	a:           int
	b:           int
}`
	if got != want {
		t.Errorf("got:  %s\nwant: %s", got, want)
	}
}

func TestFillPath(t *testing.T) {
	cuetdtest.FullMatrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		ctx := m.CueContext()

		val := ctx.BuildExpr(ast.NewStruct("bar", ast.NewString("baz")))
		if err := val.Err(); err != nil {
			t.Fatal(err)
		}

		testCases := []struct {
			in   string
			x    interface{}
			path cue.Path
			out  string
		}{{
			in: `
		foo: int
		bar: foo
		`,
			x:    3,
			path: cue.ParsePath("foo"),
			out: `
		foo: 3
		bar: 3
		`,
		}, {
			in: `
		"#foo"~(X): int
		bar: X
		`,
			x:    3,
			path: cue.ParsePath(`"#foo"`),
			out: `
		"#foo": 3
		bar: 3
		`,
		}, {
			in: `
		"#foo"~(X): foo: int
		bar: X.foo
		`,
			x:    3,
			path: cue.ParsePath(`"#foo".foo`),
			out: `
		"#foo": foo: 3
		bar: 3
		`,
		}, {
			in: `
		foo: #foo: int
		bar: foo.#foo
		`,
			x:    3,
			path: cue.ParsePath("foo.#foo"),
			out: `
		foo: {
			#foo: 3
		}
		bar: 3
		`,
		}, {
			in: `
		foo: _foo: int
		bar: foo._foo
		`,
			x:    3,
			path: cue.MakePath(cue.Str("foo"), cue.Hid("_foo", "_")),
			out: `
		foo: {
			_foo: 3
		}
		bar: 3
		`,
		}, {
			in: `
		string
		`,
			x:    "foo",
			path: cue.ParsePath(""),
			out: `
		"foo"
		`,
		}, {
			in: `
		foo: _
		`,
			x:    val,
			path: cue.ParsePath("foo"),
			out: `
		{foo: {bar: "baz"}}
		`,
		}, {
			// Resolve to enclosing
			in: `
		foo: _
		x: 1
		`,
			x:    ast.NewIdent("x"),
			path: cue.ParsePath("foo"),
			out: `
		{foo: 1, x: 1}
		`,
		}, {
			in: `
		foo: {
			bar: _
			x: 1
		}
		`,
			x:    ast.NewIdent("x"),
			path: cue.ParsePath("foo.bar"),
			out: `
		{foo: {bar: 1, x: 1}}
		`,
		}, {
			// Resolve one scope up
			in: `
		x: 1
		foo: {
			bar: _
		}
		`,
			x:    ast.NewIdent("x"),
			path: cue.ParsePath("foo.bar"),
			out: `
		{foo: {bar: 1}, x: 1}
		`,
		}, {
			// Resolve within ast expression
			in: `
		foo: {
			bar: _
		}
		`,
			x: ast.NewStruct(
				ast.NewIdent("x"), ast.NewString("1"),
				ast.NewIdent("y"), ast.NewIdent("x"),
			),
			path: cue.ParsePath("foo.bar"),
			out: `
			{foo: {bar: {x: "1", y: "1"}}}
			`,
		}, {
			// Resolve in non-existing
			in: `
		foo: x: 1
		`,
			x:    ast.NewIdent("x"),
			path: cue.ParsePath("foo.bar.baz"),
			out: `
		{foo: {x: 1, bar: baz: 1}}
		`,
		}, {
			// empty path
			in: `
		_
		#foo: 1
		`,
			x:   ast.NewIdent("#foo"),
			out: `{1, #foo: 1}`,
		}, {
			in:   `[...int]`,
			x:    1,
			path: cue.ParsePath("0"),
			out:  `[1]`,
		}, {
			in:   `[1, ...int]`,
			x:    1,
			path: cue.ParsePath("1"),
			out:  `[1, 1]`,
		}, {
			in:   `a: {b: v: int, c: v: int}`,
			x:    1,
			path: cue.MakePath(cue.Str("a"), cue.AnyString, cue.Str("v")),
			out: `{
	a: {
		b: {
			v: 1
		}
		c: {
			v: 1
		}
	}
}`,
		}, {
			in:   `a: [_]`,
			x:    1,
			path: cue.MakePath(cue.Str("a"), cue.AnyIndex, cue.Str("b")),
			out: `{
	a: [{
		b: 1
	}]
}`,
		}, {
			in:   `a: 1`,
			x:    1,
			path: cue.MakePath(cue.Str("b").Optional()),
			out:  `{a: 1}`,
		}, {
			in:   `b: int`,
			x:    1,
			path: cue.MakePath(cue.Str("b").Optional()),
			out:  `{b: 1}`,
		}, {
			in: `
				_schema: _
				// _schema is spread, as the definition filled in below would
				// otherwise deny the fields declared beside the embedding.
				_schema...
				apiVersion: "foo"
				spec: group: "foo"
			`,
			x: ctx.CompileString(`
				#Schema: spec!: group!: string
			`).LookupPath(cue.MakePath(cue.Def("#Schema"))),
			path: cue.MakePath(cue.Hid("_schema", "_")),
			out: `
				apiVersion: "foo"
				spec: group: "foo"
            `,
		}}

		for _, tc := range testCases {
			t.Run("", func(t *testing.T) {
				v := mustCompile(t, ctx, tc.in)
				v = v.FillPath(tc.path, tc.x)

				w := mustCompile(t, ctx, tc.out)

				qt.Assert(t, qt.DeepEquals(goValue(v), goValue(w)),
					qt.Commentf("got:  %s\nwant: %s", v, w))
			})
		}
	})
}

// TestFillPathSyntax checks the syntactic output of FillPath for regression
// scenarios where the rendered shape, rather than the evaluated value, matters.
func TestFillPathSyntax(t *testing.T) {
	cuetdtest.FullMatrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		ctx := m.CueContext()

		type inner struct {
			X cue.Value `json:"x"`
		}
		type outer struct {
			Name string `json:"Name"`
			Val  inner  `json:"Val"`
		}

		testCases := []struct {
			name  string
			build func() cue.Value
			out   string
		}{{
			// https://cuelang.org/issue/2127: FillPath used to export filled
			// fields as optional even though they are regular fields.
			name: "regularNotOptional",
			build: func() cue.Value {
				strType := ctx.CompileString(`string`)
				return ctx.CompileString(`{}`).
					FillPath(cue.ParsePath("a"), strType).
					FillPath(cue.ParsePath("#b"), strType)
			},
			out: "{\n\ta:  string\n\t#b: string\n}",
		}, {
			// https://cuelang.org/issue/1733: a cue.Value referring to a
			// definition is always inlined on FillPath, regardless of the Go
			// container shape (a slice of structs used to differ from maps).
			name: "inlineDefinitionReference",
			build: func() cue.Value {
				root := ctx.CompileString(`#Foo: string | int`)
				foo := root.LookupPath(cue.ParsePath("#Foo"))
				return root.
					FillPath(cue.ParsePath("structf"), outer{Name: "hello", Val: inner{X: foo}}).
					FillPath(cue.ParsePath("sliceOfStruct"), []outer{{Name: "hello", Val: inner{X: foo}}}).
					FillPath(cue.ParsePath("sliceOfValue"), []inner{{X: foo}}).
					FillPath(cue.ParsePath("mapOfValue"), map[string]inner{"hello": {X: foo}})
			},
			out: `{
	#Foo: string | int
	structf: {
		Name: "hello"
		Val: x: string | int
	}
	sliceOfStruct: [{
		Name: "hello"
		Val: x: string | int
	}]
	sliceOfValue: [{x: string | int}]
	mapOfValue: hello: x: string | int
}`,
		}, {
			// https://cuelang.org/issue/2298: an optional list field kept its
			// open-list conjunct after evaluation, rendering as
			// [1, 2] & [1, 2, ...] where the regular field beside it did not.
			// TODO(#2298): Eval should not be needed here; dropping it still
			// leaves both fields unsimplified.
			name: "optionalListEval",
			build: func() cue.Value {
				open := ctx.CompileString(`{
					a: [1, 2, ...]
					b?: [1, 2, ...]
				}`)
				closed := ctx.CompileString(`{
					a: [1, 2]
					b?: [1, 2]
				}`)
				return open.FillPath(cue.ParsePath(""), closed).Eval()
			},
			out: "{\n\ta:  [1, 2]\n\tb?: [1, 2]\n}",
		}}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				b, err := format.Node(tc.build().Syntax(cue.All()))
				qt.Assert(t, qt.IsNil(err))
				qt.Assert(t, qt.Equals(string(b), tc.out))
			})
		}
	})
}

func TestFillPathError(t *testing.T) {
	testCases := []struct {
		in   string
		x    interface{}
		path cue.Path
		err  string
	}{{
		// unsupported type.
		in:  `_`,
		x:   make(chan int),
		err: "unsupported Go type (chan int)",
	}}

	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()
			v := mustCompile(t, ctx, tc.in)
			v = v.FillPath(tc.path, tc.x)

			err := v.Err()
			if err == nil {
				t.Errorf("unexpected success")

			} else if got := err.Error(); !strings.Contains(got, tc.err) {
				t.Errorf("\ngot:  %s\nwant: %s", got, tc.err)
			}
		})
	}
}

func TestAllows(t *testing.T) {
	testCases := []struct {
		desc  string
		in    string
		sel   cue.Selector
		allow bool
	}{{
		desc: "allow new field in open struct",
		in: `
		x: {
			a: int
		}
		`,
		sel:   cue.Str("b"),
		allow: true,
	}, {
		desc: "disallow new field in definition",
		in: `
		x: #Def
		#Def: {
			a: int
		}
		`,
		sel: cue.Str("b"),
	}, {
		desc: "disallow new field in explicitly closed struct",
		in: `
		x: close({
			a: int
		})
		`,
		sel: cue.Str("b"),
	}, {
		desc: "allow field in pattern",
		in: `
				x: #X
				#X: [>"a"]: 1
				`,
		sel:   cue.Str("b"),
		allow: true,
	}, {
		desc: "allow index in open list",
		in: `
		x: [...int]
		`,
		sel:   cue.Index(100),
		allow: true,
	}, {
		desc: "disallow index in closed list",
		in: `
		x: []
		`,
		sel: cue.Index(0),
	}, {
		desc: "allow existing index in closed list",
		in: `
		x: [1]
		`,
		sel:   cue.Index(0),
		allow: true,
	}, {
		desc: "definition in non-def closed list",
		in: `
		x: [1]
		`,
		sel:   cue.Def("#foo"),
		allow: true,
	}, {
		// TODO(disallow)
		desc: "definition in def open list",
		in: `
		x: #Def
		x: [1]
		#Def: [...int]
		`,
		sel:   cue.Def("#foo"),
		allow: true,
	}, {
		desc: "field in def open list",
		in: `
		x: #Def
		x: [1]
		#Def: [...int]
		`,
		sel: cue.Str("foo"),
	}, {
		desc: "definition in open scalar",
		in: `
		x: 1
		`,
		sel:   cue.Def("#foo"),
		allow: true,
	}, {
		desc: "field in scalar",
		in: `
		x: #Def
		x: 1
		#Def: int
		`,
		sel: cue.Str("foo"),
	}, {
		desc: "any index in closed list",
		in: `
		x: [1]
		`,
		sel: cue.AnyIndex,
	}, {
		desc: "any index in open list",
		in: `
		x: [...int]
			`,
		sel:   cue.AnyIndex,
		allow: true,
	}, {
		desc: "field in open scalar",
		in: `
			x: 1
			`,
		sel: cue.AnyString,
	}, {
		// TODO: note that this may be affected by https://cuelang.org/issue/543
		// if or when we decide to implement it in the future.
		desc: "definition in closed scalar",
		in: `
			x: #Def
			x: 1
			#Def: int
			`,
		sel:   cue.Def("#foo"),
		allow: true,
	}, {
		desc: "allow field in any",
		in: `
			x: _
			`,
		sel:   cue.AnyString,
		allow: true,
	}, {
		desc: "allow index in any",
		in: `
		x: _
		`,
		sel:   cue.AnyIndex,
		allow: true,
	}, {
		desc: "allow index in disjunction",
		in: `
		x: [...int] | 1
		`,
		sel:   cue.AnyIndex,
		allow: true,
	}, {
		desc: "allow index in disjunction with empty list",
		in: `
		x: [] | [...int]
			`,
		sel:   cue.AnyIndex,
		allow: true,
	}, {
		desc: "disallow index in disjunction",
		in: `
		x: [1, 2] | [3, 2]
		`,
		sel: cue.AnyIndex,
	}, {
		desc: "disallow index in non-list disjunction",
		in: `
		x: "foo" | 1
		`,
		sel: cue.AnyIndex,
	}, {
		desc: "allow label in disjunction",
		in: `
		x: {} | 1
		`,
		sel:   cue.AnyString,
		allow: true,
	}, {
		desc: "allow label in disjunction of definition",
		in: `
		x: #Def
		#Def: { a: 1 } | { b: 1, ... }
		`,
		sel:   cue.AnyString,
		allow: true,
	}, {
		desc: "disallow label in disjunction",
		in: `
		x: #Def
		#Def: { a: 1 } | { b: 1 }
		`,
		sel: cue.AnyString,
	}, {
		desc: "pattern constraint disallows non-matching label",
		in: `
		x: #PC
		#PC: [>"m"]: int
		`,
		sel: cue.Str(""),
	}, {
		desc: "pattern constraint allows matching label",
		in: `
		x: #PC
		#PC: [>"m"]: int
		`,
		sel:   cue.Str("z"),
		allow: true,
	}, {
		desc: "any in pattern constraint",
		in: `
		x: #PC
		#PC: [>"m"]: int
		`,
		sel: cue.AnyString,
	}, {
		desc: "any in wider pattern constraint",
		in: `
		x: #PC
		#PC: [>" "]: int
		`,
		sel: cue.AnyString,
	}, {
		// An ellipsis only opens the struct it is part of.
		// https://cuelang.org/issue/4496
		desc: "disallow new field in definition with open struct",
		in: `
		x: {...} & #Def
		#Def: a: int
		`,
		sel: cue.Str("b"),
	}, {
		desc: "disallow new field in open struct with definition",
		in: `
		x: #Def & {...}
		#Def: a: int
		`,
		sel: cue.Str("b"),
	}, {
		desc: "disallow any field in definition with open struct",
		in: `
		x: #Def & {...}
		#Def: a: int
		`,
		sel: cue.AnyString,
	}, {
		desc: "disallow new field in closed struct with open definition",
		in: `
		x: #Def & close({a: int})
		#Def: {a: int, ...}
		`,
		sel: cue.Str("b"),
	}, {
		desc: "disallow new field in reference to definition with open struct",
		in: `
		x: y
		y: #Def & {...}
		#Def: a: int
		`,
		sel: cue.Str("b"),
	}, {
		desc: "disallow new field in unevaluated reference to definition with open struct",
		in: `
		x: z.f
		z: {k: 1, f: y} | {k: 2}
		z: k: 1
		y: #Def & {...}
		#Def: a: int
		`,
		sel: cue.Str("b"),
	}, {
		desc: "allow new field in open definition",
		in: `
		x: #Def
		#Def: {a: int, ...}
		`,
		sel:   cue.Str("b"),
		allow: true,
	}, {
		desc: "allow new field in open definitions",
		in: `
		x: #Def1 & #Def2
		#Def1: {a: int, ...}
		#Def2: {b: int, ...}
		`,
		sel:   cue.Str("c"),
		allow: true,
	}, {
		desc: "allow new field in open definition with open struct",
		in: `
		x: #Def & {...}
		#Def: {a: int, ...}
		`,
		sel:   cue.Str("b"),
		allow: true,
	}, {
		desc: "allow new field in nested open definition",
		in: `
		x: y.a
		y: #Def
		#Def: a: {b: int, ...}
		`,
		sel:   cue.Str("c"),
		allow: true,
	}, {
		desc: "disallow new field in definition sharing a struct opened by a spread",
		in: `
		#Def: a: int
		y: {#Def...}
		#W: y
		x: #W
		`,
		sel: cue.Str("c"),
	}}

	path := cue.ParsePath("x")

	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.desc, func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()
			v := mustCompile(t, ctx, tc.in)
			v = v.LookupPath(path)

			got := v.Allows(tc.sel)
			if got != tc.allow {
				t.Errorf("got %v; want %v", got, tc.allow)
			}
		})
	}
}

func TestFillFloat(t *testing.T) {
	// This tests panics for issue #749

	want := `{x: 3.14}`

	filltest := func(x interface{}) {
		ctx := cuecontext.New()
		val := mustCompile(t, ctx, `
	x: number
	`)
		val = val.Fill(x, "x")

		got := fmt.Sprint(val)
		if got != want {
			t.Errorf("got:  %s\nwant: %s", got, want)
		}
	}

	filltest(float32(3.14))
	filltest(float64(3.14))
	filltest(big.NewFloat(3.14))
}

func TestValue_LookupDef(t *testing.T) {
	testCases := []struct {
		in     string
		def    string // comma-separated path
		exists bool
		out    string
	}{{
		in:  `#foo: 3`,
		def: "#foo",
		out: `3`,
	}, {
		in:  `_foo: 3`,
		def: "_foo",
		out: `_|_ // field not found: #_foo`,
	}, {
		in:  `_#foo: 3`,
		def: "_#foo",
		out: `_|_ // field not found: _#foo`,
	}, {
		in:  `"foo", #foo: 3`,
		def: "#foo",
		out: `3`,
	}}

	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.def, func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()
			v := mustCompile(t, ctx, tc.in)
			v = v.LookupDef(tc.def)
			got := fmt.Sprint(v)

			if got != tc.out {
				t.Errorf("\ngot:  %s\nwant: %s", got, tc.out)
			}
		})
	}
}

// TODO: trim down to individual defaults?
func TestDefaults(t *testing.T) {
	testCases := []struct {
		value      string
		def        string
		syntax     string // of the default
		op         cue.Op
		val        string
		ok         bool
		firstField bool
	}{{
		value:  `number | *1`,
		def:    "1",
		syntax: "1",
		val:    "number",
		ok:     true,
	}, {
		// Evaluation swaps each default to the front of the disjunction.
		// TODO: keep the relative order of the other disjuncts.
		value:  `1 | 2 | *3`,
		def:    "3",
		syntax: "3",
		op:     cue.OrOp,
		val:    "3|2|1",
		ok:     true,
	}, {
		value:  `*{a:1,b:2}|{a:1}|{b:2}`,
		def:    "{a:1,b:2}",
		syntax: "{a: 1, b: 2}",
		op:     cue.OrOp,
		val:    "{a:1}|{b:2}",
		ok:     true,
	}, {
		value:  `{a:1}&{b:2}`,
		def:    `{a:1,b:2}`,
		syntax: "{a: 1, b: 2}",
		val:    `{a:1,b:2}`,
		ok:     false,
	}, {
		value:  `*_|_ | (*"x" | string)`,
		def:    `"x" | string`,
		syntax: `"x" | string`,
		op:     cue.OrOp,
		val:    `"x"|string`,
		ok:     false,
	}, {
		// The docs do not say how Syntax keeps a definition closed.
		value:  `{#x: {y: #y}, #y: {a: int}}.#y`,
		def:    `{a:int}`,
		syntax: "{_#def, _#def: a: int}",
		val:    `{a:int}`,
		ok:     false,
	}, {
		value:      `{x?: []}`,
		def:        `[]`,
		syntax:     "[]",
		val:        `[]`,
		ok:         false,
		firstField: true,
	}, {
		// With more than one default, the default is a disjunction of them.
		value:  `*1 | *2 | 3`,
		def:    "1 | 2",
		syntax: "1 | 2",
		op:     cue.OrOp,
		val:    "1|2|3",
		ok:     true,
	}, {
		value:  `(*1 | 2) & int`,
		def:    "(1 & int)",
		syntax: "1",
		op:     cue.OrOp,
		val:    "1|2",
		ok:     true,
	}, {
		value:  `(*1 | *2 | 3) & int`,
		def:    "1 | 2",
		syntax: "1 | 2",
		op:     cue.OrOp,
		val:    "1|2|3",
		ok:     true,
	}, {
		// The docs do not say whether Expr includes the value of a
		// pattern constraint.
		value:      `{[string]: *1 | 2, x: _}`,
		def:        "_ & 1",
		syntax:     "1",
		op:         cue.AndOp,
		val:        "_|(*1|2)",
		ok:         true,
		firstField: true,
	}, {
		value:      `{("x"): *1 | 2}`,
		def:        "1",
		syntax:     "1",
		op:         cue.OrOp,
		val:        "1|2",
		ok:         true,
		firstField: true,
	}, {
		// TODO: the default of a field referring to a let keeps the
		// marked disjunction, and Expr reports the unresolved reference
		// rather than the disjunction it refers to.
		value:      `{let L = *1 | 2, x: L}`,
		def:        "L",
		syntax:     "*1 | 2",
		op:         cue.NoOp,
		val:        "L",
		ok:         true,
		firstField: true,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, "a: "+tc.value).Lookup("a")

			v = v.Eval()

			if tc.firstField {
				iter, err := v.Fields(cue.All())
				if err != nil {
					t.Fatal(err)
				}
				if iter.Next() {
					v = iter.Value()
				} else {
					t.Fatal("No fields found")
				}
			}

			d, ok := v.Default()
			if ok != tc.ok {
				t.Errorf("hasDefault: got %v; want %v", ok, tc.ok)
			}

			if got := compactRawStr(d); got != tc.def {
				t.Errorf("default: got %v; want %v", got, tc.def)
			}

			b, err := format.Node(d.Syntax(), format.Compact())
			if err != nil {
				t.Fatal(err)
			}
			if got := string(b); got != tc.syntax {
				t.Errorf("syntax: got %v; want %v", got, tc.syntax)
			}

			op, val := v.Expr()
			if op != tc.op {
				t.Errorf("op: got %v; want %v", op, tc.op)
			}
			vars := []string{}
			for _, v := range val {
				vars = append(vars, compactRawStr(v))
			}
			if got := strings.Join(vars, "|"); got != tc.val {
				t.Errorf("value: got %v; want %v", got, tc.val)
			}
		})
	}
}

func TestLenOpenLists(t *testing.T) {
	// Under the openlists experiment, a data list without an ellipsis is
	// open to unification but has a fixed length; a list with an ellipsis
	// still reports a lower bound, unless it is ..._|_, which closes the list.
	ctx := cuecontext.New()
	v := ctx.CompileString("@experiment(openlists)\na: [1, 2]\nb: [1, 2, ...]\nc: [1, 2, ..._|_]")
	qt.Assert(t, qt.IsNil(v.Err()))
	for _, tc := range []struct{ path, length string }{
		{"a", "2"},
		{"b", "int & >=2"},
		{"c", "2"},
	} {
		got := fmt.Sprint(v.LookupPath(cue.ParsePath(tc.path)).Len())
		if got != tc.length {
			t.Errorf("%s: length: got %v; want %v", tc.path, got, tc.length)
		}
	}
}

// TestDefaultsOpenLists checks that under the openlists experiment a list
// without an ellipsis is its own default, although it may grow, while a
// list with an ellipsis still defaults to its shortest form. The OpenAPI
// generator relies on this: it emits a default only where Default reports
// one, and a definition's list is not a default value.
func TestDefaultsOpenLists(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString("@experiment(openlists)\na: [1, 2]\nb: [1, ...int]\n#D: [string, int]")
	qt.Assert(t, qt.IsNil(v.Err()))
	for _, tc := range []struct {
		path string
		ok   bool
		def  string
	}{
		{"a", false, "[1, 2]"},
		{"b", true, "[1]"},
		{"#D", false, "[string, int]"},
	} {
		d, ok := v.LookupPath(cue.ParsePath(tc.path)).Default()
		if ok != tc.ok {
			t.Errorf("%s: hasDefault: got %v; want %v", tc.path, ok, tc.ok)
		}
		if got := fmt.Sprint(d); got != tc.def {
			t.Errorf("%s: default: got %v; want %v", tc.path, got, tc.def)
		}
	}
}

func TestLen(t *testing.T) {
	testCases := []struct {
		input  string
		length string
	}{{
		input:  "[1, 3]",
		length: "2",
	}, {
		input:  "[1, 3, ...]",
		length: "int & >=2",
	}, {
		input:  `"foo"`,
		length: "3",
	}, {
		input:  `'foo'`,
		length: "3",
		// TODO: Currently not supported.
		// }, {
		// 	input:  "{a:1, b:3, a:1, c?: 3, _hidden: 4}",
		// 	length: "2",
	}, {
		input:  "3",
		length: "_|_ // len not supported for type int",
	}, {
		// a shares the structure of b.
		input:  "b\nb: \"foo\"",
		length: "3",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.input, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, "a: "+tc.input).Lookup("a")

			length := v.Len()
			if got := fmt.Sprint(length); got != tc.length {
				t.Errorf("length: got %v; want %v", got, tc.length)
			}
		})
	}
}

func TestTemplate(t *testing.T) {
	testCases := []struct {
		value string
		path  []string
		want  string
	}{{
		value: `
		a: [string]~(Name,_): Name
		`,
		path: []string{"a", ""},
		want: `"label"`,
	}, {
		value: `
		[string]~(Name,_): { a: Name }
		`,
		path: []string{"", "a"},
		want: `"label"`,
	}, {
		value: `
		[string]~(Name,_): { a: Name }
		`,
		path: []string{""},
		want: `{"a":"label"}`,
	}, {
		value: `
		a: [string]~(Foo,_): [string]~(Bar,_): { b: Foo+Bar }
		`,
		path: []string{"a", "", ""},
		want: `{"b":"labellabel"}`,
	}, {
		value: `
		a: [string]~(Foo,_): b: [string]~(Bar,_): { c: Foo+Bar }
		a: foo: b: [string]~(Bar,_): { d: Bar }
		`,
		path: []string{"a", "foo", "b", ""},
		want: `{"c":"foolabel","d":"label"}`,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.value)
			for _, p := range tc.path {
				if p == "" {
					v = v.Template()("label")
				} else {
					v = v.Lookup(p)
				}
			}
			b, err := v.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			if got := string(b); got != tc.want {
				t.Errorf("\n got: %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestElem(t *testing.T) {
	testCases := []struct {
		value string
		path  []string
		want  string
	}{{
		value: `
		a: [...int]
		`,
		path: []string{"a", ""},
		want: `int`,
	}, {
		value: `
		[string]~(Name,_): { a: Name }
		`,
		path: []string{"", "a"},
		want: `string`,
	}, {
		value: `
		[string]~(Name,_): { a: Name }
		`,
		path: []string{""},
		want: "{a: string}",
	}, {
		value: `
		a: [string]~(Foo,_): [string]~(Bar,_): { b: Foo+Bar }
		`,
		path: []string{"a", "", ""},
		want: "{b: string + string}",
	}, {
		value: `
		a: [string]~(Foo,_): b: [string]~(Bar,_): { c: Foo+Bar }
		a: foo: b: [string]~(Bar,_): d: Bar
		`,
		path: []string{"a", "foo", "b", ""},
		want: "{\n\tc: \"foo\" + string\n\td: string\n}",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.value)
			value.Vertex(v).Finalize(value.OpContext(v))
			for _, p := range tc.path {
				if p == "" {
					var ok bool
					v, ok = v.Elem()
					if !ok {
						t.Fatal("expected element")
					}
				} else {
					v = v.Lookup(p)
				}
			}
			got := fmt.Sprint(v)

			if got != tc.want {
				t.Errorf("\n got: %q\nwant: %q", got, tc.want)
			}
		})
	}
}

func TestSubsume(t *testing.T) {
	a := cue.ParsePath("a")
	b := cue.ParsePath("b")
	testCases := []struct {
		value   string
		pathA   cue.Path
		pathB   cue.Path
		options []cue.Option
		want    bool
	}{{
		value: `4`,
		want:  true,
	}, {
		value: `a: string, b: "foo"`,
		pathA: a,
		pathB: b,
		want:  true,
	}, {
		value: `a: string, b: "foo"`,
		pathA: b,
		pathB: a,
		want:  false,
	}, {
		value: `a: {a: string, b: 4}, b: {a: "foo", b: 4}`,
		pathA: a,
		pathB: b,
		want:  true,
	}, {
		value: `a: [string,  4], b: ["foo", 4]`,
		pathA: a,
		pathB: b,
		want:  true,
	}, {
		value: `a: [...string], b: ["foo"]`,
		pathA: a,
		pathB: b,
		want:  true,
	}, {
		value: `a: [...int], b: ["foo"]`,
		pathA: a,
		pathB: b,
		want:  false,
	}, {
		// An ellipsis only opens the struct it is part of.
		// https://cuelang.org/issue/4496
		value: `
		#Def: a: int
		a: #Def & {...}
		b: {a: 1, b: 2}
		`,
		pathA: a,
		pathB: b,
		want:  false,
	}, {
		// Issue #566
		// Closed struct subsuming open struct.
		value: `
		#Run: { action: "run", command: [...string] }
		b: { action: "run", command: ["echo", "hello"] }
		`,
		pathA: cue.ParsePath("#Run"),
		pathB: b,

		// NOTE: this is for v0.2 compatibility. Logically a closed struct
		// does not subsume an open struct. One could argue that the default
		// of an open struct is the closed struct with the minimal number
		// of fields that is an instance of it, though.
		want: true,
	}, {
		// Issue #566
		// Closed struct subsuming open struct.
		value: `
			#Run: { action: "run", command: [...string] }
			b: { action: "run", command: ["echo", "hello"] }
			`,
		pathA:   cue.ParsePath("#Run"),
		pathB:   b,
		options: []cue.Option{cue.Final()},
		want:    true,
	}, {
		// default
		value: `
		a: <5
		b: *3 | int
		`,
		pathA: a,
		pathB: b,
		want:  true,
	}, {
		// Disable default elimination.
		value: `
			a: <5
			b: *3 | int
			`,
		pathA:   a,
		pathB:   b,
		options: []cue.Option{cue.Raw()},
		want:    false,
	}, {
		value: `
			#A: {
				exact: string
			} | {
				regex: string
			}
			#B: {
				exact: string
			} | {
				regex: string
			}
			`,
		pathA:   cue.ParsePath("#A"),
		pathB:   cue.ParsePath("#B"),
		options: []cue.Option{},
		want:    true,
	}, {
		value: `
			import "time"
			a: time.Format(time.ANSIC)
			b: 1
			`,
		pathA: a,
		pathB: b,
		want:  false,
	}, {
		value: `
			import "list"
			let h = "abc"
			a: list.MatchN(>0, =~"\(h)")
			b: ["abc"]
			`,
		pathA:   a,
		pathB:   b,
		options: []cue.Option{cue.Final()},
		want:    true,
	}, {
		value: `
			import "list"
			let h = "abc"
			a: list.MatchN(>0, =~"\(h)")
			b: ["xyz"]
			`,
		pathA:   a,
		pathB:   b,
		options: []cue.Option{cue.Final()},
		want:    false,
	}, {
		value: `
			import "list"
			_h: "abc"
			a: list.MatchN(>0, =~"\(_h)")
			b: ["abc"]
			`,
		pathA:   a,
		pathB:   b,
		options: []cue.Option{cue.Final()},
		want:    true,
	}, {
		// Issue #375
		// A bulk optional field used to make the schema fail to subsume a
		// concrete instance of it.
		value: `
			#def: {
				age?:  >=0 & <=100
				hobby: string | *"hiking"
				labels?: [string]: string
			}
			concrete: #def & {
				hobby: "foo"
			}
			`,
		pathA: cue.ParsePath("#def"),
		pathB: cue.ParsePath("concrete"),
		want:  true,
	}, {
		// Issue #375
		// With Final, the default of the schema used to be forced onto the
		// concrete value, reporting a conflict with "hello".
		value: `
			#def: {
				hobby: *"hiking" | string
			}
			concrete: {
				hobby: "hello"
			}
			`,
		pathA:   cue.ParsePath("#def"),
		pathB:   cue.ParsePath("concrete"),
		options: []cue.Option{cue.Final()},
		want:    true,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.value, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.value)
			a := v.LookupPath(tc.pathA)
			b := v.LookupPath(tc.pathB)
			got := a.Subsume(b, tc.options...) == nil
			if got != tc.want {
				t.Errorf("got %v (%v); want %v (%v)", got, a, tc.want, b)
			}
		})
	}
}

func TestUnify(t *testing.T) {
	a := "a"
	b := "b"
	// validated holds a closed value, values to unify with it, and validators,
	// for the validator cases below.
	validated := `
		#D: {a: int, #def: 5}
		x: #D
		y: a: 1
		cField: b: 2
		cDef: #def: 6
		vN: matchN(1, [{...}])
		vIf: matchIf({...}, {...}, _)
		`
	type testCase struct {
		value string
		// files, if set, is a txtar archive holding a module whose root
		// package is used instead of value, so that it can import others.
		files string
		pathA string
		pathB string
		pathC string

		// pathAB, if set, is selected from the unification of A and B
		// before it is unified with C.
		pathAB string

		// pathV, if set, is the path of a validator which must accept
		// the unification of A and B before it is unified with C.
		pathV string

		want string // JSON, or the error from MarshalJSON
	}
	testCases := []testCase{{
		value: `4`,
		want:  `4`,
	}, {
		value: `a: string, b: "foo"`,
		pathA: a,
		pathB: b,
		want:  `"foo"`,
	}, {
		value: `a: string, b: "foo"`,
		pathA: b,
		pathB: a,
		want:  `"foo"`,
	}, {
		value: `a: {a: string, b: 4}, b: {a: "foo", b: 4}`,
		pathA: a,
		pathB: b,
		want:  `{"a":"foo","b":4}`,
	}, {
		value: `a: [string,  4], b: ["foo", 4]`,
		pathA: a,
		pathB: b,
		want:  `["foo",4]`,
	}, {
		value: `a: {a: string, _hidden: int, _#hidden: int}, b: close({a: "foo"})`,
		pathA: a,
		pathB: b,
		want:  `{"a":"foo"}`,
	}, {
		// Issue #2325: let should not result in a closedness error.
		value: `#T: {
			...
		}
		b: {
			let foobar = {}
			 _fb: foobar
		}`,
		pathA: "#T",
		pathB: b,
		want:  `{}`,
	}, {
		value: `
		a: #A: "foo"
		#B: {...}
		`,
		pathA: a,
		pathB: "#B",
		want:  `{}`,
	}, {
		value: `
			a: obj: initialField: "foo"
			a: #x
			#x: obj?: _
			b: obj: extraField: "bar"
			`,
		pathA: a,
		pathB: b,
		want:  `{"obj":{"initialField":"foo","extraField":"bar"}}`,
	}, {
		value: `
			a: obj: initialField: "foo"
			a: #x
			#x: obj?: {...}
			b: obj: extraField: "bar"
				`,
		pathA: a,
		pathB: b,
		want:  `{"obj":{"initialField":"foo","extraField":"bar"}}`,
	}, {
		value: `
			a: obj: initialField: "foo"
			#x: obj?: _
			b: obj: extraField: "bar"
			`,
		pathA: a,
		pathB: "#x",
		pathC: b,
		want:  `{"obj":{"initialField":"foo","extraField":"bar"}}`,
	}, {
		value: `
			a: obj: initialField: "foo"
			#x: obj?: {...}
			a: #x
			b: extraField: "bar"
			`,
		pathA: "a.obj",
		pathB: b,
		want:  `{"initialField":"foo","extraField":"bar"}`,
	}, {
		// Issue 3706
		value: `
            #site: {
                bar?: _kind & {
                    kind!:       "bar1"
                    bar1field?: string
                }
                _kind: kind!: string
            }
            b: {
                "bar": {
                    "kind": "bar1",
                    "bar1field": "expr"
                }
            }
        `,
		pathA: "#site",
		pathB: b,
		want:  `{"bar":{"kind":"bar1","bar1field":"expr"}}`,
	}, {
		// Issue #4058: unifying a value obtained via LookupPath from
		// inside a comprehension should preserve the comprehension's fields.
		value: `
			a: a: 1
			b: { if true { sub: b: 2 } }
			`,
		pathA: a,
		pathB: "b.sub",
		want:  `{"a":1,"b":2}`,
	}, {
		// A validator which converts the value it validates to data,
		// such as matchN or matchIf, leaves that value intact:
		// it stays closed and keeps its definitions.
		value: validated,
		pathA: "x",
		pathB: "y",
		pathV: "vN",
		pathC: "cField",
		want:  `cue: marshal error: x.b: field not allowed`,
	}, {
		value: validated,
		pathA: "x",
		pathB: "y",
		pathV: "vN",
		pathC: "cDef",
		want:  `cue: marshal error: x.#def: conflicting values 5 and 6`,
	}, {
		value: validated,
		pathA: "x",
		pathB: "y",
		pathV: "vIf",
		pathC: "cField",
		want:  `cue: marshal error: x.b: field not allowed`,
	}, {
		value: validated,
		pathA: "x",
		pathB: "y",
		pathV: "vIf",
		pathC: "cDef",
		want:  `cue: marshal error: x.#def: conflicting values 5 and 6`,
	}, {
		// Issue #4589: a definition is closed at every level, even when
		// close also closes its value at one level.
		value: `
			#F: close({a: b: 1})
			y: a: z: 1
			`,
		pathA: "#F",
		pathB: "y",
		want:  `cue: marshal error: #F.a.z: field not allowed`,
	}, {
		value: `
			#F: close({a: b: 1})
			x: #F
			y: a: z: 1
			`,
		pathA: "x",
		pathB: "y",
		want:  `cue: marshal error: x.a.z: field not allowed`,
	}, {
		// Data unified into a definition looked up by its name is closed
		// like the fields which the definition declares, whether or not
		// close also closes it.
		value: `
			#D: in: _
			w: in: close({a: b: 1})
			c: a: z: 1
			`,
		pathA:  "#D",
		pathB:  "w",
		pathAB: "in",
		pathC:  "c",
		want:   `cue: marshal error: #D.in.a.z: field not allowed`,
	}, {
		value: `
			#D: in: _
			w: in: a: b: 1
			c: a: z: 1
			`,
		pathA:  "#D",
		pathB:  "w",
		pathAB: "in",
		pathC:  "c",
		want:   `cue: marshal error: #D.in.a.z: field not allowed`,
	}, {
		value: `
			#Fn: {in: _, out: close(in)}
			w: in: a: b: 1
			c: a: z: 1
			`,
		pathA:  "#Fn",
		pathB:  "w",
		pathAB: "out",
		pathC:  "c",
		want:   `cue: marshal error: #Fn.out.a.z: field not allowed`,
	}, {
		// Outside a definition, close closes at one level only.
		value: `
			x: close({a: b: 1})
			y: a: z: 1
			`,
		pathA: "x",
		pathB: "y",
		want:  `{"a":{"b":1,"z":1}}`,
	}, {
		// Issue #4549: the parent of a field in an imported definition
		// keeps its evaluation state from the context which evaluated it,
		// and the unification must not use its stale closedness info.
		files: `
-- cue.mod/module.cue --
module: "x.example"
language: version: "v0.17.0"
-- t/t.cue --
package t

#Base: #D: {...}
#Base

#D: l: [...]

if true {}
-- x.cue --
package x

import "x.example/t"

#S: #D: {...}
a: #S & {#D: b}
b: c & t.#D
c: {}
out: t.#D
y: [1]
`,
		pathA: "out.l",
		pathB: "y",
		want:  `[1]`,
	}}

	matrix := cuetdtest.FullMatrix
	// adt.OpenGraphs = true
	// matrix[0].Flags.LogEval = 1

	// TODO(tdtest): use cuetest.Run when supported.
	matrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		tdtest.Run(t, testCases, func(t *cuetest.T, tc *testCase) {
			var v cue.Value
			if tc.files != "" {
				inst := cuetxtar.Load(txtar.Parse([]byte(tc.files)), t.TempDir())[0]
				v = m.CueContext().BuildInstance(inst)
			} else {
				v = getValue(m, tc.value)
			}
			x := v.LookupPath(cue.ParsePath(tc.pathA))
			y := v.LookupPath(cue.ParsePath(tc.pathB))
			x = x.Unify(y)
			if tc.pathAB != "" {
				x = x.LookupPath(cue.ParsePath(tc.pathAB))
			}
			if tc.pathV != "" {
				val := v.LookupPath(cue.ParsePath(tc.pathV))
				if err := val.Unify(x).Validate(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.pathC != "" {
				z := v.LookupPath(cue.ParsePath(tc.pathC))
				x = x.Unify(z)
			}
			b, err := x.MarshalJSON()
			if err != nil {
				b = []byte(err.Error())
			}
			t.Equal(string(b), tc.want)
		})
	})
}

// TestUnify2 is similar to TestUnify, but uses CompileString and Validate.
func TestUnify2(t *testing.T) {
	type testCase struct {
		a   string
		b   string
		err bool
	}
	testCases := []testCase{{
		a:   `null | close({})`,
		b:   `quux: "boom"`,
		err: true,
	}, {
		a:   `close({[=~"a"]: _})`,
		b:   `a: 1`,
		err: false,
	}, {
		a:   `close({{[=~"a"]: _}})`,
		b:   `a: 1`,
		err: false,
	}, {
		a:   `close({{["d"]: _}})`,
		b:   `e: 1`,
		err: true,
	}, {
		a:   `close({{["d"]: f: int}})`,
		b:   `d: e: 1`,
		err: false,
	}, {
		a:   `#D, #D: d: f: int`,
		b:   `d: e: 1`,
		err: true,
	}, {
		a:   `_x, _x: null | close({ foo?: bool })`,
		b:   `bar: false`,
		err: true,
	}, {
		a:   `_x, _x: null | close({ foo?: _x })`,
		b:   `bar: false`,
		err: true,
	}, {
		a:   `#d, #d: null | { foo?: #d }`,
		b:   `bar: false`,
		err: true,
	}}

	cuetdtest.Run(t, testCases, func(t *cuetdtest.T, tc *testCase) {
		ctx := t.M.CueContext()

		a := ctx.CompileString(tc.a)
		b := ctx.CompileString(tc.b)
		qt.Assert(t, qt.IsNil(a.Validate()))

		// r := (*runtime.Runtime)(ctx)
		// r.SetDebugOptions(&cuedebug.Config{LogEval: 1})

		c := a.Unify(b)

		err := c.Validate()
		t.Equal(err != nil, tc.err, "hasError")
		t.Log("error:", err)
	})

}

// TestUnifyVariadic tests the top-level Unify function,
// checking that it behaves like a chain of Value.Unify calls.
func TestUnifyVariadic(t *testing.T) {
	type testCase struct {
		vals []string
		// separateContexts compiles each value in a Context of its own.
		separateContexts bool
		want             string // JSON; unused if err is true
		err              bool
	}
	testCases := []testCase{{
		vals: []string{`a: int, b: string`, `a: 1`, `b: "foo"`, `c: true`},
		want: `{"a":1,"b":"foo","c":true}`,
	}, {
		// Conflicts between later arguments are still detected.
		vals: []string{`a: int`, `a: 1`, `a: 2`},
		err:  true,
	}, {
		// Closedness of the receiver applies to all arguments.
		vals: []string{`close({a: int, b: int})`, `a: 1`, `b: 2`},
		want: `{"a":1,"b":2}`,
	}, {
		vals: []string{`close({a: int})`, `a: 1`, `b: 2`},
		err:  true,
	}, {
		// Closedness of a later argument applies as well.
		vals: []string{`a: 1`, `close({a: int})`, `b: 2`},
		err:  true,
	}, {
		vals: []string{`#D, #D: d: f: int`, `d: f: 1`, `d: f: <10`},
		want: `{"d":{"f":1}}`,
	}, {
		vals: []string{`#D, #D: d: f: int`, `d: f: 1`, `d: e: 1`},
		err:  true,
	}, {
		// Defaults are retained.
		vals: []string{`a: *1 | int`, `b: 2`, `c: 3`},
		want: `{"a":1,"b":2,"c":3}`,
	}, {
		// Lets declared by different values never unify.
		vals: []string{`let v = 1, x: v`, `let v = 2, y: v`},
		want: `{"x":1,"y":2}`,
	}, {
		// Also when each value comes from a different Context.
		vals:             []string{`let v = 1, x: v`, `let v = 2, y: v`},
		separateContexts: true,
		want:             `{"x":1,"y":2}`,
	}}

	cuetdtest.Run(t, testCases, func(t *cuetdtest.T, tc *testCase) {
		ctx := t.M.CueContext()
		vals := make([]cue.Value, len(tc.vals))
		for i, src := range tc.vals {
			if tc.separateContexts {
				ctx = t.M.CueContext()
			}
			vals[i] = ctx.CompileString(src)
		}

		batched := cue.Unify(vals...)
		chained := vals[0]
		for _, w := range vals[1:] {
			chained = chained.Unify(w)
		}

		for i, v := range []cue.Value{batched, chained} {
			name := [...]string{"batched", "chained"}[i]
			err := v.Validate(cue.Concrete(true))
			t.Equal(err != nil, tc.err, name+" hasError")
			if err != nil {
				t.Log(name, "error:", err)
				continue
			}
			b, err := v.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			t.Equal(string(b), tc.want, name)
		}
	})
}

// TestUnifyMissingValues tests Unify calls involving zero and duplicate
// values, which are skipped.
func TestUnifyMissingValues(t *testing.T) {
	ctx := cuecontext.New()
	a := ctx.CompileString(`x: 1`)
	b := ctx.CompileString(`y: 2`)
	var zero cue.Value

	qt.Assert(t, qt.Equals(cue.Unify(), zero))
	qt.Assert(t, qt.Equals(cue.Unify(a), a))
	qt.Assert(t, qt.Equals(a.Unify(zero), a))
	qt.Assert(t, qt.Equals(zero.Unify(a), a))
	qt.Assert(t, qt.Equals(zero.Unify(zero), zero))
	qt.Assert(t, qt.Equals(cue.Unify(a, a, a), a))

	v := cue.Unify(zero, a, b)
	data, err := v.MarshalJSON()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(data), `{"x":1,"y":2}`))

	// Duplicates between the incoming values are not skipped,
	// but unification is idempotent.
	v = cue.Unify(a, b, b)
	data, err = v.MarshalJSON()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(data), `{"x":1,"y":2}`))
}

// TestUnifyBuiltInstance tests unifying a built instance with other values.
func TestUnifyBuiltInstance(t *testing.T) {
	type testCase struct {
		lang string // language version of the instance's module, if any
		inst string
		vals []string
		want string // JSON; unused if err is true
		err  bool
	}
	testCases := []testCase{{
		inst: `a: int, b: string`,
		vals: []string{`a: 1`, `b: "foo"`, `c: true`},
		want: `{"a":1,"b":"foo","c":true}`,
	}, {
		inst: `a: int`,
		vals: []string{`a: 1`, `a: 2`},
		err:  true,
	}, {
		inst: `a: 1, a: 2`,
		vals: []string{`b: 1`},
		err:  true,
	}, {
		inst: `a: int, b: a + 1`,
		vals: []string{`a: 1`},
		want: `{"a":1,"b":2}`,
	}, {
		inst: `x: {for k, v in y {(k): v + 1}}, y: [string]: int`,
		vals: []string{`y: a: 1`, `y: b: 2`},
		want: `{"x":{"a":2,"b":3},"y":{"a":1,"b":2}}`,
	}, {
		inst: `#D, #D: d: f: int`,
		vals: []string{`d: f: 1`, `d: f: <10`},
		want: `{"d":{"f":1}}`,
	}, {
		inst: `#D, #D: d: f: int`,
		vals: []string{`d: f: 1`, `d: e: 1`},
		err:  true,
	}, {
		inst: `close({a: int})`,
		vals: []string{`a: 1`, `b: 2`},
		err:  true,
	}, {
		inst: `a: 1, b: 2`,
		vals: []string{`close({a: int})`},
		err:  true,
	}, {
		inst: `a: *1 | int, b: [...int]`,
		vals: []string{`b: [2]`},
		want: `{"a":1,"b":[2]}`,
	}, {
		// Before v0.18.0, embedding a closed struct closes the root only
		// through the closedness the instance's evaluation records.
		lang: "v0.17.0",
		inst: `close({a: int})`,
		vals: []string{`a: 1`},
		want: `{"a":1}`,
	}, {
		lang: "v0.17.0",
		inst: `close({a: int})`,
		vals: []string{`c: 1`},
		err:  true,
	}, {
		lang: "v0.17.0",
		inst: `#D, #D: close({a: int})`,
		vals: []string{`c: 1`},
		err:  true,
	}, {
		lang: "v0.17.0",
		inst: `close({}), b: 1`,
		vals: []string{`c: 1`},
		err:  true,
	}}

	cuetdtest.Run(t, testCases, func(t *cuetdtest.T, tc *testCase) {
		ctx := t.M.CueContext()
		var inst *build.Instance
		if tc.lang == "" {
			inst = newInstance(t, tc.inst)
		} else {
			fsys := fstest.MapFS{
				"cue.mod/module.cue": {Data: fmt.Appendf(nil, "module: \"mod.test\"\nlanguage: version: %q\n", tc.lang)},
				"in.cue":             {Data: []byte("package p\n" + tc.inst)},
			}
			inst = cueload.Instances([]string{"."}, &cueload.Config{FS: fsys})[0]
			if inst.Err != nil {
				t.Fatal(inst.Err)
			}
		}
		base := ctx.BuildInstance(inst)
		vals := []cue.Value{base}
		for _, src := range tc.vals {
			vals = append(vals, ctx.CompileString(src))
		}
		reversed := slices.Clone(vals)
		slices.Reverse(reversed)
		empty := ctx.CompileString(`{}`)
		// Unifying the instance again, in either order, gives the same
		// result, as does unifying the result once more.
		for i, v := range []cue.Value{cue.Unify(vals...), cue.Unify(vals...), cue.Unify(reversed...)} {
			for j, v := range []cue.Value{v, cue.Unify(v, empty), cue.Unify(empty, v)} {
				err := v.Validate()
				if (err != nil) != tc.err {
					t.Errorf("result %d, unified again %d: Validate error %v, want error %v", i, j, err, tc.err)
				}
				err = v.Validate(cue.Concrete(true))
				if (err != nil) != tc.err {
					t.Errorf("result %d, unified again %d: concrete Validate error %v, want error %v", i, j, err, tc.err)
				}
				if err != nil || i == 2 {
					// Reordering the conjuncts reorders the fields.
					continue
				}
				b, err := v.MarshalJSON()
				if err != nil {
					t.Fatal(err)
				}
				t.Equal(string(b), tc.want)
			}
		}
	})

	// Unifying a result with the instance again adds nothing new, so each
	// step of a chain costs about the same, however long the chain.
	t.Run("Chain", func(t *testing.T) {
		ctx := cuecontext.New()
		base := ctx.BuildInstance(newInstance(t, `#A | #B, #A: {a: int, c: int}, #B: {b: int, c: int}`))
		step := func(n int) float64 {
			r := cue.Unify(base, ctx.CompileString(`{}`))
			for range n {
				r = cue.Unify(r, base)
			}
			return testing.AllocsPerRun(5, func() { cue.Unify(r, base) })
		}
		first, last := step(1), step(16)
		qt.Assert(t, qt.IsTrue(last < 2*first), qt.Commentf("allocations per step: %v after 1 step, %v after 16", first, last))
	})

	// A built instance unifies like the same source compiled, down to the
	// syntax and error positions of the results and of unifying them again.
	t.Run("LikeCompiled", func(t *testing.T) {
		tests := []struct{ src, other string }{
			{`a: 1, a: 2`, `b: 1`},
			{`x: {y: 1, y: 2}`, `z: 1`},
			{`1 & 2`, `{}`},
			{`a: int, b: a + 1`, `a: 1`},
			{`#D: a: 1, #D: a: 2, b: 1`, `c: 1`},
			{`int`, `int`},
			{`int`, `"s"`},
			{`#D, #D: int`, `int`},
			{`[1, 2]`, `[1, 2]`},
			{`matchN(1, [{a: int}, {b: int}])`, `a: 1`},
			{`matchN(1, [{a: int}, {b: int}])`, `1`},
			{`matchN(1, [{a: int}, {b: int}])`, `a: 1, b: 2`},
			{`#A | #B, #A: {kind: "a", a: int}, #B: {kind: "b", b: int}`, `{}`},
			{`#A | #B, #A: {kind: "a", a: int}, #B: {kind: "b", b: int}`, `kind: "a", b: 1`},
			{`#D, #D: a: int`, `a: 1`},
			{`#D, #D: a: int`, `b: 1`},
			{`a: int`, `a: "s"`},
		}
		show := func(v cue.Value) string {
			b, err := format.Node(v.Syntax(cue.Definitions(true), cue.Optional(true)))
			qt.Assert(t, qt.IsNil(err))
			return fmt.Sprintf("%s\nerr: %s", b, errors.Details(v.Validate(), nil))
		}
		ctx := cuecontext.New()
		probes := []cue.Value{ctx.CompileString(`zz: 1`), ctx.CompileString(`a: zz: 1`)}
		for _, test := range tests {
			t.Run(test.src+" & "+test.other, func(t *testing.T) {
				built := ctx.BuildInstance(newInstance(t, test.src))
				compiled := ctx.CompileString(test.src, cue.Filename("in.cue"))
				other := ctx.CompileString(test.other)
				for _, op := range []struct {
					name string
					f    func(v cue.Value) cue.Value
				}{
					{"Unify(v, other)", func(v cue.Value) cue.Value { return cue.Unify(v, other) }},
					{"Unify(other, v)", func(v cue.Value) cue.Value { return cue.Unify(other, v) }},
					{"UnifyAccept", func(v cue.Value) cue.Value { return v.UnifyAccept(other, ctx.CompileString(`_`)) }},
				} {
					got, want := op.f(built), op.f(compiled)
					qt.Check(t, qt.Equals(show(got), show(want)), qt.Commentf("%s", op.name))
					qt.Check(t, qt.Equals(show(cue.Unify(got, built)), show(cue.Unify(want, compiled))), qt.Commentf("Unify(%s, v)", op.name))
					for _, p := range probes {
						qt.Check(t, qt.Equals(show(cue.Unify(got, p)), show(cue.Unify(want, p))), qt.Commentf("Unify(%s, %v)", op.name, p))
						qt.Check(t, qt.Equals(show(cue.Unify(p, got)), show(cue.Unify(p, want))), qt.Commentf("Unify(%v, %s)", p, op.name))
					}
				}
			})
		}
	})
}

// TestBuildInstanceRetention tests whether the evaluated value of a built
// instance stays reachable once the caller drops it.
func TestBuildInstanceRetention(t *testing.T) {
	ctx := cuecontext.New()
	inst := newInstance(t, `a: int, b: a + 1`)

	// buildKeep builds inst and returns a weak pointer to its evaluated root
	// and what keep keeps of it. No other reference to the root outlives
	// its frame, even without optimizations.
	buildKeep := func(keep func(cue.Value) cue.Value) (weak.Pointer[adt.Vertex], cue.Value) {
		base := ctx.BuildInstance(inst)
		return weak.Make(value.Vertex(base)), keep(base)
	}

	tests := []struct {
		name string
		// keep returns what the caller keeps of the built instance.
		keep      func(cue.Value) cue.Value
		reachable bool
	}{{
		name:      "Dropped",
		keep:      func(cue.Value) cue.Value { return cue.Value{} },
		reachable: true, // The runtime keeps the evaluated instance.
	}, {
		name: "Unified",
		keep: func(v cue.Value) cue.Value {
			return cue.Unify(v, ctx.CompileString(`a: 1`))
		},
		reachable: true, // The runtime and the result keep the evaluated instance.
	}, {
		name: "UnifiedTwice",
		keep: func(v cue.Value) cue.Value {
			return cue.Unify(ctx.CompileString(`a: 1`), v, v)
		},
		reachable: true, // The runtime and the result keep the evaluated instance.
	}, {
		name: "UnifiedAccept",
		keep: func(v cue.Value) cue.Value {
			return v.UnifyAccept(ctx.CompileString(`a: 1`), ctx.CompileString(`a: _, b: _`))
		},
		reachable: true, // The runtime and the result keep the evaluated instance.
	}, {
		name: "Filled",
		keep: func(v cue.Value) cue.Value {
			return ctx.CompileString(`c: 1`).FillPath(cue.ParsePath("x"), v)
		},
		reachable: true, // The runtime keeps the evaluated instance.
	}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			evaluated, kept := buildKeep(test.keep)
			qt.Assert(t, qt.Equals(reachableAfterGC(evaluated), test.reachable),
				qt.Commentf("whether the evaluated instance is reachable"))
			// Both the Context, whose runtime caches the instance, and
			// what the caller keeps may hold the evaluated instance.
			runtime.KeepAlive(ctx)
			runtime.KeepAlive(kept)
		})
	}

	// A builtin unified with the instance checks whether unifying keeps it
	// alive while it evaluates the unification.
	unifyTests := []struct {
		name      string
		unify     func(base, probe cue.Value) cue.Value
		reachable bool
	}{{
		name:      "Unify",
		unify:     func(base, probe cue.Value) cue.Value { return cue.Unify(base, probe) },
		reachable: true, // The runtime and the unification keep the evaluated instance.
	}, {
		name:      "UnifyLast",
		unify:     func(base, probe cue.Value) cue.Value { return cue.Unify(probe, base) },
		reachable: true, // The runtime and the unification keep the evaluated instance.
	}, {
		name: "UnifyAccept",
		unify: func(base, probe cue.Value) cue.Value {
			return base.UnifyAccept(probe, ctx.CompileString(`a: _, b: _`))
		},
		reachable: true, // The runtime and the unification keep the evaluated instance.
	}, {
		name: "UnifyAcceptArg",
		unify: func(base, probe cue.Value) cue.Value {
			return probe.UnifyAccept(base, ctx.CompileString(`a: _, b: _`))
		},
		reachable: true, // The runtime and the unification keep the evaluated instance.
	}}
	for _, test := range unifyTests {
		t.Run("During"+test.name, func(t *testing.T) {
			var evaluated weak.Pointer[adt.Vertex]
			calls, reachable := 0, false
			probe := &adt.Vertex{}
			probe.AddConjunct(adt.MakeRootConjunct(nil, &adt.CallExpr{Fun: &adt.Builtin{
				Name:   "probe",
				Result: adt.TopKind,
				Func: func(adt.BuiltinCallContext) adt.Expr {
					// Encode evaluates the probe as well, before the build.
					if evaluated != (weak.Pointer[adt.Vertex]{}) {
						calls++
						reachable = reachableAfterGC(evaluated)
					}
					return &adt.Top{}
				},
			}}))
			probeValue := ctx.Encode(probe)
			var base cue.Value
			evaluated, base = buildKeep(func(v cue.Value) cue.Value { return v })
			kept := test.unify(base, probeValue)
			qt.Assert(t, qt.IsNil(kept.Err()))
			qt.Assert(t, qt.Not(qt.Equals(calls, 0)), qt.Commentf("the unification did not evaluate the probe"))
			qt.Assert(t, qt.Equals(reachable, test.reachable),
				qt.Commentf("whether the evaluated instance is reachable during the unification"))
		})
	}

	data, err := cue.Unify(ctx.BuildInstance(inst), ctx.CompileString(`a: 2`)).MarshalJSON()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(data), `{"a":2,"b":3}`))

	// A value derived from the instance keeps what was added to it.
	filled := ctx.BuildInstance(inst).FillPath(cue.ParsePath("a"), 3)
	data, err = filled.Unify(ctx.CompileString(`c: 1`)).MarshalJSON()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(data), `{"a":3,"b":4,"c":1}`))
}

// newInstance returns an instance whose only file, in.cue, holds src.
func newInstance(t testing.TB, src string) *build.Instance {
	t.Helper()
	inst := build.NewContext().NewInstance("", nil)
	//lint:ignore SA1019 AddFile is due to be renamed, not removed
	qt.Assert(t, qt.IsNil(inst.AddFile("in.cue", src)))
	return inst
}

// reachableAfterGC reports whether the target of p is still reachable after
// a few collections, in case a cleanup or finalizer has to release it first.
func reachableAfterGC[T any](p weak.Pointer[T]) bool {
	for range 3 {
		runtime.GC()
		if p.Value() == nil {
			return false
		}
	}
	return true
}

func TestUnifyAccept(t *testing.T) {
	type testCase struct {
		value string
		want  string
		// again is the result of unifying the result with #u, if any, and
		// then #u with the result, both accepting #accept as well.
		again string
		// conjuncts is how many values the first of those unifies.
		conjuncts int
		// operand is the path of the first operand, if not #v.
		operand string
		// raw is the raw syntax of the first of those, for a result which
		// is an error.
		raw string
		// open is the result of unifying a copy of the result as data with
		// #u, accepting #accept, and then the result as it is with the
		// field more, if any.
		open string
	}
	testCases := []testCase{{
		value: `#v: 4, #w: 4, #accept: int`,
		want:  `4`,
	}, {
		value: `#v: string, #w: "foo", #accept: string`,
		want:  `"foo"`,
	}, {
		value: `#v: {a: "foo"}, #w: {b: 4}, #accept: {a: string, b: int}`,
		want: `{
	a: "foo"
	b: 4
}`,
	}, {
		value: `#v: [string,  4], #w: ["foo", 4], #accept: [string, int, ...]`,
		want:  `["foo", 4]`,
	}, {
		value: `#v: {a: string, b: 1, _#hidden: int}, #w: {a: "foo"}, #accept: {...}`,
		want: `{
	a: "foo"
	b: 1
}`,
	}, {
		// Issue #2325: let should not result in a closedness error.
		value: `#accept: {
			...
		}
		#v: {}
		#w: {
			let foobar = {}
			 _fb: foobar
		}`,
		want: `{}`,
	}, {
		value: `
		#v: #v: "foo"
		#w: {b:1}
		#accept: {...}
		`,
		want: `{b: 1}`,
	}, {
		// A result stays open to what it was unified with.
		value: `#v: close({a: int}), #w: {b: 1}, #u: {c: 1}, #accept: {...}, data: {b: 1}`,
		want: `{
	a: int
	b: 1
}`,
		again: `{
	a: int
	b: 1
	c: 1
}
{
	a: int
	b: 1
	c: 1
}`,
		conjuncts: 3,
	}, {
		value: `#v: {a: int, s: x: int}, #w: {b: 1, s: y: 1}, #u: {c: 1, s: z: 1}, #accept: {...}, data: {b: 1}`,
		want: `{
	a: int
	s: {
		x: int
		y: 1
	}
	b: 1
}`,
		again: `{
	a: int
	s: {
		x: int
		y: 1
		z: 1
	}
	b: 1
	c: 1
}
{
	a: int
	s: {
		x: int
		y: 1
		z: 1
	}
	b: 1
	c: 1
}`,
		conjuncts: 3,
	}, {
		// A regular field holding a definition, which only its conjuncts
		// close.
		value:   `#V: {a: int}, v: #V, #w: {b: 1}, #u: {c: 1}, #accept: {...}, data: {a: 1}`,
		operand: "v",
		want: `{
	a: int
	b: 1
}`,
		again: `{
	a: int
	b: 1
	c: 1
}
{
	a: int
	b: 1
	c: 1
}`,
		conjuncts: 3,
	}, {
		// A definition within the operands, which closes a field of theirs.
		// TODO: add data to check that an operand unified as it is closes
		// the field again, which depends on the order of the conjuncts.
		value:   `#S: {x: int}, v: {s: #S}, #w: {s: y: 1}, #u: {s: z: 1}, #accept: {...}, more: {s: t: 1}`,
		operand: "v",
		want: `{
	s: {
		x: int
		y: 1
	}
}`,
		again: `{
	s: {
		x: int
		y: 1
		z: 1
	}
}
{
	s: {
		x: int
		y: 1
		z: 1
	}
}`,
		conjuncts: 3,
		open: `{
	s: {
		x: int
		y: 1
		z: 1
	}
}
{
	s: {
		x: int
		y: 1
		t: 1
	}
}`,
	}, {
		// A result which is an error stays a conjunct of what it is unified
		// into, whose syntax shows the error.
		value: `#v: {[string]: int}, #w: {c: "x"}, #u: {q: 1}, #accept: {...}`,
		want:  `_|_ // #v.c: conflicting values "x" and int (mismatched types string and int)`,
		again: `_|_ // #v.c: conflicting values "x" and int (mismatched types string and int)
_|_ // #u.c: conflicting values "x" and int (mismatched types string and int)`,
		conjuncts: 2,
		raw: `{
	_|_ // #v.c: conflicting values "x" and int (mismatched types string and int)
	q: 1
}`,
	}}

	matrix := cuetdtest.FullMatrix
	// adt.OpenGraphs = true
	// matrix[0].Flags.LogEval = 1
	// TODO(tdtest): use cuetest.Run when supported.

	matrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		tdtest.Run(t, testCases, func(t *cuetest.T, tc *testCase) {
			v := getValue(m, tc.value)
			if err := v.Err(); err != nil {
				t.Fatal(err)
			}
			x := v.LookupPath(cue.ParsePath(cmp.Or(tc.operand, "#v")))
			y := v.LookupPath(cue.ParsePath("#w"))
			a := v.LookupPath(cue.ParsePath("#accept"))
			z := x.UnifyAccept(y, a)
			if err := z.Err(); err != nil && tc.raw == "" {
				t.Fatal(err)
			}
			t.Equal(fmt.Sprint(z), tc.want)

			u := v.LookupPath(cue.ParsePath("#u"))
			if !u.Exists() {
				return
			}
			again := z.UnifyAccept(u, a)
			t.Equal(fmt.Sprintf("%v\n%v", again, u.UnifyAccept(z, a)), tc.again)
			_, args := again.Expr()
			t.Equal(len(args), tc.conjuncts)
			if tc.raw != "" {
				b, err := format.Node(again.Syntax(cue.Raw()))
				qt.Assert(t, qt.IsNil(err))
				t.Equal(string(b), tc.raw)
			}

			if more := v.LookupPath(cue.ParsePath("more")); more.Exists() {
				t.Equal(fmt.Sprintf("%v\n%v", z.Eval().UnifyAccept(u, a), cue.Unify(z, more)), tc.open)
			}

			// Unifying the result with either operand as it is closes it
			// again, in any order and beside the open data.
			d := v.LookupPath(cue.ParsePath("data"))
			if !d.Exists() {
				return
			}
			for i, closed := range []cue.Value{
				cue.Unify(z, x),
				cue.Unify(x, z),
				cue.Unify(z, y),
				cue.Unify(d, z, x),
				cue.Unify(z, d, x),
			} {
				if closed.Err() == nil {
					t.Errorf("%d: got %v, want an error", i, closed)
				}
			}
		})
	})
}

// TestConjunctDedup tests a case where the same expression is added within
// multiple Vertices. Normally, duplicate expressions happen when the same
// Vertex is unified into the same node multiple times. But when CUE is
// programmatically created, for instance through an API, the same expression
// may end up in different vertices. Such duplicate expressions, when dedupped,
// need to be handled similarly as when dedupping normal Vertices. This test
// tests this case.
//
// Issue #3829
func TestConjunctDedup(t *testing.T) {
	type testCase struct {
		value     string
		want      string
		conjuncts string // only tested if not ""
	}
	testCases := []testCase{{
		value: `
		#t: {} | {f1: int}
		#t: {f: string}
		`,
		want: `{f: string} | {
	f1: int
	f:  string
}`,
	}, {
		// Issue #3847
		value: `
		import "struct"

		#t: struct.MinFields(4)
		#t: struct.MaxFields(9)
		`,
		want:      `struct.MinFields(4) & struct.MaxFields(9)`,
		conjuncts: `[struct.MinFields(4) struct.MaxFields(9)]`,
	}}

	matrix := cuetdtest.FullMatrix
	matrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		tdtest.Run(t, testCases, func(t *cuetest.T, tc *testCase) {
			ctx := m.CueContext()
			tPath := cue.MakePath(cue.Def("#t"))
			vOrig := ctx.CompileString(tc.value).LookupPath(tPath)

			if err := vOrig.Err(); err != nil {
				t.Fatal(err)
			}

			_, args := vOrig.Expr()

			var v cue.Value
			for _, a := range args {
				v = v.UnifyAccept(a, vOrig)
				if err := v.Err(); err != nil {
					t.Fatal(errors.Details(v.Err(), nil))
				}
			}
			t.Equal(fmt.Sprint(v), tc.want)

			_, args = v.Expr()
			if tc.conjuncts == "" {
				return
			}
			t.Equal(fmt.Sprint(args), tc.conjuncts)
		})
	})
}

// TestIssue3826 tests that if the same value gets added through multiple paths,
// as can happen more readily through the API, that the deduplication of the
// conjuncts works as expected.
func TestIssue3826(t *testing.T) {
	cuetdtest.FullMatrix.Run(t, "test", func(t *testing.T, m *cuetdtest.M) {
		ctx := m.CueContext()

		v := ctx.CompileString(`
			_schema: _
			// _schema is spread, as the definition filled in below would
			// otherwise deny the fields declared beside the embedding.
			_schema...
			apiVersion: "foo"
			spec: group: "foo"
		`)
		schema := ctx.CompileString(`
			#Schema: spec!: group!: string
		`).LookupPath(cue.MakePath(cue.Def("#Schema")))

		v = v.FillPath(cue.MakePath(cue.Hid("_schema", "_")), schema)

		if err := v.Validate(); err != nil {
			t.Error(err)
		}
	})
}

// TestIssue4093 tests that a value that's a *adt.NodeLink
// under the hood can be formatted OK.
func TestIssue4093(t *testing.T) {
	cuetdtest.FullMatrix.Run(t, "test", func(t *testing.T, m *cuetdtest.M) {
		v := m.CueContext().CompileString(`x: #X, #X: int`)
		qt.Assert(t, qt.IsNil(v.Err()))
		v = v.LookupPath(cue.MakePath(cue.Str("x")))
		op, args := v.Expr()
		qt.Assert(t, qt.Equals(op, cue.SelectorOp))
		qt.Assert(t, qt.HasLen(args, 2))
		// Note: we see the entire value because the #X is represented
		// internally as a selector operation topLevelValue.#X
		// and we're looking at the first argument to that operation.
		// It's not clear why we see `x: int` not `x: #X`.
		s := fmt.Sprintf("%#v", args[0])
		qt.Assert(t, qt.Equals(s, "x:  int\n#X: int"))
	})
}

func TestIssue3985(t *testing.T) {
	// Evaluating this uses emptyNode. Ensure that it does not get assigned
	// a nodeContext.
	cuecontext.New(cuecontext.EvaluatorVersion(cuecontext.EvalV3)).CompileString(`a!: _, b: [for c in a if a != _|_ {}]`)

}

func TestIssue2293(t *testing.T) {
	ctx := cuecontext.New()
	c := `a: {}, a`
	v1 := ctx.CompileString(c)
	v2 := ctx.CompileString(c)

	v1.Unify(v2)
}

func closeAll(ctx *cue.Context, v cue.Value) cue.Value {
	path := cue.MakePath(cue.Def("#x"))
	return ctx.CompileString("#x: _").FillPath(path, v).LookupPath(path)
}

type editConfig struct {
	Edits []cue.Value `json:"edits,omitempty"`
}

// Modifying values can cause a mix of non-finalized nodes as children of
// a finalized parent. Ensure that this does not cause issues.
func TestAPIModifyingValues(t *testing.T) {
	ctx := cuecontext.New()

	v := ctx.CompileString(`
        edits: [{
            type: "replace"
            data!: "^wrong"
        }]
    `)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	closed := closeAll(ctx, ctx.EncodeType(editConfig{}))

	v = v.Unify(closed)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	var cfg editConfig
	if err := v.Decode(&cfg); err != nil {
		t.Fatal(err)
	}

	w := ctx.CompileString(`
        type!: "fill" | "replace"
        data!: _
    `)

	if err := w.Err(); err != nil {
		t.Fatal(err)
	}
	x := cfg.Edits[0]
	x = x.Unify(w)

	if err := x.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestEquals(t *testing.T) {
	testCases := []struct {
		a, b string
		want bool
	}{{
		`4`, `4`, true,
	}, {
		`"str"`, `2`, false,
	}, {
		`2`, `3`, false,
	}, {
		`[1]`, `[3]`, false,
	}, {
		`[{a: 1,...}]`, `[{a: 1,...}]`, true,
	}, {
		`[]`, `[]`, true,
	}, {
		`{
			a: b,
			b: a,
		}`,
		`{
			a: b,
			b: a,
		}`,
		true,
	}, {
		`{
			a: "foo",
			b: "bar",
		}`,
		`{
			a: "foo",
		}`,
		false,
	}, {
		// Ignore closedness
		`{ #Foo: { k: 1 }, a: #Foo }`,
		`{ #Foo: { k: 1 }, a: { k: 1 } }`,
		true,
	}, {
		// Ignore optional fields
		`{ #Foo: { k: 1 }, a: #Foo }`,
		`{ #Foo: { k: 1 }, a: { #Foo, i?: 1 } }`,
		true,
	}, {
		// Treat embedding as equal
		`{ a: 2, b: { 3 } }`,
		`{ a: { 2 }, b: 3 }`,
		true,
	}, {
		`{a: *1 | 2 | 3}`,
		`{a: 3 | *1}`,
		true,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()

			a := mustCompile(t, ctx, tc.a)
			b := mustCompile(t, ctx, tc.b)
			got := a.Equals(b)
			if got != tc.want {
				t.Errorf("got %v; want %v", got, tc.want)
			}
		})
	}
}

// TODO: options: disallow cycles.
func TestValidate(t *testing.T) {
	type valueFunc = func(ctx *cue.Context, v cue.Value) cue.Value
	at := func(path string) valueFunc {
		return func(_ *cue.Context, v cue.Value) cue.Value {
			return v.LookupPath(cue.ParsePath(path))
		}
	}
	testCases := []struct {
		desc string
		in   string
		err  bool
		opts []cue.Option

		// value, if set, derives the value to validate from the compiled one.
		value valueFunc
		// count, if set, is the number of errors to expect.
		count int
	}{{
		desc: "issue #51",
		in: `
		a: [string]: foo
		a: b: {}
		`,
		err: true,
	}, {
		desc: "concrete",
		in: `
		a: 1
		b: { c: 2, d: 3 }
		c: d: e: f: 5
		g?: int
		`,
		opts: []cue.Option{cue.Concrete(true)},
	}, {
		desc: "definition error",
		in: `
			#b: 1 & 2
			`,
		opts: []cue.Option{},
		err:  true,
	}, {
		desc: "definition error okay if optional",
		in: `
			#b?: 1 & 2
			`,
		opts: []cue.Option{},
	}, {
		desc: "definition with optional",
		in: `
			#b: {
				a: int
				b?: >=0
			}
		`,
		opts: []cue.Option{cue.Concrete(true)},
	}, {
		desc: "disjunction",
		in:   `a: 1 | 2`,
	}, {
		desc: "disjunction concrete",
		in:   `a: 1 | 2`,
		opts: []cue.Option{cue.Concrete(true)},
		err:  true,
	}, {
		desc: "incomplete",
		in:   `a: string`,
	}, {
		desc: "incomplete concrete",
		in:   `a: string`,
		opts: []cue.Option{cue.Concrete(true)},
		err:  true,
	}, {
		desc: "list",
		in:   `a: [{b: string}, 3]`,
	}, {
		desc: "list concrete",
		in:   `a: [{b: string}, 3]`,
		opts: []cue.Option{cue.Concrete(true)},
		err:  true,
	}, {
		desc: "allow cycles",
		in: `
			a: b - 100
			b: a + 100
			c: [c[1], c[0]]
			`,
	}, {
		desc: "disallow cycles",
		in: `
			a: b - 100
			b: a + 100
			c: [c[1], c[0]]
			`,
		opts: []cue.Option{cue.DisallowCycles(true)},
		err:  true,
	}, {
		desc: "builtins are okay",
		in: `
		import "time"

		a: { b: time.Duration } | { c: time.Duration }
		`,
	}, {
		desc: "comprehension error",
		in: `
			a: { if b == "foo" { field: 2 } }
			`,
		err: true,
	}, {
		desc: "ignore optional in schema",
		in: `
		#Schema1: {
			a?: int
		}
		instance1: #Schema1
		`,
		opts: []cue.Option{cue.Concrete(true)},
	}, {
		desc: "issue324",
		in: `
		import "encoding/yaml"

		x: string
		a: b: c: *["\(x)"] | _
		d: yaml.Marshal(a.b)
		`,
	}, {
		desc: "allow non-concrete values for definitions",
		in: `
		variables: #variables

		{[!~"^[.]"]: #job}

		#variables: [string]: int | string

		#job: ({a: int} | {b: int}) & {
			"variables"?: #variables
		}
		`,
	}, {
		// Ranging over the finalized struct m.e must leave its field a,
		// which shares forms.a, as it is.
		desc: "comprehension over a field sharing another value",
		in: `
		#Info: x?: string
		modes: [string]: e!: [_]: #Info
		modes: def: e: a: forms.a
		all: {
			for m in modes {
				for name, _ in m.e {
					e: (name): true
				}
			}
			for name, _ in forms {
				f: (name): true
			}
		}
		forms: [string]: #Info
		forms: a: {}
		`,
		opts: []cue.Option{cue.Concrete(true)},
	}, {
		desc: "reference to a structural cycle",
		in: `
		in: {a: b: a}
		ref: in
		`,
		value: at("ref"),
		err:   true,
	}, {
		desc: "dereferenced structural cycle",
		in: `
		in: {a: b: a}
		ref: in
		`,
		value: func(_ *cue.Context, v cue.Value) cue.Value {
			return cue.Dereference(v.LookupPath(cue.ParsePath("ref")))
		},
		err: true,
	}, {
		desc: "reference to a structural cycle with more fields",
		in: `
		in: {a: b: a}
		ref: in & {c: 1}
		`,
		value: at("ref"),
		err:   true,
	}, {
		desc: "reference to a structural cycle with an error of its own",
		in: `
		#D: {a: b: a}
		#E: {c?: int}
		ref: #D & #E & {typo: 1}
		`,
		value: at("ref"),
		err:   true,
		count: 2,
	}, {
		desc: "structural cycle referenced more than once",
		in: `
		in: {a: b: a}
		ref: [in, in]
		`,
		err:   true,
		count: 1,
	}, {
		desc: "comprehension with an error in a struct",
		in: `
		s: {a: 1 & 2}
		x: {if s {y: 1}}
		`,
		value: at("x"),
		err:   true,
	}, {
		desc: "expression with an error in a struct",
		in:   `s: {a: 1 & 2}`,
		value: func(ctx *cue.Context, v cue.Value) cue.Value {
			return ctx.BuildExpr(ast.NewCall(ast.NewIdent("s")), cue.Scope(v))
		},
		err: true,
	}, {
		desc: "evaluated struct with errors in its fields",
		in:   `{a: 1 & 2, b: 3 & 4}`,
		value: func(ctx *cue.Context, v cue.Value) cue.Value {
			return ctx.CompileString("{}").FillPath(cue.ParsePath("f"), v.Eval())
		},
		err:   true,
		count: 2,
	}, {
		desc: "same error held by many fields",
		in: `
		l: [1, 2, 3]
		for k, v in l {
			y: v
			let X = y * 4
			"\(k)": X
		}
		`,
		err:   true,
		count: 2,
	}, {
		desc: "same error reached through different references",
		in: `
		f: {
			in:  number
			out: in + 1
		}
		a: (f & {in: b}).out
		b: (f & {in: a}).out
		`,
		opts:  []cue.Option{cue.Concrete(true)},
		err:   true,
		count: 3,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.desc, func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()
			val := ctx.CompileString(tc.in, cue.Filename("validate"))
			if tc.value != nil {
				val = tc.value(ctx, val)
			}
			err := val.Validate(tc.opts...)
			if gotErr := err != nil; gotErr != tc.err {
				t.Errorf("got %v; want %v", err, tc.err)
			}
			if got := len(errors.Errors(err)); tc.count != 0 && got != tc.count {
				t.Errorf("got %d errors; want %d:\n%v", got, tc.count, errors.Details(err, nil))
			}
		})
	}
}

func TestPath(t *testing.T) {
	config := `
	a: b: c: 5
	b: {
		b1: 3
		b2: 4
		"b 3": 5
		"4b": 6
		l: [
			{a: 2},
			{c: 2},
		]
	}
	let x = c
	c: 5
	d: x
	`
	testCases := []struct {
		path []string
		// deref dereferences the looked-up value before taking its path.
		deref bool
		// wantErr asserts that Path reports an error rather than a valid path.
		wantErr bool
	}{{
		path: []string{"a", "b", "c"},
	}, {
		path: []string{"b", "l", "1", "c"},
	}, {
		path: []string{"b", `"b 3"`},
	}, {
		path: []string{"b", `"4b"`},
	}, {
		path:    []string{"d"},
		deref:   true,
		wantErr: true,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, strings.Join(tc.path, "."), func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()
			val := mustCompile(t, ctx, config)

			v := val.Lookup(tc.path[0])
			for _, e := range tc.path[1:] {
				if '0' <= e[0] && e[0] <= '9' {
					i, err := strconv.Atoi(e)
					if err != nil {
						t.Fatal(err)
					}
					iter, err := v.List()
					if err != nil {
						t.Fatal(err)
					}
					for c := 0; iter.Next(); c++ {
						if c == i {
							v = iter.Value()
							break
						}
					}
				} else if e[0] == '"' {
					v = v.Lookup(e[1 : len(e)-1])
				} else {
					v = v.Lookup(e)
				}
			}
			if tc.deref {
				v = cue.Dereference(v)
			}
			p := v.Path()
			if tc.wantErr {
				if p.Err() == nil {
					t.Errorf("got valid path %q; want an error path", p)
				}
				return
			}
			var got []string
			for _, sel := range p.Selectors() {
				got = append(got, sel.String())
			}
			if !reflect.DeepEqual(got, tc.path) {
				t.Errorf("got %v; want %v", got, tc.path)
			}
		})
	}
}

func TestValueLookup(t *testing.T) {
	config := `
		a: {
			a: 0
			b: 1
			c: 2
		}
		b: {
			d: a.a
			e: int
		}
	`

	strList := func(s ...string) []string { return s }

	testCases := []struct {
		config    string
		path      []string
		str       string
		notExists bool
	}{{
		config: "_|_",
		path:   strList(""),
		str:    "explicit error (_|_ literal) in source",
	}, {
		config: "_|_",
		path:   strList("a"),
		str:    "explicit error (_|_ literal) in source",
	}, {
		config: config,
		path:   strList(),
		str:    "{a:{a:0,b:1,c:2},b:{d:0,e:int}",
	}, {
		config: config,
		path:   strList("a", "a"),
		str:    "0",
	}, {
		config: config,
		path:   strList("a"),
		str:    "{a:0,b:1,c:2}",
	}, {
		config: config,
		path:   strList("b", "d"),
		str:    "0",
	}, {
		config:    config,
		path:      strList("c", "non-existing"),
		str:       "not found",
		notExists: true,
	}, {
		config: config,
		path:   strList("b", "d", "lookup in non-struct"),
		str:    "cannot use value 0 (type int) as struct",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.str, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.config).Lookup(tc.path...)
			if got := !v.Exists(); got != tc.notExists {
				t.Errorf("exists: got %v; want %v", got, tc.notExists)
			}

			got := value.OpContext(v).String(value.Vertex(v))
			if tc.str == "" {
				t.Fatalf("str empty, got %q", got)
			}
			if !strings.Contains(got, tc.str) {
				t.Errorf("\n got %v\nwant %v", got, tc.str)
			}
		})
	}
}

func cmpError(a, b error) bool {
	if a == nil {
		return b == nil
	}
	if b == nil {
		return a == nil
	}
	return a.Error() == b.Error()
}

// TODO: duplicate docs.
func TestValueDoc(t *testing.T) {
	const config = `
	// foobar defines at least foo.
	package foobar

	// A Foo fooses stuff.
	Foo: {
		// field1 is an int.
		field1: int

		field2: int

		// duplicate field comment
		dup3: int
	}

	// foos are instances of Foo.
	foos: [string]: Foo

	// My first little foo.
	foos: MyFoo: {
		// local field comment.
		field1: 0

		// Dangling comment.

		// other field comment.
		field2: 1

		// duplicate field comment
		dup3: int
	}

	bar: {
		// comment from bar on field 1
		field1: int
		// comment from bar on field 2
		field2: int // don't include this
	}

	baz: bar & {
		// comment from baz on field 1
		field1: int
		field2: int
	}
	`
	config2 := `
	// Another Foo.
	Foo: {}
	`

	cuetdtest.FullMatrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		ctx := m.CueContext()
		v1 := mustCompile(t, ctx, config)
		v2 := mustCompile(t, ctx, config2)
		both := v1.Unify(v2)

		testCases := []struct {
			val  cue.Value
			path string
			doc  string
		}{{
			val:  v1,
			path: "foos",
			doc:  "foos are instances of Foo.\n",
		}, {
			val:  v1,
			path: "foos MyFoo",
			doc:  "My first little foo.\n",
		}, {
			val:  v1,
			path: "foos MyFoo field1",
			doc: `local field comment.

field1 is an int.
`,
		}, {
			val:  v1,
			path: "foos MyFoo field2",
			doc:  "other field comment.\n",
		}, {
			// Duplicates are now removed.
			val:  v1,
			path: "foos MyFoo dup3",
			doc:  "duplicate field comment\n",
		}, {
			val:  v1,
			path: "bar field1",
			doc:  "comment from bar on field 1\n",
		}, {
			val:  v1,
			path: "baz field1",
			doc: `comment from baz on field 1

comment from bar on field 1
`,
		}, {
			val:  v1,
			path: "baz field2",
			doc:  "comment from bar on field 2\n",
		}, {
			val:  v2,
			path: "Foo",
			doc: `Another Foo.
`,
		}, {
			val:  both,
			path: "Foo",
			doc: `A Foo fooses stuff.

Another Foo.
`,
		}}
		for _, tc := range testCases {
			t.Run("field:"+tc.path, func(t *testing.T) {
				v := tc.val.Lookup(strings.Split(tc.path, " ")...)
				doc := docStr(v.Doc())
				if doc != tc.doc {
					t.Errorf("doc: got:\n%vwant:\n%v", doc, tc.doc)
				}
			})
		}
		want := "foobar defines at least foo.\n"
		if got := docStr(v1.Doc()); got != want {
			t.Errorf("pkg: got:\n%vwant:\n%v", got, want)
		}
	})
}

func docStr(docs []*ast.CommentGroup) string {
	doc := ""
	for _, d := range docs {
		if doc != "" {
			doc += "\n"
		}
		doc += d.Text()
	}
	return doc
}

// TODO: unwrap marshal error
// TODO: improve error messages
func TestMarshalJSON(t *testing.T) {
	type testCase struct {
		value string
		json  string
		err   string
	}
	testCases := []testCase{{
		value: `""`,
		json:  `""`,
	}, {
		value: `null`,
		json:  `null`,
	}, {
		value: `_|_`,
		err:   "explicit error (_|_ literal) in source",
	}, {
		value: `(a.b)
		a: {}`,
		err: "undefined field",
	}, {
		value: `true`,
		json:  `true`,
	}, {
		value: `false`,
		json:  `false`,
	}, {
		value: `bool`,
		err:   "cannot convert incomplete value",
	}, {
		value: `"str"`,
		json:  `"str"`,
	}, {
		value: `12_000`,
		json:  `12000`,
	}, {
		value: `12.000`,
		json:  `12.000`,
	}, {
		value: `12M`,
		json:  `12000000`,
	}, {
		value: `3.0e100`,
		json:  `3.0E+100`,
	}, {
		value: `0/0`,
		err:   "division undefined",
	}, {
		value: `[]`,
		json:  `[]`,
	}, {
		value: `[1, 2, 3]`,
		json:  `[1,2,3]`,
	}, {
		value: `[int]`,
		err:   `0: cannot convert incomplete value`,
	}, {
		value: `{}`,
		json:  `{}`,
	}, {
		value: `{a: 2, b: 3, c: ["A", "B"]}`,
		json:  `{"a":2,"b":3,"c":["A","B"]}`,
	}, {
		value: `{a: 2, b: 3, c: [string, "B"]}`,
		err:   `c.0: cannot convert incomplete value`,
	}, {
		value: `{a: [{b: [0, {c: string}] }] }`,
		err:   `a.0.b.1.c: cannot convert incomplete value`,
	}, {
		value: `{foo?: 1, bar?: 2, baz: 3}`,
		json:  `{"baz":3}`,
	}, {
		value: `{foo!: 1, bar: 2}`,
		err:   "cue: marshal error: foo: field is required but not present",
	}, {
		// Has an unresolved cycle, but should not matter as all fields involved
		// are optional
		value: `{foo?: bar, bar?: foo, baz: 3}`,
		json:  `{"baz":3}`,
	}, {
		// Issue #107
		value: `a: 1.0/1`,
		json:  `{"a":1.0}`,
	}, {
		// Issue #108: no longer supported.
		value: `
		a: int
		a: 1
		a: <2

		b: int
		b: 1
		b: <1.1

		c: int
		c: >1
		c: 2

		d: int
		d: >=1
		d: <=1.5
		d: 1

		e: int
		e: >=1
		e: <=1.32
		e: 1

		f: >=1.1 & <=1.1
		f: 1.1
		`,
		json: `{"a":1,"b":1,"c":2,"d":1,"e":1,"f":1.1}`,
	}, {
		value: `
		#Task: {
			{
				op:          "pull"
				tag:         *"latest" | string
				tagInString: tag + "dd"
			} | {
				op: "scratch"
			}
		}

		foo: #Task & {"op": "pull"}
		`,
		json: `{"foo":{"op":"pull","tag":"latest","tagInString":"latestdd"}}`,
	}, {
		// Issue #326
		value: `x: "\(string)": "v"`,
		err:   `cue: marshal error: x: invalid dynamic field key: invalid interpolation: non-concrete value string (type string)`,
	}, {
		// Issue #326
		value: `x: "\(bool)": "v"`,
		err:   `invalid interpolation`,
	}, {
		// Issue #326
		value: `
		x: {
			for k, v in y {
				"\(k)": v
			}
		}
		y: {}
		`,
		json: `{"x":{},"y":{}}`,
	}, {
		// Issue #326
		value: `
		x: {
			for k, v in y {
				"\(k)": v
			}
		}
		y: _
		`,
		err: `x: cannot range over y (incomplete type _)`,
	}, {
		value: `
		package foo

		#SomeBaseType: {
			"a" | "b"
			#AUTO: "z"
		}

		V1: ("x" | "y") | *"z"
		V2: ("x" | "y") | *#SomeBaseType.#AUTO
		`,
		err: "cue: marshal error: V2: cannot convert incomplete value \"|((string){ \\\"x\\\" }, (string){ \\\"y\\\" })\" to JSON",
	}}
	for i, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, fmt.Sprintf("%d/%v", i, tc.value), func(t *testing.T, m *cuetdtest.M) {
			val := getValue(m, tc.value)
			b, err := val.MarshalJSON()
			if !checkErr(t, err, tc.err, "MarshalJSON") {
				return
			}

			if got := string(b); got != tc.json {
				t.Errorf("\n got %v;\nwant %v", got, tc.json)
			}
		})
	}
}

func TestWalk(t *testing.T) {
	testCases := []struct {
		value string
		out   string
	}{{
		value: `""`,
		out:   `""`,
	}, {
		value: `null`,
		out:   `null`,
	}, {
		value: `_|_`,
		out:   "_|_(explicit error (_|_ literal) in source)",
	}, {
		value: `(a.b)
			a: {}`,
		out: `_|_(undefined field: b)`,
	}, {
		value: `true`,
		out:   `true`,
	}, {
		value: `false`,
		out:   `false`,
	}, {
		value: `bool`,
		out:   "bool",
	}, {
		value: `"str"`,
		out:   `"str"`,
	}, {
		value: `12_000`,
		out:   `12000`,
		// out:   `12_000`,
	}, {
		value: `12.000`,
		out:   `12.000`,
	}, {
		value: `12M`,
		out:   `12000000`,
		// out:   `12M`,
	}, {
		value: `3.0e100`,
		out:   `3.0e+100`,
		// out:   `3.0e100`,
	}, {
		value: `[]`,
		out:   `[]`,
	}, {
		value: `[1, 2, 3]`,
		out:   `[1,2,3]`,
	}, {
		value: `[int]`,
		out:   `[int]`,
	}, {
		value: `3 * [1, 2]`,
		out:   `_|_(Multiplication of lists is superseded by list.Repeat; see https://cuelang.org/e/v0.11-list-arithmetic)`,
	}, {
		value: `[7, 8] + [1, 2]`,
		out:   `_|_(Addition of lists is superseded by list.Concat; see https://cuelang.org/e/v0.11-list-arithmetic)`,
	}, {
		value: `{}`,
		out:   `{}`,
	}, {
		value: `{a: 2, b: 3, c: ["A", "B"]}`,
		out:   `{a:2,b:3,c:["A","B"]}`,
	}}
	for i, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, fmt.Sprintf("%d/%v", i, tc.value), func(t *testing.T, m *cuetdtest.M) {
			val := getValue(m, tc.value)
			buf := []byte{}
			stripComma := func() {
				if n := len(buf) - 1; buf[n] == ',' {
					buf = buf[:n]
				}
			}
			val.Walk(func(v cue.Value) bool {
				v = v.Eval()
				if !value.Vertex(v).Label.IsInt() {
					if k, ok := v.Label(); ok {
						buf = append(buf, k+":"...)
					}
				}
				switch v.Kind() {
				case cue.StructKind:
					buf = append(buf, '{')
				case cue.ListKind:
					buf = append(buf, '[')
				default:
					if b := value.Vertex(v).Bottom(); b != nil {
						s := debug.NodeString(value.OpContext(v), b, nil)
						buf = append(buf, fmt.Sprint(s, ",")...)
						return true
					}
					buf = append(buf, fmt.Sprint(v, ",")...)
				}
				return true
			}, func(v cue.Value) {
				switch v.Kind() {
				case cue.StructKind:
					stripComma()
					buf = append(buf, "},"...)
				case cue.ListKind:
					stripComma()
					buf = append(buf, "],"...)
				}
			})
			stripComma()
			if got := string(buf); got != tc.out {
				t.Errorf("\n got %v;\nwant %v", got, tc.out)
			}

			// Walking a value with no fields or elements allocates nothing,
			// such as an evaluation context.
			if k := val.Kind(); k != cue.StructKind && k != cue.ListKind {
				if n := testing.AllocsPerRun(10, func() { val.Walk(nil, nil) }); n != 0 {
					t.Errorf("allocs: got %v; want 0", n)
				}
			}
		})
	}
}

func TestReferencePath(t *testing.T) {
	testCases := []struct {
		input          string
		scope          string // compile input with this as its scope
		files          string // txtar archive of a package to use instead of input
		path           string
		want           string
		wantImportPath string
		alt            string

		// wantNoShare, if set, is the expected path without sharing.
		wantNoShare string
	}{{
		input: "v: w: x: _|_",
		path:  "v.w.x",
		want:  "",
	}, {
		input: "v: w: x: 2",
		path:  "v.w.x",
		want:  "",
	}, {
		input: "v: w: x: a, a: 1",
		path:  "v.w.x",
		want:  "a",
	}, {
		input: "v: w: x: a.b.c, a: b: c: 1",
		path:  "v.w.x",
		want:  "a.b.c",
	}, {
		// A default subsumed by a referenced value leaves a reference.
		input: "v: w: x: *1 | a, a: int",
		path:  "v.w.x",
		want:  "a",
		alt:   "int",
	}, {
		input: "if true { v: w: x: a, a: 1 }",
		path:  "v.w.x",
		want:  "a",
	}, {
		input: "v: w: x: w.a.b.c, v: w: a: b: c: 1",
		path:  "v.w.x",
		want:  "v.w.a.b.c",
	}, {
		input: `v: w: x: w.a.b.c, v: w: a: b: c: 1, #D: 3, opt?: 3, "v\(#D)": 3, X: {a: 3}, X`,
		path:  "v.w.x",
		want:  "v.w.a.b.c",
	}, {
		input: `
		v: w: x: w.a[bb]["c"]
		v: w: a: b: c: 1
		bb: "b"`,
		path: "v.w.x",
		want: "v.w.a.b.c",
	}, {
		input: `
		("\(y)")~(X): 1
		v: w: x: X // TODO: Move up for crash
		y: "foo"`,
		path: "v.w.x",
		want: "foo",
	}, {
		input: `
		v: w: _
		v: [string]~(X,_): x: a[X]
		a: w: 1`,
		path: "v.w.x",
		want: "a.w",
	}, {
		input: `v: {
			for t in src {
				w: "t\(t)": 1
				w: "\(t)": w["t\(t)"]
			}
		},
		src: ["x", "y"]`,
		path: "v.w.x",
		want: "v.w.tx",
	}, {
		input: `
		v: w: x: a
		a: 1
		for i in [] {
		}
		`,
		path: "v.w.x",
		want: "a",
	}, {
		// No path from the root addresses a comprehension's variables.
		input: `for k, _ in ["A"] { v: w: x: k }`,
		path:  "v.w.x",
		want:  "",
	}, {
		input: `for _, e in ["A"] { v: w: x: e }`,
		path:  "v.w.x",
		want:  "",
	}, {
		input: `if true let z = 1 { v: w: x: z }`,
		path:  "v.w.x",
		want:  "",
	}, {
		input: `
		@experiment(try)
		a: 1
		try z = a? { v: w: x: z }
		`,
		path: "v.w.x",
		want: "",
	}, {
		// Nor a value within a let field.
		// TODO(structureshare): the reference is lost when v.w shares X.a.
		input: `
		let X = {a: {b: 1, x: b}}
		v: w: X.a
		`,
		path:        "v.w.x",
		want:        "",
		wantNoShare: "v.w.b",
	}, {
		input: `
		v: w: close({x: a})
		a: 1
		`,
		path: "v.w.x",
		want: "a",
	}, {
		input: `
		import "math"

		v: w: x: math.Pi
		`,
		want:           "Pi",
		wantImportPath: "math",
		path:           "v.w.x",
		alt:            "3.14159265358979323846264338327950288419716939937510582097494459",
	}, {
		input: `
		import "time"

		time.RFC3339
		`,
		path:           "",
		want:           "RFC3339",
		wantImportPath: "time",
		alt:            `"2006-01-02T15:04:05Z07:00"`,
	}, {
		// A file embedding a reference to its scope.
		input: "x",
		scope: "x: 1",
		path:  "",
		want:  "x",
	}, {
		// Files which together only embed a reference are one.
		files: `
-- cue.mod/module.cue --
module: "example.com"
language: version: "v0.9.0"
-- doc.cue --
// Package x is documented here.
package x
-- root.cue --
package x

import "example.com/lib"

lib.X
-- lib/lib.cue --
package lib

X: {}
`,
		path:           "",
		want:           "X",
		wantImportPath: "example.com/lib",
		alt:            "{}",
	}, {
		// An embedding next to another file's declaration is not a reference.
		files: `
-- a.cue --
package x

#A: {c?: string}
-- root.cue --
package x

#A
`,
		path: "",
		want: "",
	},
	}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			tc := tc // each matrix entry may adjust its own copy
			if !m.Flags.Sharing && tc.wantNoShare != "" {
				tc.want = tc.wantNoShare
			}
			ctx := m.CueContext()

			var val cue.Value
			switch {
			case tc.files != "":
				val = loadFiles(t, m, tc.files)
			case tc.scope != "":
				scope := ctx.CompileString(tc.scope)
				val = ctx.CompileString(tc.input, cue.Filename("in"), cue.Scope(scope))
			default:
				val = ctx.CompileString(tc.input, cue.Filename("in"))
			}
			v := val.LookupPath(cue.ParsePath(tc.path))

			root, path := v.ReferencePath()
			if got := path.String(); got != tc.want {
				t.Errorf("\n got %v;\nwant %v", got, tc.want)
			}
			// A value which is no expression is no reference either, and
			// telling so needs no evaluation context.
			if op, _ := v.Expr(); tc.want == "" && op == cue.NoOp {
				if n := testing.AllocsPerRun(10, func() { v.ReferencePath() }); n != 0 {
					t.Errorf("ReferencePath allocated %v times, want 0", n)
				}
			}
			if tc.want != "" {
				want := "1"
				if tc.alt != "" {
					want = tc.alt
				}
				v := fmt.Sprint(root.LookupPath(path))
				if v != want {
					t.Errorf("path resolved to %s; want %s", v, want)
				}
				buildInst := root.BuildInstance()
				if buildInst == nil {
					t.Fatalf("no build instance found for reference path root")
				}
				if got, want := buildInst.ImportPath, tc.wantImportPath; got != want {
					t.Errorf("unexpected import path; got %q want %q", got, want)
				}
			}

			inst, a := v.Reference()
			if got := strings.Join(a, "."); got != tc.want {
				t.Errorf("\n got %v;\nwant %v", got, tc.want)
			}

			if tc.want != "" {
				want := "1"
				if tc.alt != "" {
					want = tc.alt
				}
				sels := make([]cue.Selector, len(a))
				for i, p := range a {
					sels[i] = cue.Str(p)
				}
				v := fmt.Sprint(inst.Value().LookupPath(cue.MakePath(sels...)))
				if v != want {
					t.Errorf("path resolved to %s; want %s", v, want)
				}
			}

			// Eval resolves references, so the result is no longer one.
			ev := v.Eval()
			if root, path := ev.ReferencePath(); root.Exists() || path.String() != "" {
				t.Errorf("after eval: got reference root exists=%v, path %q; want none",
					root.Exists(), path)
			}
		})
	}
}

// TestReferencePathNonIntegerIndex checks that a reference indexing a list
// with a non-integer number reports an invalid path.
func TestReferencePathNonIntegerIndex(t *testing.T) {
	v := cuecontext.New().CompileString("x: l[1.5], l: [1, 2]").LookupPath(cue.ParsePath("x"))
	_, p := v.ReferencePath()
	qt.Assert(t, qt.Equals(fmt.Sprint(p.Err()), "invalid number: 1.5: has fractional part"))
	qt.Assert(t, qt.Equals(p.String(), "_|_"))
}

func TestDereference(t *testing.T) {
	testCases := []struct {
		desc string
		in   string

		// path is looked up in the last disjunct of #E if there is one,
		// or otherwise in the root.
		path string

		want string

		// wantExpr, if set, is the expected operator and operands
		// of [cue.Value.Expr] on the looked-up value.
		wantExpr string
	}{{
		// Following the reference, the only disjunct which survives the
		// filtering of subsumed defaults in [cue.Value.Expr], would drop
		// the default, so the disjunction is left alone.
		desc: "DisjunctionWithDefault",
		in:   "v: *1 | a, a: int",
		path: "v",
		want: "*1 | int",
	}, {
		// TODO: want int; #T resolves in the original #E, which holds the
		// disjunction rather than the fields of its disjuncts.
		desc: "FieldOfEmbeddedDisjunct",
		in:   "#E: {#T: int, {} | {d: #T}}",
		path: "d",
		want: "_|_ // undefined field: #T",
	}, {
		// TODO: want int, as for FieldOfEmbeddedDisjunct.
		desc: "NestedFieldOfEmbeddedDisjunct",
		in:   "#E: {#T: int, {} | {d: {x: #T}}}",
		path: "d.x",
		want: "_|_ // undefined field: #T",
	}, {
		// TODO: want "& [int int]"; the operand #T is an error, as it
		// resolves in the original #E.
		desc:     "ExprOfFieldOfEmbeddedDisjunct",
		in:       "#E: {#T: int, {} | {d: #T & int}}",
		path:     "d",
		want:     "int",
		wantExpr: "& [#T int]",
	}, {
		// TODO: want int, as for FieldOfEmbeddedDisjunct.
		desc: "FieldOfCrossProductDisjunct",
		in:   "#E: {#T: int, ({} | {a: 1}) & ({} | {d: #T})}",
		path: "d",
		want: "_|_ // undefined field: #T",
	}, {
		// TODO: want int, as for FieldOfEmbeddedDisjunct.
		desc: "FieldOutsideEmbeddedDisjunct",
		in:   "#E: {#T: int, u: #T, {} | {d: 1}}",
		path: "u",
		want: "_|_ // undefined field: #T",
	}, {
		// TODO: want 1; #T resolves in the original s, which the disjunct
		// does not refine.
		desc: "FieldOfStructRefinedByDisjunct",
		in:   "#E: {s: {#T: int, u: #T}, {} | {s: #T: 1}}",
		path: "s.u",
		want: "int",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.desc, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.in)
			if e := v.LookupPath(cue.ParsePath("#E")); e.Exists() {
				op, ds := e.Eval().Expr()
				qt.Assert(t, qt.Equals(op, cue.OrOp))
				v = ds[len(ds)-1]
			}
			v = v.LookupPath(cue.ParsePath(tc.path))
			d := cue.Dereference(v)
			qt.Assert(t, qt.Equals(fmt.Sprint(d), tc.want))
			if tc.wantExpr != "" {
				op, args := v.Expr()
				qt.Assert(t, qt.Equals(fmt.Sprint(op, args), tc.wantExpr))
			}
		})
	}
}

func TestZeroValue(t *testing.T) {
	var v cue.Value
	qt.Assert(t, qt.IsNil(v.BuildInstance()))
	b, err := v.MarshalJSON()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(b), "null"))
}

// TestReferencePathEmbeddedImport is a regression test for
// https://cuelang.org/issue/4436: a reference reached through an embedded
// cross-package definition resolves into the imported package, whose root
// must map to its build instance.
func TestReferencePathEmbeddedImport(t *testing.T) {
	fsys := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{Data: []byte(`module: "example.com"
language: version: "v0.17.0"
`)},
		"lib/lib.cue": &fstest.MapFile{Data: []byte(`package lib

#Inner: X: int
#Outer: Inner: #Inner

#D: a?: string
bad: #D & {b: 2}
list: [#D & {b: 2}]
`)},
		"leaf/leaf.cue": &fstest.MapFile{Data: []byte(`package leaf

import "example.com/lib"

#MyLeaf: {
	lib.#Outer
	Extra: string
}
#Schema: lib.#Inner
`)},
	}
	insts := cueload.Instances([]string{"./leaf"}, &cueload.Config{FS: fsys})
	if err := insts[0].Err; err != nil {
		t.Fatal(err)
	}

	ctx := cuecontext.New()
	val := ctx.BuildInstance(insts[0])
	if err := val.Err(); err != nil {
		t.Fatal(err)
	}
	inner := val.LookupPath(cue.ParsePath("#MyLeaf.Inner"))

	root, path := inner.ReferencePath()
	if !root.Exists() {
		t.Fatal("no root found for reference path")
	}
	if got, want := path.String(), "#Inner"; got != want {
		t.Errorf("unexpected path; got %q want %q", got, want)
	}
	inst := root.BuildInstance()
	if inst == nil {
		t.Fatal("no build instance found for reference path root")
	}
	if got, want := inst.ImportPath, "example.com/lib"; got != want {
		t.Errorf("unexpected import path; got %q want %q", got, want)
	}
	// Evaluating leaf evaluates only part of lib; the root is all of lib,
	// with the errors it has when built on its own.
	for _, tc := range []struct{ path, err string }{
		{"bad", "bad.b: field not allowed"},
		{"list[0]", "list.0.b: field not allowed"},
	} {
		got := fmt.Sprint(root.LookupPath(cue.ParsePath(tc.path)).Err())
		if got != tc.err {
			t.Errorf("unexpected error at %s; got %q want %q", tc.path, got, tc.err)
		}
	}

	// Encoders compare roots, so lib has one root: its value when built on
	// its own, whether a reference resolves before or after that build.
	tests := []struct {
		path          string
		before, after bool
	}{
		{"#MyLeaf.Inner", true, true},
		{"#Schema", true, true},
	}
	resolve := func() (roots []cue.Value) {
		for _, tc := range tests {
			root, _ := val.LookupPath(cue.ParsePath(tc.path)).ReferencePath()
			roots = append(roots, root)
		}
		return roots
	}
	before := resolve()
	lib := ctx.BuildInstance(insts[0].Imports[0])
	after := resolve()
	for i, tc := range tests {
		if got := before[i] == lib; got != tc.before {
			t.Errorf("root of %s before building lib is the built lib: got %v want %v", tc.path, got, tc.before)
		}
		if got := after[i] == lib; got != tc.after {
			t.Errorf("root of %s after building lib is the built lib: got %v want %v", tc.path, got, tc.after)
		}
	}
}

func TestPos(t *testing.T) {
	testCases := []struct {
		value string
		pos   string
	}{{
		value: `
a: string
a: "foo"`,
		pos: "3:4",
	}, {
		value: `
a: x: string
a: x: "x"`,
		pos: "3:4",
	}, {
		// Prefer struct conjuncts with actual fields.
		value: `
a: [string]: string
a: x: "x"`,
		pos: "3:4",
	}, {
		value: `
a: [string]: [string]: string
a: x: y: "x"`,
		pos: "3:4",
	}, {
		value: `
a: [string]: [string]: [string]: string
a: x: y: z: "x"`,
		pos: "3:4",
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			c := m.CueContext()
			v := c.CompileString(tc.value)
			v = v.LookupPath(cue.ParsePath("a"))
			pos := v.Pos().String()
			if pos != tc.pos {
				t.Errorf("got %v; want %v", pos, tc.pos)
			}
		})
	}
}

func TestPathCorrection(t *testing.T) {
	testCases := []struct {
		input  string
		lookup func(t testing.TB, i cue.Value) cue.Value
		want   string
	}{{
		input: `
			a: b: {
				c: d: b
			}
			`,
		lookup: func(t testing.TB, i cue.Value) cue.Value {
			op, a := i.Lookup("a", "b", "c", "d").Expr()
			_ = op
			return a[0] // structural cycle errors.
		},
		want: "a",
	}, {

		// TODO: embedding: have field operators.
		input: `
			a: {
				{x: c}
				c: 3
			}
			`,
		lookup: func(t testing.TB, i cue.Value) cue.Value {
			op, a := i.Lookup("a").Expr()
			_ = op
			return a[0].Lookup("x")
		},
		want: "a.c",
	}, {

		// TODO: implement proper Elem()
		input: `
			a: b: [...T]
			a: b: [...T]
			T: int
			`,
		lookup: func(t testing.TB, i cue.Value) cue.Value {
			v, _ := i.Lookup("a", "b").Elem()
			_, a := v.Expr()
			return a[0]
		},
		want: "T",
	}, {
		input: `
				#S: {
					b?: [...#T]
					b?: [...#T]
				}
				#T: int
				`,
		lookup: func(t testing.TB, i cue.Value) cue.Value {
			v := i.LookupDef("#S")
			f, _ := v.LookupField("b")
			v, _ = f.Value.Elem()
			_, a := v.Expr()
			return a[0]
		},
		want: "#T",
	}, {
		input: `
		#S: {
			a?: [...#T]
			b?: [...#T]
		}
		#T: int
		`,
		lookup: func(t testing.TB, i cue.Value) cue.Value {
			v := i.LookupDef("#S")
			f, _ := v.LookupField("a")
			x := f.Value
			f, _ = v.LookupField("b")
			y := f.Value
			u := x.Unify(y)
			v, _ = u.Elem()
			_, a := v.Expr()
			return a[0]
		},
		want: "#T",
	}, {
		input: `
		#a: {
			close({}) | close({c: #T}) | close({d: string})
			#T: {b: 3}
		}
		`,
		lookup: func(t testing.TB, i cue.Value) cue.Value {
			f, _ := i.LookupField("#a")
			_, a := f.Value.Expr() // &
			_, a = a[0].Expr()     // |
			return a[1].Lookup("c")
		},
		want: "#a.#T",
	}, {
		input: `
		package foo

		#Struct: {
			#T: int

			{b?: #T}
		}`,
		want: "#Struct.#T",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			// Locate Struct
			i, _ := val.Fields(cue.Definitions(true))
			if !i.Next() {
				t.Fatal("no fields")
			}
			// Locate b, the second field
			i, _ = i.Value().Fields(cue.Definitions(true), cue.Optional(true))
			for range 2 {
				if !i.Next() {
					t.Fatal("no fields")
				}
			}
			v := i.Value()
			return v
		},
	}, {

		input: `
		package foo

		#A: #B: #T

		#T: {
			a: #S.#U
			#S: #U: {}
		}
		`,
		want: "#T.#S.#U",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			f, _ := val.LookupField("#A")
			f, _ = f.Value.LookupField("#B")
			v := f.Value
			v = cue.Dereference(v)
			v = v.Lookup("a")
			return v
		},
	}, {

		// TODO: record additionalItems in list
		input: `
			package foo

			#A: #B: #T

			#T: {
				a: [...#S]
				#S: {}
			}
			`,
		want: "#T.#S",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			f, _ := val.LookupField("#A")
			f, _ = f.Value.LookupField("#B")
			v := f.Value
			v = cue.Dereference(v)
			v, _ = v.Lookup("a").Elem()
			return v
		},
	}, {
		input: `
		#A: {
			b: #T
		}

		#T: {
			a: #S
			#S: {}
		}
		`,
		want: "#T.#S",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			f, _ := val.LookupField("#A")
			v := f.Value.Lookup("b")
			v = cue.Dereference(v)
			v = v.Lookup("a")
			return v
		},
	}, {
		input: `
			#Tracing: {
				#T: { address?: string }
				#S: { ip?: string }

				close({}) | close({
					t: #T
				}) | close({
					s: #S
				})
			}
			#X: {}
			#X // Disconnect top-level struct from the one visible by close.
			`,
		want: "#Tracing.#T",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			f, _ := val.LookupField("#Tracing")
			v := f.Value.Eval()
			_, args := v.Expr()
			v = args[1]
			v = v.Lookup("t")
			return v
		},
	}, {
		input: `
		x: { if true { v: a } }
		a: b
		b: 2
		`,
		want: "b",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			v := val.LookupPath(cue.ParsePath("x.v"))
			v = cue.Dereference(v)
			return v
		},
	}, {
		input: `
		package foo

		#A:{ if true { #B: #T } }

		#T: {
			a: #S.#U
			#S: #U: {}
		}
		`,
		want: "#T.#S.#U",
		lookup: func(t testing.TB, val cue.Value) cue.Value {
			f, _ := val.LookupField("#A")
			f, _ = f.Value.LookupField("#B")
			v := f.Value
			v = cue.Dereference(v)
			v = v.Lookup("a")
			return v
		},
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, "", func(t *testing.T, m *cuetdtest.M) {
			ctx := m.CueContext()

			val := ctx.CompileString(tc.input, cue.Filename("in"))
			v := tc.lookup(t, val)
			gotVal, ref := v.ReferencePath()
			if gotVal != val {
				t.Error("reference not in original instance")
			}
			gotPath := ref.String()
			if gotPath != tc.want {
				t.Errorf("got path %s; want %s", gotPath, tc.want)
			}
		})
	}
}

// func TestReferences(t *testing.T) {
// 	config1 := `
// 	a: {
// 		b: 3
// 	}
// 	c: {
// 		d: a.b
// 		e: c.d
// 		f: a
// 	}
// 	`
// 	config2 := `
// 	a: { c: 3 }
// 	b: { c: int, d: 4 }
// 	r: (a & b).c
// 	c: {args: s1 + s2}.args
// 	s1: string
// 	s2: string
// 	d: ({arg: b}).arg.c
// 	e: f.arg.c
// 	f: {arg: b}
// 	`
// 	testCases := []struct {
// 		config string
// 		in     string
// 		out    string
// 	}{
// 		{config1, "c.d", "a.b"},
// 		{config1, "c.e", "c.d"},
// 		{config1, "c.f", "a"},

// 		{config2, "r", "a.c b.c"},
// 		{config2, "c", "s1 s2"},
// 		// {config2, "d", "b.c"}, // TODO: make this work as well.
// 		{config2, "e", "f.arg.c"}, // TODO: should also report b.c.
// 	}
// 	for _, tc := range testCases {
// 		t.Run(tc.in, func(t *testing.T) {
// 			ctx, st := compileFile(t, tc.config)
// 			v := newValueRoot(ctx, st)
// 			for _, k := range strings.Split(tc.in, ".") {
// 				obj, err := v.structValFull(ctx)
// 				if err != nil {
// 					t.Fatal(err)
// 				}
// 				v = obj.Lookup(k)
// 			}
// 			got := []string{}
// 			for _, r := range v.References() {
// 				got = append(got, strings.Join(r, "."))
// 			}
// 			want := strings.Split(tc.out, " ")
// 			if !reflect.DeepEqual(got, want) {
// 				t.Errorf("got %v; want %v", got, want)
// 			}
// 		})
// 	}
// }

// checkErr checks that err contains str, or is nil when str is empty,
// and reports whether err is nil and no error was expected.
func checkErr(t *testing.T, err error, str, name string) bool {
	t.Helper()
	if err == nil {
		if str != "" {
			t.Errorf(`err:%s: got ""; want %q`, name, str)
		}
		return str == ""
	}
	return checkFailed(t, err, str, name)
}

// checkFailed is like [checkErr], but accepts a nil err even when str is set,
// for tests where the wanted error may come from a later step.
func checkFailed(t *testing.T, err error, str, name string) bool {
	t.Helper()
	if err != nil {
		got := err.Error()
		if str == "" {
			t.Fatalf(`err:%s: got %q; want ""`, name, got)
		}
		if !strings.Contains(got, str) {
			t.Errorf(`err:%s: got %q; want %q`, name, got, str)
		}
		return false
	}
	return true
}

func TestExpr(t *testing.T) {
	testCases := []struct {
		input string
		files string // txtar archive of a package to use instead of input
		path  string // path to lookup, defaults to "v" for input
		want  string
	}{{
		input: "v: 3",
		want:  "3",
	}, {
		// The files of a package are described together, as one file.
		files: `
-- a.cue --
package x

#A: {c?: string}
-- root.cue --
package x

#A
`,
		want: `&(.(〈〉 "#A") {#A:{c?:string}})`,
	}, {
		files: `
-- a.cue --
package x

a: 1
-- b.cue --
package x

b: a
`,
		want: `{a:1} & {b:a}`,
	}, {
		// Fields next to an embedding may refer to other files.
		files: `
-- a.cue --
package x

_A: {c?: string}
_B: 1
-- root.cue --
package x

_A
b: _B
`,
		want: `&(.(〈〉 "_A") {_A(:x):{c?:string},_B(:x):1,b:_B(:x)})`,
	}, {
		// A file declaring nothing leaves a single embedding.
		files: `
-- cue.mod/module.cue --
module: "example.com"
language: version: "v0.9.0"
-- doc.cue --
// Package x is documented here.
package x
-- root.cue --
package x

import "example.com/lib"

lib.#S
-- lib/lib.cue --
package lib

#S: {c?: string}
`,
		want: `.("example.com/lib" "#S")`,
	}, {
		input: "v: 3 + 4",
		want:  "+(3 4)",
	}, {
		input: "v: !a, a: bool",
		want:  `!(.(〈〉 "a"))`,
	}, {
		input: "v: !a, a: 3", // TODO: Should still look up.
		want:  `!(.(〈〉 "a"))`,
	}, {
		input: "v: 1 | 2 | 3 | *4",
		want:  "|(1 2 3 4)",
	}, {
		// A default subsumed by the other arm is dropped, leaving that arm.
		input: "v: *20 | int & >=1 & <=100",
		want:  "&(&(int >=(1)) <=(100))",
	}, {
		input: "v: int & >=1 | *5",
		want:  "&(int >=(1))",
	}, {
		input: "v: 2 & 5", // Allow even with error.
		want:  "&(2 5)",
	}, {
		input: "v: 2 | 5",
		want:  "|(2 5)",
	}, {
		input: "v: 2 && 5",
		want:  "&&(2 5)",
	}, {
		input: "v: 2 || 5",
		want:  "||(2 5)",
	}, {
		input: "v: 2 == 5",
		want:  "==(2 5)",
	}, {
		input: "v: !b, b: true",
		want:  `!(.(〈〉 "b"))`,
	}, {
		input: "v: 2 != 5",
		want:  "!=(2 5)",
	}, {
		input: "v: <5",
		want:  "<(5)",
	}, {
		input: "v: 2 <= 5",
		want:  "<=(2 5)",
	}, {
		input: "v: 2 > 5",
		want:  ">(2 5)",
	}, {
		input: "v: 2 >= 5",
		want:  ">=(2 5)",
	}, {
		input: "v: 2 =~ 5",
		want:  "=~(2 5)",
	}, {
		input: "v: 2 !~ 5",
		want:  "!~(2 5)",
	}, {
		input: "v: 2 + 5",
		want:  "+(2 5)",
	}, {
		input: "v: 2 - 5",
		want:  "-(2 5)",
	}, {
		input: "v: 2 * 5",
		want:  "*(2 5)",
	}, {
		input: "v: 2 / 5",
		want:  "/(2 5)",
	}, {
		input: "v: quo(2, 5)",
		want:  "()(quo 2 5)",
	}, {
		input: "v: rem(2, 5)",
		want:  "()(rem 2 5)",
	}, {
		input: "v: div(2, 5)",
		want:  "()(div 2 5)",
	}, {
		input: "v: mod(2, 5)",
		want:  "()(mod 2 5)",
	}, {
		input: "v: #Y..., #Y: {b: 2}",
		want:  `...(.(〈〉 "#Y"))`,
	}, {
		input: "v: {#Y..., a: 1}, #Y: {b: 2}",
		want:  `&(...(.(〈〉 "#Y")) {a:1})`,
	}, {
		input: "v: {#Y, a: 1}, #Y: {b: 2}",
		want:  `&(.(〈〉 "#Y") {a:1})`,
	}, {
		input: "v: a.b, a: b: 4",
		want:  `.(.(〈〉 "a") "b")`,
	}, {
		input: `v: a["b"], a: b: 3 `,
		want:  `[](.(〈〉 "a") "b")`,
	}, {
		input: "v: a[2:5], a: [1, 2, 3, 4, 5]",
		want:  `[:](.(〈〉 "a") 2 5)`,
	}, {
		// An omitted bound is the zero Value.
		input: "v: a[2:], a: [1, 2, 3, 4, 5]",
		want:  `[:](.(〈〉 "a") 2 <nil>)`,
	}, {
		input: "v: a[:5], a: [1, 2, 3, 4, 5]",
		want:  `[:](.(〈〉 "a") <nil> 5)`,
	}, {
		input: "v: len([])",
		want:  "()(len [])",
	}, {
		input: "v: a.b, a: { b: string }",
		want:  `.(.(〈〉 "a") "b")`,
	}, {
		input: `v: "Hello, \(x)! Welcome to \(place)", place: string, x: string`,
		want:  `\()("Hello, " .(〈〉 "x") "! Welcome to " .(〈〉 "place") "")`,
	}, {
		// Split out the reference, but ensure the split-off outer struct
		// remains valid.
		input: `v: { a, #b: 1 }, a: 2`,
		want:  `&(.(〈〉 "a") {int,#b:1})`,
	}, {
		// The result is an error, but the reference is still split off.
		input: `v: { a, b: 1 }, a: 2`,
		want:  `&(.(〈〉 "a") {b:1})`,
	}, {
		// Don't split off concrete values.
		input: `v: { "foo", #def: 1 }`,
		want:  `{"foo",#def:1}`,
	}, {
		input: `v: { {} | { a: #A, b: #B}, #A: {} | { c: int} }, #B: int | bool`,
		want:  `&(|({} {a:#A,b:#B}) {#A:({}|{c:int})})`,
	}, {
		input: `v: { {c: a}, b: a }, a: int`,
		want:  `&({c:a} {b:a})`,
	}, {
		input: `v: [...number] | *[1, 2, 3]`,
		// Filter defaults that are subsumed by another value.
		want: `[...number]`,
	}, {
		input: `v: or([1, 2, 3])`,
		want:  `|(1 2 3)`,
	}, {
		input: `v: or([])`,
		want:  `_|_(empty list in call to or)`,
	}, {
		input: `v: and([1, 2, 3])`,
		want:  `&(1 2 3)`,
	}, {
		input: `v: and([])`,
		want:  `_`,
	}, {
		//Issue #1245
		input: `
				x: *4 | int
				v: x | *7
				`,
		want: `|(.(〈〉 "x") 7)`,
	}, {
		// Issue #1119
		// Unwrap single embedded values.
		input: `v: {>30}`,
		want:  `>(30)`,
	}, {
		input: `v: {>30, <40}`,
		want:  `&(>(30) <(40))`,
	}, {
		input: `a: string, if true { v: a }`,
		want:  `.(〈〉 "a")`,
	}, {
		// Issue #4198: panic with opID mismatch when calling Expr() on LookupPath result.
		input: `
			x: #B & {
				y: [ 1 ]
			}

			#B: #A | []

			#A: {
				y?: [...int]
				...
			}
		`,
		path: "x.y",
		want: `&([1] [...int])`,
	}}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.input, func(t *testing.T, m *cuetdtest.M) {
			var v cue.Value
			if tc.files != "" {
				v = loadFiles(t, m, tc.files).LookupPath(cue.ParsePath(tc.path))
			} else {
				path := tc.path
				if path == "" {
					path = "v"
				}
				v = getValue(m, tc.input).LookupPath(cue.ParsePath(path))
			}
			got := exprStr(v)
			if tc.files != "" {
				// Each operand must evaluate in the scope of the package.
				_, operands := v.Expr()
				for _, o := range operands {
					if err := o.Validate(cue.Concrete(true)); err != nil {
						got += "; " + err.Error()
					}
				}
			}
			if got != tc.want {
				t.Errorf("\n got %v;\nwant %v", got, tc.want)
			}
		})
	}

	// The operands of an expression share one evaluation context, so each
	// one after the first costs few allocations.
	allocs := func(src string) float64 {
		v := cuecontext.New().CompileString(src).LookupPath(cue.ParsePath("v"))
		return testing.AllocsPerRun(10, func() { v.Expr() })
	}
	one := allocs(`v: "\(a)", a: int`)
	six := allocs(`v: "\(a)\(a)\(a)\(a)\(a)\(a)", a: int`)
	qt.Assert(t, qt.IsTrue(six < 3*one), qt.Commentf("allocations: %v for one interpolated value, %v for six", one, six))
}

// TestExprCallFuncFormat checks the formatting of the function operand of a
// builtin call returned by Value.Expr, across builtins with different result
// kinds. The bottom-result error builtin once formatted as "error()" while
// len, close, and div formatted as bare references. Issue #4133.
func TestExprCallFuncFormat(t *testing.T) {
	testCases := []struct {
		input string
		want  string
	}{
		{input: `len([1, 2])`, want: "len"},
		{input: `error("x")`, want: "error"},
		{input: `close({})`, want: "close"},
		{input: `div(2, 1)`, want: "div"},
	}
	for _, tc := range testCases {
		cuetdtest.FullMatrix.Run(t, tc.input, func(t *testing.T, m *cuetdtest.M) {
			v := getValue(m, tc.input)
			_, args := v.Expr()
			got := fmt.Sprintf("%v", args[0])
			if got != tc.want {
				t.Errorf("Expr() func operand for %q:\n got %q;\nwant %q", tc.input, got, tc.want)
			}
		})
	}
}

func exprStr(v cue.Value) string {
	if !v.Exists() {
		return "<nil>"
	}
	op, operands := v.Expr()
	if op == cue.NoOp {
		return compactRawStr(operands[0])
	}
	var s strings.Builder
	s.WriteString(op.String())
	s.WriteString("(")
	for i, v := range operands {
		if i > 0 {
			s.WriteString(" ")
		}
		s.WriteString(exprStr(v))
	}
	s.WriteString(")")
	return s.String()
}

func compactRawStr(v cue.Value) string {
	ctx := value.OpContext(v)
	cfg := &debug.Config{Compact: true, Raw: true}
	return debug.NodeString(ctx, value.Vertex(v), cfg)
}

func TestIsClosed(t *testing.T) {
	testCases := []struct {
		desc                string
		input               string
		path                string
		wantClosed          bool
		wantClosedRecursive bool
	}{
		{
			desc:                "open struct",
			input:               `x: {a: 1}`,
			path:                "x",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc:                "struct with close builtin",
			input:               `x: close({a: 1})`,
			path:                "x",
			wantClosed:          true,
			wantClosedRecursive: false,
		},
		{
			desc:                "definition",
			input:               `#X: {a: 1}`,
			path:                "#X",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "field in definition",
			input:               `#X: {a: {b: 1}}`,
			path:                "#X.a",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "structure sharing: definition reference",
			input:               `#X: {a: 1}, y: #X`,
			path:                "y",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "structure sharing: definition nested field",
			input:               `#X: {a: {b: 1}}, y: #X`,
			path:                "y.a",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "structure sharing: mixed open and closed",
			input:               `#X: {a: 1}, y: {b: 2, c: #X}`,
			path:                "y.c",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "structure sharing: open struct in closed",
			input:               `#X: {a: open}, open: {b: 1}, y: #X.a`,
			path:                "y",
			wantClosed:          true, // Inherits closed status from definition
			wantClosedRecursive: true, // Inherits closed status from definition
		},
		{
			desc:                "disjunction with close",
			input:               `x: close({a: 1}) | close({b: 2})`,
			path:                "x",
			wantClosed:          false, // Disjunction itself is not closed
			wantClosedRecursive: false,
		},
		{
			desc:                "disjunction with close and elimination",
			input:               `x: close({a: 1}) | close({b: 2}), x: a: 1`,
			path:                "x",
			wantClosed:          true,
			wantClosedRecursive: false,
		},
		{
			desc:                "disjunction with definition",
			input:               `#A: {a: 1}, #B: {b: 2}, x: #A | #B`,
			path:                "x",
			wantClosed:          false, // Disjunction itself is not closed
			wantClosedRecursive: false, // Disjunction itself is not closed
		},
		{
			desc:                "disjunction with mixed closedness",
			input:               `#A: {a: 1}, x: #A | {b: 2}`,
			path:                "x",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc:                "disjunction resolved to closed",
			input:               `#A: {a: 1}, #B: {b: 2}, x: (#A | #B) & {a: 1}`,
			path:                "x",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "nested definition in open struct",
			input:               `x: {#D: {a: 1}}`,
			path:                "x.#D",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "empty struct with close",
			input:               `x: close({})`,
			path:                "x",
			wantClosed:          true,
			wantClosedRecursive: false,
		},
		{
			desc:                "empty definition",
			input:               `#X: {}`,
			path:                "#X",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "close with pattern constraint",
			input:               `x: close({[string]: int})`,
			path:                "x",
			wantClosed:          true,
			wantClosedRecursive: false,
		},
		{
			desc:                "definition with pattern constraint",
			input:               `#X: {[string]: int}`,
			path:                "#X",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "multiple levels of structure sharing 1",
			input:               `#A: {a: 1}, #B: {b: #A}, y: #B.b`,
			path:                "y",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "multiple levels of structure sharing 2",
			input:               `#A: {a: 1}, x: {b: #A}, y: x.b`,
			path:                "y",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "multiple levels of structure sharing 3",
			input:               `#A: {a: {c: 1}}, x: {b: #A}, y: x.b.a`,
			path:                "y",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "multiple levels of structure sharing 4",
			input:               `a: {a: c: 1}, x: {#b: a}, y: x.#b.a`,
			path:                "y",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "scalar value (non-struct)",
			input:               `x: 42`,
			path:                "x",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc:                "list value",
			input:               `x: [1, 2, 3]`,
			path:                "x",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc: "default disjunction with closed values",
			input: `
				#A: {a: 1}
				#B: {b: 2}
				x: *#A | #B
			`,
			path:                "x",
			wantClosed:          false, // Disjunction itself is not closed
			wantClosedRecursive: false,
		},
		{
			desc: "nested disjunction in definition",
			input: `
				x: #X
				#X: {
					field: close({a: 1}) | close({b: 2})
				}
			`,
			path:                "x",
			wantClosed:          true, // Definition is closed
			wantClosedRecursive: true, // Definition is recursively closed
		},
		{
			desc: "triple disjunction all closed",
			input: `
				#A: {a: 1}
				#B: {b: 2}
				#C: {c: 3}
				x: #A | #B | #C
			`,
			path:                "x",
			wantClosed:          false, // Disjunction itself is not closed
			wantClosedRecursive: false,
		},
		{
			desc: "triple disjunction with one open",
			input: `
				#A: {a: 1}
				#B: {b: 2}
				x: #A | #B | {c: 3}
			`,
			path:                "x",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc:                "definition with disjunction of scalar and struct",
			input:               `#A: 1 | {a!: int}`,
			path:                "#A",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "closed list with definition elements",
			input:               `#A: {a: 1}, x: [#A, #A]`,
			path:                "x",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc:                "list element from definition",
			input:               `#A: {a: 1}, x: [#A, #A]`,
			path:                "x[0]",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition",
			input:               `#X: {a: 1}, y: #X...`,
			path:                "y",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a definition in a struct",
			input:               `#X: {a: 1}, y: {#X...}`,
			path:                "y",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a struct with close builtin in a struct",
			input:               `x: close({a: 1}), y: {x...}`,
			path:                "y",
			wantClosed:          false,
			wantClosedRecursive: false,
		},
		{
			desc:                "spread of a definition: nested field",
			input:               `#X: {a: {b: 1}}, y: {#X...}`,
			path:                "y.a",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a definition: structure sharing",
			input:               `#X: {a: 1}, x: #X..., y: x`,
			path:                "y",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a definition: disjunction with elimination",
			input:               `#A: {a: 1}, #B: {b: 2}, #X: #A | #B, y: #X... & {a: 1}`,
			path:                "y",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a list definition",
			input:               `#X: [{a: 1}], y: #X...`,
			path:                "y",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a definition in a definition",
			input:               `#X: {a: 1}, #Y: {b: #X...}`,
			path:                "#Y.b",
			wantClosed:          true, // The enclosing definition closes it again
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in an embedded definition",
			input:               `#X: {a: 1}, #Y: {b: #X...}, y: {#Y}`,
			path:                "y.b",
			wantClosed:          true, // The embedded definition closes it again
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in a unified definition",
			input:               `#X: {a: 1}, #Y: {b: #X...}, y: #Y & {}`,
			path:                "y.b",
			wantClosed:          true, // The unified definition closes it again
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition: field selected through the spread",
			input:               `#Y: {b: 1}, #X: {a: #Y}, y: #X...`,
			path:                "y.a",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a definition: inner spread selected through the spread",
			input:               `#D: {a: 1}, #Z: {d: #D...}, y: #Z...`,
			path:                "y.d",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a field holding a definition",
			input:               `#D: {a: 1}, #Z: {d: #D...}, x: {#Z}, y: x...`,
			path:                "y.d",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a field holding a definition: reference",
			input:               `#D: {a: 1}, #Z: {d: #D...}, x: {#Z}, y: x..., r: y.d`,
			path:                "r",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a unification with a definition",
			input:               `#D: {a: 1}, #Z: {d: #D...}, p: (#Z & {d: _})...`,
			path:                "p.d",
			wantClosed:          true, // incorrect: opened by the spread
			wantClosedRecursive: true, // incorrect: opened by the spread
		},
		{
			desc:                "spread of a definition in an embedded definition: reference",
			input:               `#X: {a: 1}, #Y: {b: #X...}, y: {#Y}, r: y.b`,
			path:                "r",
			wantClosed:          true, // The embedded definition closes it again
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in an embedded definition: references",
			input:               `#X: {a: 1}, #Y: {b: #X...}, y: {#Y}, r: y.b, r: y.b`,
			path:                "r",
			wantClosed:          true, // The embedded definition closes it again
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in an embedded definition: unified reference",
			input:               `#X: {a: 1}, #Y: {b: #X...}, y: {#Y}, r: y.b & {}`,
			path:                "r",
			wantClosed:          true, // The embedded definition closes it again
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in an embedded definition: selection from a unification",
			input:               `#D: {a: 1}, #Z: {d: #D...}, x: {#Z}, r: (x & {}).d`,
			path:                "r",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in an embedded definition: reference beside a spread",
			input:               `#D: {a: 1}, #Z: {d: #D...}, #E: {a: int}, x: {#Z}, r: {x.d, #E...}`,
			path:                "r",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in an embedded definition: reference unified with a spread",
			input:               `#D: {a: 1}, #Z: {d: #D...}, #E: {a: int}, x: {#Z}, r: #E... & x.d`,
			path:                "r",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a spread in an embedded definition",
			input:               `#X: {a: 1}, y: #X..., #V: {q: y}, r: {#V}`,
			path:                "r.q",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a spread in a unified definition: nested field",
			input:               `#X: {a: {b: 1}}, y: #X..., #V: {q: y}, r: #V & {}`,
			path:                "r.q.a",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition in a field allowed by a definition",
			input:               `#X: {a: 1}, #C: {b: _}, y: #C & {b: #X...}`,
			path:                "y.b",
			wantClosed:          true, // incorrect: #C allows any value for b
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a definition holding a spread",
			input:               `#X: {a: 1}, y: {#X...}, #W: y, r: #W`,
			path:                "r",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a definition holding a spread: nested field",
			input:               `#X: {a: {b: 1}}, y: {#X...}, #W: y, r: #W`,
			path:                "r.a",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a definition holding a spread: reference",
			input:               `#X: {a: 1}, y: {#X...}, #W: y, r: #W, s: r`,
			path:                "s",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a definition holding a spread: let",
			input:               `#X: {a: 1}, y: {#X...}, #W: y, let L = #W, r: L`,
			path:                "r",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a definition holding a spread: list element",
			input:               `#X: {a: 1}, y: {#X...}, #W: y, r: [#W][0]`,
			path:                "r",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "reference to a definition holding a spread: optional field",
			input:               `#X: {a: 1}, y: {#X...}, #W: {p?: y}, r: #W & {p: _}`,
			path:                "r.p",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
		{
			desc:                "spread of a definition unified with the definition",
			input:               `#X: {a: 1}, y: #X... & #X`,
			path:                "y",
			wantClosed:          true,
			wantClosedRecursive: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			cuetdtest.FullMatrix.Run(t, tc.input, func(t *testing.T, m *cuetdtest.M) {
				v := getValue(m, tc.input)

				v = v.LookupPath(cue.ParsePath(tc.path))

				if err := v.Err(); err != nil {
					t.Fatalf("unexpected error: %v", err)
				}

				qt.Check(t, qt.Equals(v.IsClosed(), tc.wantClosed))
				qt.Check(t, qt.Equals(v.IsClosedRecursively(), tc.wantClosedRecursive))

				if v.IsClosedRecursively() {
					qt.Check(t, qt.IsTrue(v.IsClosed()))
				}
			})
		})
	}
}
