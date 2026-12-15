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
// It contains the Heap's-algorithm permutation engine and the AST field-finder
// that locates struct literals by CUE path.
package cuetxtar

import (
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/walk"
	"cuelang.org/go/internal/cuetest"
	"golang.org/x/sync/errgroup"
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
func (r *inlineRunner) runInlinePermutes(t testing.TB, rootPath cue.Path, records []attrRecord, version string) {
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
		if rec.parsed.directive != "permute" || !r.isActive(rec, version) {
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
		if n := r.runPermuteAssertion(t, g.lit, g.path, fields, records, version); n > 0 {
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
	directive := "permute"
	if pa.version != "" {
		directive += ":" + pa.version
	}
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

// runPermuteAssertion evaluates all N! field-order permutations of the struct
// literal targetLit, which is at structPath, and asserts that every ordering
// passes the @test directives within that struct, as the source ordering does.
// fieldNames lists the fields to permute; nil means permute all fields.
// Uses Heap's algorithm to enumerate the permutations by in-place swaps.
// Returns the total number of permutations evaluated (N!), or 0 if skipped
// (fewer than 2 permutable fields, or more than [maxPermuteFields]).
func (r *inlineRunner) runPermuteAssertion(t testing.TB, targetLit *ast.StructLit, structPath cue.Path, fieldNames []string, records []attrRecord, version string) int {
	t.Helper()
	permIndices := permFieldIndices(targetLit, fieldNames)
	if len(permIndices) < 2 {
		return 0 // fewer than two permutable fields — nothing to test
	}

	n := len(permIndices)
	if n > maxPermuteFields {
		t.Errorf("path %s: @test(permute): cannot permute %d fields, the limit is %d; mark only the fields whose order matters with @test(permute)",
			structPath, n, maxPermuteFields)
		return 0
	}

	// Name the permuted fields, for reporting a failing ordering.
	fields := make([]ast.Node, n)
	labels := make([]string, n)
	for i, idx := range permIndices {
		fields[i] = targetLit.Elts[idx]
		labels[i] = labelKey(targetLit.Elts[idx].(*ast.Field).Label)
	}

	// perm[i] = which original field goes to permuted position i.
	perm := make([]int, n)
	for i := range perm {
		perm[i] = i
	}

	type ordering struct {
		perm []int
		val  cue.Value
		err  error
	}
	var orderings []*ordering

	// Heap's algorithm: generates all N! permutations via in-place swaps,
	// starting with the identity.
	var generate func(k int)
	generate = func(k int) {
		if k == 1 {
			orderings = append(orderings, &ordering{perm: slices.Clone(perm)})
			return
		}
		for i := 0; i < k; i++ {
			generate(k - 1)
			if k%2 == 0 {
				perm[i], perm[k-1] = perm[k-1], perm[i]
			} else {
				perm[0], perm[k-1] = perm[k-1], perm[0]
			}
		}
	}
	generate(n)

	compiled := r.neededBy(structPath)

	// Evaluating the orderings dominates the cost, so do it in parallel.
	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for _, o := range orderings {
		g.Go(func() error {
			o.val, o.err = r.buildPermuted(compiled, targetLit, fields, o.perm)
			return nil
		})
	}
	g.Wait()

	// The identity ordering is the baseline the others are compared with.
	if err := orderings[0].err; err != nil {
		t.Errorf("path %s: @test(permute): baseline evaluation error: %v", structPath, err)
		return 0
	}
	baseline := orderings[0].val.LookupPath(structPath)

	// Select the directives to replay on each ordering once.
	type pathDirectives struct {
		path       cue.Path
		directives []parsedTestAttr
	}
	var checks []pathDirectives
	seenPaths := make(map[string]bool)
	for _, rec := range records {
		key := rec.path.String()
		if seenPaths[key] || !pathHasPrefix(rec.path, structPath) {
			continue
		}
		seenPaths[key] = true
		directives := slices.DeleteFunc(selectActiveDirectives(r.byPath, rec.path, version), func(pa parsedTestAttr) bool {
			return pa.directive == "permute" // avoid recursion
		})
		checks = append(checks, pathDirectives{rec.path, directives})
	}

	for _, o := range orderings[1:] {
		if o.err != nil {
			continue
		}
		cap := &failCapture{TB: t}
		prevSuppress := r.suppressWritebacks
		r.suppressWritebacks = true
		for _, c := range checks {
			r.runDirectivesForPath(cap, c.path, o.val.LookupPath(c.path), c.directives)
		}
		r.suppressWritebacks = prevSuppress
		msgs := strings.TrimSpace(cap.msgs.String())
		if msgs != "" {
			permNames := make([]string, n)
			for i, p := range o.perm {
				permNames[i] = labels[p]
			}
			t.Errorf("path %s: @test(permute): ordering [%s] fails directive checks:\n%s\ngot:  %s\nwant: %s",
				structPath, strings.Join(permNames, ", "),
				msgs,
				r.formatValue(o.val.LookupPath(structPath), "", 0), r.formatValue(baseline, "", 0))
			break // report only the first differing permutation
		}
	}
	t.Logf("path %s: @test(permute): evaluated %d permutations of %d fields", structPath, len(orderings), n)
	return len(orderings)
}

// neededBy returns the compiled files without the top-level fields and lets
// which evaluating path cannot need, as each ordering would otherwise evaluate
// the entire archive. What remains is the field holding path, the declarations
// without a fixed label, such as embeddings and pattern constraints, and any
// field or let which those refer to, directly or not.
//
// References are matched by label alone, so a reference to a nested field also
// keeps a top-level field with the same label.
func (r *inlineRunner) neededBy(path cue.Path) []adt.Conjunct {
	root := path.Selectors()[0].String()
	needed := map[adt.Feature]bool{}
	needAll := false
	refs := walk.Visitor{Before: func(n adt.Node) bool {
		switch x := n.(type) {
		case *adt.FieldReference:
			needed[x.Label] = true
		case *adt.LetReference:
			needed[x.Label] = true
		case *adt.ValueReference:
			needAll = true // `self` may select any field
		}
		return true
	}}
	unneeded := func(d adt.Decl) bool {
		switch x := d.(type) {
		case *adt.Field:
			return !needed[x.Label] && labelKey(x.Src.Label) != root
		case *adt.LetField:
			return !needed[x.Label]
		}
		return false
	}

	// Each declaration kept may refer to others, so repeat until none is added.
	conjuncts := slices.Clone(r.compiled)
	for n := -1; n < len(needed); {
		n = len(needed)
		for i, c := range r.compiled {
			lit := c.Expr().(*adt.StructLit)
			decls := slices.DeleteFunc(slices.Clone(lit.Decls), unneeded)
			lit = &adt.StructLit{Src: lit.Src, Decls: decls}
			refs.Elem(lit)
			conjuncts[i] = adt.MakeRootConjunct(c.Env, lit)
		}
	}
	if needAll {
		return r.compiled
	}
	return conjuncts
}

// buildPermuted evaluates compiled with the fields of target reordered so
// that the position of fields[i] holds fields[perm[i]]. Rather than compiling
// a reordered copy of the file, it reorders the compiled declarations, copying
// only the structs and fields on the path to them. Evaluation does not modify
// compiled values, so it may be called concurrently.
//
// The fields keep their source positions, so only the evaluation order
// changes, and errors still point at the archive's source lines.
func (r *inlineRunner) buildPermuted(compiled []adt.Conjunct, target *ast.StructLit, fields []ast.Node, perm []int) (cue.Value, error) {
	conjuncts := slices.Clone(compiled)
	for i, c := range conjuncts {
		if lit := permuteCompiled(c.Expr(), target, fields, perm); lit != nil {
			// Reuse the archive's context, which is safe for concurrent use,
			// rather than loading the builtin packages again for each ordering.
			conjuncts[i] = adt.MakeRootConjunct(c.Env, lit)
			val, _ := finalize(r.ctx, &adt.Vertex{Conjuncts: conjuncts})
			return val, nil
		}
	}
	return cue.Value{}, fmt.Errorf("cannot find the compiled fields")
}

// permuteCompiled returns a copy of x with the declarations of the struct
// compiled from target reordered as in [inlineRunner.buildPermuted], or nil
// if x does not contain them.
func permuteCompiled(x adt.Expr, target *ast.StructLit, fields []ast.Node, perm []int) *adt.StructLit {
	lit, ok := x.(*adt.StructLit)
	if !ok {
		return nil
	}
	if lit.Src == target {
		at := make([]int, len(fields)) // the index in lit.Decls of each field
		found := 0
		for i, d := range lit.Decls {
			if k := slices.Index(fields, d.Source()); k >= 0 {
				at[k] = i
				found++
			}
		}
		if found != len(fields) {
			return nil
		}
		decls := slices.Clone(lit.Decls)
		for i, p := range perm {
			decls[at[i]] = lit.Decls[at[p]]
		}
		return &adt.StructLit{Src: lit.Src, Decls: decls}
	}
	for i, d := range lit.Decls {
		if f, ok := d.(*adt.Field); ok {
			if sub := permuteCompiled(f.Value, target, fields, perm); sub != nil {
				f2 := *f
				f2.Value = sub
				decls := slices.Clone(lit.Decls)
				decls[i] = &f2
				return &adt.StructLit{Src: lit.Src, Decls: decls}
			}
		}
	}
	return nil
}

// permFieldIndices returns the indices in lit.Elts of the fields to permute:
// those named in fieldNames, or every field if fieldNames is empty.
func permFieldIndices(lit *ast.StructLit, fieldNames []string) []int {
	var indices []int
	for i, elt := range lit.Elts {
		f, ok := elt.(*ast.Field)
		if ok && (len(fieldNames) == 0 || slices.Contains(fieldNames, labelKey(f.Label))) {
			indices = append(indices, i)
		}
	}
	return indices
}
