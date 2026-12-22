// Copyright 2025 CUE Authors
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
	"fmt"
	"maps"
	"math/big"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"weak"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	cueload "cuelang.org/go/cue/load"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/internal/core/adt"
	cueruntime "cuelang.org/go/internal/core/runtime"
	"cuelang.org/go/internal/value"
	"github.com/go-quicktest/qt"
)

// The tests in this file verify that cue.Value operations are safe for
// concurrent use. They are designed to trigger the race detector if
// there is a problem.
//
// Many of these are regression tests for https://github.com/cue-lang/cue/issues/2733.

// The race detector reports two unsynchronized accesses even if they do not
// overlap, and values are evaluated on first use, so a few calls per worker
// are as likely to find a race as many.
const (
	concurrentWorkers    = 10
	concurrentIterations = 5
)

// TestConcurrentValueAccess tests that cue.Value read operations are race-free
// when called concurrently on a shared finalized value.
// This is a regression test for https://github.com/cue-lang/cue/issues/2733
func TestConcurrentValueAccess(t *testing.T) {
	ctx := cuecontext.New()

	// Create a value similar to what http.Serve would use
	v := ctx.CompileString(`
		listenAddr: "localhost:0"
		routing: {
			path: "/test/{id}"
			method: "GET"
		}
		request: {
			method: string
			url: string
			body: bytes
			form: [string]: [...string]
			header: [string]: [...string]
			pathValues: [string]: string
		}
		response: {
			body: *"default" | bytes
			statusCode: *200 | int
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	listenPath := cue.ParsePath("listenAddr")
	pathPath := cue.ParsePath("routing.path")
	requestPath := cue.ParsePath("request")
	respBodyPath := cue.ParsePath("response.body")

	// Simulate concurrent request handling by calling cue.Value methods
	// that would be used in the serve handler.
	runConcurrent(t, func() {
		// Operations that http.Serve uses:
		// 1. LookupPath + String
		addr, err := v.LookupPath(listenPath).String()
		if err != nil {
			t.Error(err)
			return
		}
		if addr != "localhost:0" {
			t.Errorf("unexpected addr: %s", addr)
			return
		}

		// 2. LookupPath + Exists + String
		if p := v.LookupPath(pathPath); p.Exists() {
			s, err := p.String()
			if err != nil {
				t.Error(err)
				return
			}
			if s != "/test/{id}" {
				t.Errorf("unexpected path: %s", s)
				return
			}
		}

		// 3. Path()
		_ = v.Path()

		// 4. FillPath (creates new value)
		filled := v.FillPath(requestPath, map[string]any{
			"method": "GET",
			"url":    "/test/123",
			"body":   []byte("test body"),
		})
		if err := filled.Err(); err != nil {
			t.Error(err)
			return
		}

		// 5. LookupPath on filled value + Bytes
		body := filled.LookupPath(respBodyPath)
		if body.Exists() {
			_, err := body.Bytes()
			if err != nil {
				// Expected - default is string not bytes
			}
		}

		// 6. Default() - known race point
		resp := v.LookupPath(respBodyPath)
		if d, ok := resp.Default(); ok {
			_, _ = d.String()
		}
	})
}

// TestConcurrentg tests concurrent EncodeType on a shared context.
// This triggers a panic ("invalid Node type <nil>") due to a race in
// exprToVertex when called concurrently.
func TestConcurrentEncodeType(t *testing.T) {
	ctx := cuecontext.New()
	type S struct {
		Name string `json:"name"`
		Age  int    `json:"age"`
		Next *S     `json:"next,omitempty"`
	}

	runConcurrent(t, func() {
		v := ctx.EncodeType(S{})
		if err := v.Err(); err != nil {
			t.Error(err)
		}
	})

}

// TestConcurrentDefault tests that Default() is safe for concurrent use.
// This was one of the primary race conditions reported in #2733:
// Vertex.DefaultDisjunct() modifies the Conjuncts slice without synchronization.
func TestConcurrentDefault(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: *1 | int
		b: *"hello" | string
		c: *true | bool
		d: *"default" | "other"
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")
	cPath := cue.ParsePath("c")
	dPath := cue.ParsePath("d")

	runConcurrent(t, func() {
		if d, ok := v.LookupPath(aPath).Default(); ok {
			n, _ := d.Int64()
			if n != 1 {
				t.Errorf("unexpected default for a: %d", n)
			}
		}
		if d, ok := v.LookupPath(bPath).Default(); ok {
			s, _ := d.String()
			if s != "hello" {
				t.Errorf("unexpected default for b: %s", s)
			}
		}
		if d, ok := v.LookupPath(cPath).Default(); ok {
			b, _ := d.Bool()
			if b != true {
				t.Errorf("unexpected default for c: %v", b)
			}
		}
		if d, ok := v.LookupPath(dPath).Default(); !ok {
			t.Error("no default for d")
		} else if s, _ := d.String(); s != "default" {
			t.Errorf("unexpected default for d: %s", s)
		}
	})

}

// TestConcurrentDisjunctions tests concurrent access to values with disjunctions,
// which internally use Default() and can race on Conjuncts slices.
func TestConcurrentDisjunctions(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: *1 | 2 | 3
		b: "x" | "y" | *"z"
		c: *[1, 2] | [...int]
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")
	cPath := cue.ParsePath("c")

	runConcurrent(t, func() {
		d, _ := v.LookupPath(aPath).Default()
		_ = d.Kind()

		d, _ = v.LookupPath(bPath).Default()
		_ = d.Kind()

		d, _ = v.LookupPath(cPath).Default()
		_ = d.Kind()
	})

}

// TestConcurrentSyntax tests that Syntax() is safe for concurrent use.
// This triggers Race 2 from #2733: Runtime.SetBuildData/BuildData
// accessing the loaded map without synchronization.
func TestConcurrentSyntax(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: b: c: 1
		d: e: f: "hello"
		g: h: i: true
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		_ = v.Syntax()
		_ = v.Syntax(cue.Final())
		_ = v.Syntax(cue.Concrete(true))
		_ = v.Syntax(cue.Raw())
	})

}

// TestConcurrentFillPath tests concurrent FillPath operations on the same value.
func TestConcurrentFillPath(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		request: {
			method: string
			url: string
			body: bytes
		}
		response: {
			body: *"default" | bytes
			statusCode: *200 | int
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	requestPath := cue.ParsePath("request")
	respBodyPath := cue.ParsePath("response.body")

	runConcurrent(t, func() {
		filled := v.FillPath(requestPath, map[string]any{
			"method": "GET",
			"url":    "/test/123",
			"body":   []byte("test body"),
		})
		if err := filled.Err(); err != nil {
			t.Error(err)
			return
		}
		body := filled.LookupPath(respBodyPath)
		if body.Exists() {
			_, _ = body.Bytes()
		}
	})

}

// TestConcurrentFillPathComprehension is a regression test for
// https://cuelang.org/issue/4351: concurrent FillPath on a
// schema that contains a comprehension referencing the filled path.
func TestConcurrentFillPathComprehension(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		input!: _
		out: [for x in input { x }]
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	in := ctx.CompileString(`[1, 2, 3]`)
	inputPath := cue.MakePath(cue.Str("input"))
	outPath := cue.MakePath(cue.Str("out"))

	runConcurrent(t, func() {
		filled := v.FillPath(inputPath, in)
		if err := filled.LookupPath(outPath).Validate(); err != nil {
			t.Error(err)
		}
	})
}

// TestConcurrentFillPathCrossContext tests FillPath using values from
// different contexts.
func TestConcurrentFillPathCrossContext(t *testing.T) {
	ctx1 := cuecontext.New()
	ctx2 := cuecontext.New()

	v1 := ctx1.CompileString(`
		a: int
		b: string
	`)
	v2 := ctx2.CompileString(`
		x: 42
		y: "hello"
	`)
	if err := v1.Err(); err != nil {
		t.Fatal(err)
	}
	if err := v2.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")
	xPath := cue.ParsePath("x")
	yPath := cue.ParsePath("y")

	runConcurrent(t, func() {
		xVal := v2.LookupPath(xPath)
		filled := v1.FillPath(aPath, xVal)
		if err := filled.Err(); err != nil {
			t.Error(err)
			return
		}
		n, err := filled.LookupPath(aPath).Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if n != 42 {
			t.Errorf("unexpected a: %d", n)
		}

		yVal := v2.LookupPath(yPath)
		filled2 := v1.FillPath(bPath, yVal)
		if err := filled2.Err(); err != nil {
			t.Error(err)
			return
		}
		s, err := filled2.LookupPath(bPath).String()
		if err != nil {
			t.Error(err)
			return
		}
		if s != "hello" {
			t.Errorf("unexpected b: %s", s)
		}
	})

}

// TestConcurrentUnify tests concurrent Unify operations.
func TestConcurrentUnify(t *testing.T) {
	ctx := cuecontext.New()
	schema := ctx.CompileString(`{
		name: string
		age: int
	}`)
	data := ctx.CompileString(`{
		name: "Alice"
		age: 30
	}`)
	if err := schema.Err(); err != nil {
		t.Fatal(err)
	}
	if err := data.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		result := schema.Unify(data)
		if err := result.Err(); err != nil {
			t.Error(err)
			return
		}
		name, err := result.LookupPath(cue.ParsePath("name")).String()
		if err != nil {
			t.Error(err)
			return
		}
		if name != "Alice" {
			t.Errorf("unexpected name: %s", name)
		}
	})

}

// TestConcurrentUnifyCrossContext tests unification of values from
// different contexts.
func TestConcurrentUnifyCrossContext(t *testing.T) {
	ctx1 := cuecontext.New()
	ctx2 := cuecontext.New()

	schema := ctx1.CompileString(`{
		name: string
		age: int
		score: *100 | int
	}`)
	data := ctx2.CompileString(`{
		name: "Bob"
		age: 25
	}`)
	if err := schema.Err(); err != nil {
		t.Fatal(err)
	}
	if err := data.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		result := schema.Unify(data)
		if err := result.Err(); err != nil {
			t.Error(err)
			return
		}
		name, err := result.LookupPath(cue.ParsePath("name")).String()
		if err != nil {
			t.Error(err)
			return
		}
		if name != "Bob" {
			t.Errorf("unexpected name: %s", name)
		}
		age, err := result.LookupPath(cue.ParsePath("age")).Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if age != 25 {
			t.Errorf("unexpected age: %d", age)
		}
	})

}

// TestConcurrentMarshalJSON tests concurrent JSON marshaling.
func TestConcurrentMarshalJSON(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		name: "test"
		value: 42
		nested: {
			a: true
			b: [1, 2, 3]
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		b, err := v.MarshalJSON()
		if err != nil {
			t.Error(err)
			return
		}
		if len(b) == 0 {
			t.Error("empty JSON")
		}
	})

}

// TestConcurrentValidate tests concurrent validation.
func TestConcurrentValidate(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		name: "test"
		value: 42
		nested: {
			a: true
			b: [1, 2, 3]
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		if err := v.Validate(); err != nil {
			t.Error(err)
		}
		if err := v.Validate(cue.Concrete(true)); err != nil {
			t.Error(err)
		}
		if err := v.Validate(cue.Final()); err != nil {
			t.Error(err)
		}
	})

}

// TestConcurrentFields tests concurrent iteration over struct fields.
func TestConcurrentFields(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: 1
		b: "two"
		c: true
		d: [1, 2, 3]
		e: {x: 1, y: 2}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		iter, err := v.Fields()
		if err != nil {
			t.Error(err)
			return
		}
		count := 0
		for iter.Next() {
			_ = iter.Selector()
			_ = iter.Value()
			count++
		}
		if count != 5 {
			t.Errorf("unexpected field count: %d", count)
		}
	})

}

// TestConcurrentPatterns tests concurrent use of pattern constraints,
// which are evaluated on demand when iterating, subsuming,
// or comparing disjuncts.
func TestConcurrentPatterns(t *testing.T) {
	ctx := cuecontext.New()
	root := ctx.CompileString(`
		#S: [string]: *"a" | "b"
		#S: [#K]: string
		#K: =~"^x" | =~"^y"
		a: [string]: *"a" | "b"
		b: [string]: *"a" | "b"

		#R: [string]: #R | int
		r1: #R
		r2: #R

		// Comparing these disjuncts reaches the constraints of #A and #B,
		// or of #C and #D once filled into p and q.
		#A: [string]: *"a" | "b"
		#B: [string]: *"a" | "b"
		d: [string]: {x: #A} | {x: #B}
		#C: [string]: *"a" | "b"
		#D: [string]: *"a" | "b"
		f: {x: p} | {x: q}
		p: _
		q: _
	`)
	if err := root.Err(); err != nil {
		t.Fatal(err)
	}
	v := root.LookupPath(cue.ParsePath("#S"))
	a := root.LookupPath(cue.ParsePath("a"))
	b := root.LookupPath(cue.ParsePath("b"))
	r1 := root.LookupPath(cue.ParsePath("r1"))
	r2 := root.LookupPath(cue.ParsePath("r2"))
	d := root.LookupPath(cue.ParsePath("d"))
	defC := root.LookupPath(cue.ParsePath("#C"))
	defD := root.LookupPath(cue.ParsePath("#D"))

	iterate := func(v cue.Value) {
		iter, err := v.Fields(cue.Patterns(true))
		if err != nil {
			t.Error(err)
			return
		}
		for iter.Next() {
			_ = iter.Selector().Pattern().IncompleteKind()
			_ = iter.Value().IncompleteKind()
		}
	}

	// Each phase starts with the first use of the constraints it races on.
	runConcurrent(t, func() {
		iterate(d)
	})
	runConcurrent(t, func() {
		f := root.FillPath(cue.ParsePath("p"), defC).
			FillPath(cue.ParsePath("q"), defD).
			LookupPath(cue.ParsePath("f"))
		if err := f.Validate(); err != nil {
			t.Error(err)
		}
	})
	runConcurrent(t, func() {
		iterate(v)
		if err := a.Subsume(b); err != nil {
			t.Error(err)
		}
		_ = r1.Subsume(r2)
	})
}

// TestConcurrentList tests concurrent iteration over list elements.
func TestConcurrentList(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`[1, 2, 3, 4, 5]`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		iter, err := v.List()
		if err != nil {
			t.Error(err)
			return
		}
		count := 0
		for iter.Next() {
			_, _ = iter.Value().Int64()
			count++
		}
		if count != 5 {
			t.Errorf("unexpected list length: %d", count)
		}
	})

}

// TestConcurrentWalk tests concurrent Walk traversal.
func TestConcurrentWalk(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: {
			b: {
				c: 1
				d: "hello"
			}
			e: [1, 2, 3]
		}
		f: true
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		count := 0
		v.Walk(func(v cue.Value) bool {
			count++
			return true
		}, nil)
		if count == 0 {
			t.Error("walk visited no nodes")
		}
	})

}

// TestConcurrentDecode tests concurrent Decode operations.
func TestConcurrentDecode(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		name: "test"
		value: 42
		tags: ["a", "b", "c"]
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	type T struct {
		Name  string   `json:"name"`
		Value int      `json:"value"`
		Tags  []string `json:"tags"`
	}

	runConcurrent(t, func() {
		var result T
		if err := v.Decode(&result); err != nil {
			t.Error(err)
			return
		}
		if result.Name != "test" || result.Value != 42 || len(result.Tags) != 3 {
			t.Errorf("unexpected decode result: %+v", result)
		}
	})

}

// TestConcurrentEquals tests concurrent equality checks.
func TestConcurrentEquals(t *testing.T) {
	ctx := cuecontext.New()
	v1 := ctx.CompileString(`{a: 1, b: "hello"}`)
	v2 := ctx.CompileString(`{a: 1, b: "hello"}`)
	v3 := ctx.CompileString(`{a: 2, b: "world"}`)
	if err := v1.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		if !v1.Equals(v2) {
			t.Error("v1 should equal v2")
		}
		if v1.Equals(v3) {
			t.Error("v1 should not equal v3")
		}
	})

}

// TestConcurrentWide tests concurrent lookups in structs and lists with
// enough arcs for lookups to use an index.
func TestConcurrentWide(t *testing.T) {
	ctx := cuecontext.New()
	var sb strings.Builder
	sb.WriteString("s: {" + wideFields() + "}\nl: [")
	for i := range 70 {
		fmt.Fprintf(&sb, "%d, ", i)
	}
	sb.WriteString("]\nd: *s | {}\n")
	// The operand of a validator is not finalized along with it. Each call
	// below evaluates a copy of it, where g looks a field up.
	sb.WriteString("#m: matchN(1, [{" + wideFields() + "g: f69, ...}])\nb: s & #m\n")
	v1 := ctx.CompileString(sb.String())
	v2 := ctx.CompileString(sb.String())
	if err := v1.Err(); err != nil {
		t.Fatal(err)
	}
	s1, s2 := v1.LookupPath(cue.ParsePath("s")), v2.LookupPath(cue.ParsePath("s"))
	m1, m2 := v1.LookupPath(cue.ParsePath("#m")), v2.LookupPath(cue.ParsePath("#m"))

	runConcurrent(t, func() {
		for i := range 71 {
			p := cue.ParsePath(fmt.Sprintf("s.f%d", i))
			if got, want := v1.LookupPath(p).Exists(), i < 70; got != want {
				t.Errorf("%v exists: got %v, want %v", p, got, want)
			}
		}
		if !s1.Equals(s2) || !v1.LookupPath(cue.ParsePath("l")).Equals(v2.LookupPath(cue.ParsePath("l"))) {
			t.Error("values should be equal")
		}
		if err := s1.Subsume(s2); err != nil {
			t.Error(err)
		}
		if err := s1.Unify(s2).Validate(cue.Concrete(true)); err != nil {
			t.Error(err)
		}
		if d, _ := v1.LookupPath(cue.ParsePath("d")).Default(); !d.Equals(s2) {
			t.Error("default should equal s")
		}
		if _, err := v1.MarshalJSON(); err != nil {
			t.Error(err)
		}
		if err := v1.LookupPath(cue.ParsePath("b")).Validate(cue.Concrete(true)); err != nil {
			t.Error(err)
		}
		if !m1.Equals(m2) {
			t.Error("validators should be equal")
		}
		if err := m1.Unify(s2).Validate(cue.Concrete(true)); err != nil {
			t.Error(err)
		}
		_, args := m1.Expr()
		if p := cue.ParsePath("[0].g"); !args[2].LookupPath(p).Exists() {
			t.Errorf("%v should exist in the operand of #m", p)
		}
	})
}

// TestConcurrentSubsume tests concurrent subsumption checks.
func TestConcurrentSubsume(t *testing.T) {
	ctx := cuecontext.New()
	schema := ctx.CompileString(`{name: string, age: int}`)
	concrete := ctx.CompileString(`{name: "Alice", age: 30}`)
	if err := schema.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		if err := schema.Subsume(concrete); err != nil {
			t.Error(err)
		}
	})

}

// TestConcurrentExpr tests concurrent Expr decomposition.
func TestConcurrentExpr(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: *1 | 2 | 3
		b: >0 & <100
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")

	runConcurrent(t, func() {
		op, vals := v.LookupPath(aPath).Expr()
		_ = op
		_ = vals

		op, vals = v.LookupPath(bPath).Expr()
		_ = op
		_ = vals
	})

	// The list argument is not finalized along with the call.
	v = ctx.CompileString(`a: matchN(1, [_, int])`)
	_, args := v.LookupPath(aPath).Eval().Expr()
	if len(args) != 3 {
		t.Fatalf("unexpected args: %v", args)
	}
	list := args[2]
	runConcurrent(t, func() {
		_ = list.LookupPath(cue.MakePath(cue.Index(0))).IncompleteKind()
		iter, err := list.List()
		if err != nil {
			t.Error(err)
			return
		}
		for iter.Next() {
			_ = iter.Value().IncompleteKind()
		}
	})

	// The argument may also be selected from an unfinished inline struct
	// or comprehension.
	for _, src := range []string{
		`a: matchN(1, [_, int])`,
		`a: matchN(1, {b: [_, c], c: {d: int}}.b)`,
		`for _, x in [[_, int]] {a: matchN(1, x)}`,
	} {
		v := ctx.CompileString(src)
		runConcurrent(t, func() {
			_, args := v.LookupPath(aPath).Eval().Expr()
			_ = args[2].LookupPath(cue.MakePath(cue.Index(1))).IncompleteKind()
		})
	}
}

// TestConcurrentReferencePath tests concurrent reference resolution.
func TestConcurrentReferencePath(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		#Def: {
			name: string
			value: int
		}
		x: #Def & {
			name: "test"
			value: 42
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	xPath := cue.ParsePath("x")

	runConcurrent(t, func() {
		_, _ = v.LookupPath(xPath).ReferencePath()
	})

}

// TestConcurrentReferencePathImport tests concurrent
// [cue.Value.ReferencePath] calls returning the root of an imported package,
// while [cue.Context.BuildInstance] builds that package on its own.
func TestConcurrentReferencePathImport(t *testing.T) {
	fsys := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{Data: []byte(`module: "example.com"
language: version: "v0.16.0"
`)},
		// Evaluating the ellipsis writes to the root which evaluates it.
		"lib/lib.cue": &fstest.MapFile{Data: []byte(`package lib

#Inner: X: int
#Outer: Inner: #Inner
other: [for i in [1, 2, 3] {i * 2}]
...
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
	for _, p := range []string{
		"#MyLeaf.Inner",
		"#Schema",
	} {
		insts := cueload.Instances([]string{"./leaf"}, &cueload.Config{FS: fsys})
		if err := insts[0].Err; err != nil {
			t.Fatal(err)
		}
		ctx := cuecontext.New()
		v := ctx.BuildInstance(insts[0])
		if err := v.Err(); err != nil {
			t.Fatal(err)
		}
		ref := v.LookupPath(cue.ParsePath(p))
		resolve := func() {
			runConcurrent(t, func() {
				root, _ := ref.ReferencePath()
				if !root.Exists() {
					t.Error("no root found for reference path")
					return
				}
				if err := root.Validate(cue.Concrete(true)); err != nil {
					t.Error(err)
				}
			})
		}
		// Resolve while and after lib is built on its own.
		var lib cue.Value
		var wg sync.WaitGroup
		wg.Go(func() { lib = ctx.BuildInstance(insts[0].Imports[0]) })
		resolve()
		wg.Wait()
		resolve()
		if root, _ := ref.ReferencePath(); root != lib {
			t.Errorf("root of %s is not the built lib", p)
		}
	}
}

// TestConcurrentKindAndType tests concurrent kind and type checking.
func TestConcurrentKindAndType(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: 42
		b: "hello"
		c: true
		d: 3.14
		e: null
		f: [1, 2]
		g: {x: 1}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	paths := []cue.Path{
		cue.ParsePath("a"),
		cue.ParsePath("b"),
		cue.ParsePath("c"),
		cue.ParsePath("d"),
		cue.ParsePath("e"),
		cue.ParsePath("f"),
		cue.ParsePath("g"),
	}

	runConcurrent(t, func() {
		for _, p := range paths {
			val := v.LookupPath(p)
			_ = val.Kind()
			_ = val.IncompleteKind()
			_ = val.IsConcrete()
			_ = val.Exists()
			_ = val.Err()
		}
	})

}

// TestConcurrentNumericConversions tests concurrent numeric value extraction.
func TestConcurrentNumericConversions(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: 42
		b: 3.14
		c: 100
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")
	cPath := cue.ParsePath("c")

	runConcurrent(t, func() {
		_, _ = v.LookupPath(aPath).Int64()
		_, _ = v.LookupPath(aPath).Uint64()
		_, _ = v.LookupPath(bPath).Float64()
		v.LookupPath(aPath).Int(new(big.Int))
		v.LookupPath(bPath).Float(new(big.Float))
		_, _ = v.LookupPath(cPath).MantExp(new(big.Int))
		_, _ = v.LookupPath(aPath).AppendInt(nil, 10)
		_, _ = v.LookupPath(bPath).AppendFloat(nil, 'f', 2)
	})

}

// TestConcurrentAttributes tests concurrent attribute access.
func TestConcurrentAttributes(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: 1 @foo(bar)
		b: "hello" @tag(value)
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")

	runConcurrent(t, func() {
		_ = v.LookupPath(aPath).Attribute("foo")
		_ = v.LookupPath(bPath).Attribute("tag")
		_ = v.LookupPath(aPath).Attributes(cue.FieldAttr)
	})

}

// TestConcurrentDoc tests concurrent documentation access.
func TestConcurrentDoc(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		// This is a.
		a: 1
		// This is b.
		b: "hello"
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")

	runConcurrent(t, func() {
		docs := v.LookupPath(aPath).Doc()
		if len(docs) == 0 {
			t.Error("expected docs")
		}
	})

}

// TestConcurrentAllows tests concurrent Allows checks.
func TestConcurrentAllows(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: 1
		b: 2
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		_ = v.Allows(cue.Str("a"))
		_ = v.Allows(cue.Str("b"))
		_ = v.Allows(cue.Str("c"))
	})

}

// TestConcurrentIsClosed tests concurrent IsClosed checks.
func TestConcurrentIsClosed(t *testing.T) {
	ctx := cuecontext.New()
	open := ctx.CompileString(`{a: 1, b: 2}`)
	closed := ctx.CompileString(`close({a: 1, b: 2})`)
	if err := open.Err(); err != nil {
		t.Fatal(err)
	}
	if err := closed.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		if open.IsClosed() {
			t.Error("open struct should not be closed")
		}
		if !closed.IsClosed() {
			t.Error("closed struct should be closed")
		}
	})

}

// TestConcurrentLen tests concurrent Len operations.
func TestConcurrentLen(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`[1, 2, 3, 4, 5]`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		l := v.Len()
		n, err := l.Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if n != 5 {
			t.Errorf("unexpected len: %d", n)
		}
	})

}

// TestConcurrentFormat tests concurrent fmt.Formatter use.
func TestConcurrentFormat(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		#Schema: {
			name: string
			data: {
				x: int
				y: int
			}
		}
		instance: #Schema & {
			name: "test"
			data: x: 1
			data: y: 2
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		s := fmt.Sprint(v)
		if len(s) == 0 {
			t.Error("empty format output")
		}
	})

}

// TestConcurrentCompileString tests concurrent compilation on a shared context.
func TestConcurrentCompileString(t *testing.T) {
	ctx := cuecontext.New()

	runConcurrent(t, func() {
		v := ctx.CompileString(`import "strconv", a: "123", b: strconv.Atoi(a)`)
		if err := v.Err(); err != nil {
			t.Error(err)
			return
		}
		s, err := v.LookupPath(cue.ParsePath("b")).Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if s != 123 {
			t.Errorf("unexpected: %v", s)
		}
	})

}

// TestConcurrentCompileBytes tests concurrent CompileBytes on a shared context.
// This was specifically mentioned as a race in #2733.
func TestConcurrentCompileBytes(t *testing.T) {
	ctx := cuecontext.New()

	runConcurrent(t, func() {
		v := ctx.CompileBytes([]byte(`import "strconv", a: "123", b: strconv.Atoi(a)`))
		if err := v.Err(); err != nil {
			t.Error(err)
			return
		}
		n, err := v.LookupPath(cue.ParsePath("b")).Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if n != 123 {
			t.Errorf("unexpected: %d", n)
		}
	})

}

// TestConcurrentEncode tests concurrent Encode on a shared context.
func TestConcurrentEncode(t *testing.T) {
	ctx := cuecontext.New()

	runConcurrent(t, func() {
		v := ctx.Encode(map[string]any{
			"name": "test",
			"val":  42,
		})
		if err := v.Err(); err != nil {
			t.Error(err)
		}
	})

}

// TestConcurrentBuildExpr tests concurrent BuildExpr on a shared context.
func TestConcurrentBuildExpr(t *testing.T) {
	ctx := cuecontext.New()

	runConcurrent(t, func() {
		v := ctx.CompileString(`{x: 1}`)
		if err := v.Err(); err != nil {
			t.Error(err)
			return
		}
		n, ok := v.Syntax().(ast.Expr)
		if !ok {
			t.Error("Syntax did not return an Expr")
			return
		}
		v2 := ctx.BuildExpr(n)
		if err := v2.Err(); err != nil {
			t.Error(err)
		}
	})

}

// TestConcurrentRegexp tests concurrent operations on values that use
// regexp-based constraints. The internal OpContext.regexp method was
// identified as a race point in #2733.
func TestConcurrentRegexp(t *testing.T) {
	ctx := cuecontext.New()
	schema := ctx.CompileString(`
		email: =~"^[a-zA-Z0-9.]+@[a-zA-Z0-9.]+$"
		phone: =~"^[0-9]{3}-[0-9]{4}$"
	`)
	if err := schema.Err(); err != nil {
		t.Fatal(err)
	}
	emailPath := cue.ParsePath("email")
	phonePath := cue.ParsePath("phone")

	runConcurrent(t, func() {
		v := schema.FillPath(emailPath, "test@example.com")
		if err := v.Validate(); err != nil {
			t.Error(err)
			return
		}
		v = schema.FillPath(phonePath, "555-1234")
		if err := v.Validate(); err != nil {
			t.Error(err)
		}
	})

}

// TestConcurrentInterpolation tests concurrent operations on values
// with string interpolation.
func TestConcurrentInterpolation(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		first: "John"
		last: "Doe"
		full: "\(first) \(last)"
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	fullPath := cue.ParsePath("full")

	runConcurrent(t, func() {
		s, err := v.LookupPath(fullPath).String()
		if err != nil {
			t.Error(err)
			return
		}
		if s != "John Doe" {
			t.Errorf("unexpected: %s", s)
		}
	})

}

// TestConcurrentComprehensions tests concurrent access to values with
// comprehensions.
func TestConcurrentComprehensions(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		input: {a: 1, b: 2, c: 3}
		output: {for k, v in input {(k): v + 10}}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	outputPath := cue.ParsePath("output")

	runConcurrent(t, func() {
		out := v.LookupPath(outputPath)
		iter, err := out.Fields()
		if err != nil {
			t.Error(err)
			return
		}
		count := 0
		for iter.Next() {
			count++
		}
		if count != 3 {
			t.Errorf("unexpected field count: %d", count)
		}
	})

}

// TestConcurrentListComprehension tests concurrent access with list
// comprehensions.
func TestConcurrentListComprehension(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		input: [1, 2, 3, 4, 5]
		output: [for x in input {x * 2}]
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	outputPath := cue.ParsePath("output")

	runConcurrent(t, func() {
		out := v.LookupPath(outputPath)
		iter, err := out.List()
		if err != nil {
			t.Error(err)
			return
		}
		count := 0
		for iter.Next() {
			count++
		}
		if count != 5 {
			t.Errorf("unexpected list length: %d", count)
		}
	})

}

// TestConcurrentCycles tests concurrent access to values with references
// that exercise cycle detection.
func TestConcurrentCycles(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		x: {y: z}
		z: 1
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	xyPath := cue.ParsePath("x.y")

	runConcurrent(t, func() {
		val := v.LookupPath(xyPath)
		n, err := val.Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if n != 1 {
			t.Errorf("unexpected: %d", n)
		}
	})

}

// TestConcurrentEmbedding tests concurrent access to values with embeddings.
func TestConcurrentEmbedding(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		#Base: {
			name: string
			kind: string
		}
		#Extended: {
			#Base...
			extra: int
		}
		val: #Extended & {
			name: "test"
			kind: "widget"
			extra: 42
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	valPath := cue.ParsePath("val")

	runConcurrent(t, func() {
		val := v.LookupPath(valPath)
		if err := val.Validate(cue.Concrete(true)); err != nil {
			t.Error(err)
			return
		}
		iter, err := val.Fields()
		if err != nil {
			t.Error(err)
			return
		}
		for iter.Next() {
			_ = iter.Value().Kind()
		}
	})

}

// TestConcurrentHiddenAndOptionalFields tests concurrent access to values
// with hidden and optional fields.
func TestConcurrentHiddenAndOptionalFields(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		_hidden: 42
		optional?: string
		required: "yes"
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		iter, err := v.Fields(cue.Hidden(true), cue.Optional(true))
		if err != nil {
			t.Error(err)
			return
		}
		for iter.Next() {
			_ = iter.Selector()
			_ = iter.Value()
		}
	})

	// The optional fields share the definitions they refer to.
	shared := ctx.CompileString(`
		#Foo: bar?: #Bar
		#Bar: foo?: #Foo
		y: #Foo

		#Baz: qux?: #Qux
		#Qux: baz?: #Baz
		z: #Baz

		// A structural cycle leaves #Cyc.a unfinished.
		#Cyc: {a?: #Cyc, [string]: _}
		c1: #Cyc
		c2: #Cyc
	`)
	if err := shared.Err(); err != nil {
		t.Fatal(err)
	}
	y := shared.LookupPath(cue.ParsePath("y"))
	z := shared.LookupPath(cue.ParsePath("z"))
	iterate := func(v cue.Value) {
		iter, err := v.Fields(cue.Optional(true))
		if err != nil {
			t.Error(err)
			return
		}
		for iter.Next() {
			_ = iter.Value().IncompleteKind()
		}
	}
	runConcurrent(t, func() {
		iterate(y)
	})
	runConcurrent(t, func() {
		qux := z.LookupPath(cue.MakePath(cue.Str("qux").Optional()))
		if err := qux.Err(); err != nil {
			t.Error(err)
		}
		_ = qux.IncompleteKind()
	})
	c1 := shared.LookupPath(cue.ParsePath("c1"))
	c2 := shared.LookupPath(cue.ParsePath("c2"))
	runConcurrent(t, func() {
		iterate(c1)
		a := c2.LookupPath(cue.MakePath(cue.Str("a").Optional()))
		_ = a.IncompleteKind()
	})

	// The fields below an erroneous struct are never evaluated.
	for _, src := range []string{
		`a: {x: {y: int}}, a: 2`,
		`a: [a], a: c: a`,
	} {
		v := ctx.CompileString(src)
		a := v.LookupPath(cue.ParsePath("a"))
		runConcurrent(t, func() {
			_ = a.LookupPath(cue.ParsePath("x")).IncompleteKind()
			_ = a.LookupPath(cue.ParsePath("c")).Err()
			iter, _ := a.Fields()
			for iter != nil && iter.Next() {
				_ = iter.Value().IncompleteKind()
			}
		})
	}
}

// TestConcurrentDefinitions tests concurrent access to definitions.
func TestConcurrentDefinitions(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		#A: {x: int, ...}
		#B: {y: string, ...}
		#C: #A & #B
		val: #C & {x: 1, y: "hello"}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	valPath := cue.ParsePath("val")
	defPath := cue.ParsePath("#C")

	runConcurrent(t, func() {
		val := v.LookupPath(valPath)
		_ = val.IsClosed()
		_ = val.Allows(cue.Str("x"))
		_ = val.Allows(cue.Str("z"))

		def := v.LookupPath(defPath)
		_ = def.Exists()
		_ = def.IsClosed()
	})

}

// TestConcurrentBuiltinCalls tests concurrent operations on values that
// involve builtin function calls.
func TestConcurrentBuiltinCalls(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		import "strings"
		a: strings.ToUpper("hello")
		b: strings.Join(["a", "b", "c"], ",")
		c: strings.HasPrefix("hello world", "hello")
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")
	cPath := cue.ParsePath("c")

	runConcurrent(t, func() {
		s, err := v.LookupPath(aPath).String()
		if err != nil {
			t.Error(err)
			return
		}
		if s != "HELLO" {
			t.Errorf("unexpected: %s", s)
		}
		s, err = v.LookupPath(bPath).String()
		if err != nil {
			t.Error(err)
			return
		}
		if s != "a,b,c" {
			t.Errorf("unexpected: %s", s)
		}
		b, err := v.LookupPath(cPath).Bool()
		if err != nil {
			t.Error(err)
			return
		}
		if !b {
			t.Error("expected true")
		}
	})

}

// TestConcurrentMixedOperations tests a mixture of different operations
// concurrently, simulating a realistic workload where multiple goroutines
// perform different types of access on shared values.
func TestConcurrentMixedOperations(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		#Schema: {
			name: string
			age: int
			role: *"user" | "admin" | "editor"
			tags: [...string]
			meta: {
				created: string
				updated: string
			}
		}
		val: #Schema & {
			name: "Alice"
			age: 30
			tags: ["go", "cue"]
			meta: {
				created: "2024-01-01"
				updated: "2024-06-01"
			}
		}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	valPath := cue.ParsePath("val")
	namePath := cue.ParsePath("val.name")
	rolePath := cue.ParsePath("val.role")
	tagsPath := cue.ParsePath("val.tags")
	metaPath := cue.ParsePath("val.meta")
	schemaPath := cue.ParsePath("#Schema")

	var wg sync.WaitGroup
	for range concurrentWorkers {
		// Reader: lookups and string extraction
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				s, _ := v.LookupPath(namePath).String()
				if s != "Alice" {
					t.Errorf("unexpected name: %s", s)
					return
				}
			}
		}()

		// Reader: defaults
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				d, ok := v.LookupPath(rolePath).Default()
				if ok {
					s, _ := d.String()
					if s != "user" {
						t.Errorf("unexpected default role: %s", s)
						return
					}
				}
			}
		}()

		// Reader: validation
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				if err := v.LookupPath(valPath).Validate(cue.Concrete(true)); err != nil {
					t.Error(err)
					return
				}
			}
		}()

		// Reader: field iteration
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				iter, err := v.LookupPath(metaPath).Fields()
				if err != nil {
					t.Error(err)
					return
				}
				for iter.Next() {
					_, _ = iter.Value().String()
				}
			}
		}()

		// Reader: list iteration
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				iter, err := v.LookupPath(tagsPath).List()
				if err != nil {
					t.Error(err)
					return
				}
				for iter.Next() {
					_, _ = iter.Value().String()
				}
			}
		}()

		// Reader: JSON marshal
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				_, err := v.LookupPath(valPath).MarshalJSON()
				if err != nil {
					t.Error(err)
					return
				}
			}
		}()

		// Reader: syntax
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				_ = v.LookupPath(valPath).Syntax()
			}
		}()

		// Reader: subsumption
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				schema := v.LookupPath(schemaPath)
				val := v.LookupPath(valPath)
				_ = schema.Subsume(val)
			}
		}()

		// Writer: FillPath (creates new values from shared base)
		wg.Add(1)
		go func() {
			defer wg.Done()
			schema := v.LookupPath(schemaPath)
			for range concurrentIterations {
				filled := schema.FillPath(cue.ParsePath("name"), "Bob")
				filled = filled.FillPath(cue.ParsePath("age"), 25)
				_ = filled.Err()
			}
		}()

		// Writer: Unify (creates new values from shared base)
		wg.Add(1)
		go func() {
			defer wg.Done()
			schema := v.LookupPath(schemaPath)
			data := ctx.CompileString(`{name: "Charlie", age: 35, tags: ["test"]}`)
			for range concurrentIterations {
				result := schema.Unify(data)
				_ = result.Err()
			}
		}()
	}
	wg.Wait()
}

// TestConcurrentUnifyChain tests concurrent chained unification,
// where multiple goroutines unify a chain of values together.
func TestConcurrentUnifyChain(t *testing.T) {
	ctx := cuecontext.New()
	base := ctx.CompileString(`{a: int, b: string, c: bool}`)
	v1 := ctx.CompileString(`{a: 1}`)
	v2 := ctx.CompileString(`{b: "hello"}`)
	v3 := ctx.CompileString(`{c: true}`)
	if err := base.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		result := base.Unify(v1).Unify(v2).Unify(v3)
		if err := result.Err(); err != nil {
			t.Error(err)
			return
		}
		n, _ := result.LookupPath(cue.ParsePath("a")).Int64()
		if n != 1 {
			t.Errorf("unexpected a: %d", n)
		}
		s, _ := result.LookupPath(cue.ParsePath("b")).String()
		if s != "hello" {
			t.Errorf("unexpected b: %s", s)
		}
	})

}

// TestConcurrentNewList tests concurrent NewList on a shared context.
func TestConcurrentNewList(t *testing.T) {
	ctx := cuecontext.New()
	v1 := ctx.CompileString(`1`)
	v2 := ctx.CompileString(`2`)
	v3 := ctx.CompileString(`3`)

	runConcurrent(t, func() {
		list := ctx.NewList(v1, v2, v3)
		if err := list.Err(); err != nil {
			t.Error(err)
			return
		}
		iter, err := list.List()
		if err != nil {
			t.Error(err)
			return
		}
		count := 0
		for iter.Next() {
			count++
		}
		if count != 3 {
			t.Errorf("unexpected length: %d", count)
		}
	})

}

// TestConcurrentSource tests concurrent Source access.
func TestConcurrentSource(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`{a: 1, b: "hello"}`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		_ = v.Source()
		_ = v.LookupPath(cue.ParsePath("a")).Source()
	})

}

// TestConcurrentPos tests concurrent position access.
func TestConcurrentPos(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`{a: 1, b: "hello"}`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		_ = v.Pos()
		_ = v.LookupPath(cue.ParsePath("a")).Pos()
	})

}

// TestConcurrentStructDefault tests concurrent default on struct-level disjunctions.
func TestConcurrentStructDefault(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		x: *{a: 1, b: 2} | {a: 3, b: 4}
		y: {a: *1 | int, b: *"x" | string}
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	xPath := cue.ParsePath("x")
	yPath := cue.ParsePath("y")

	runConcurrent(t, func() {
		if d, ok := v.LookupPath(xPath).Default(); ok {
			n, _ := d.LookupPath(cue.ParsePath("a")).Int64()
			if n != 1 {
				t.Errorf("unexpected x.a default: %d", n)
			}
		}

		ya := v.LookupPath(yPath).LookupPath(cue.ParsePath("a"))
		if d, ok := ya.Default(); ok {
			n, _ := d.Int64()
			if n != 1 {
				t.Errorf("unexpected y.a default: %d", n)
			}
		}

		yb := v.LookupPath(yPath).LookupPath(cue.ParsePath("b"))
		if d, ok := yb.Default(); ok {
			s, _ := d.String()
			if s != "x" {
				t.Errorf("unexpected y.b default: %s", s)
			}
		}
	})

}

// TestConcurrentBuildFile tests concurrent BuildFile on a shared context.
func TestConcurrentBuildFile(t *testing.T) {
	ctx := cuecontext.New()

	// Parse once and build a clone of the file AST from every goroutine,
	// as BuildFile resolves identifiers in the AST it is given.
	f, err := parser.ParseFile("test.cue", `x: 1, y: x + 1`)
	if err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		v := ctx.BuildFile(ast.Clone(f))
		if err := v.Err(); err != nil {
			t.Error(err)
			return
		}
		n, _ := v.LookupPath(cue.ParsePath("y")).Int64()
		if n != 2 {
			t.Errorf("unexpected y: %d", n)
		}
	})
}

// TestConcurrentEval tests concurrent Eval calls.
func TestConcurrentEval(t *testing.T) {
	ctx := cuecontext.New()
	v := ctx.CompileString(`
		a: 1 + 2
		b: "hello" + " world"
		c: len([1, 2, 3])
	`)
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	aPath := cue.ParsePath("a")
	bPath := cue.ParsePath("b")
	cPath := cue.ParsePath("c")

	runConcurrent(t, func() {
		a := v.LookupPath(aPath).Eval()
		n, _ := a.Int64()
		if n != 3 {
			t.Errorf("unexpected a: %d", n)
		}

		b := v.LookupPath(bPath).Eval()
		s, _ := b.String()
		if s != "hello world" {
			t.Errorf("unexpected b: %s", s)
		}

		c := v.LookupPath(cPath).Eval()
		m, _ := c.Int64()
		if m != 3 {
			t.Errorf("unexpected c: %d", m)
		}
	})

}

// TestConcurrentMultipleContexts tests using multiple contexts concurrently,
// where each context creates and operates on values independently.
func TestConcurrentMultipleContexts(t *testing.T) {
	runConcurrent(t, func() {
		ctx := cuecontext.New()
		v := ctx.CompileString(`{a: 1, b: "hello", c: *true | bool}`)
		if err := v.Err(); err != nil {
			t.Error(err)
			return
		}
		n, _ := v.LookupPath(cue.ParsePath("a")).Int64()
		if n != 1 {
			t.Errorf("unexpected: %d", n)
		}
		d, ok := v.LookupPath(cue.ParsePath("c")).Default()
		if ok {
			b, _ := d.Bool()
			if !b {
				t.Error("unexpected default")
			}
		}
	})

}

// TestConcurrentScopeOption tests concurrent compilation with Scope option
// from a shared value.
func TestConcurrentScopeOption(t *testing.T) {
	ctx := cuecontext.New()
	scope := ctx.CompileString(`
		x: 42
		y: "hello"
	`)
	if err := scope.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		v := ctx.CompileString(`z: x + 1`, cue.Scope(scope))
		if err := v.Err(); err != nil {
			t.Error(err)
			return
		}
		n, err := v.LookupPath(cue.ParsePath("z")).Int64()
		if err != nil {
			t.Error(err)
			return
		}
		if n != 43 {
			t.Errorf("unexpected: %d", n)
		}
	})

	// The field modes.def.e.a shares forms.a, and the comprehension ranges
	// over its parent once that is finalized.
	scope = ctx.CompileString(`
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
	`)
	if err := scope.Err(); err != nil {
		t.Fatal(err)
	}
	runConcurrent(t, func() {
		v := ctx.CompileString(`z: modes.def.e.a`, cue.Scope(scope))
		if err := v.Err(); err != nil {
			t.Error(err)
		}
	})

	// The comprehension is the first to range over the parent of the
	// sharing field.
	scope = ctx.CompileString(`
		#Info: x?: string
		modes: [string]: e!: [_]: #Info
		modes: [string]: e: {a: forms.a, b: forms.a, c: forms.a, d: forms.a}
		modes: {m1: _, m2: _, m3: _, m4: _}
		forms: [string]: #Info
		forms: a: {}
	`)
	if err := scope.Err(); err != nil {
		t.Fatal(err)
	}
	runConcurrent(t, func() {
		v := ctx.CompileString(`z: {for m in modes for k, v in m.e {(k): v}}`, cue.Scope(scope))
		if err := v.LookupPath(cue.ParsePath("z")).Err(); err != nil {
			t.Error(err)
		}
	})

	// A structural cycle leaves #Cyc.a unfinished.
	scope = ctx.CompileString(`
		#Cyc: {a?: #Cyc, [string]: _}
		c1: #Cyc
		c2: #Cyc
		c3: #Cyc
		c4: #Cyc
	`)
	if err := scope.Err(); err != nil {
		t.Fatal(err)
	}
	runConcurrent(t, func() {
		v := ctx.CompileString(`
			y: [c1.a, c2.a, c3.a]
			z: {for k, v in c4 {(k): v}}
		`, cue.Scope(scope))
		_ = v.LookupPath(cue.ParsePath("y")).IncompleteKind()
		if err := v.LookupPath(cue.ParsePath("z")).Err(); err != nil {
			t.Error(err)
		}
	})

	// An encoded Go value is finalized without being evaluated, and the
	// values compiled in its scope share its fields.
	scope = ctx.Encode(map[string]any{"a": 1, "b": map[string]any{"c": []int{1, 2}}})
	runConcurrent(t, func() {
		v := ctx.CompileString(`x: a, y: b, z: b.c`, cue.Scope(scope))
		if err := v.Err(); err != nil {
			t.Error(err)
		}
		_ = v.LookupPath(cue.ParsePath("y.c")).IncompleteKind()
	})
}

// TestConcurrentUnifyImportedSchema is a regression test for
// https://github.com/cue-lang/cue/issues/4379. A schema loaded via cue/load
// that references a definition in an imported package (here #Schema:
// inner.#Item) is not fully finalized when handed to the caller: the
// cross-package reference resolves to a package root that the runtime caches
// and shares. Concurrently unifying such a value used to race while
// evaluating that shared import in place.
func TestConcurrentUnifyImportedSchema(t *testing.T) {
	fsys := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{Data: []byte(`module: "example.com"
language: version: "v0.16.0"
`)},
		"outer/schema.cue": &fstest.MapFile{Data: []byte(`package outer

import "example.com/inner"

#Schema: inner.#Item
`)},
		"inner/schema.cue": &fstest.MapFile{Data: []byte(`package inner

#Item: {
	level!: int
	flag?:  bool
}
`)},
	}
	insts := cueload.Instances([]string{"./outer"}, &cueload.Config{FS: fsys})
	if err := insts[0].Err; err != nil {
		t.Fatal(err)
	}

	ctx := cuecontext.New()
	v := ctx.BuildInstance(insts[0])
	if err := v.Err(); err != nil {
		t.Fatal(err)
	}
	schema := v.LookupPath(cue.MakePath(cue.Def("Schema")))
	if err := schema.Err(); err != nil {
		t.Fatal(err)
	}
	data := ctx.CompileString(`{level: 1, flag: true}`)
	if err := data.Err(); err != nil {
		t.Fatal(err)
	}

	runConcurrent(t, func() {
		result := schema.Unify(data)
		if err := result.Err(); err != nil {
			t.Error(err)
			return
		}
		if err := result.Validate(cue.Concrete(true)); err != nil {
			t.Error(err)
		}
	})
}

// TestImportAcrossContexts tests that the values of a Context only resolve
// imports to packages which that Context built, even when they come from the
// values of another, so that no Context reads or writes the package roots of
// another, nor keeps it alive via them.
func TestImportAcrossContexts(t *testing.T) {
	fsys := fstest.MapFS{
		"cue.mod/module.cue": {Data: []byte(`
module: "example.com/test@v0"
language: version: "v0.16.0"
`)},
		"s/s.cue": {Data: []byte("package s\nm: 1\nS: n: m\n#D: x: int\n...\n")},
		"a/a.cue": {Data: []byte("package a\nimport \"example.com/test/s\"\nA: s.S\nD: s.#D\n")},
	}
	load := func() *build.Instance {
		return cueload.Instances([]string{"./a"}, &cueload.Config{FS: fsys})[0]
	}
	pathA, pathN := cue.ParsePath("A"), cue.ParsePath("A.n")
	// sharedRoot returns the root of s which the evaluation of v's import of
	// it was made from.
	sharedRoot := func(v cue.Value) *adt.Vertex {
		root, _ := v.LookupPath(pathN).ReferencePath()
		return value.Vertex(root).ImportTemplate()
	}
	unifyIn := func(ctx *cue.Context, v cue.Value) cue.Value {
		return ctx.CompileString("{zz: 1}").Unify(v)
	}

	t.Run("NotBuilt", func(t *testing.T) {
		v := unifyIn(cuecontext.New(), cuecontext.New().BuildInstance(load()))
		qt.Assert(t, qt.ErrorMatches(v.Validate(), `(?s).*cannot find package "example.com/test/s".*`))
		for _, p := range []cue.Path{pathA, pathN} {
			root, _ := v.LookupPath(p).ReferencePath()
			qt.Check(t, qt.IsFalse(root.Exists()), qt.Commentf("%v", p))
		}
	})

	t.Run("BuiltInBoth", func(t *testing.T) {
		inst := load()
		va := cuecontext.New().BuildInstance(inst)
		ctx := cuecontext.New()
		vb := ctx.BuildInstance(inst)
		v := unifyIn(ctx, va)
		qt.Assert(t, qt.IsNil(v.Validate()))
		root, _ := v.LookupPath(pathA).ReferencePath()
		qt.Assert(t, qt.IsTrue(root.Exists()))
		qt.Assert(t, qt.Not(qt.Equals(sharedRoot(v), sharedRoot(va))))
		qt.Assert(t, qt.Equals(sharedRoot(v), sharedRoot(vb)))
	})

	t.Run("BuiltInBothCollected", func(t *testing.T) {
		// Having built the packages is enough, whatever is still referenced.
		inst := load()
		va := cuecontext.New().BuildInstance(inst)
		ctx := cuecontext.New()
		ctx.BuildInstance(inst)
		runtime.GC()
		qt.Assert(t, qt.IsNil(unifyIn(ctx, va).Validate()))
		runtime.KeepAlive(inst)
	})

	t.Run("Let", func(t *testing.T) {
		// Every Context using a value shares the environments of its lets, so
		// another Context, which cannot resolve the import, must not decide
		// what a let evaluates to in the owner.
		for _, tc := range []struct {
			name, src, want string
		}{
			{"Simple", "let X = s.S\np: [string]: X.n\n", "{k: 1}"},
			{"Incomplete", "m: int\nlet X = s.S.n + m\np: [string]: X\n", "{k: _ & s.S.n+m}"},
			{"Conflict", "let X = s.S.n & 2\np: [string]: X\n", "_|_ // k: conflicting values 1 and 2"},
			{"Selected", "let X = {a: s.S.n, b: 1 & 2}\np: [string]: X.a\n", "{k: 1}"},
			{"Comprehension", "p: {for i in [1] {let X = s.S.n, [string]: X}}\n", "{k: 1}"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				letFS := maps.Clone(fsys)
				letFS["a/a.cue"] = &fstest.MapFile{Data: []byte("package a\nimport \"example.com/test/s\"\n" + tc.src)}
				ctx := cuecontext.New()
				v := ctx.BuildInstance(cueload.Instances([]string{"./a"}, &cueload.Config{FS: letFS})[0])
				v = v.LookupPath(cue.ParsePath("p"))
				_ = cuecontext.New().CompileString("k: _").Unify(v).Validate()
				// Nor may the owner's own concurrent evaluations race.
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						got := ctx.CompileString("k: _").Unify(v)
						qt.Check(t, qt.Equals(fmt.Sprint(got), tc.want))
					})
				}
				wg.Wait()
			})
		}
	})

	t.Run("Concurrent", func(t *testing.T) {
		// The owner evaluates the root in place, which is only safe as long
		// as no other Context reads it. The package is big enough for the
		// evaluations to overlap once released together.
		var src strings.Builder
		src.WriteString("package s\nm: 1\nS: n: m\n...\n")
		for i := range 30 {
			fmt.Fprintf(&src, "#D%d: {a: int, b: string | *\"x\"}\nf%d: #D%d & {a: %d}\n", i, i, i, i)
		}
		bigFS := maps.Clone(fsys)
		bigFS["s/s.cue"] = &fstest.MapFile{Data: []byte(src.String())}
		bigFS["a/a.cue"] = &fstest.MapFile{Data: []byte("package a\nimport \"example.com/test/s\"\nA: s.S\n")}
		p := cueload.Instances([]string{"./a"}, &cueload.Config{FS: bigFS})[0]
		// Each iteration is costly but reliably overlaps, so a few are enough.
		for range 10 {
			v := cuecontext.New().BuildInstance(p)
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Go(func() {
				<-start
				v.LookupPath(pathA).ReferencePath()
			})
			for range 3 {
				extra := cuecontext.New().CompileString("{zz: 1}")
				wg.Go(func() {
					<-start
					u := extra.Unify(v)
					_ = u.Validate() // only races matter here
					u.LookupPath(pathA).ReferencePath()
					_ = fmt.Sprint(u.LookupPath(pathN))
				})
			}
			close(start)
			wg.Wait()
		}
	})

	t.Run("Reference", func(t *testing.T) {
		v := cuecontext.New().BuildInstance(load())
		shared := sharedRoot(v)
		inst, _ := v.LookupPath(pathN).Reference()
		inst.Value()
		qt.Assert(t, qt.IsTrue(shared.IsUnprocessed()))
		again, _ := v.LookupPath(pathN).Reference()
		qt.Assert(t, qt.Equals(again, inst))
	})

	t.Run("InstanceValue", func(t *testing.T) {
		// The deprecated Instance gives the value which the Context builds,
		// however many goroutines ask for it first.
		ctx := cuecontext.New()
		inst := load()
		v := ctx.BuildInstance(inst)
		insts, err := (*cue.Runtime)(ctx).BuildInstances([]*build.Instance{inst, inst.Imports[0]})
		qt.Assert(t, qt.IsNil(err))
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				qt.Check(t, qt.Equals(insts[0].Value(), v))
				qt.Check(t, qt.IsNil(insts[1].Value().Err()))
			})
		}
		wg.Wait()
	})

	t.Run("ReferencePath", func(t *testing.T) {
		// A reference to an imported package resolves to an evaluated
		// instance of its root.
		ctx := cuecontext.New()
		v := ctx.BuildInstance(load())
		shared := sharedRoot(v)
		root, path := v.LookupPath(pathA).ReferencePath()
		qt.Assert(t, qt.Equals(path.String(), "S"))
		qt.Assert(t, qt.Equals(root.BuildInstance().ImportPath, "example.com/test/s"))
		qt.Assert(t, qt.Equals(fmt.Sprint(root.LookupPath(path)), "{n: 1}"))
		// Callers may compare roots, with each other and with a build of the
		// package.
		again, _ := v.LookupPath(pathA).ReferencePath()
		qt.Assert(t, qt.Equals(again, root))
		qt.Assert(t, qt.Equals(ctx.BuildInstance(root.BuildInstance()), root))
		// So may they for a builtin package, which is evaluated as it is
		// loaded.
		fn := ctx.CompileString("import \"strings\"\nx: strings.ToUpper").LookupPath(cue.ParsePath("x"))
		builtin, _ := fn.ReferencePath()
		qt.Assert(t, qt.Equals(builtin.BuildInstance().ImportPath, "strings"))
		qt.Assert(t, qt.Equals(ctx.BuildInstance(builtin.BuildInstance()), builtin))
		// A copy of the built value, as data or as its default, is not a
		// root of the package.
		qt.Assert(t, qt.IsNil(v.Eval().BuildInstance()))
		def, _ := ctx.BuildInstance(newInstance(t, "*1 | 2")).Default()
		qt.Assert(t, qt.IsNil(def.BuildInstance()))
		// A reference within a disjunct of a root resolves to that root.
		disj := ctx.BuildInstance(newInstance(t, "*{#A: 1, b: #A} | {c: 2}"))
		def, _ = disj.Default()
		disjRoot, disjPath := def.LookupPath(cue.ParsePath("b")).ReferencePath()
		qt.Assert(t, qt.Equals(disjPath.String(), "#A"))
		qt.Assert(t, qt.Equals(disjRoot, disj))

		qt.Check(t, qt.IsTrue(shared.IsUnprocessed()))
		evaluated := weak.Make(value.Vertex(root))
		root, again = cue.Value{}, cue.Value{}
		qt.Check(t, qt.Equals(reachableAfterGC(evaluated), true)) // The runtime keeps the evaluated instance.
		runtime.KeepAlive(ctx)
	})

	t.Run("Retention", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			use  func(cue.Value)
			// caches is whether use caches an Instance of the imported
			// package, which encloses the value at pathN.
			caches bool
		}{
			// Formatting and Syntax only need the build instance.
			{"Format", func(v cue.Value) { _ = fmt.Sprint(v.LookupPath(pathN)) }, false},
			{"Syntax", func(v cue.Value) { v.LookupPath(pathN).Syntax() }, false},
			{"Reference", func(v cue.Value) { v.LookupPath(pathN).Reference() }, true},
			{"BuildInstances", func(v cue.Value) {
				_, err := (*cue.Runtime)(v.Context()).BuildInstances(v.BuildInstance().Imports)
				qt.Check(t, qt.IsNil(err))
			}, true},
		} {
			ctxPtr, shared := func() (weak.Pointer[cue.Context], *adt.Vertex) {
				ctx := cuecontext.New()
				v := ctx.BuildInstance(load())
				shared := sharedRoot(v)
				tc.use(v)
				_, cached := (*cueruntime.Runtime)(ctx).BuildData(v.BuildInstance().Imports[0])
				qt.Check(t, qt.Equals(cached, tc.caches), qt.Commentf("%s: cached an Instance", tc.name))
				return weak.Make(ctx), shared
			}()
			runtime.GC()
			qt.Check(t, qt.IsNil(ctxPtr.Value()), qt.Commentf("%s: the root keeps its Context alive", tc.name))
			runtime.KeepAlive(shared)
		}
	})
}

// TestConcurrentBuildInstanceError tests concurrent builds of a failing
// package and of two packages importing it, while reading the load errors of
// their build instances, which no build may write to.
func TestConcurrentBuildInstanceError(t *testing.T) {
	fsys := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{Data: []byte(`module: "example.com"
language: version: "v0.16.0"
`)},
		"bad/bad.cue": &fstest.MapFile{Data: []byte(`package bad

x: y
`)},
		"usebad1/usebad1.cue": &fstest.MapFile{Data: []byte(`package usebad1

import "example.com/bad"

z: bad.x
`)},
		"usebad2/usebad2.cue": &fstest.MapFile{Data: []byte(`package usebad2

import "example.com/bad"

z: bad.x
`)},
	}
	// Each iteration builds the instances anew, for another chance to race.
	for range 50 {
		var insts []*build.Instance
		for _, inst := range cueload.Instances([]string{"./usebad1", "./usebad2"}, &cueload.Config{FS: fsys}) {
			insts = append(insts, inst, inst.Imports[0])
		}
		ctx := cuecontext.New()
		var wg sync.WaitGroup
		for _, inst := range insts {
			wg.Go(func() {
				if err := inst.Err; err != nil {
					t.Errorf("load error: %v", err)
				}
				if err := ctx.BuildInstance(inst).Err(); err == nil {
					t.Errorf("building %s succeeded", inst.ImportPath)
				}
			})
		}
		wg.Wait()
	}
}

// TestConcurrentBuildInstancesError tests concurrent calls of the deprecated
// [cue.Runtime.BuildInstances] which share the [cue.Instance] of a failed
// build: its error must be recorded before another call can see it.
func TestConcurrentBuildInstancesError(t *testing.T) {
	fsys := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{Data: []byte(`module: "example.com"
language: version: "v0.16.0"
`)},
		"bad/bad.cue": &fstest.MapFile{Data: []byte(`package bad

x: y
`)},
		"usebad/usebad.cue": &fstest.MapFile{Data: []byte(`package usebad

import "example.com/bad"

z: bad.x
`)},
	}
	usebad := cueload.Instances([]string{"./usebad"}, &cueload.Config{FS: fsys})[0]
	if err := usebad.Err; err != nil {
		t.Fatal(err)
	}
	bad := usebad.Imports[0]

	// The zero cue.Runtime initializes itself lazily, without synchronization.
	r := (*cue.Runtime)(cuecontext.New())
	// Build bad on behalf of an importer, but not its cue.Instance.
	if _, err := r.BuildInstances([]*build.Instance{usebad}); err == nil {
		t.Fatal("building usebad succeeded")
	}
	runConcurrent(t, func() {
		if _, err := r.BuildInstances([]*build.Instance{bad}); err == nil {
			t.Error("building bad succeeded")
		}
	})
}

// TestConcurrentBuiltinPackages tests that separate contexts can evaluate,
// iterate over and export the values of the same builtin packages
// concurrently, including the values which those packages declare in CUE.
func TestConcurrentBuiltinPackages(t *testing.T) {
	const src = `
		import (
			"list"
			"strings"
			"tool/exec"
			"tool/http"
		)

		run: exec.Run & {cmd: ["echo", strings.ToUpper("x")]}
		get: http.Get & {url: "http://localhost"}
		sorted: list.Sort([3, 1, 2], list.Ascending)

		// Values of the packages themselves.
		pkgRun: exec.Run
		pkgDo:  http.Do
		pkgCmp: list.Ascending
		pkgFn:  strings.Join
	`
	var walk func(v cue.Value)
	walk = func(v cue.Value) {
		iter, err := v.Fields(cue.All())
		if err != nil {
			return // not a struct
		}
		for iter.Next() {
			walk(iter.Value())
		}
	}
	runConcurrent(t, func() {
		v := cuecontext.New().CompileString(src)
		if err := v.Validate(); err != nil {
			t.Error(err)
			return
		}
		walk(v)
		_ = v.Syntax(cue.All(), cue.Docs(true))
		_ = v.Syntax(cue.Final())
		if _, err := v.LookupPath(cue.ParsePath("sorted")).MarshalJSON(); err != nil {
			t.Error(err)
		}
	})
}

// runConcurrent launches concurrentWorkers goroutines that each call fn concurrentIterations times.
func runConcurrent(t *testing.T, fn func()) {
	t.Helper()
	var wg sync.WaitGroup
	for range concurrentWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range concurrentIterations {
				fn()
			}
		}()
	}
	wg.Wait()
}
