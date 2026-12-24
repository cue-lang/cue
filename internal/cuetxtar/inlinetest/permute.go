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

// This file implements @test(permute) assertions for the inline test runner.

package inlinetest

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/runtime"
	"cuelang.org/go/internal/core/walk"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/value"
)

// maxPermuteFields limits the fields in a @test(permute) group, as each of the
// N! orderings is evaluated: 120 for five fields, but 720 for six.
const maxPermuteFields = 5

// runInlinePermutes processes @test(permute) attributes within an inline-form
// test root. It supports two forms:
//
//  1. Field attribute: @test(permute) on individual fields collects those fields
//     into a group under their parent struct. Only the marked fields are permuted.
//
//  2. Decl attribute: @test(permute[, count=N]) as a declaration inside a struct
//     means "permute all fields within this struct." The optional count=N asserts
//     the number of permutations (N!); count= (empty) is a fill-in placeholder
//     that CUE_UPDATE=1 fills automatically.
func (r *inlineRunner) runInlinePermutes(t testing.TB, rootPath cue.Path, records []attrRecord) {
	type permuteGroup struct {
		lit     *ast.StructLit // the struct whose fields are permuted
		path    cue.Path       // the path of lit
		all     bool           // decl form: permute all fields
		fields  []string       // field form: the fields to permute
		countPA parsedTestAttr // the directive which holds, or is to hold, count=
	}
	var groups []*permuteGroup
	byLit := make(map[*ast.StructLit]*permuteGroup)

	for _, rec := range records {
		if !pathHasPrefix(rec.path, rootPath) || rec.structLit == nil {
			continue // a top-level field has no struct to permute
		}
		if rec.parsed.directive != "permute" || !r.isActive(rec) {
			continue
		}
		pa := rec.parsed
		r.markEffective(pa)
		// The decl form sits in the struct at the record's path,
		// and the field form on one of its fields.
		path := rec.path
		if rec.field != nil {
			sels := path.Selectors()
			path = cue.MakePath(sels[:len(sels)-1]...)
		}
		g := byLit[rec.structLit]
		if g == nil {
			g = &permuteGroup{lit: rec.structLit, path: path, countPA: pa}
			byLit[rec.structLit] = g
			groups = append(groups, g)
		} else if g.countPA.count == nil && pa.count != nil {
			// The count= option may be on any attribute of the group,
			// such as the last of several declarations of one field.
			g.countPA = pa
		}
		if rec.field == nil {
			g.all = true
		} else {
			g.fields = append(g.fields, labelKey(rec.field.Label))
		}
	}

	for _, g := range groups {
		fields := g.fields
		if g.all {
			fields = nil
		}
		if n := r.runPermuteAssertion(t, g.lit, g.path, fields, records); n > 0 {
			r.checkPermuteCount(t, g.path, g.countPA, n)
		}
	}
}

// checkPermuteCount verifies or auto-updates the count= option inside a
// @test(permute, count=N) directive after all permutations for a group have
// run. CUE_UPDATE fills a missing or empty count; only CUE_UPDATE=force
// replaces a wrong one.
func (r *inlineRunner) checkPermuteCount(t testing.TB, path cue.Path, pa parsedTestAttr, actualCount int) {
	t.Helper()
	if pa.count == nil || pa.count.Value() == "" {
		// No count= option yet, or an empty placeholder: fill it in when updating.
		if cuetest.UpdateOrDiffGoldenFiles() {
			r.enqueueInlineFill(pa, buildPermuteAttr(pa, actualCount))
		}
		return
	}
	countVal := pa.count.Value()
	expected, err := strconv.Atoi(countVal)
	if err != nil {
		t.Errorf("path %s: @test(permute, count=%q): cannot parse as integer", path, countVal)
		return
	}
	if expected == actualCount {
		return // matches
	}
	if cuetest.ForceUpdateGoldenFiles() {
		r.enqueueInlineFill(pa, buildPermuteAttr(pa, actualCount))
		return
	}
	t.Errorf("path %s: @test(permute, count=...): got %d permutations, want %d", path, actualCount, expected)
}

// buildPermuteAttr constructs the replacement text for a @test(permute, count=N)
// directive, preserving any version suffix and non-count options.
func buildPermuteAttr(pa parsedTestAttr, count int) string {
	directive := pa.versioned("permute")
	var extras []string
	for _, f := range pa.raw.Fields[1:] {
		if f.Key() == "count" {
			continue // replaced below
		}
		extras = append(extras, f.Text())
	}
	if len(extras) > 0 {
		return fmt.Sprintf("@test(%s, %s, count=%d)", directive, strings.Join(extras, ", "), count)
	}
	return fmt.Sprintf("@test(%s, count=%d)", directive, count)
}

// runPermuteAssertion evaluates targetLit, the struct at structPath, with its
// fields in each of the N! orders, and asserts that all of them pass the @test
// directives within that struct, as the source order does. fieldNames lists the
// fields to permute; nil means permute all fields.
//
// It reorders the compiled declarations rather than the source, so the fields
// keep their positions, and errors still point at the archive's source lines.
//
// Returns the number of permutations evaluated (N!), or 0 after reporting why
// there are none.
func (r *inlineRunner) runPermuteAssertion(t testing.TB, targetLit *ast.StructLit, structPath cue.Path, fieldNames []string, records []attrRecord) int {
	t.Helper()
	lit := r.compiledStruct(targetLit)
	if lit == nil {
		t.Errorf("path %s: @test(permute): cannot find the compiled struct", structPath)
		return 0
	}
	var at []int // the indices in lit.Decls of the fields to permute
	for i, d := range lit.Decls {
		f, ok := d.Source().(*ast.Field)
		if ok && (len(fieldNames) == 0 || slices.Contains(fieldNames, labelKey(f.Label))) {
			at = append(at, i)
		}
	}
	n := len(at)
	if n < 2 {
		t.Errorf("path %s: @test(permute): need at least two fields to permute, got %d", structPath, n)
		return 0
	}
	if n > maxPermuteFields {
		t.Errorf("path %s: @test(permute): cannot permute %d fields, the limit is %d; mark only the fields whose order matters with @test(permute)",
			structPath, n, maxPermuteFields)
		return 0
	}

	// Select the directives to replay on each ordering once.
	type pathDirectives struct {
		path       cue.Path
		rel        cue.Path // path relative to structPath
		directives []parsedTestAttr
	}
	depth := len(structPath.Selectors())
	var checks []pathDirectives
	seenPaths := make(map[string]bool)
	for _, rec := range records {
		key := rec.path.String()
		if seenPaths[key] || !pathHasPrefix(rec.path, structPath) {
			continue
		}
		seenPaths[key] = true
		directives := selectActiveDirectives(r.byPath, rec.path)
		rel := cue.MakePath(rec.path.Selectors()[depth:]...)
		checks = append(checks, pathDirectives{rec.path, rel, directives})
	}

	// Reorder the declarations in place, as evaluating them does not keep any
	// state in them, and the value of the entire archive is already final.
	defer func(prev []adt.Decl) { lit.Decls = prev }(lit.Decls)
	decls := slices.Clone(lit.Decls)
	lit.Decls = decls

	defer func(prev bool) { r.suppressWritebacks = prev }(r.suppressWritebacks)
	r.suppressWritebacks = true
	count, failed := 0, false
	check := func() {
		count++
		// Reuse the archive's context, so that the builtin packages are only
		// loaded once.
		val := finalizeAt(r.ctx, &adt.Vertex{Conjuncts: slices.Clone(r.compiled)}, structPath)
		cap := &failCapture{TB: t}
		for _, c := range checks {
			r.runDirectivesForPath(cap, c.path, val.LookupPath(c.rel), c.directives)
		}
		// Report only the first failing ordering, but check them all, as any
		// may fail an @test(eq:todo) which must then not be promoted.
		if failed || !cap.failed {
			return
		}
		failed = true
		var order []string
		for _, i := range at {
			order = append(order, labelKey(decls[i].Source().(*ast.Field).Label))
		}
		t.Errorf("path %s: @test(permute): ordering [%s] fails directive checks:\n%s\ngot:  %s",
			structPath, strings.Join(order, ", "), strings.TrimSpace(cap.msgs.String()), r.formatValue(val, "", 0))
	}

	// Heap's algorithm: generates all N! permutations via in-place swaps,
	// starting with the source order.
	var generate func(k int)
	generate = func(k int) {
		if k == 1 {
			check()
			return
		}
		for i := range k {
			generate(k - 1)
			j := 0
			if k%2 == 0 {
				j = i
			}
			decls[at[j]], decls[at[k-1]] = decls[at[k-1]], decls[at[j]]
		}
	}
	generate(n)
	t.Logf("path %s: @test(permute): evaluated %d permutations of %d fields", structPath, count, n)
	return count
}

// compiledStruct returns the struct compiled from lit, or nil if there is none.
func (r *inlineRunner) compiledStruct(lit *ast.StructLit) (found *adt.StructLit) {
	v := walk.Visitor{Before: func(n adt.Node) bool {
		if s, ok := n.(*adt.StructLit); ok && s.Src == lit {
			found = s
		}
		return found == nil
	}}
	for _, c := range r.compiled {
		v.Elem(c.Elem())
	}
	return found
}

// finalizeAt returns the value at path in v. It evaluates that value and what it
// depends on, but not the other fields of v and of the structs on the way there.
//
// Hence it lacks an error which one of those structs reports on the field
// leading to path, such as one that a closed struct does not allow, even if a
// test expects it. It also misses any effect of evaluating another field first.
func finalizeAt(ctx *cue.Context, v *adt.Vertex, path cue.Path) cue.Value {
	opCtx := adt.NewContext((*runtime.Runtime)(ctx), nil)
	sels := path.Selectors()
	for len(sels) > 0 {
		v.CompleteArcsShallow(opCtx)
		arcs := v.DerefValue().Arcs
		i := slices.IndexFunc(arcs, func(a *adt.Vertex) bool {
			// A constraint such as "foo?" is not a field yet.
			return a.ArcType == adt.ArcMember &&
				a.Label.SelectorString(opCtx) == sels[0].String() &&
				a.Label.PkgID(opCtx) == sels[0].PkgPath()
		})
		if i < 0 {
			break // no such field, which LookupPath reports
		}
		v, sels = arcs[i], sels[1:]
	}
	v.Finalize(opCtx)
	return value.Make(opCtx, v).LookupPath(cue.MakePath(sels...))
}
