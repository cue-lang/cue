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
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/cuetest"
	"golang.org/x/sync/errgroup"
)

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
		parentPath cue.Path
		fields     []string       // nil means permute all fields
		permutePA  parsedTestAttr // permute directive (decl form); used for count
		hasPA      bool           // true when permutePA is set (decl form)
	}
	var permuteGroups []permuteGroup
	parentSeen := map[string]int{} // parentPath.String() → index in permuteGroups

	for _, rec := range records {
		if !pathHasPrefix(rec.path, rootPath) {
			continue
		}
		for _, pa := range selectActiveDirectives(r.byPath, rec.path, version) {
			if pa.directive != "permute" {
				continue
			}
			if rec.isDeclAttr {
				// Decl form: @test(permute[, count=N]) inside a struct → permute all
				// fields in that struct. The path points to the struct itself.
				key := rec.path.String()
				if _, ok := parentSeen[key]; !ok {
					parentSeen[key] = len(permuteGroups)
					permuteGroups = append(permuteGroups, permuteGroup{
						parentPath: rec.path,
						permutePA:  pa,
						hasPA:      true,
					})
				}
				continue
			}

			// Field form: @test(permute) on a field → collect into parent group.
			sels := rec.path.Selectors()
			if len(sels) < 2 {
				continue // top-level field permute not supported in inline form
			}
			parentPath := cue.MakePath(sels[:len(sels)-1]...)
			fieldName := sels[len(sels)-1].String()
			key := parentPath.String()
			if idx, ok := parentSeen[key]; ok {
				g := &permuteGroups[idx]
				g.fields = append(g.fields, fieldName)
				// The count= option may be on any field of the group, such
				// as the last of several declarations of one field.
				if !hasPermuteCount(g.permutePA) && hasPermuteCount(pa) {
					g.permutePA = pa
				}
			} else {
				parentSeen[key] = len(permuteGroups)
				permuteGroups = append(permuteGroups, permuteGroup{
					parentPath: parentPath,
					fields:     []string{fieldName},
					permutePA:  pa,
					hasPA:      true,
				})
			}
		}
	}

	for _, group := range permuteGroups {
		groupPerms := r.runPermuteAssertion(t, group.parentPath, group.fields, records, version)
		if groupPerms > 0 && group.hasPA {
			r.checkPermuteCount(t, group.parentPath, group.permutePA, groupPerms)
		}
	}
}

// hasPermuteCount reports whether a permute directive has a count= option.
func hasPermuteCount(pa parsedTestAttr) bool {
	return slices.ContainsFunc(pa.raw.Fields[1:], func(kv internal.KeyValue) bool { return kv.Key() == "count" })
}

// checkPermuteCount verifies or auto-updates the count= option inside a
// @test(permute, count=N) directive after all permutations for a group have
// run. Under CUE_UPDATE modes the count is filled or replaced with the actual
// value.
func (r *inlineRunner) checkPermuteCount(t testing.TB, path cue.Path, pa parsedTestAttr, actualCount int) {
	t.Helper()
	// Find the count= option.
	countVal := ""
	hasCount := false
	for _, f := range pa.raw.Fields[1:] {
		if f.Key() == "count" {
			hasCount = true
			countVal = f.Value()
			break
		}
	}
	if !hasCount {
		// No count= option yet — add it when updating.
		if cuetest.UpdateOrDiffGoldenFiles() {
			r.enqueueInlineFill(pa, buildPermuteAttr(pa, actualCount))
		}
		return
	}
	if countVal == "" {
		// Empty count= placeholder — fill with actual count.
		if cuetest.UpdateOrDiffGoldenFiles() {
			r.enqueueInlineFill(pa, buildPermuteAttr(pa, actualCount))
		}
		return
	}
	expected, err := strconv.Atoi(countVal)
	if err != nil {
		t.Errorf("path %s: @test(permute, count=%q): cannot parse as integer", path, countVal)
		return
	}
	if expected == actualCount {
		return // matches
	}
	if cuetest.UpdateOrDiffGoldenFiles() {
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
// at structPath and asserts that every ordering passes the @test directives
// within that struct, as the source ordering does.
// fieldNames lists the fields to permute; nil means permute all fields.
// Uses Heap's algorithm to enumerate the permutations by in-place swaps.
// Returns the total number of permutations evaluated (N!), or 0 if skipped
// (fewer than 2 permutable fields).
func (r *inlineRunner) runPermuteAssertion(t testing.TB, structPath cue.Path, fieldNames []string, records []attrRecord, version string) int {
	t.Helper()
	if r.cueFiles == nil {
		return 0
	}

	// Locate the struct literal and the indices of permutable fields in the AST.
	var targetLit *ast.StructLit
	var permIndices []int
	for _, cf := range r.cueFiles {
		targetLit, permIndices = findPermFieldsAtPath(cf.strippedAST, structPath, fieldNames)
		if targetLit != nil && len(permIndices) >= 2 {
			break
		}
	}
	if targetLit == nil || len(permIndices) < 2 {
		return 0 // fewer than two permutable fields — nothing to test
	}

	n := len(permIndices)

	// Name the permuted fields, for reporting a failing ordering.
	fields := make([]ast.Node, n)
	labels := make([]string, n)
	for i, idx := range permIndices {
		fields[i] = targetLit.Elts[idx]
		if f, ok := targetLit.Elts[idx].(*ast.Field); ok {
			labels[i] = identStr(f.Label)
		} else {
			labels[i] = fmt.Sprintf("[%d]", i)
		}
	}

	// perm[i] = which original field goes to permuted position i.
	perm := make([]int, n)
	for i := range perm {
		perm[i] = i
	}
	c := make([]int, n)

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
			c[i]++
		}
	}
	generate(n)

	// Evaluating the orderings dominates the cost, so do it in parallel.
	var g errgroup.Group
	g.SetLimit(runtime.GOMAXPROCS(0))
	for _, o := range orderings {
		g.Go(func() error {
			o.val, o.err = r.buildPermuted(targetLit, fields, o.perm)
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

// buildPermuted evaluates the archive with the fields of target reordered so
// that the position of fields[i] holds fields[perm[i]]. Rather than compiling
// a reordered copy of the file, it reorders the compiled declarations, copying
// only the structs and fields on the path to them. Evaluation does not modify
// compiled values, so it may be called concurrently.
//
// The fields keep their source positions, so only the evaluation order
// changes, and errors still point at the archive's source lines.
func (r *inlineRunner) buildPermuted(target *ast.StructLit, fields []ast.Node, perm []int) (cue.Value, error) {
	conjuncts := slices.Clone(r.compiled)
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

// findPermFieldsAtPath walks file following structPath and returns the
// *ast.StructLit at that location together with the indices of permutable
// *ast.Field entries inside it.  If fieldNames is nil or empty every
// *ast.Field in the struct is included; otherwise only the named ones.
func findPermFieldsAtPath(file *ast.File, structPath cue.Path, fieldNames []string) (*ast.StructLit, []int) {
	sels := structPath.Selectors()
	if len(sels) == 0 {
		return nil, nil
	}

	// Navigate the AST following each selector.
	decls := file.Decls
	var targetLit *ast.StructLit
	for i, sel := range sels {
		name := sel.String()
		var found *ast.Field
		for _, d := range decls {
			f, ok := d.(*ast.Field)
			if !ok {
				continue
			}
			if identStr(f.Label) == name {
				found = f
				break
			}
		}
		if found == nil {
			return nil, nil
		}
		sl, ok := found.Value.(*ast.StructLit)
		if !ok {
			return nil, nil
		}
		if i == len(sels)-1 {
			targetLit = sl
		} else {
			decls = sl.Elts
		}
	}
	if targetLit == nil {
		return nil, nil
	}

	// Collect the indices of fields to permute.
	permSet := make(map[string]bool, len(fieldNames))
	for _, name := range fieldNames {
		permSet[name] = true
	}
	allFields := len(fieldNames) == 0

	var indices []int
	for i, elt := range targetLit.Elts {
		f, ok := elt.(*ast.Field)
		if !ok {
			continue
		}
		name := identStr(f.Label)
		if allFields || permSet[name] {
			indices = append(indices, i)
		}
	}
	return targetLit, indices
}
