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

package cuetxtar

// This file implements value formatting for @test(eq, ...) bodies and
// @test(debug, ...) / @test(debugCheck, ...) output capture.
// Changes here are low-risk: their effect is immediately visible in test
// output and golden files.

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	cueerrors "cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/debug"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/value"
)

// eqWriter bundles the runner and source file name for writing @test(eq, ...)
// bodies. Methods on eqWriter access r.formatPosSpec and the opCtx directly,
// eliminating the need to thread a formatPos closure through every call.
type eqWriter struct {
	r           *inlineRunner
	srcFileName string
	baseLine    int
	opCtx       *adt.OpContext
	// seen tracks vertices currently on the write stack for cycle detection.
	// When writeStruct encounters a vertex already in seen, it emits "~" to
	// indicate a shared/cyclic reference and avoids infinite recursion.
	seen map[*adt.Vertex]bool
}

func (w *eqWriter) formatPos(p token.Pos) string {
	return w.r.formatPosSpec(p, w.baseLine, w.srcFileName)
}

// makeSafeVal wraps v in a cue.Value via value.Make, guarding against infinite
// evaluator recursion. When v is an *adt.Vertex that has already been touched
// by the evaluator (BaseValue != nil), it may be stuck in "evaluating" state
// due to a structural cycle. Calling value.Make would trigger Finalize, which
// re-enters the evaluator and recurses infinitely. ForceDone marks the vertex
// as finalized so that Finalize is an immediate no-op for such vertices.
func (w *eqWriter) makeSafeVal(v adt.Value) cue.Value {
	if vx, ok := v.(*adt.Vertex); ok && vx.BaseValue != nil {
		vx.ForceDone()
	}
	return value.Make(w.opCtx, v)
}

// eqFillAttr builds an @test(eq, <value>[, at=<atStr>]) attribute for fill/force-update.
func (r *inlineRunner) eqFillAttr(v cue.Value, atStr string, pa parsedTestAttr) string {
	if r.isError(v) {
		return "@test(err)"
	}
	return r.eqFillAttrStr(r.formatValue(v, pa.srcFileName, pa.baseLine), atStr, pa)
}

// eqFillAttrStr builds @test(eq, <exprStr>[, at=<atStr>]).
// For multi-line expressions, if the compact single-line form is < 20 chars it
// is used directly; otherwise lines after the first are re-indented using the
// leading whitespace of the source line containing the @test attribute (the
// same offset trick as formatDebugAttr, but without an extra tab because
// format.Node already carries one tab of relative indentation).
func (r *inlineRunner) eqFillAttrStr(exprStr, atStr string, pa parsedTestAttr) string {
	if strings.Contains(exprStr, "\n") {
		if compact := compactCUEExpr(exprStr); len(compact) < 20 {
			exprStr = compact
		} else {
			indent := r.attrLineIndent(pa)
			exprStr = strings.ReplaceAll(exprStr, "\n", "\n"+indent)
			// Strip trailing whitespace from blank lines to avoid
			// "non-matching whitespace" parse errors in multiline strings:
			// a blank line that is all-whitespace must have zero characters
			// (not indentation spaces) to satisfy CUE's multiline string rules.
			lines := strings.Split(exprStr, "\n")
			for i, line := range lines {
				if strings.TrimSpace(line) == "" {
					lines[i] = ""
				}
			}
			exprStr = strings.Join(lines, "\n")
		}
	}
	if atStr != "" {
		return fmt.Sprintf("@test(eq, %s, at=%s)", exprStr, atStr)
	}
	return fmt.Sprintf("@test(eq, %s)", exprStr)
}

// compactCUEExpr collapses a multi-line CUE expression produced by format.Node
// into a single line. It handles struct and list literals by joining their
// tab-indented field lines with ", ". Only safe for shallow (non-nested)
// structures; deeply-nested values will exceed the 20-char threshold and use
// the indented form instead.
func compactCUEExpr(s string) string {
	lines := strings.Split(s, "\n")
	parts := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimLeft(line, "\t")
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	open, close_ := parts[0], parts[len(parts)-1]
	middle := parts[1 : len(parts)-1]
	if (open == "{" || open == "[") && len(middle) > 0 {
		return open + strings.Join(middle, ", ") + close_
	}
	return strings.Join(parts, " ")
}

// eqCompactThreshold is the maximum byte length of a compact struct expression
// before writeValue switches to multi-line (one field per line) form.
const eqCompactThreshold = 40

// formatValue returns a human-readable CUE string for a value.
// Short values are returned compact (single line). Struct values whose compact
// form exceeds eqCompactThreshold are returned in multi-line form with
// recursive indentation; eqFillAttrStr handles re-indentation relative to the
// source attribute line.
func (r *inlineRunner) formatValue(v cue.Value, srcFileName string, baseLine int) string {
	var b strings.Builder
	w := &eqWriter{r: r, srcFileName: srcFileName, baseLine: baseLine, opCtx: value.OpContext(v)}
	w.writeValue(&b, v, "\t")
	// When the root value itself collapses to a bare _|_ (e.g. a struct
	// whose BaseValue is *adt.Bottom), there is no enclosing writeStruct
	// to attach the @test(err, ...) annotation. Add it here so the
	// rendered output remains informative at any nesting depth.
	if isLeafError(v) {
		w.writeErrAnnotation(&b, v)
	}
	return b.String()
}

// writeValue writes a CUE value to b in @test(eq, ...) body notation.
//
// nestedIndent controls multi-line formatting for struct values: when non-empty,
// a struct whose compact form exceeds eqCompactThreshold is written in
// multi-line form — each field prefixed by "\n"+nestedIndent, the closing "}"
// by "\n"+nestedIndent[:-1]. Nested struct values receive nestedIndent+"\t" so
// every level of nesting gains one extra tab. When nestedIndent is empty the
// value is always written compact (used internally for disjuncts, conjuncts,
// and nested field values that already fit in the threshold).
//
// Compared with v.Syntax() + cue.Final() + format.Node:
//   - Hidden fields use _foo$pkg notation (matching astcmp.go conventions).
//   - adt.Disjunction values are emitted as *d1 | d2 (with * for defaults)
//     instead of being collapsed to the default by cue.Final().
//   - adt.Conjunction values are emitted as c1 & c2.
func (w *eqWriter) writeValue(b *strings.Builder, v cue.Value, nestedIndent string) {
	tv := v.Core()
	vx := tv.V.DerefValue()

	switch bv := vx.BaseValue.(type) {
	case *adt.Disjunction:
		w.writeDisjunction(b, bv)
		return
	case *adt.Conjunction:
		w.writeConjunction(b, bv)
		return
	case *adt.Bottom:
		// A struct-level error: emit just _|_ and skip the (possibly
		// successfully-evaluated) child arcs. The error itself is what
		// matters; the children may diverge across orderings without
		// changing the meaning of the test. Caller's isLeafError check
		// appends the @test(err, ...) annotation.
		_ = bv
		b.WriteString("_|_")
		return
	}

	// Use struct emission if the kind is struct OR if there are arcs — the
	// latter handles error vertices that still carry child fields (e.g. a
	// struct with one bad field: the parent vertex is _|_ but its arcs hold
	// the successfully-evaluated sibling fields).
	k := v.IncompleteKind()
	if k == cue.StructKind || (len(vx.Arcs) > 0 && k != cue.ListKind) {
		if nestedIndent != "" {
			// Multi-line mode: use compact if it fits, else recurse one level deeper.
			var compact strings.Builder
			w.writeStruct(&compact, vx, "")
			if compact.Len() <= eqCompactThreshold {
				b.WriteString(compact.String())
				return
			}
		}
		w.writeStruct(b, vx, nestedIndent)
		return
	}

	// Lists: use a custom formatter so that struct elements (which may carry
	// definition fields like #D1) are routed through writeValue instead of
	// v.Syntax(), which omits definitions without cue.All().
	if k == cue.ListKind {
		if nestedIndent != "" {
			var compact strings.Builder
			w.writeList(&compact, vx, "")
			if compact.Len() <= eqCompactThreshold {
				b.WriteString(compact.String())
				return
			}
		}
		w.writeList(b, vx, nestedIndent)
		return
	}

	// Error/incomplete values (e.g. int + 3 where int is abstract) — emit _|_.
	// This avoids the confusing let-containing struct that v.Syntax(Final())
	// generates when it tries to make the expression self-contained.
	// astCmp requires _|_ to match only error values.
	// writeStruct adds the @test(err, ...) annotation after _|_ for field arcs.
	if v.Err() != nil {
		b.WriteString("_|_")
		return
	}

	// Scalar values: fall back to the standard syntax formatter.
	// cue.Final() resolves defaults and avoids _#def wrapping.
	syn := v.Syntax(cue.Docs(false), cue.Final(), cue.Optional(true), cue.Raw())
	stripComments(syn)
	syn = stripImports(syn)
	bs, err := format.Node(syn, format.Simplify())
	if err != nil {
		fmt.Fprintf(b, "%#v", v)
	} else {
		b.Write(bs)
	}
}

// writeDisjunction emits disjuncts as *d1 | d2 | d3 (defaults first with *).
func (w *eqWriter) writeDisjunction(b *strings.Builder, dj *adt.Disjunction) {
	for i, v := range dj.Values {
		if i > 0 {
			b.WriteString(" | ")
		}
		if i < dj.NumDefaults {
			b.WriteByte('*')
		}
		w.writeValue(b, w.makeSafeVal(v), "")
	}
}

// writeConjunction emits conjuncts as c1 & c2 & c3.
func (w *eqWriter) writeConjunction(b *strings.Builder, conj *adt.Conjunction) {
	for i, v := range conj.Values {
		if i > 0 {
			b.WriteString(" & ")
		}
		w.writeValue(b, w.makeSafeVal(v), "")
	}
}

// writeList emits a list value, routing each integer-indexed arc through
// writeValue so that struct elements include their definition fields (#X).
// nestedIndent follows the same compact/multi-line convention as writeStruct.
// An open list ends in an ellipsis with its element constraint, as in
// [1, ...int].
//
// In multi-line mode the first element starts immediately after '[' (no extra
// newline), saving one level of indentation. Struct elements that contain their
// own newlines (e.g. {field: val}) therefore produce output like:
//
//	[{
//		field: val
//	}]
//
// Subsequent elements are placed on a new line at the outer indent level.
func (w *eqWriter) writeList(b *strings.Builder, vx *adt.Vertex, nestedIndent string) {
	b.WriteByte('[')
	first := true
	sep := func() {
		if !first && nestedIndent != "" {
			// Subsequent elements: new line at the outer indent level so the
			// element's opening { aligns with the closing } of the previous one.
			b.WriteString(",\n")
			b.WriteString(nestedIndent[:len(nestedIndent)-1])
		} else if !first {
			b.WriteString(", ")
		}
		first = false
	}
	for _, arc := range vx.Arcs {
		if !arc.Label.IsInt() || arc.ArcType == adt.ArcNotPresent {
			continue
		}
		sep()
		// Pass nestedIndent (not nestedIndent+"\t") so that struct fields land
		// at nestedIndent and the closing } lands at nestedIndent[:-1], i.e.
		// immediately before ']'.
		w.writeValue(b, w.makeSafeVal(arc), nestedIndent)
	}
	if !vx.IsClosedList() {
		sep()
		b.WriteString("...")
		elem := w.makeSafeVal(vx).LookupPath(cue.MakePath(cue.AnyIndex))
		// Write [...] rather than [..._]. Check the value rather than its kind,
		// which is also top for a disjunction such as *1 | _.
		if elem.Exists() && !isTop(elem.Core().V.DerefValue().BaseValue) {
			w.writeValue(b, elem, nestedIndent)
		}
	}

	// In multi-line mode the last element's struct already wrote "\n"+indent[:-1]
	// before its closing '}', so ']' can follow directly without an extra newline.
	b.WriteByte(']')
}

// isTop mirrors the helper of the same name in internal/core/export.
func isTop(v adt.BaseValue) bool {
	switch v := v.(type) {
	case *adt.Top:
		return true
	case *adt.BasicType:
		return v.K == adt.TopKind
	}
	return false
}

// isLeafError reports whether writeValue would render v as bare _|_
// (i.e. an error that is neither a struct with child arcs nor a list).
// Used by writeStruct to decide whether to append a @test(err, ...) annotation.
func isLeafError(v cue.Value) bool {
	if v.Err() == nil {
		return false
	}
	tv := v.Core()
	vx := tv.V.DerefValue()
	// BaseValue=Bottom: writeValue emits bare _|_ regardless of arcs,
	// so the annotation belongs at this level too.
	if _, isBot := vx.BaseValue.(*adt.Bottom); isBot {
		return true
	}
	k := v.IncompleteKind()
	return !((k == cue.StructKind || len(vx.Arcs) > 0) && k != cue.ListKind)
}

// writeErrAnnotation appends a @test(err, code=..., contains="...", pos=[...])
// annotation for a leaf error arc value. code=, contains=, and pos= are all
// filled immediately from the actual error so the annotation is stable after a
// single CUE_UPDATE=1 pass.
func (w *eqWriter) writeErrAnnotation(b *strings.Builder, v cue.Value) {
	if v.Core().V == nil || v.Core().V.Bottom() == nil {
		return
	}
	b.WriteString(" @test(")
	w.writeErrAnnotationBody(b, v)
	b.WriteByte(')')
}

// writeErrAnnotationBody writes the contents of an err annotation body —
// "err, code=..., contains=..., pos=[...]" — without surrounding "@test(...)".
// Caller is responsible for the @test( ... ) framing. v must be a Bottom.
func (w *eqWriter) writeErrAnnotationBody(b *strings.Builder, v cue.Value) {
	tv := v.Core()
	if tv.V == nil {
		return
	}
	bot := tv.V.Bottom()
	if bot == nil {
		return
	}
	b.WriteString("err, code=")
	b.WriteString(bot.Code.String())
	if bot.Err != nil {
		fmt.Fprintf(b, ", contains=%q", bot.Err.Error())
	}
	// Fill positions immediately so the annotation is stable in one pass.
	positions := cueerrors.Positions(v.Err())
	b.WriteString(", pos=[")
	for i, p := range positions {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(w.formatPos(p))
	}
	b.WriteString("]")
}

// writeStruct emits a struct using _foo$pkg notation for hidden-field labels.
//
// nestedIndent controls layout:
//   - ""  (compact): fields are separated by ", ".
//   - non-empty: each field is preceded by "\n"+nestedIndent; the closing "}"
//     is preceded by "\n"+nestedIndent[:-1] (one tab less). Field values
//     receive nestedIndent+"\t" so they can recurse one level deeper.
func (w *eqWriter) writeStruct(b *strings.Builder, vx *adt.Vertex, nestedIndent string) {
	// Cycle guard: if vx is already on the write stack (structure sharing),
	// emit a placeholder to avoid infinite recursion.
	if w.seen[vx] {
		b.WriteString("~")
		return
	}
	if w.seen == nil {
		w.seen = make(map[*adt.Vertex]bool)
	}
	w.seen[vx] = true
	defer delete(w.seen, vx)

	b.WriteByte('{')
	first := true

	// If BaseValue is a concrete scalar or constraint (not a struct/list
	// marker), it represents an embedded expression, e.g. {4} or {>=5}.
	// *StructMarker and *ListMarker do not implement adt.Value (they lack
	// Concreteness()), so this check correctly skips them. Bottoms are
	// mostly handled by writeValue's early-return path, but can still reach
	// writeStruct, such as via an embedded vertex.
	if embVal, ok := vx.BaseValue.(adt.Value); ok {
		// Build the representation of the embedded value into a scratch buffer
		// so we know whether anything was written before committing to the
		// indent and first-separator bookkeeping.
		var emb strings.Builder
		switch ev := embVal.(type) {
		case *adt.Bottom:
			// Error or cycle placeholder: write directly to avoid the
			// infinite-recursion loop where a fresh vertex wrapping Bottom
			// also has BaseValue=Bottom, firing this path forever.
			emb.WriteString("_|_")
		case *adt.Conjunction:
			// Avoid re-evaluating cyclic conjuncts via value.Make.
			w.writeConjunction(&emb, ev)
		case *adt.Disjunction:
			// Avoid re-evaluating cyclic disjuncts via value.Make.
			w.writeDisjunction(&emb, ev)
		case *adt.Vertex:
			// Structure-sharing embedded vertex: write directly via writeStruct
			// to avoid value.Make → Finalize → evaluator recursion.
			// This handles both ev.BaseValue==nil (vertex stuck in cyclic
			// evaluation) and ev.BaseValue!=nil cases. The seen-map in
			// writeStruct provides cycle detection.
			w.writeStruct(&emb, ev, "")
		case *adt.BasicType:
			// BasicType represents a type constraint (int, string, etc.).
			// For struct/list kinds, skip the embVal — it is redundant with
			// the outer struct/list literal AND debug.NodeString produces
			// "struct"/"list" which are not valid CUE identifiers.
			// For scalar kinds, debug.NodeString produces the valid CUE name.
			if ev.K != adt.StructKind && ev.K != adt.ListKind {
				emb.WriteString(debug.NodeString(w.opCtx, ev, nil))
			}
		default:
			// Scalar, bound, builtin, etc.: use debug.NodeString for a safe
			// representation that avoids evaluator recursion.
			// value.Make would create a new vertex from embVal via
			// exprToVertex and then Finalize it, which re-evaluates
			// potentially-cyclic references (e.g. a BuiltinValidator whose
			// arguments depend on a cyclic field).
			emb.WriteString(debug.NodeString(w.opCtx, embVal, nil))
		}
		if emb.Len() > 0 {
			if nestedIndent != "" {
				b.WriteString("\n" + nestedIndent)
			}
			first = false
			b.WriteString(emb.String())
		}
	}

	for _, arc := range vx.Arcs {
		if arc.ArcType == adt.ArcNotPresent || arc.Label.IsLet() {
			continue
		}
		// Skip hidden fields from external packages: their PkgID is a full
		// module path (e.g. "mod.test/pkg") which cannot be encoded as a
		// valid CUE identifier in the $pkg suffix notation.
		if arc.Label.IsHidden() {
			pkg := arc.Label.PkgID(w.opCtx)
			if pkg != "_" && !strings.HasPrefix(pkg, ":") {
				continue
			}
		}
		if nestedIndent != "" {
			b.WriteString("\n" + nestedIndent)
		} else if !first {
			b.WriteString(", ")
		}
		first = false
		eqWriteLabel(w.opCtx, b, arc.Label, arc.ArcType)
		b.WriteString(": ")
		arcVal := w.makeSafeVal(arc)
		w.writeValue(b, arcVal, nestedIndent+"\t")
		// For leaf error fields, append a @test(err, ...) annotation with
		// actual error details and immediately-filled positions.
		if isLeafError(arcVal) {
			w.writeErrAnnotation(b, arcVal)
		}
	}
	if nestedIndent != "" && !first {
		b.WriteString("\n" + nestedIndent[:len(nestedIndent)-1])
	}
	b.WriteByte('}')
}

// eqWriteLabel writes a field label.
// For hidden labels the $pkg qualifier is included when the field is
// package-scoped (pkg != "_"). Callers must ensure the label's PkgID is
// either "_" or colon-prefixed (inline package) before calling — see
// the skip guard in writeStruct.
func eqWriteLabel(opCtx *adt.OpContext, b *strings.Builder, f adt.Feature, arcType adt.ArcType) {
	if f.IsHidden() {
		name := f.IdentString(opCtx)
		pkg := f.PkgID(opCtx)
		if pkg != "_" {
			// PkgID returns ":pkgname" for inline sources; convert to "$pkgname".
			b.WriteString(name + "$" + strings.TrimPrefix(pkg, ":"))
		} else {
			b.WriteString(name)
		}
	} else {
		b.WriteString(f.SelectorString(opCtx))
	}
	b.WriteString(arcType.Suffix())
}

// stripImports removes import declarations from a syntax node, since the
// test runner uses InferBuiltins(true) when parsing expected expressions,
// making explicit import declarations unnecessary and invalid inside @test(eq, ...).
// If the node is an *ast.File and after stripping imports it contains a single
// *ast.EmbedDecl, the embedded expression is returned directly.
func stripImports(node ast.Node) ast.Node {
	f, ok := node.(*ast.File)
	if !ok {
		return node
	}
	f.Decls = slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
		_, ok := d.(*ast.ImportDecl)
		return ok
	})
	if len(f.Decls) == 1 {
		if embed, ok := f.Decls[0].(*ast.EmbedDecl); ok {
			return embed.Expr
		}
	}
	return f
}

// stripComments removes all comment groups from every node in the AST.
// Error nodes produced by v.Syntax() carry line comments like
// "// path: error message"; if left in, the // sequence inside an
// @test(eq, ...) attribute body would be parsed as a CUE comment and
// consume the closing ), corrupting the attribute syntax.
func stripComments(node ast.Node) {
	ast.Walk(node, func(n ast.Node) bool {
		ast.SetComments(n, nil)
		return true
	}, nil)
}

// eqBodySupportedDirectives lists the @test directive names that are
// intentionally processed by astCmp when they appear inside an @test(eq, ...)
// body (as field-level attributes or struct-level decl attributes).
// Any other directive has no effect there.
var eqBodySupportedDirectives = map[string]bool{
	"final":      true, // field-level and struct-level: resolve default before comparing
	"ignore":     true, // field-level: skip eq descent; field need not exist
	"err":        true, // field-level: check that value is an error
	"shareID":    true, // field-level: sharing assertion (handled by extractShareIDsFromEqExpr)
	"checkOrder": true, // struct-level decl: require fields in declaration order
}

// reportEqBodyTestAttrs walks the expected expression of an @test(eq, ...)
// body and reports any @test field attributes that have no effect there.
// Directives listed in eqBodySupportedDirectives are intentionally processed
// by astCmp and are excluded from the error.
func reportEqBodyTestAttrs(t testing.TB, path cue.Path, expr ast.Node) {
	t.Helper()
	ast.Walk(expr, func(n ast.Node) bool {
		f, ok := n.(*ast.Field)
		if !ok {
			return true
		}
		for _, a := range f.Attrs {
			k, _ := a.Split()
			if k != "test" {
				continue
			}
			pa, err := parseTestAttr(a)
			if err != nil {
				continue
			}
			if eqBodySupportedDirectives[pa.directive] {
				continue
			}
			t.Errorf("path %s: @test(%s) in @test(eq, ...) body has no effect; place it as a field attribute on the actual value", path, pa.directive)
		}
		return true
	}, nil)
}

// runDebugCheckInline checks the debug printer output of val against the
// expected string in the @test(debugCheck, "...") attribute.
// When CUE_UPDATE modes are active, enqueues a write-back.
func (r *inlineRunner) runDebugCheckInline(t testing.TB, path cue.Path, val cue.Value, pa parsedTestAttr) {
	t.Helper()
	name := pa.raw.Fields[0].Value() // preserves any :vN version suffix
	if len(pa.raw.Fields) < 2 {
		// Empty @test(debugCheck) — fill placeholder. A :todo directive states
		// an output the evaluator does not produce yet, so never fill it in.
		if cuetest.UpdateOrDiffGoldenFiles() && !pa.isTodo {
			actual := r.debugPrinterOutput(val)
			r.enqueueInlineFill(pa, r.formatDebugAttr(name, actual, pa))
		}
		return
	}
	expected := pa.raw.Fields[1].Value()
	actual := r.debugPrinterOutput(val)
	match := normalizeLines(actual) == normalizeLines(expected)
	// @test(debugCheck:todo, "...") — expected-to-fail form, as for eq and
	// kind. The expected output is what the printer should produce once a
	// known issue is fixed, so a mismatch is logged rather than reported, and
	// the directive is never auto-updated to the current output.
	if pa.isTodo {
		if match {
			t.Logf("WARNING: path %s: TODO debugCheck:todo now passes — consider upgrading to @test(debugCheck, ...)", path)
		} else {
			t.Logf("path %s: TODO debugCheck:todo still failing:\ngot:  %q\nwant: %q", path, actual, expected)
		}
		return
	}
	if match {
		return
	}
	if cuetest.UpdateOrDiffGoldenFiles() {
		r.enqueueInlineFill(pa, r.formatDebugAttr(name, actual, pa))
		return
	}
	t.Errorf("path %s: @test(debugCheck) mismatch:\ngot:  %q\nwant: %q", path, actual, expected)
	logHint(t, pa.hint)
}

// runDebugOutputInline captures the debug printer output of val as an
// informational annotation (@test(debug, ...)).  Unlike debugCheck, a
// mismatch does not fail the test — it only logs and auto-updates when
// CUE_UPDATE is active.
func (r *inlineRunner) runDebugOutputInline(t testing.TB, path cue.Path, val cue.Value, pa parsedTestAttr) {
	t.Helper()
	name := pa.raw.Fields[0].Value() // preserves any :vN version suffix
	actual := r.debugPrinterOutput(val)
	if len(pa.raw.Fields) < 2 {
		// Empty @test(debug) — fill placeholder.
		if cuetest.UpdateOrDiffGoldenFiles() {
			r.enqueueInlineFill(pa, r.formatDebugAttr(name, actual, pa))
		}
		return
	}
	expected := pa.raw.Fields[1].Value()
	match := normalizeLines(actual) == normalizeLines(expected)
	if match {
		return
	}
	// Always auto-update on mismatch (informational, not an assertion).
	if cuetest.UpdateOrDiffGoldenFiles() {
		r.enqueueInlineFill(pa, r.formatDebugAttr(name, actual, pa))
		return
	}
	t.Logf("path %s: @test(debug) changed:\ngot:  %q\nwant: %q", path, actual, expected)
}

// formatDebugAttr returns the @test(name, ...) attribute text for a debug value.
func (r *inlineRunner) formatDebugAttr(name, actual string, pa parsedTestAttr) string {
	actual = strings.TrimRight(actual, "\n")
	n := strings.Count(r.attrLineIndent(pa), "\t")
	actual = literal.String.WithOptionalTabIndent(n + 1).Quote(actual)
	return fmt.Sprintf("@test(%s, %s)", name, actual)
}

// attrLineIndent returns the leading tabs on the source line that
// contains pa's @test attribute. Used to compute the indentation level
// for multi-line debug attribute values.
func (r *inlineRunner) attrLineIndent(pa parsedTestAttr) string {
	offset := pa.srcAttr.Pos().Offset()
	for _, f := range r.archive.Files {
		if f.Name != pa.srcFileName {
			continue
		}
		data := f.Data
		start := offset
		for start > 0 && data[start-1] != '\n' {
			start--
		}
		end := start
		for end < offset && data[end] == '\t' {
			end++
		}
		return string(data[start:end])
	}
	return ""
}

// debugPrinterOutput returns the standard debug-printer representation of val,
// equivalent to what appears in out/eval golden sections.
// Absolute file paths from module-aware loading are normalized to relative.
func (r *inlineRunner) debugPrinterOutput(val cue.Value) string {
	c := val.Core()
	if c.V == nil {
		return ""
	}
	out := debug.NodeString(c.R, c.V, nil)
	if r.dir != "" {
		out = strings.ReplaceAll(out, filepath.ToSlash(r.dir)+"/", "")
	}
	return out
}

// normalizeLines trims trailing whitespace from each line and strips any
// trailing blank lines, for use in debug: textual comparison.
func normalizeLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}
