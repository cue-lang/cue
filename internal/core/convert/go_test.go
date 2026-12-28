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

package convert_test

// TODO: generate tests from Go's json encoder.

import (
	"encoding"
	"encoding/json"
	"math/big"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/apd/v3"
	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/convert"
	"cuelang.org/go/internal/core/debug"
	"cuelang.org/go/internal/core/runtime"

	_ "cuelang.org/go/pkg"
)

type recursiveA struct {
	Next *recursiveA
	Val  int
}

type recursiveSlice [][]recursiveSlice

type recursivePtr *recursivePtr

type crossRefA struct {
	Y string
	B *crossRefB
}

type crossRefB struct {
	X int
	A *crossRefA
}

type sharedS struct {
	Other string
}

type sharedT struct {
	S  *sharedS
	S2 *sharedS
}

func mkBigInt(a int64) (v apd.Decimal) { v.SetInt64(a); return }

type textMarshaller struct {
	b string
}

func (t *textMarshaller) MarshalText() (b []byte, err error) {
	return []byte(t.b), nil
}

var _ encoding.TextMarshaler = &textMarshaller{}

type jsonMarshaller struct {
	b string
}

func (j *jsonMarshaller) MarshalJSON() ([]byte, error) {
	return []byte(`"` + j.b + `"`), nil
}

var _ json.Marshaler = &jsonMarshaller{}

type ptrError struct {
	msg string
}

func (e *ptrError) Error() string { return e.msg }

var _ error = &ptrError{}

// isZeroer reports zero when V is -1, disagreeing with the reflect zero
// value, so tests can tell that omitzero consults the IsZero method.
type isZeroer struct {
	V int
}

func (z isZeroer) IsZero() bool { return z.V == -1 }

// ptrIsZeroer is like isZeroer, but with a pointer receiver.
type ptrIsZeroer struct {
	V int
}

func (z *ptrIsZeroer) IsZero() bool { return z.V == -1 }

// Types to embed in Go structs. Like in encoding/json, the fields of an
// embedded struct are promoted, and any other embedded field is named after
// its type.
type (
	EmbedSlice  []int
	EmbedMap    map[string]int
	EmbedInt    int
	EmbedIface  any
	EmbedStruct struct{ A int }

	EmbedHello struct {
		Hello string `json:"hello"`
	}
	EmbedWorld struct {
		World string `json:"world"`
	}
	EmbedPtr        struct{ P int }
	EmbedString     string
	EmbedInner      struct{ X, Y int }
	EmbedOther      struct{ Y string }
	embedUnexported struct{ U int }

	// EmbedRef has a cue tag referring to a sibling field,
	// which must still be its sibling once promoted.
	// Other fields named b use yaml tags to avoid vet's check
	// for repeated json tags.
	EmbedRef struct {
		A int `json:"a" cue:"b+1"`
		B int `json:"b"`
	}
	EmbedRefB struct {
		B string `yaml:"b"`
	}
	EmbedRefInt struct {
		A int `json:"a" cue:"int"`
	}

	// EmbedInline is from https://cuelang.org/issue/1772.
	EmbedInline struct {
		EmbedHello `json:",inline"`
		EmbedWorld `json:",inline"`
	}
	EmbedRules struct {
		*EmbedPtr
		EmbedString
		embedUnexported
		EmbedHello `json:"named"`
		EmbedInner // X is hidden by the shallower X, and Y is ambiguous
		EmbedOther
		X string
	}

	// EmbedOption promotes the fields of struct fields via the json
	// option "embed", like encoding/json since Go 1.27, unless named.
	EmbedOption struct {
		Opt      EmbedHello    `json:",embed"`
		Ptr      *EmbedWorld   `json:",embed"`
		Named    EmbedHello    `json:"named,embed"`
		NamedPtr EmbedWorldPtr `json:",embed"` // a named pointer is a regular field
	}
	EmbedWorldPtr *EmbedWorld

	embedTextA struct{ A int }
	embedTextB struct{ B int }
	astFile    = ast.File
	// EmbedMethods embeds unexported types under tag names, which are
	// skipped as their methods cannot be called, like encoding/json.
	// This includes types which convert by their type rather than methods.
	EmbedMethods struct {
		embedTextA `json:"a"`
		embedTextB `json:"b"`
		*astFile   `json:"f"`
		Z          int
	}
)

func (embedTextA) MarshalText() ([]byte, error) { return []byte("a"), nil }
func (embedTextB) MarshalText() ([]byte, error) { return []byte("b"), nil }

// EmbedJSONMethods embeds unexported types under tag names whose methods
// encoding/json would call, so they are skipped: an UnmarshalJSON method,
// and IsZero with the "omitzero" option. IsZero alone does not count.
type EmbedJSONMethods struct {
	embedUnmarshal `json:"u"`
	embedZero      `json:"z,omitzero"`
	embedZeroKeep  `json:"k"`
	Z              int
}

type (
	embedUnmarshal struct{ U int }
	embedZero      struct{ X int }
	embedZeroKeep  struct{ K int }
)

func (*embedUnmarshal) UnmarshalJSON([]byte) error { return nil }
func (embedZero) IsZero() bool                     { return false }
func (embedZeroKeep) IsZero() bool                 { return false }

func TestConvert(t *testing.T) {
	type key struct {
		a int
	}
	type stringType string
	i34 := big.NewInt(34)
	d35 := mkBigInt(35)
	n36 := mkBigInt(-36)
	f37 := big.NewFloat(37.0000)
	r38 := big.NewRat(38, 1)
	r39 := big.NewRat(39, 2)
	r40 := big.NewRat(-4000, 100)
	r41 := big.NewRat(100, 1)
	d42, _, err := apd.NewFromString("1234567890123456789012345678901234567890123456789.5")
	qt.Assert(t, qt.IsNil(err))
	testCases := []struct {
		goVal interface{}
		want  string
	}{{
		nil, "(_){ _ }",
	}, {
		true, "(bool){ true }",
	}, {
		false, "(bool){ false }",
	}, {
		errors.New("oh noes"), "(_|_){\n  // [eval] oh noes\n}",
	}, {
		"foo", `(string){ "foo" }`,
	}, {
		"\x80", `(string){ "�" }`,
	}, {
		3, "(int){ 3 }",
	}, {
		uint(3), "(int){ 3 }",
	}, {
		uint8(3), "(int){ 3 }",
	}, {
		uint16(3), "(int){ 3 }",
	}, {
		uint32(3), "(int){ 3 }",
	}, {
		uint64(3), "(int){ 3 }",
	}, {
		int8(-3), "(int){ -3 }",
	}, {
		int16(-3), "(int){ -3 }",
	}, {
		int32(-3), "(int){ -3 }",
	}, {
		int64(-3), "(int){ -3 }",
	}, {
		float64(3), "(float){ 3.0 }",
	}, {
		float64(3.1), "(float){ 3.1 }",
	}, {
		float32(3.1), "(float){ 3.1 }",
	}, {
		uintptr(3), "(int){ 3 }",
	}, {
		&i34, "(int){ 34 }",
	}, {
		&f37, "(float){ 37.0 }",
	}, {
		big.NewFloat(1.2345678901234567), "(float){ 1.2345678901234567 }",
	}, {
		new(big.Float).SetInt(new(big.Int).Lsh(big.NewInt(1), 100)), "(float){ 1267650600228229401496703205376.0 }",
	}, {
		&d35, "(int){ 35 }",
	}, {
		&n36, "(int){ -36 }",
	}, {
		// A coefficient too large for apd to store inline.
		d42, "(float){ 1234567890123456789012345678901234567890123456789.5 }",
	}, {
		r38, "(int){ 38 }",
	}, {
		r39, "(float){ 19.5 }",
	}, {
		r40, "(int){ -40 }",
	}, {
		r41, "(int){ 100 }",
	}, {
		[]int{1, 2, 3, 4}, `(#list){
  0: (int){ 1 }
  1: (int){ 2 }
  2: (int){ 3 }
  3: (int){ 4 }
}`,
	}, {
		struct {
			A int
			B *int
		}{3, nil},
		"(struct){\n  A: (int){ 3 }\n}",
	}, {
		[]interface{}{}, "(#list){\n}",
	}, {
		[]interface{}{nil}, "(#list){\n  0: (_){ _ }\n}",
	}, {
		map[string]interface{}{"a": 1, "x": nil}, `(struct){
  a: (int){ 1 }
  x: (_){ _ }
}`,
	}, {
		map[string][]int{
			"a": {1},
			"b": {3, 4},
		}, `(struct){
  a: (#list){
    0: (int){ 1 }
  }
  b: (#list){
    0: (int){ 3 }
    1: (int){ 4 }
  }
}`,
	}, {
		map[bool]int{}, "(_|_){\n  // [eval] unsupported Go type for map key (bool)\n}",
	}, {
		map[struct{}]int{{}: 2}, "(_|_){\n  // [eval] unsupported Go type for map key (struct {})\n}",
	}, {
		map[int]int{1: 2}, `(struct){
  "1": (int){ 2 }
}`,
	}, {
		struct {
			a int
			b int
		}{3, 4},
		"(struct){\n}",
	}, {
		struct {
			A int
			B int `json:"-"`
			C int `json:",omitempty"`
			//lint:ignore SA5008 the field is named "-"
			D int `json:"-,"`
		}{3, 4, 0, 5},
		`(struct){
  A: (int){ 3 }
  "-": (int){ 5 }
}`,
	}, {
		struct {
			A int             `json:",omitzero"`
			B string          `json:",omitzero"`
			C struct{ X int } `json:",omitzero"`
			D int             `json:",omitzero"`
		}{D: 4},
		`(struct){
  D: (int){ 4 }
}`,
	}, {
		struct {
			T time.Time `json:",omitzero"`
			U time.Time `json:",omitzero"`
		}{U: time.Date(2019, 4, 1, 0, 0, 0, 0, time.UTC)},
		`(struct){
  U: (string){ "2019-04-01T00:00:00Z" }
}`,
	}, {
		struct {
			A isZeroer                   `json:",omitzero"` // IsZero true despite non-zero value
			B isZeroer                   `json:",omitzero"` // IsZero false despite zero value
			C ptrIsZeroer                `json:",omitzero"` // pointer receiver, non-addressable value
			D *isZeroer                  `json:",omitzero"` // nil pointer
			E *isZeroer                  `json:",omitzero"` // non-nil pointer, IsZero true
			F interface{ IsZero() bool } `json:",omitzero"` // non-nil interface, IsZero true
			G interface{ IsZero() bool } `json:",omitzero"` // non-nil interface holding a nil pointer
			H any                        `json:",omitzero"` // IsZero true, but not in the static type's method set
		}{A: isZeroer{-1}, C: ptrIsZeroer{-1}, E: &isZeroer{-1}, F: isZeroer{-1}, G: (*isZeroer)(nil), H: isZeroer{-1}},
		`(struct){
  B: (struct){
    V: (int){ 0 }
  }
  H: (struct){
    V: (int){ -1 }
  }
}`,
	}, {
		struct {
			A int
			B int
		}{3, 4},
		`(struct){
  A: (int){ 3 }
  B: (int){ 4 }
}`,
	}, {
		struct {
			A int `json:"a"`
			B int `yaml:"b"`
		}{3, 4},
		`(struct){
  a: (int){ 3 }
  b: (int){ 4 }
}`,
	}, {
		// Names in json tags follow encoding/json as of Go 1.28: a quote
		// in the name gives the Go name instead, and any other characters
		// are allowed. Names in yaml tags are not validated.
		struct {
			//lint:ignore SA5008 the odd name is what is being tested
			A int `json:"a'b"`
			B int `yaml:"b'c"`
			C int `json:"€ c,omitempty"`
			D int `json:"'d,e'"`
			//lint:ignore SA5008 the odd name is what is being tested
			E int `json:"\xff"`
		}{3, 4, 5, 6, 7},
		`(struct){
  A: (int){ 3 }
  "b'c": (int){ 4 }
  "€ c": (int){ 5 }
  D: (int){ 6 }
  "�": (int){ 7 }
}`,
	}, {
		// Like encoding/json, only the leading identifier of an option counts.
		struct {
			//lint:ignore SA5008 the odd option is what is being tested
			A int `json:"a,omitempty."`
			//lint:ignore SA5008 the odd option is what is being tested
			B int `json:"b,omitzero;x"`
			//lint:ignore SA5008 the odd option is what is being tested
			C int `json:"c,-omitempty"`
		}{},
		`(struct){
  c: (int){ 0 }
}`,
	}, {
		struct {
			A int    `json:"" yaml:"aa" protobuf:"bytes,1,opt,name=aa"`
			B int    `yaml:"cc" json:"bb" protobuf:"bytes,2,opt,name=aa"`
			C string `json:",omitempty" protobuf:"bytes,3,opt,name=foo"`
			D int    `yaml:"dd" protobuf:"varint,4,opt,name=foo"`
			E int    `protobuf:"varint,5,opt,name=ee,proto3"`
			F int    `protobuf:"fixed64,6,opt"`
		}{3, 4, "hello", 5, 6, 7},
		`(struct){
  A: (int){ 3 }
  bb: (int){ 4 }
  C: (string){ "hello" }
  dd: (int){ 5 }
  ee: (int){ 6 }
  F: (int){ 7 }
}`,
	}, {
		&struct{ A int }{3}, `(struct){
  A: (int){ 3 }
}`,
	}, {
		(*struct{ A int })(nil), "(_){ _ }",
	}, {
		time.Date(2019, 4, 1, 0, 0, 0, 0, time.UTC), `(string){ "2019-04-01T00:00:00Z" }`,
	}, {
		func() interface{} {
			type T struct {
				B int
			}
			type S struct {
				A string
				T
			}
			return S{}
		}(),
		`(struct){
  A: (string){ "" }
  B: (int){ 0 }
}`,
	}, {
		struct {
			EmbedSlice
			Z int
		}{EmbedSlice{1, 2}, 5},
		`(struct){
  EmbedSlice: (#list){
    0: (int){ 1 }
    1: (int){ 2 }
  }
  Z: (int){ 5 }
}`,
	}, {
		struct {
			EmbedMap
			Z int
		}{EmbedMap{"k": 1}, 5},
		`(struct){
  EmbedMap: (struct){
    k: (int){ 1 }
  }
  Z: (int){ 5 }
}`,
	}, {
		struct {
			EmbedInt
			Z int
		}{1, 5},
		`(struct){
  EmbedInt: (int){ 1 }
  Z: (int){ 5 }
}`,
	}, {
		struct {
			*EmbedInt
			Z int
		}{new(EmbedInt(1)), 5},
		`(struct){
  EmbedInt: (int){ 1 }
  Z: (int){ 5 }
}`,
	}, {
		struct {
			EmbedIface
			Z int
		}{"s", 5},
		`(struct){
  EmbedIface: (string){ "s" }
  Z: (int){ 5 }
}`,
	}, {
		struct {
			EmbedIface
			Z int
		}{EmbedStruct{1}, 5},
		`(struct){
  EmbedIface: (struct){
    A: (int){ 1 }
  }
  Z: (int){ 5 }
}`,
	}, {
		// A field named by a tag wins over an embedded field of the same name.
		struct {
			EmbedInt
			Z EmbedInt `json:"EmbedInt"`
		}{1, 2},
		`(struct){
  EmbedInt: (int){ 2 }
}`,
	}, {
		// Fields named by tags as the same name are ambiguous, so both are dropped.
		struct {
			A int `json:"X"`
			B int `yaml:"X"`
			Z int
		}{1, 2, 5},
		`(struct){
  Z: (int){ 5 }
}`,
	}, {
		EmbedMethods{astFile: &ast.File{}}, `(struct){
  Z: (int){ 0 }
}`,
	}, {
		EmbedJSONMethods{embedUnmarshal{1}, embedZero{2}, embedZeroKeep{3}, 4}, `(struct){
  k: (struct){
    K: (int){ 3 }
  }
  Z: (int){ 4 }
}`,
	}, {
		EmbedOption{Opt: EmbedHello{"h"}, NamedPtr: &EmbedWorld{"w"}}, `(struct){
  hello: (string){ "h" }
  named: (struct){
    hello: (string){ "" }
  }
  NamedPtr: (struct){
    world: (string){ "w" }
  }
}`,
	}, {
		EmbedInline{EmbedHello{"h"}, EmbedWorld{"w"}}, `(struct){
  hello: (string){ "h" }
  world: (string){ "w" }
}`,
	}, {
		EmbedRules{
			EmbedString:     "s",
			embedUnexported: embedUnexported{1},
			EmbedHello:      EmbedHello{"n"},
			EmbedInner:      EmbedInner{2, 3},
			EmbedOther:      EmbedOther{"o"},
			X:               "x",
		},
		`(struct){
  EmbedString: (string){ "s" }
  U: (int){ 1 }
  named: (struct){
    hello: (string){ "n" }
  }
  X: (string){ "x" }
}`,
	}, {
		EmbedRules{EmbedPtr: &EmbedPtr{4}},
		`(struct){
  P: (int){ 4 }
  EmbedString: (string){ "" }
  U: (int){ 0 }
  named: (struct){
    hello: (string){ "" }
  }
  X: (string){ "" }
}`,
	}, {
		struct {
			*EmbedStruct
			Z int
		}{&EmbedStruct{1}, 5},
		`(struct){
  A: (int){ 1 }
  Z: (int){ 5 }
}`,
	}, {
		struct {
			EmbedSlice `json:"s"`
			EmbedInt   `yaml:"i"`
		}{EmbedSlice{1}, 2},
		`(struct){
  s: (#list){
    0: (int){ 1 }
  }
  i: (int){ 2 }
}`,
	},
		{map[key]string{{a: 1}: "foo"},
			"(_|_){\n  // [eval] unsupported Go type for map key (convert_test.key)\n}"},
		{map[*textMarshaller]string{{b: "bar"}: "foo"},
			"(struct){\n  \"&{bar}\": (string){ \"foo\" }\n}"},
		{map[int]string{1: "foo"},
			"(struct){\n  \"1\": (string){ \"foo\" }\n}"},
		{map[string]encoding.TextMarshaler{"foo": nil},
			"(struct){\n  foo: (_){ _ }\n}"},
		{map[string]encoding.TextMarshaler{"foo": &textMarshaller{b: "bar"}},
			"(struct){\n  foo: (string){ \"bar\" }\n}"},
		{make(chan int),
			"(_|_){\n  // [eval] unsupported Go type (chan int)\n}"},
		{[]interface{}{func() {}},
			"(_|_){\n  // [eval] unsupported Go type (func())\n}"},
		{[]encoding.TextMarshaler{nil},
			"(#list){\n  0: (_){ _ }\n}"},
		{[]encoding.TextMarshaler{&textMarshaller{b: "bar"}},
			"(#list){\n  0: (string){ \"bar\" }\n}"},
		{stringType("\x80"), `(string){ "�" }`},
		{jsonMarshaller{b: "bar"}, `(string){ "bar" }`},
		{&jsonMarshaller{b: "bar"}, `(string){ "bar" }`},
		{textMarshaller{b: "bar"}, `(string){ "bar" }`},
		{ptrError{msg: "bad"}, "(_|_){\n  // [eval] bad\n}"},

		// A nil pointer encodes like an untyped nil, whatever its type
		// and wherever it appears.
		{(*big.Int)(nil), "(_){ _ }"},
		{[]*big.Int{nil}, "(#list){\n  0: (_){ _ }\n}"},
		{(*big.Rat)(nil), "(_){ _ }"},
		{(*big.Float)(nil), "(_){ _ }"},
		{(*apd.Decimal)(nil), "(_){ _ }"},
		{(*ast.File)(nil), "(_){ _ }"},
		{(*ast.Ident)(nil), "(_){ _ }"},
		{(*time.Time)(nil), "(_){ _ }"},
		{[]*time.Time{nil}, "(#list){\n  0: (_){ _ }\n}"},
		{map[string]*time.Time{"a": nil}, "(struct){\n  a: (_){ _ }\n}"},
		{(*jsonMarshaller)(nil), "(_){ _ }"},
		{(*textMarshaller)(nil), "(_){ _ }"},
		{(*ptrError)(nil), "(_){ _ }"},
		{(*cue.Value)(nil), "(_){ _ }"},

		// Cyclic Go values exceed the nesting limit.
		{func() any {
			n := &recursiveA{}
			n.Next = n
			return n
		}(), "(_|_){\n  // [eval] unsupported Go value: exceeded max nesting depth of 10000\n}"},
		{func() any {
			var x any
			x = &x
			return x
		}(), "(_|_){\n  // [eval] unsupported Go value: exceeded max nesting depth of 10000\n}"},
		{func() any {
			l := make([]any, 1)
			l[0] = l
			return l
		}(), "(_|_){\n  // [eval] unsupported Go value: exceeded max nesting depth of 10000\n}"},
		{func() any {
			m := map[string]any{}
			m["a"] = m
			return m
		}(), "(_|_){\n  // [eval] unsupported Go value: exceeded max nesting depth of 10000\n}"},
	}
	r := runtime.New()
	for _, tc := range testCases {
		ctx := adt.NewContext(r, &adt.Vertex{})
		t.Run("", func(t *testing.T) {
			v := convert.FromGoValue(ctx, tc.goVal, true)
			// The result does not alias the Go value,
			// so modifying the latter has no effect.
			if d, ok := tc.goVal.(*apd.Decimal); ok && d != nil {
				_, err := apd.BaseContext.Add(d, d, apd.New(1, 0))
				qt.Assert(t, qt.IsNil(err))
			}
			n, ok := v.(*adt.Vertex)
			if !ok {
				n = &adt.Vertex{BaseValue: v}
			}
			got := debug.NodeString(ctx, n, nil)
			qt.Assert(t, qt.Equals(got, tc.want))
		})
	}
}

// Go values and types nested up to 10000 levels deep convert, and anything
// deeper is an error, which also catches cyclic ones that would otherwise
// recurse without bound.
func TestConvertNestingLimit(t *testing.T) {
	// chain returns a linked list of n nodes, nested 2n levels deep,
	// as each node is a struct behind a pointer.
	chain := func(n int) *recursiveA {
		var head *recursiveA
		for range n {
			head = &recursiveA{Next: head}
		}
		return head
	}
	// pointers returns the zero value of n nested pointer types to int.
	pointers := func(n int) any {
		typ := reflect.TypeFor[int]()
		for range n {
			typ = reflect.PointerTo(typ)
		}
		return reflect.Zero(typ).Interface()
	}
	r := runtime.New()
	valueErr := func(goVal any) string {
		ctx := adt.NewContext(r, &adt.Vertex{})
		if b, ok := convert.FromGoValue(ctx, goVal, true).(*adt.Bottom); ok {
			return b.Err.Error()
		}
		return ""
	}
	typeErr := func(goTyp any) string {
		ctx := adt.NewContext(r, &adt.Vertex{})
		if _, err := convert.FromGoType(ctx, goTyp); err != nil {
			return err.Error()
		}
		return ""
	}
	qt.Assert(t, qt.Equals(valueErr(chain(5000)), ""))
	qt.Assert(t, qt.Equals(typeErr(pointers(10000)), ""))
	qt.Assert(t, qt.Equals(valueErr(chain(5001)), "unsupported Go value: exceeded max nesting depth of 10000"))
	qt.Assert(t, qt.Equals(typeErr(pointers(10001)), "unsupported Go type (int): exceeded max nesting depth of 10000"))
}

func TestX(t *testing.T) {
	t.Skip()

	x := []string{}

	r := runtime.New()
	ctx := adt.NewContext(r, &adt.Vertex{})

	v := convert.FromGoValue(ctx, x, false)
	// if err != nil {
	// 	t.Fatal(err)
	// }
	got := debug.NodeString(ctx, v, nil)
	t.Error(got)
}

func TestConvertType(t *testing.T) {
	testCases := []struct {
		goTyp       interface{}
		want        string
		expectError bool
	}{{
		goTyp: struct {
			A int      `cue:">=0&<100"`
			B *big.Int `cue:">=0"`
			C *big.Int
			D big.Int
			F *big.Float
		}{},
		want: `(struct){
  A: (int){ &(>=0, <100, int) }
  B: (int){ &(>=0, int) }
  C?: (int){ int }
  D: (int){ int }
  F?: (number){ number }
}`,
	}, {
		goTyp: &struct {
			A int16 `cue:">=0&<100"`
			B error `json:"b"`
			C string
			D bool
			F float64
			L []byte
			T time.Time
			G func()
		}{},
		want: `((null|struct)){ |(*(null){ null }, (struct){
    A: (int){ &(>=0, <100, int) }
    b: (null){ null }
    C: (string){ string }
    D: (bool){ bool }
    F: (number){ number }
    L?: ((null|bytes)){ |(*(null){ null }, (bytes){ bytes }) }
    T: (_){ _ }
  }) }`,
	}, {
		goTyp: struct {
			A int `json:",omitempty"`
			B int `json:",omitzero"`
			C int `json:"c,omitzero"`
		}{},
		want: `(struct){
  A?: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  B?: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  c?: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
}`,
	}, {
		goTyp: struct {
			A string `json:",omitempty" protobuf:"bytes,1,opt,name=foo"`
			B int    `protobuf:"varint,2,opt,name=bb"`
		}{},
		want: `(struct){
  A?: (string){ string }
  bb: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
}`,
	}, {
		goTyp: struct {
			A int `cue:"<"` // invalid
		}{},
		want:        "(_|_){// _|_(invalid tag \"<\" for field \"A\": expected operand, found 'EOF')\n}",
		expectError: true,
	}, {
		goTyp: struct {
			A int `json:"-"` // skip
			//lint:ignore SA5008 the field is named "-"
			N int `json:"-,"`
			D *apd.Decimal
			P ***apd.Decimal
			I interface{ Foo() }
			T string `cue:""` // allowed
			h int
		}{},
		want: `(struct){
  "-": (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  D?: (number){ number }
  P?: ((null|number)){ |(*(null){ null }, (number){ number }) }
  I?: (_){ _ }
  T: (string){ string }
}`,
	}, {
		goTyp: struct {
			A int8 `cue:"C-B"`
			B int8 `cue:"C-A,opt"`
			C int8 `cue:"A+B"`
		}{},
		want: "(struct){\n  A: (_|_){\n    // [incomplete] A: non-concrete value int8 in operand to -:\n    //     <field:>:1:1\n    // A: cannot reference optional field: B:\n    //     <field:>:1:3\n  }\n  B?: (_|_){\n    // [incomplete] B: non-concrete value int8 in operand to -:\n    //     <field:>:1:1\n  }\n  C: (_|_){\n    // [incomplete] C: non-concrete value int8 in operand to +:\n    //     <field:>:1:1\n    // C: cannot reference optional field: B:\n    //     <field:>:1:3\n  }\n}",
	}, {
		goTyp: struct {
			EmbedSlice
			*EmbedInt
			EmbedIface
		}{},
		want: `(struct){
  EmbedSlice?: ((null|list)){ |(*(null){ null }, (list){
    }) }
  EmbedInt?: ((null|int)){ |(*(null){ null }, (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }) }
  EmbedIface?: (_){ _ }
}`,
	}, {
		goTyp: struct {
			EmbedInt
			Z string `json:"EmbedInt"`
			A int    `json:"X"`
			B int    `yaml:"X"`
		}{},
		want: `(struct){
  EmbedInt: (string){ string }
}`,
	}, {
		goTyp: EmbedMethods{},
		want: `(struct){
  _EmbedMethods_0: (struct){
    Z: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  }
  Z: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
}`,
	}, {
		goTyp: EmbedOption{},
		want: `(struct){
  _EmbedOption_0: (struct){
    hello: (string){ string }
    world?: (string){ string }
    named: ~(_EmbedHello_0)
    NamedPtr: ((null|struct)){ |(*(null){ null }, (struct){
        world: (string){ string }
      }) }
  }
  _EmbedHello_0: (struct){
    hello: (string){ string }
  }
  _EmbedWorld_0: (struct){
    world: (string){ string }
  }
  hello: (string){ string }
  world?: (string){ string }
  named: ~(_EmbedHello_0)
  NamedPtr: ((null|struct)){ |(*(null){ null }, (struct){
      world: (string){ string }
    }) }
}`,
	}, {
		// A cue tag on a field whose fields are promoted via the json option
		// "embed" has no struct value left to constrain.
		goTyp: struct {
			Opt EmbedPtr `json:",embed" cue:"{P: >0}"`
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for field \"Opt\", whose fields are promoted)\n}",
		expectError: true,
	}, {
		// Even when no promoted fields are left.
		goTyp: struct {
			Opt struct{} `json:",embed" cue:"_|_"`
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for field \"Opt\", whose fields are promoted)\n}",
		expectError: true,
	}, {
		goTyp: struct {
			EmbedPtr `cue:"{P: >0}"`
			P        int
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for field \"EmbedPtr\", whose fields are promoted)\n}",
		expectError: true,
	}, {
		goTyp: EmbedInline{},
		want: `(struct){
  _EmbedInline_0: (struct){
    hello: (string){ string }
    world: (string){ string }
  }
  hello: (string){ string }
  world: (string){ string }
}`,
	}, {
		goTyp: EmbedRules{},
		want: `(struct){
  _EmbedRules_0: (struct){
    P?: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
    EmbedString: (string){ string }
    U: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
    named: ~(_EmbedHello_0)
    X: (string){ string }
  }
  _EmbedHello_0: (struct){
    hello: (string){ string }
  }
  P?: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  EmbedString: (string){ string }
  U: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  named: ~(_EmbedHello_0)
  X: (string){ string }
}`,
	}, {
		goTyp: struct{ EmbedRef }{},
		want: `(struct){
  a: (_|_){
    // [incomplete] a: non-concrete value int64 in operand to +:
    //     <field:>:1:1
  }
  b: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
}`,
	}, {
		goTyp: struct {
			EmbedRef
			B string `yaml:"b"`
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for promoted field \"a\": reference \"b\" resolves to a different field)\n}",
		expectError: true,
	}, {
		goTyp: struct {
			EmbedRef
			EmbedRefB
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for promoted field \"a\": reference \"b\" resolves to a different field)\n}",
		expectError: true,
	}, {
		goTyp: struct{ EmbedRefInt }{},
		want: `(struct){
  a: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
}`,
	}, {
		goTyp: struct {
			EmbedRefInt
			I int `yaml:"int"`
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for promoted field \"a\": reference \"int\" resolves to a different field)\n}",
		expectError: true,
	}, {
		// A cue tag on a field whose fields are promoted
		// has no struct value left to constrain.
		goTyp: struct {
			EmbedInner `cue:"{X: >0}"`
		}{},
		want:        "(_|_){// _|_(unsupported cue tag for field \"EmbedInner\", whose fields are promoted)\n}",
		expectError: true,
	}, {
		goTyp: []string{},
		want: `((null|list)){ |(*(null){ null }, (list){
  }) }`,
	}, {
		goTyp: [4]string{},
		want: `(#list){
  0: (string){ string }
  1: (string){ string }
  2: (string){ string }
  3: (string){ string }
}`,
	}, {
		goTyp:       []func(){},
		want:        "(_|_){// _|_(unsupported Go type (func()))\n}",
		expectError: true,
	}, {
		goTyp: map[string]struct{ A map[string]uint }{},
		want: `((null|struct)){ |(*(null){ null }, (struct){
  }) }`,
	}, {
		goTyp:       map[float32]int{},
		want:        "(_|_){// _|_(unsupported Go type for map key (float32))\n}",
		expectError: true,
	}, {
		goTyp:       map[int]map[float32]int{},
		want:        "(_|_){// _|_(unsupported Go type for map key (float32))\n}",
		expectError: true,
	}, {
		goTyp:       map[int]func(){},
		want:        "(_|_){// _|_(unsupported Go type (func()))\n}",
		expectError: true,
	}, {
		goTyp:       time.Now, // a function
		want:        "(_|_){// _|_(unsupported Go type (func() time.Time))\n}",
		expectError: true,
	}, {
		goTyp: struct {
			Foobar string `cue:"\"foo,bar\",opt"`
		}{},
		want: `(struct){
  Foobar?: (string){ "foo,bar" }
}`,
	}, {
		goTyp: struct {
			Foobar string `cue:"\"foo,opt,bar\""`
		}{},
		want: `(struct){
  Foobar: (string){ "foo,opt,bar" }
}`,
	}, {
		// Recursive Go types which are not structs exceed the nesting limit.
		goTyp:       recursiveSlice(nil),
		want:        "(_|_){// _|_(unsupported Go type ([]convert_test.recursiveSlice): exceeded max nesting depth of 10000)\n}",
		expectError: true,
	}, {
		goTyp:       recursivePtr(nil),
		want:        "(_|_){// _|_(unsupported Go type (convert_test.recursivePtr): exceeded max nesting depth of 10000)\n}",
		expectError: true,
	}}

	r := runtime.New()

	for _, tc := range testCases {
		t.Run("", func(t *testing.T) {
			ctx := adt.NewContext(r, &adt.Vertex{})
			v, err := convert.FromGoType(ctx, tc.goTyp)
			got := debug.NodeString(ctx, v, nil)
			if got != tc.want {
				t.Errorf("\n got %q;\nwant %q", got, tc.want)
			}
			if tc.expectError && err == nil {
				t.Errorf("\n expected an error but didn't get one")
			} else if !tc.expectError && err != nil {
				t.Errorf("\n got unexpected error: %v", err)
			}
			if err == nil && !tc.expectError {
				val, _ := ctx.Evaluate(&adt.Environment{}, v)
				if bot, ok := val.(*adt.Bottom); ok {
					t.Errorf("\n unexpected error when evaluating result of conversion: %v", bot)
				}
			}
		})
	}
}

func TestFromGoTypeRecursive(t *testing.T) {
	r := runtime.New()

	testCases := []struct {
		name  string
		goTyp any
		want  string
	}{{
		name:  "self-recursive",
		goTyp: recursiveA{},
		want: `(struct){
  _recursiveA_0: (struct){
    Next?: (null){ null }
    Val: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
  }
  Next?: ((null|struct)){ |(*(null){ null }, (struct){
      Next?: ((null|struct)){ |(*(null){ null }, (struct){
          Next?: (null){ null }
          Val: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
        }) }
      Val: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
    }) }
  Val: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
}`,
	}, {
		name:  "mutually-recursive",
		goTyp: crossRefA{},
		want: `(struct){
  _crossRefA_0: (struct){
    Y: (string){ string }
    B?: ((null|struct)){ |(*(null){ null }, (struct){
        X: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
        A?: (null){ null }
      }) }
  }
  _crossRefB_0: (struct){
    X: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
    A?: ((null|struct)){ |(*(null){ null }, (struct){
        Y: (string){ string }
        B?: (null){ null }
      }) }
  }
  Y: (string){ string }
  B?: ((null|struct)){ |(*(null){ null }, (struct){
      X: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
      A?: ((null|struct)){ |(*(null){ null }, (struct){
          Y: (string){ string }
          B?: ((null|struct)){ |(*(null){ null }, (struct){
              X: (int){ &(>=-9223372036854775808, <=9223372036854775807, int) }
              A?: ((null|struct)){ |(*(null){ null }, (struct){
                  Y: (string){ string }
                  B?: (null){ null }
                }) }
            }) }
        }) }
    }) }
}`,
	}, {
		name:  "shared-type",
		goTyp: sharedT{},
		want: `(struct){
  _sharedT_0: (struct){
    S?: ((null|struct)){ |(*(null){ null }, (struct){
        Other: (string){ string }
      }) }
    S2?: ((null|struct)){ |(*(null){ null }, (struct){
        Other: (string){ string }
      }) }
  }
  _sharedS_0: (struct){
    Other: (string){ string }
  }
  S?: ((null|struct)){ |(*(null){ null }, (struct){
      Other: (string){ string }
    }) }
  S2?: ((null|struct)){ |(*(null){ null }, (struct){
      Other: (string){ string }
    }) }
}`,
	}}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := adt.NewContext(r, &adt.Vertex{})
			v, err := convert.FromGoType(ctx, tc.goTyp)
			if err != nil {
				t.Fatal(err)
			}
			got := debug.NodeString(ctx, v, nil)
			if got != tc.want {
				t.Errorf("\n got %q;\nwant %q", got, tc.want)
			}
			val, _ := ctx.Evaluate(&adt.Environment{}, v)
			if bot, ok := val.(*adt.Bottom); ok {
				t.Errorf("unexpected error when evaluating: %v", bot)
			}
		})
	}
}

func TestFromGoTypeConcurrent(t *testing.T) {
	// Note: there is a pre-existing race in compile.Expr which mutates
	// cached AST nodes. This test verifies that astFromGoType itself
	// (the AST construction) does not race, by checking that concurrent
	// calls complete without panicking or producing errors.
	// The -race flag may still detect the compile.Expr race which is
	// outside the scope of this fix.
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := runtime.New()
			ctx := adt.NewContext(r, &adt.Vertex{})
			_, err := convert.FromGoType(ctx, recursiveA{})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
}
