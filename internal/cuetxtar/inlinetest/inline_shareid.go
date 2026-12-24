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

package inlinetest

// This file implements @test(shareID=...) vertex-sharing assertions.
// This is isolated here because it is high-scrutiny: it verifies evaluator
// internals (vertex identity) and any logic change could silently allow
// regressions in structure sharing.

import (
	"maps"
	"slices"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/internal/cuetest"
)

// ─────────────────────────────────────────────────────────────────────────────
// Section 8: shareID — vertex sharing assertions
// ─────────────────────────────────────────────────────────────────────────────

// extractShareIDsFromEqExpr walks the expression of an @test(eq, EXPR) body
// and collects all @test(shareID=name) annotations.
// basePath is the CUE path of the @test(eq) attribute.
//
// Supported expression forms:
//   - *ast.StructLit: @test(shareID=name) on fields → path = basePath.fieldLabel
//   - *ast.ListLit:   @test(shareID=name) as decl attrs inside struct elements
//     → path = basePath.Index(i)
//
// Returns a map from shareID name to the absolute paths of fields in that group.
func extractShareIDsFromEqExpr(expr ast.Expr, basePath cue.Path) map[string][]cue.Path {
	var result map[string][]cue.Path
	addResult := func(name string, p cue.Path) {
		if result == nil {
			result = make(map[string][]cue.Path)
		}
		result[name] = append(result[name], p)
	}
	collectShareIDAttrs := func(attrs []*ast.Attribute, path cue.Path) {
		for _, a := range attrs {
			if k, _ := a.Split(); k != "test" {
				continue
			}
			pa, err := parseTestAttr(a)
			if err != nil || pa.directive != "shareID" {
				continue
			}
			addResult(pa.value, applyAt(path, pa))
		}
	}

	switch x := expr.(type) {
	case *ast.StructLit:
		// Struct body: look for @test(shareID=name) on fields.
		for _, d := range x.Elts {
			f, ok := d.(*ast.Field)
			if !ok || len(f.Attrs) == 0 {
				continue
			}
			collectShareIDAttrs(f.Attrs, basePath.Append(labelSelector(f.Label, "")))
		}

	case *ast.ListLit:
		// List body: look for @test(shareID=name) as decl attrs inside
		// struct elements. The path for element i is basePath.Index(i).
		for i, elt := range x.Elts {
			s, ok := elt.(*ast.StructLit)
			if !ok {
				continue
			}
			elemPath := basePath.Append(cue.Index(i))
			for _, d := range s.Elts {
				a, ok := d.(*ast.Attribute)
				if !ok {
					continue
				}
				collectShareIDAttrs([]*ast.Attribute{a}, elemPath)
			}
		}
	}
	return result
}

// collectShareIDsForRoot builds a map of shareID name → CUE paths by scanning
// all attrRecords within rootPath in two ways:
//
//  1. Direct @test(shareID=name) field attributes in the source — each record
//     with directive "shareID" contributes its rec.path to the named group.
//
//  2. @test(shareID=name) annotations on fields inside @test(eq, STRUCT) bodies
//     — the struct is parsed and fields carrying shareID annotations are mapped
//     to their absolute paths (basePath + fieldLabel).
//
// An empty rootPath scans all records, for sharing across roots.
func (r *InlineRunner) collectShareIDsForRoot(records []attrRecord, rootPath cue.Path) map[string][]cue.Path {
	var shareGroups map[string][]cue.Path
	add := func(id string, p cue.Path) {
		if shareGroups == nil {
			shareGroups = make(map[string][]cue.Path)
		}
		shareGroups[id] = append(shareGroups[id], p)
	}

	for _, rec := range records {
		if !pathHasPrefix(rec.path, rootPath) {
			continue
		}
		pa := rec.parsed
		if pa.directive != "shareID" && pa.directive != "eq" {
			continue
		}
		// A todo form is left to collectTodoShareIDs, and an unversioned
		// form which a versioned one replaces asserts nothing.
		if pa.version == "todo" || !r.isActive(rec) {
			continue
		}

		switch pa.directive {
		case "shareID":
			// Direct field attribute: @test(shareID=name) on a source field.
			// Optional at=N sub-option selects list element N within the field.
			add(pa.value, applyAt(rec.path, pa))
			r.markEffective(pa)

		case "eq":
			// Eq body: extract @test(shareID=name) from fields in the struct
			// literal, which is compared with the value at the at= path.
			for id, paths := range extractShareIDsFromEqExpr(pa.eqExpr, applyAt(rec.path, pa)) {
				for _, p := range paths {
					add(id, p)
				}
			}
		}
	}
	return shareGroups
}

// runShareIDChecks verifies that all paths in each shareID group dereference to
// the same canonical *adt.Vertex, confirming that the CUE evaluator shares the
// vertex rather than copying it.
func (r *InlineRunner) runShareIDChecks(t testing.TB, fileVal cue.Value, shareGroups map[string][]cue.Path) {
	t.Helper()
	for _, id := range slices.Sorted(maps.Keys(shareGroups)) {
		r.checkShareIDGroup(t, fileVal, id, shareGroups[id])
	}
}

// checkShareIDGroup reports the paths of one shareID group that do not
// dereference to the vertex of its first path.
func (r *InlineRunner) checkShareIDGroup(t testing.TB, fileVal cue.Value, id string, paths []cue.Path) {
	t.Helper()
	if len(paths) < 2 {
		return // need at least two to assert sharing
	}
	firstVal := fileVal.LookupPath(paths[0])
	firstCore := firstVal.Core()
	if firstCore.V == nil {
		t.Errorf("@test(shareID=%s): path %s: not found in evaluated value", id, paths[0])
		return
	}
	derefFirst := firstCore.V.DerefValue()
	for _, p := range paths[1:] {
		otherVal := fileVal.LookupPath(p)
		otherCore := otherVal.Core()
		if otherCore.V == nil {
			t.Errorf("@test(shareID=%s): path %s: not found in evaluated value", id, p)
			continue
		}
		derefOther := otherCore.V.DerefValue()
		if derefFirst != derefOther {
			t.Errorf("@test(shareID=%s): %s and %s are not shared (different vertices)",
				id, paths[0], p)
		}
	}
}

// todoShareID is a direct @test(shareID:todo=name) attribute with the path
// it asserts.
type todoShareID struct {
	attr parsedTestAttr
	path cue.Path
}

// collectTodoShareIDs collects the direct @test(shareID:todo=name)
// attributes by group name.
func (r *InlineRunner) collectTodoShareIDs(records []attrRecord) map[string][]todoShareID {
	var todos map[string][]todoShareID
	for _, rec := range records {
		pa := rec.parsed
		if pa.directive != "shareID" || pa.version != "todo" {
			continue
		}
		if todos == nil {
			todos = make(map[string][]todoShareID)
		}
		todos[pa.value] = append(todos[pa.value], todoShareID{pa, applyAt(rec.path, pa)})
		r.markEffective(pa)
	}
	return todos
}

// runTodoShareIDChecks checks each group of todos, joined by the members of
// the same name in groups, as expected to fail: a group that is not shared
// is logged, and one that is shared warns and, under CUE_UPDATE, has the
// :todo qualifier dropped from its attributes.
func (r *InlineRunner) runTodoShareIDChecks(t testing.TB, fileVal cue.Value, groups map[string][]cue.Path, todos map[string][]todoShareID) {
	t.Helper()
	for id, members := range todos {
		paths := slices.Clone(groups[id])
		for _, m := range members {
			paths = append(paths, m.path)
		}
		if len(paths) < 2 {
			continue // asserts nothing, so it can neither fail nor pass
		}
		cap := &FailCapture{TB: t}
		r.checkShareIDGroup(cap, fileVal, id, paths)
		if cap.Failed() {
			t.Logf("TODO shareID:todo (still failing): %s\n%s", id, cap.Messages())
			continue
		}
		t.Logf("WARNING: TODO shareID:todo now passes for %s — consider upgrading to @test(shareID=%s)", id, id)
		if !cuetest.UpdateOrDiffGoldenFiles() {
			continue
		}
		for _, m := range members {
			r.enqueueInlineFill(m.attr, func() string { return promoteTodoAttr(m.attr) })
		}
	}
}
