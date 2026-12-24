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

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	cueerrors "cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/export"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/value"
)

// cmpCtx carries comparison options through the recursive astCmp calls.
type cmpCtx struct {
	// baseLine resolves pos= specs in nested @test(err) directives:
	// wantLine = baseLine + deltaLine. Nested @test(err) directives inside
	// @test(eq, ...) use the outer attribute's base line so force/update
	// writebacks stay relative to the surrounding assertion instead of baking
	// in absolute source lines.
	baseLine int
	// posWriteback, when non-nil, is called by cmpErr when it encounters a
	// pos=[] placeholder inside an @test(eq, {...}) body.  The runner uses it
	// to locate and fill that placeholder in the source attribute.
	// innerAttrText is the raw text of the inner @test(err,...) attribute
	// (used to locate it within the outer @test(eq,...) source text).
	posWriteback func(innerAttrText string, positions []token.Pos)
	// experiments, when non-empty, is a source prefix of file attributes (e.g.
	// "@version(v0.19.0)\n@experiment(predicates)\n") that carries the
	// language version and experiments of the file under test; see
	// [fileExperimentPrefix]. Expected expressions in @test(eq, ...) that are
	// builtin calls or selectors are compiled with this prefix so they may
	// reference experiment-gated builtins (such as countN). Empty means the
	// expression is compiled with a bare BuildExpr at the default language
	// version (the common case).
	experiments string
}

// CompareExpr compares a parsed CUE AST expression against an evaluated
// cue.Value. It returns nil when they match, or a descriptive error.
//
// Unlike compiling the expected expression and using Value.Equal or diff.Diff,
// this approach avoids masking evaluator bugs — the expected expression is
// compared structurally rather than compiled as a whole, so a bug that affects
// both sides equally cannot hide a mismatch. Only leaves, such as literals,
// identifiers, and builtin calls or selectors, and @test(final) values are
// compiled and compared as values.
//
// Additionally, this enables richer comparison than cue.Final() allows:
//   - Disjunctions are compared structurally, order-independently, preserving
//     default markers.
//   - Pattern constraints ([T]: V) are checked for existence and value.
//   - A trailing list ellipsis (...T) checks the list's element constraint.
//   - Definitions (#D) and hidden definitions (_#D) are compared.
func CompareExpr(expr ast.Expr, val cue.Value) error {
	return (&cmpCtx{}).astCmp(cue.Path{}, expr, val)
}

// astCmp is the recursive comparison workhorse. path accumulates the
// human-readable location for error messages.
//
// It checks structural consistency: if the value is a disjunction but the
// expected AST is not (or vice versa for conjunctions), an error is reported.
// Use @test(final) on a field in the expected struct to opt into
// default-resolution, allowing a plain value to match a disjunction default.
func (c *cmpCtx) astCmp(path cue.Path, expr ast.Expr, val cue.Value) error {
	// Structural consistency check: if the value is a disjunction or
	// conjunction, the expected AST must reflect that structure.
	if err := checkStructuralMatch(path, expr, val); err != nil {
		return err
	}

	switch e := expr.(type) {
	case *ast.StructLit:
		return c.cmpStruct(path, e, val)
	case *ast.ListLit:
		if err := checkNoExtraFields(path, val); err != nil {
			return err
		}
		return c.cmpList(path, e, val)
	case *ast.BinaryExpr:
		switch e.Op {
		case token.AND:
			return c.cmpConjunction(path, e, val)
		case token.OR:
			return c.cmpDisjunction(path, e, val)
		}
	case *ast.UnaryExpr:
		// evaluate non-boundary expressions.
		switch e.Op {
		case token.ADD, token.SUB, token.NOT:
			return cmpFinal(path, e, val)
		}
		return c.cmpUnaryExpr(path, e, val)
	case *ast.BasicLit:
		if err := checkNoExtraFields(path, val); err != nil {
			return err
		}
		return cmpFinal(path, e, val)
	case *ast.Ident:
		if err := checkNoExtraFields(path, val); err != nil {
			return err
		}
		return cmpIdent(path, e, val)
	case *ast.ParenExpr:
		return c.astCmp(path, e.X, val)
	case *ast.BottomLit:
		// Kind is BottomKind for any non-concrete value, such as int, so
		// it does not tell an error apart.
		if val.Err() == nil && checkIsErr(val) != nil {
			return pathErr(path, "_|_: expected error, got %v", val)
		}
		return nil
	case *ast.CallExpr, *ast.SelectorExpr:
		return c.cmpBuiltinExpr(path, expr, val)
	}
	return pathErr(path, "unsupported AST node type %T", expr)
}

// checkNoExtraFields reports an error if val has any hidden or definition
// fields that would be silently ignored when the expected expression is a
// non-struct (e.g. a list literal or scalar). In those cases the caller
// must use a struct-form expected value to make hidden fields explicit:
//
//	@test(eq, {_foo: "foo", ["bar"]})
func checkNoExtraFields(path cue.Path, val cue.Value) error {
	iter, err := val.Fields(cue.Definitions(true), cue.Hidden(true))
	if err != nil {
		// Not a struct — no extra fields possible.
		return nil
	}
	for iter.Next() {
		name := iter.Selector().String()
		// Skip list-element index selectors (e.g. "0", "1") that arise when
		// val is a struct with an embedded list — those are part of the list
		// value itself, not extra struct fields.
		if !internal.IsDefOrHidden(name) {
			continue
		}
		return pathErr(path, "value has field %q not present in the non-struct"+
			" expected expression; use a struct form, e.g. @test(eq, {%s: ..., ...})",
			name, name)
	}
	return nil
}

// cmpFinal compiles the AST expression and checks that the compiled value
// equals val. This is the @test(final) path: it opts out of structural
// AST comparison in favor of compile-and-compare. Defaults are resolved
// on val before the check.
func cmpFinal(path cue.Path, expr ast.Expr, val cue.Value) error {
	ctx := value.Context(val)
	var b []byte
	var expected cue.Value
	if lit, ok := expr.(*ast.BasicLit); ok {
		// Literals are the common case; build them without formatting and
		// parsing them again.
		b = []byte(lit.Value)
		expected = ctx.BuildExpr(lit)
	} else {
		var err error
		b, err = format.Node(expr)
		if err != nil {
			return pathErr(path, "cannot format expression: %v", err)
		}
		expected = ctx.CompileString(string(b))
	}
	if err := expected.Err(); err != nil {
		return pathErr(path, "cannot compile expression %q: %v", b, err)
	}
	if !valuesEqual(expected, val) {
		return pathErr(path, "expected %s, got %#v", b, val)
	}
	return nil
}

// valuesEqual compares two cue.Values for equality, ignoring ArcType
// differences. This is necessary because values from optional/required
// fields have a different ArcType than compiled values, which causes
// cue.Value.Equals to return false even when the values are identical.
//
// Unlike CUE equality, an int never equals a float, such as 1 and 1.0.
func valuesEqual(a, b cue.Value) bool {
	if !sameNumberKinds(a, b) {
		return false
	}
	if a.Equals(b) {
		return true
	}
	av, bv := a.Core().V, b.Core().V
	opCtx := value.OpContext(a)
	// Follow structure-sharing pointers on both sides and compare the terminal
	// scalar BaseValues directly. This handles two v3 evaluator behaviors:
	//
	//  1. Disjunct arc vertices may be thin wrappers (ArcType mismatch,
	//     BaseValue = *adt.Vertex sharing) whose deref'd scalar matches a.
	//  2. Arc vertices may have extra hidden arcs via the shared vertex that
	//     prevent adt.Equal from succeeding even when scalar values agree.
	avFinal := av.DerefValue()
	bvFinal := bv.DerefValue()
	if avFinal.Kind() == bvFinal.Kind() {
		avBV, avOk := avFinal.BaseValue.(adt.Value)
		bvBV, bvOk := bvFinal.BaseValue.(adt.Value)
		if avOk && bvOk && adt.Equal(opCtx, avBV, bvBV, 0) {
			return true
		}
	}

	return false
}

// sameNumberKinds reports whether no int in a is a float in b, or the other
// way around, including within the elements and fields which both have.
// Like [cue.Value.Equals], it takes defaults at every level.
func sameNumberKinds(a, b cue.Value) bool {
	a, _ = a.Default()
	b, _ = b.Default()
	switch ak, bk := a.Kind(), b.Kind(); {
	case ak&cue.NumberKind != 0 && bk&cue.NumberKind != 0:
		return ak == bk
	case ak == cue.ListKind && bk == cue.ListKind:
		// On an error, the iterators are empty.
		ai, _ := a.List()
		bi, _ := b.List()
		for ai.Next() && bi.Next() {
			if !sameNumberKinds(ai.Value(), bi.Value()) {
				return false
			}
		}
	case ak == cue.StructKind && bk == cue.StructKind:
		ai, _ := a.Fields(cue.All())
		for ai.Next() {
			bf := b.LookupPath(cue.MakePath(ai.Selector()))
			if bf.Exists() && !sameNumberKinds(ai.Value(), bf) {
				return false
			}
		}
	}
	return true
}

// IsDisjunction reports whether expr represents a disjunction (| or *).
func IsDisjunction(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		return e.Op == token.OR
	case *ast.ParenExpr:
		return IsDisjunction(e.X)
	}
	return false
}

// isASTConjunction reports whether expr represents a conjunction (&).
func isASTConjunction(expr ast.Expr) bool {
	e, ok := expr.(*ast.BinaryExpr)
	return ok && e.Op == token.AND
}

// checkStructuralMatch checks that the AST and value agree on whether
// they are disjunctions or conjunctions. This prevents a plain expected
// value like 1 from silently matching *1 | 2 through default-resolution.
//
// The check is skipped for concrete values: a concrete int like 1 is fine
// even if its Expr() decomposes to a conjunction (e.g. from a pattern
// constraint int & 1), since the result is unambiguously concrete.
func checkStructuralMatch(path cue.Path, expr ast.Expr, val cue.Value) error {
	if val.IsConcrete() {
		return nil
	}
	// Struct literals may contain @test(final) which handles mismatches
	// internally via cmpFinal, so defer the check to cmpStruct.
	if _, ok := expr.(*ast.StructLit); ok {
		return nil
	}
	tv := val.Core()
	switch tv.V.DerefValue().BaseValue.(type) {
	case *adt.Disjunction:
		if !IsDisjunction(expr) {
			return pathErr(path, "value is a disjunction but expected expression is not; "+
				"use a disjunction in the expected value or @test(final) on the field")
		}
	case *adt.Conjunction:
		if !isASTConjunction(expr) {
			return pathErr(path, "value is a conjunction but expected expression is not; "+
				"use a conjunction in the expected value or @test(final) on the field")
		}
	}

	return nil
}

// ── structs ─────────────────────────────────────────────────────────────────

func (c *cmpCtx) cmpStruct(path cue.Path, s *ast.StructLit, val cue.Value) error {
	// Collect expected fields, let bindings, and pattern constraints from the AST.
	// Also detect @test(checkOrder), @test(final), and non-@test attributes.
	type expectedField struct {
		name      string       // raw field name (for errors and checkOrder)
		sel       cue.Selector // ready-to-use selector (encodes kind, pkg, constraint)
		final     bool         // @test(final): resolve default before comparing
		ignore    bool         // @test(ignore): skip eq descent; field need not exist
		errChecks []*errArgs   // each @test(err, ...): check value is error instead of comparing
		value     ast.Expr
		attrs     []*ast.Attribute // non-@test attributes
	}
	type expectedLet struct {
		name string
		expr ast.Expr
	}
	type expectedPattern struct {
		pattern ast.Expr // the expression inside [...]
		value   ast.Expr
	}

	var fields []expectedField
	var lets []expectedLet
	var patterns []expectedPattern
	checkOrder := false
	allFinal := false
	hasEmbed := false
	hasEmbedBottom := false       // expected struct has embedded _|_ (lenient mode)
	var embedErrChecks []*errArgs // @test(err, ...) at struct top level (applies to BaseValue)
	seenShareIDs := make(map[string]bool)

	for _, d := range s.Elts {
		switch d := d.(type) {
		case *ast.Attribute:
			// Look for @test directives; ignore other attributes.
			if k, _ := d.Split(); k == "test" {
				pa, err := parseTestAttr(d)
				if err != nil {
					return pathErr(path, "%v", err)
				}
				switch pa.directive {
				case "checkOrder":
					checkOrder = true
				case "final":
					allFinal = true
				case "err":
					// Top-level @test(err, ...) refers to the error
					// carried by the struct's BaseValue (paired with an
					// embedded _|_ on the same struct).
					ea := cmp.Or(pa.errArgs, &errArgs{})
					ea.srcAttrText = d.Text
					embedErrChecks = append(embedErrChecks, ea)
				}
			}
		case *ast.LetClause:
			lets = append(lets, expectedLet{name: d.Ident.Name, expr: d.Expr})
		case *ast.Field:
			// Separate non-@test attributes from @test attributes.
			// Detect @test(final), @test(ignore), @test(err), and @test(shareID=name)
			// on individual fields.
			var nonTestAttrs []*ast.Attribute
			isFinal := false
			isIgnore := false
			var errCks []*errArgs
			for _, a := range d.Attrs {
				if k, _ := a.Split(); k == "test" {
					pa, err := parseTestAttr(a)
					if err != nil {
						return pathErr(path, "%v", err)
					}
					switch pa.directive {
					case "final":
						isFinal = true
					case "ignore":
						isIgnore = true
					case "err":
						ea := cmp.Or(pa.errArgs, &errArgs{}) // bare @test(err) → empty errArgs
						ea.srcAttrText = a.Text
						errCks = append(errCks, ea)
					case "shareID":
						// The first field with a given shareID name runs the eq check
						// normally so every value-expr pair is checked at least once.
						// Subsequent fields with the same shareID name skip the eq
						// check; sharing is verified separately by runShareIDChecks.
						if seenShareIDs[pa.value] {
							isIgnore = true
						} else {
							seenShareIDs[pa.value] = true
						}
					}
				} else {
					nonTestAttrs = append(nonTestAttrs, a)
				}
			}
			constraint := d.Constraint
			switch label := d.Label.(type) {
			case *ast.Ident:
				name := label.Name
				// For hidden fields, a $pkg suffix specifies the package scope.
				// e.g. _foo$mypkg means hidden field _foo scoped to package mypkg,
				// stored as ":mypkg" in inline-compiled sources (colon-prefixed).
				var sel cue.Selector
				if !internal.IsHidden(name) {
					sel = cue.Label(label)
				} else {
					pkg := "_"
					if i := strings.IndexByte(name, '$'); i >= 0 {
						pkg = ":" + name[i+1:]
						name = name[:i]
					}
					sel = cue.Hid(name, pkg)
				}
				sel = applyConstraint(sel, constraint)
				fields = append(fields, expectedField{
					name:      name,
					sel:       sel,
					final:     isFinal,
					ignore:    isIgnore,
					errChecks: errCks,
					value:     d.Value,
					attrs:     nonTestAttrs,
				})
			case *ast.BasicLit:
				sel := cue.Label(label)
				fields = append(fields, expectedField{
					name:      sel.String(),
					sel:       applyConstraint(sel, constraint),
					final:     isFinal,
					ignore:    isIgnore,
					errChecks: errCks,
					value:     d.Value,
					attrs:     nonTestAttrs,
				})
			case *ast.ListLit:
				// Pattern constraint [expr]: value.
				if len(label.Elts) != 1 {
					return pathErr(path, "pattern constraint label must have exactly one element")
				}
				patterns = append(patterns, expectedPattern{pattern: label.Elts[0], value: d.Value})
			}
		case *ast.EmbedDecl:
			hasEmbed = true
			// The parser emits `_|_` (token.BOTTOM) as *ast.BottomLit
			// unconditionally, so a single type assertion suffices.
			if _, ok := d.Expr.(*ast.BottomLit); ok {
				hasEmbedBottom = true
			}
			if err := c.cmpEmbedExpr(path, d.Expr, val); err != nil {
				return err
			}
			// Embeddings are collected for non-struct value handling below.
		}
	}

	// When the expected struct has no embedded expression, verify that the actual
	// value also carries no embedded scalar or type constraint. Without this check,
	// omitting an embed from the expected value silently passes (e.g. writing
	// {_#cond: true} when the actual value is {5, _#cond: true}).
	if !hasEmbed {
		if scalar, ok := embeddedScalar(val); ok {
			return pathErr(path, "value has embedded %v but expected struct has no embedded expression",
				scalar)
		}
	}
	// Reject a value which is itself an error, including an incomplete one,
	// even when it keeps its arcs, as with an unsatisfied struct validator:
	// an expected struct without an embedded _|_ asserts a struct, not an
	// error. An error which is only a descendant's, marked as a child error,
	// is left to the field loop below, which finds it at the child's path,
	// unless the descendant is another node's, as with a reference to a
	// structural cycle, which holds the error without the fields.
	if !hasEmbedBottom {
		if vx := val.Core().V; vx != nil {
			if b := vx.Bottom(); b != nil && !(b.ChildError && b.Node == vx.DerefValue()) {
				return pathErr(path, "value is an error (%v) but expected struct has no embedded _|_; use {_|_, ...} to assert error", b.Err)
			}
		}
	}

	// Check struct-level @test(err, ...) (paired with embedded _|_) against
	// the BaseValue's error.
	if err := c.cmpErrs(path, val, embedErrChecks); err != nil {
		return err
	}

	// Lenient mode: when the expected struct has an embedded _|_, the
	// struct itself is being asserted as erroneous. The error itself
	// (and any @test(err, ...) annotation) is what matters; the other
	// expected decls (fields, patterns, lets, attributes) are
	// informational and may diverge across evaluation orderings. Skip
	// them so test assertions are robust to where exactly within the
	// erroneous subtree the error surfaces.
	if hasEmbedBottom {
		return nil
	}

	// Compare regular fields (including definitions, optional, required, hidden).
	seen := make(map[cue.Selector]bool, len(fields))
	for _, ef := range fields {
		seen[ef.sel] = true
		child := val.LookupPath(cue.MakePath(ef.sel))

		fieldPath := path.Append(ef.sel)

		// @test(ignore): skip eq descent; field need not be present.
		// Other directives (e.g. @test(err)) still run if the field exists.
		if ef.ignore {
			if child.Exists() {
				if err := c.cmpErrs(fieldPath, child, ef.errChecks); err != nil {
					return err
				}
			}
			continue
		}

		if !child.Exists() {
			return pathErr(path, "field %q not found in value", ef.name)
		}

		// @test(err): check value is an error instead of normal comparison.
		if len(ef.errChecks) > 0 {
			if err := c.cmpErrs(fieldPath, child, ef.errChecks); err != nil {
				return err
			}
			continue
		}

		cmpChild := child
		isFinal := ef.final || allFinal
		if isFinal {
			// @test(final): resolve the default value before comparing,
			// and skip the structural disjunction/conjunction check.
			if d, ok := child.Default(); ok {
				cmpChild = d
			}
		}
		var cmpErr error
		if isFinal {
			cmpErr = cmpFinal(fieldPath, ef.value, cmpChild)
		} else {
			cmpErr = c.astCmp(fieldPath, ef.value, cmpChild)
		}
		if cmpErr != nil {
			return cmpErr
		}
		// Check attributes: order-independent matching, supporting
		// multiple attributes with the same key (e.g. @foo() @foo(other)).
		if err := cmpFieldAttrs(fieldPath, ef.attrs, child); err != nil {
			return err
		}
	}

	// Check for unexpected fields in the value.
	opts := []cue.Option{cue.Definitions(true), cue.Hidden(true), cue.Optional(true)}
	iter, err := val.Fields(opts...)
	if err != nil {
		return pathErr(path, "cannot iterate value fields: %v", err)
	}
	var valFieldOrder []string
	for iter.Next() {
		sel := iter.Selector()
		if sel.IsConstraint() && sel.ConstraintType() == cue.PatternConstraint {
			continue // skip pattern constraints here
		}
		var name string
		if sel.IsString() {
			name = sel.Unquoted()
		} else {
			name = sel.String()
		}
		valFieldOrder = append(valFieldOrder, name)
		// When the expected struct embeds a non-struct value (list or scalar),
		// Fields() may also return list-element index selectors (e.g. "0", "1").
		// These are part of the embedded base value and should not be flagged
		// as unexpected — skip them when there was an EmbedDecl in the expected.
		if hasEmbed && !sel.IsString() && !internal.IsDefOrHidden(name) {
			continue
		}
		// In a closed struct, optional fields with an error value (e.g.
		// b?: _|_ from a disallowed field) are a structural consequence of
		// closing, not a value mismatch. Skip them so that the expected
		// expression need not enumerate every disallowed optional field.
		if val.IsClosed() && iter.IsOptional() && iter.Value().Err() != nil {
			continue
		}
		// A hidden field is seen only if the expected struct names its
		// package scope: bare _foo (pkg="_") does not match a _foo scoped
		// to a package, which must be written as _foo$pkg.
		if !seen[sel] {
			displayName := name
			if iter.IsOptional() {
				displayName += "?"
			}
			return pathErr(path, "unexpected field %q in value", displayName)
		}
	}

	// Check field ordering if @test(checkOrder) was present.
	if checkOrder {
		astOrder := make([]string, len(fields))
		for i, f := range fields {
			astOrder[i] = f.name
		}
		if len(astOrder) != len(valFieldOrder) {
			return pathErr(path, "checkOrder: field count mismatch: expected %d, got %d",
				len(astOrder), len(valFieldOrder))
		}
		for i := range astOrder {
			if astOrder[i] != valFieldOrder[i] {
				return pathErr(path, "checkOrder: field %d: expected %q, got %q",
					i, astOrder[i], valFieldOrder[i])
			}
		}
	}

	// Compare pattern constraints.
	if len(patterns) > 0 {
		patIter, err := val.Fields(cue.Patterns(true))
		if err != nil {
			return pathErr(path, "cannot iterate value patterns: %v", err)
		}
		type valPat struct {
			sel   cue.Selector
			value cue.Value
		}
		var valPatterns []valPat
		for patIter.Next() {
			sel := patIter.Selector()
			if !sel.IsConstraint() {
				continue
			}
			valPatterns = append(valPatterns, valPat{sel, patIter.Value()})
		}

		if len(valPatterns) != len(patterns) {
			return pathErr(path, "expected %d pattern constraint(s), got %d",
				len(patterns), len(valPatterns))
		}

		// Match each expected pattern constraint with a distinct one of the
		// value, independently of their order. An expected one may compare
		// equal to several of the value's, as [] does with both [...int] and
		// [...string], so find a complete matching by augmenting paths rather
		// than taking the first match.
		patPaths := make([]cue.Path, len(patterns))
		candidates := make([][]int, len(patterns))
		for i, ep := range patterns {
			patPaths[i] = path.Append(cue.Str(fmt.Sprintf("[%s]", toStr(ep.pattern))))
			var valueErrs []error
			for j, vp := range valPatterns {
				if c.astCmp(patPaths[i], ep.pattern, vp.sel.Pattern()) != nil {
					continue
				}
				if err := c.astCmp(patPaths[i], ep.value, vp.value); err != nil {
					valueErrs = append(valueErrs, err)
					continue
				}
				candidates[i] = append(candidates[i], j)
			}
			if len(candidates[i]) == 0 {
				if len(valueErrs) > 0 {
					return pathErr(patPaths[i], "incompatible pattern value: %w", errors.Join(valueErrs...))
				}
				return pathErr(patPaths[i], "pattern constraint %v not found in value", toStr(ep.pattern))
			}
		}
		owner := slices.Repeat([]int{-1}, len(valPatterns)) // index into patterns
		seen := make([]bool, len(valPatterns))
		var augment func(i int) bool
		augment = func(i int) bool {
			for _, j := range candidates[i] {
				if seen[j] {
					continue
				}
				seen[j] = true
				if owner[j] < 0 || augment(owner[j]) {
					owner[j] = i
					return true
				}
			}
			return false
		}
		for i, ep := range patterns {
			clear(seen)
			if !augment(i) {
				return pathErr(patPaths[i], "pattern constraint %v already matched by another expected one", toStr(ep.pattern))
			}
		}
	}

	// Compare let bindings listed in the expected struct.
	// Each expected let must be present in the evaluated vertex with a matching value.
	if len(lets) > 0 {
		opCtx := value.OpContext(val)
		v := value.Vertex(val)

		// Build a map from let base-name to arc.
		valLets := make(map[string]*adt.Vertex, len(v.Arcs))
		for _, arc := range v.Arcs {
			if arc.Label.IsLet() {
				name := arc.Label.IdentString(opCtx)
				valLets[name] = arc
			}
		}

		for _, el := range lets {
			arc, ok := valLets[el.name]
			if !ok {
				return pathErr(path, "let binding %q not found in value", el.name)
			}
			letPath := path.Append(cue.Str("let " + el.name))
			letVal := value.Make(opCtx, arc)
			if err := c.astCmp(letPath, el.expr, letVal); err != nil {
				return err
			}
		}
	}

	return nil
}

// ── attribute comparison ────────────────────────────────────────────────────

// cmpFieldAttrs compares expected AST attributes against the actual attributes
// on a cue.Value field. Matching is order-independent and supports multiple
// attributes with the same key (e.g. @foo() @foo(other)).
// Both missing and unexpected attributes are reported as errors.
func cmpFieldAttrs(path cue.Path, expected []*ast.Attribute, child cue.Value) error {
	// Collect value attributes as key:body pairs.
	type attrEntry struct {
		key  string
		body string
	}
	var valAttrs []attrEntry
	for _, a := range export.ExtractFieldAttrs(child.Core().V) {
		k, body := a.Split()
		if k == "test" {
			continue // skip @test directives
		}
		valAttrs = append(valAttrs, attrEntry{k, body})
	}

	// Order-independent matching: each expected attr must match exactly one
	// value attr, and vice versa.
	matched := make([]bool, len(valAttrs))
	for _, a := range expected {
		k, body := a.Split()
		found := false
		for j, va := range valAttrs {
			if matched[j] {
				continue
			}
			if va.key == k && va.body == body {
				matched[j] = true
				found = true
				break
			}
		}
		if !found {
			return pathErr(path, "expected attribute @%s(%s), not found in value", k, body)
		}
	}
	// Check for unexpected value attributes.
	for j, va := range valAttrs {
		if !matched[j] {
			return pathErr(path, "unexpected attribute @%s(%s) in value", va.key, va.body)
		}
	}
	return nil
}

// ── error assertions ────────────────────────────────────────────────────────

// cmpErrs runs [cmpCtx.cmpErr] for each of eas.
func (c *cmpCtx) cmpErrs(path cue.Path, val cue.Value, eas []*errArgs) error {
	for _, ea := range eas {
		if err := c.cmpErr(path, val, ea); err != nil {
			return err
		}
	}
	return nil
}

// cmpErr checks that val is an error, optionally validating error code and
// positions. This implements @test(err, ...) on fields within an expected struct.
//
// Position specs without a file name are relative to [cmpCtx.baseLine].
func (c *cmpCtx) cmpErr(path cue.Path, val cue.Value, ea *errArgs) error {
	if ea.any {
		// @test(err, any, ...): val itself need not carry the error
		// directly; the assertion holds when any descendant matches
		// the supplied properties (code=, contains=, args=). pos=
		// is not supported with any= because positions describe a
		// specific source location, not a property of the subtree.
		if ea.posSet {
			return pathErr(path, "@test(err, any, pos=...): pos= is not supported with any")
		}
		if !findDescendantError(val, ea) {
			return pathErr(path, "expected a descendant error matching code=%v contains=%q, none found", ea.codes, ea.contains)
		}
		return nil
	}
	if err := checkIsErr(val); err != nil {
		return pathErr(path, "%v", err)
	}
	if err := ea.validateErrProperties(val); err != nil {
		return pathErr(path, "%v", err)
	}
	if ea.posSet {
		err := val.Err()
		if err == nil {
			return pathErr(path, "@test(err, pos=...): value has no error")
		}
		positions := cueerrors.Positions(err)
		isPlaceholder := len(ea.pos) == 0
		// pos=[] is a fill-in placeholder: update with CUE_UPDATE=1, same as
		// the top-level @test(err, pos=[]) path in checkErrPositions.
		if ((isPlaceholder && cuetest.UpdateOrDiffGoldenFiles()) || cuetest.ForceUpdateGoldenFiles()) && c.posWriteback != nil && ea.srcAttrText != "" {
			c.posWriteback(ea.srcAttrText, positions)
			return nil
		}
		if len(positions) != len(ea.pos) {
			var got []string
			for _, p := range positions {
				got = append(got, fmtPos(p))
			}
			msg := formatPosCountMismatch("@test(err, pos=...)", len(positions), len(ea.pos))
			return pathErr(path, "%s %v", msg, got)
		}
		// Order-independent matching: each expected position must match
		// exactly one actual position.
		matched := make([]bool, len(positions))
		for _, exp := range ea.pos {
			found := false
			for j, got := range positions {
				if matched[j] {
					continue
				}
				if exp.fileName != "" {
					if got.Filename() == exp.fileName && got.Line() == exp.absLine && got.Column() == exp.col {
						matched[j] = true
						found = true
						break
					}
				} else {
					wantLine := c.baseLine + exp.deltaLine
					if got.Line() == wantLine && got.Column() == exp.col {
						matched[j] = true
						found = true
						break
					}
				}
			}
			if !found {
				var got []string
				for _, p := range positions {
					got = append(got, fmtPos(p))
				}
				wantLine := c.baseLine + exp.deltaLine
				return pathErr(path, "@test(err, pos=...): no match for expected position %d:%d in %v",
					wantLine, exp.col, got)
			}
		}
	}
	return nil
}

// ── lists ───────────────────────────────────────────────────────────────────

// cmpList compares a list literal against a list value. A trailing ellipsis
// ...T in the expected list requires the value to be an open list whose
// element constraint compares equal to T. Without one, the value's openness
// and element constraints are not checked.
func (c *cmpCtx) cmpList(path cue.Path, l *ast.ListLit, val cue.Value) error {
	if val.IncompleteKind() != cue.ListKind {
		return pathErr(path, "expected list, got %v", val.IncompleteKind())
	}
	elts := l.Elts
	var ellipsis *ast.Ellipsis
	if n := len(elts); n > 0 {
		if e, ok := elts[n-1].(*ast.Ellipsis); ok {
			ellipsis = e
			elts = elts[:n-1]
		}
	}
	iter, err := val.List()
	if err != nil {
		return pathErr(path, "cannot iterate value list: %v", err)
	}
	i := 0
	for ; i < len(elts) && iter.Next(); i++ {
		elemPath := path.Append(cue.Index(i))
		if err := c.astCmp(elemPath, elts[i], iter.Value()); err != nil {
			return err
		}
	}
	// Count remaining value elements.
	count := i
	for iter.Next() {
		count++
	}
	if count != len(elts) {
		what := "elements"
		if ellipsis != nil {
			what = "elements before the ellipsis"
		}
		return pathErr(path, "list: expected %d %s, value has %d", len(elts), what, count)
	}
	if ellipsis != nil {
		return c.cmpListEllipsis(path, ellipsis, val)
	}
	return nil
}

// cmpListEllipsis checks that val is an open list whose element constraint
// compares equal to the type of the ellipsis e.
func (c *cmpCtx) cmpListEllipsis(path cue.Path, e *ast.Ellipsis, val cue.Value) error {
	// Do not use the default value, which closes an open list.
	if val.Core().V.DerefValue().IsClosedList() {
		return pathErr(path, "list: expected an open list, value is closed")
	}
	// The value's element constraints may be split across several patterns,
	// such as with [...int] & [1, ...]. Compare what applies to an index past
	// the elements, which all of them match.
	elemPath := path.Append(cue.AnyIndex)
	elem := val.LookupPath(cue.MakePath(cue.AnyIndex))
	if !elem.Exists() {
		return pathErr(elemPath, "cannot look up element constraint: %v", elem.Err())
	}
	var typ ast.Expr = ast.NewIdent("_")
	if e.Type != nil {
		typ = e.Type
	}
	if err := c.astCmp(elemPath, typ, elem); err != nil {
		return pathErr(elemPath, "incompatible element constraint: %w", err)
	}
	return nil
}

// ── disjunctions ────────────────────────────────────────────────────────────

// astDisjunct holds a single disjunct extracted from the AST.
type astDisjunct struct {
	expr      ast.Expr
	isDefault bool
}

// flattenDisjunction recursively collects disjuncts from nested OR
// expressions, tracking default markers (*expr).
func flattenDisjunction(expr ast.Expr) []astDisjunct {
	switch e := expr.(type) {
	case *ast.BinaryExpr:
		if e.Op == token.OR {
			return append(flattenDisjunction(e.X), flattenDisjunction(e.Y)...)
		}
	case *ast.UnaryExpr:
		if e.Op == token.MUL {
			ds := flattenDisjunction(e.X)
			for i := range ds {
				ds[i].isDefault = true
			}
			return ds
		}
	case *ast.ParenExpr:
		return flattenDisjunction(e.X)
	}
	return []astDisjunct{{expr: expr}}
}

func (c *cmpCtx) cmpDisjunction(path cue.Path, expr ast.Expr, val cue.Value) error {
	astDs := flattenDisjunction(expr)

	// Get disjuncts from the value's disjunction.
	// Use DerefValue() to follow sharing/forwarding pointers to the actual vertex.
	tv := val.Core()
	dj, ok := tv.V.DerefValue().BaseValue.(*adt.Disjunction)
	if !ok {
		return pathErr(path, "expected expression is a disjunction but value is not; "+
			"wrap the expected value in a struct or use at= to target a sub-field")
	}

	// Match value disjuncts to AST disjuncts order-independently.
	// Each value disjunct must match exactly one AST disjunct.
	if len(dj.Values) != len(astDs) {
		return pathErr(path, "disjunction: expected %d disjunct(s), got %d",
			len(astDs), len(dj.Values))
	}

	// Separate AST disjuncts into defaults and non-defaults.
	var astDefaults, astNonDefaults []ast.Expr
	for _, d := range astDs {
		if d.isDefault {
			astDefaults = append(astDefaults, d.expr)
		} else {
			astNonDefaults = append(astNonDefaults, d.expr)
		}
	}

	vDefs := dj.Values[:dj.NumDefaults]
	vNonDefs := dj.Values[dj.NumDefaults:]

	// Check count agreement between AST and value for defaults and non-defaults.
	if len(astDefaults) != len(vDefs) {
		return pathErr(path, "disjunction: expected %d default(s), got %d",
			len(astDefaults), len(vDefs))
	}
	if len(astNonDefaults) != len(vNonDefs) {
		return pathErr(path, "disjunction: expected %d non-default(s), got %d",
			len(astNonDefaults), len(vNonDefs))
	}

	opCtx := value.OpContext(val)

	// Order-independent matching: defaults against defaults.
	if err := c.matchDisjuncts(path, opCtx, "default", astDefaults, vDefs); err != nil {
		return err
	}
	// Non-defaults against non-defaults.
	return c.matchDisjuncts(path, opCtx, "non-default", astNonDefaults, vNonDefs)
}

// matchDisjuncts performs order-independent matching of AST expressions
// against value disjuncts. kind is "default" or "non-default" for error
// messages.
func (c *cmpCtx) matchDisjuncts(path cue.Path, opCtx *adt.OpContext, kind string, astExprs []ast.Expr, vals []adt.Value) error {
	matched := make([]bool, len(vals))
	for _, ae := range astExprs {
		found := false
		for j, v := range vals {
			if matched[j] {
				continue
			}
			if c.astCmp(path, ae, value.Make(opCtx, v)) == nil {
				matched[j] = true
				found = true
				break
			}
		}
		if !found {
			return pathErr(path, "%s: no matching %s disjunct %s", pos(ae), kind, toStr(ae))
		}
	}
	return nil
}

// FlattenConjunction collects all conjuncts from nested & expressions.
func FlattenConjunction(expr ast.Expr) []ast.Expr {
	if e, ok := expr.(*ast.BinaryExpr); ok && e.Op == token.AND {
		return append(FlattenConjunction(e.X), FlattenConjunction(e.Y)...)
	}
	if e, ok := expr.(*ast.ParenExpr); ok {
		return FlattenConjunction(e.X)
	}
	return []ast.Expr{expr}
}

func (c *cmpCtx) cmpConjunction(path cue.Path, e *ast.BinaryExpr, val cue.Value) error {
	// Try to build the conjunction expression to validate it.  This fails for
	// experimental operators such as == (structcmp).  In that case proceed with
	// per-conjunct comparison; if the expression is genuinely wrong the
	// individual c.astCmp calls below will still catch the mismatch.
	// TODO(inline): allow setting the experiments in the cue.Context?
	ctx := value.Context(val)
	ctx.BuildExpr(e, cue.InferBuiltins(true)) //nolint:errcheck

	astParts := FlattenConjunction(e)
	op, args := val.Eval().Expr()
	if op != cue.AndOp && op != cue.NoOp {
		// The conjunction may have been simplified during evaluation
		// (e.g. struct.MaxFields(2) & {} evaluates to a plain struct value).
		// We could be comparing a struct and a struct and a validator.
		return pathErr(path, "expected conjunction (&), got %v", op)
	}
	if len(args) != len(astParts) {
		return pathErr(path, "conjunction: expected %d conjunct(s), got %d",
			len(astParts), len(args))
	}
	// Order-independent matching.
	matched := make([]bool, len(args))
	for _, ae := range astParts {
		found := false
		if s, ok := ae.(*ast.StructLit); ok {
			if err := c.cmpStruct(path, s, val); err != nil {
				return err
			}
			continue
		}
		for j, vd := range args {
			if matched[j] {
				continue
			}
			if c.astCmp(path, ae, vd) == nil {
				matched[j] = true
				found = true
				break
			}
		}
		if !found {
			return pathErr(path, "%s: no matching conjunct expr %s", pos(ae), toStr(ae))
		}
	}
	return nil
}

// ── unary expressions (non-default) ────────────────────────────────────────

func (c *cmpCtx) cmpUnaryExpr(path cue.Path, e *ast.UnaryExpr, val cue.Value) error {
	op, args := val.Eval().Expr()
	if len(args) != 1 {
		return pathErr(path, "expected unary %v, got op=%v with %d args", e.Op, op, len(args))
	}
	wantOp := tokenToOp(e.Op)
	if op != wantOp {
		return pathErr(path, "expected op %v, got %v", wantOp, op)
	}
	return c.astCmp(path, e.X, args[0])
}

func toStr(expr ast.Expr) string {
	b, err := format.Node(expr)
	if err != nil {
		return fmt.Sprintf("cannot format expression: %v", err)
	}
	return string(b)
}

// ── builtin call and selector expressions ───────────────────────────────────

// cmpBuiltinExpr compiles expr using InferBuiltins so that unresolved
// package-qualified references (e.g. struct.MaxFields(2), math.Pi) resolve to
// CUE builtin packages, then compares the resulting value against val.
//
// When the file under test enables per-file experiments (c.experiments), expr
// is compiled as the file-level embedding of a synthetic file whose attributes
// carry the file's language version and experiments, so it may reference
// experiment-gated builtins (e.g. countN). The synthetic file is compiled in
// val's context so the resulting value is comparable to val.
func (c *cmpCtx) cmpBuiltinExpr(path cue.Path, expr ast.Expr, val cue.Value) error {
	ctx := value.Context(val)
	var expected cue.Value
	if c.experiments != "" {
		src := c.experiments + toStr(expr) + "\n"
		expected = ctx.CompileString(src, cue.InferBuiltins(true))
	} else {
		expected = ctx.BuildExpr(expr, cue.InferBuiltins(true))
	}
	if err := expected.Err(); err != nil {
		return pathErr(path, "cannot compile expression %s: %v", toStr(expr), err)
	}
	if !valuesEqual(expected, val) {
		return pathErr(path, "expected %s, got %v", toStr(expr), val)
	}
	return nil
}

// ── identifiers (types and special values) ──────────────────────────────────

func cmpIdent(path cue.Path, id *ast.Ident, val cue.Value) error {
	switch id.Name {

	// Bottom: value must be an error.
	case "_|_":
		if val.Err() == nil {
			return pathErr(path, "expected bottom (_|_), got %v", val)
		}
		return nil

	default:
		return cmpFinal(path, id, val)
	}
}

// ── field selector helpers ──────────────────────────────────────────────────

// applyConstraint wraps sel with Optional or Required based on the constraint token.
func applyConstraint(sel cue.Selector, constraint token.Token) cue.Selector {
	switch constraint {
	case token.OPTION:
		return sel.Optional()
	case token.NOT:
		return sel.Required()
	}
	return sel
}

// ── helpers ─────────────────────────────────────────────────────────────────

// cmpEmbedExpr compares an embedded expression from an expected struct against
// the actual value. It bypasses checkNoExtraFields because the outer cmpStruct
// already validates all struct-level fields via its seen-set check.
//
// Lists are compared directly via cmpList. Scalars are extracted first via
// embeddedScalar so that astCmp sees a pure scalar rather than the surrounding
// struct arcs.
func (c *cmpCtx) cmpEmbedExpr(path cue.Path, expr ast.Expr, val cue.Value) error {
	if listExpr, ok := expr.(*ast.ListLit); ok {
		return c.cmpList(path, listExpr, val)
	}
	innerVal := val
	if scalar, ok := embeddedScalar(val); ok {
		innerVal = scalar
	}
	return c.astCmp(path, expr, innerVal)
}

// embeddedScalar extracts the embedded non-struct, non-list BaseValue from a
// vertex value, following vertex indirections that arise with structure sharing.
// Returns (scalar, true) when the base value is an adt.Value that is not a
// further Vertex (e.g. a concrete int, a type constraint like string, a bound).
// Returns (zero, false) when the base value is a StructMarker, ListMarker, or nil.
func embeddedScalar(val cue.Value) (cue.Value, bool) {
	for v := val.Core().V; v != nil; {
		bv, ok := v.BaseValue.(adt.Value)
		if !ok {
			return cue.Value{}, false // *StructMarker or *ListMarker
		}
		if _, isBottom := bv.(*adt.Bottom); isBottom {
			return cue.Value{}, false // error base value — not an embedded scalar
		}
		if vertex, ok2 := bv.(*adt.Vertex); ok2 {
			v = vertex // follow structure-sharing indirection
			continue
		}
		// *adt.BasicType{K: StructKind|ListKind} is semantically equivalent to
		// *StructMarker/*ListMarker: it just means "it's a struct/list". Treat
		// it the same way so that {port: ""} matches a struct whose BaseValue
		// is BasicType{StructKind} without requiring an embedded expression.
		if bt, ok2 := bv.(*adt.BasicType); ok2 && (bt.K == adt.StructKind || bt.K == adt.ListKind) {
			return cue.Value{}, false
		}
		return value.Make(value.OpContext(val), bv), true
	}
	return cue.Value{}, false
}

func pathErr(path cue.Path, format string, args ...any) error {
	prefix := path.String()
	if prefix == "" {
		return fmt.Errorf(format, args...)
	}
	return fmt.Errorf("%s: "+format, append([]any{prefix}, args...)...)
}

func pos(n ast.Node) token.Pos {
	return n.Pos()
}

// tokenToOp converts an ast token to the cue.Op equivalent.
func tokenToOp(t token.Token) cue.Op {
	switch t {
	case token.ADD:
		return cue.AddOp
	case token.SUB:
		return cue.SubtractOp
	case token.MUL:
		return cue.MultiplyOp
	case token.QUO:
		return cue.FloatQuotientOp
	case token.LSS:
		return cue.LessThanOp
	case token.LEQ:
		return cue.LessThanEqualOp
	case token.GTR:
		return cue.GreaterThanOp
	case token.GEQ:
		return cue.GreaterThanEqualOp
	case token.NEQ:
		return cue.NotEqualOp
	case token.EQL:
		return cue.EqualOp
	case token.MAT:
		return cue.RegexMatchOp
	case token.NMAT:
		return cue.NotRegexMatchOp
	default:
		return cue.NoOp
	}
}
