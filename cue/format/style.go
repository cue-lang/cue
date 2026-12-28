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

package format

import (
	"bytes"
	"reflect"
	"slices"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/pretty"
)

// ASTStyle rewrites a CUE AST to reflect CUE's conventional style.
// Each rewrite is gated behind one of the flags below, so callers pick
// the subset they want. The fields are independent and may be enabled
// in any combination; the zero value is a no-op, leaving the AST
// untouched.
//
// The rewrites mutate an AST in place rather than printing it: pass
// the rewritten node to [Node] to obtain formatted bytes.
//
// [ASTStyle.RelPos] applies the layout heuristics catalogued below.
// These are the "blank line after Package", "one decl per line", and
// related rules: we only set RelPos on existing nodes, never altering
// structure.
//
// [ASTStyle.InlineStructs] strips the Lbrace / Rbrace of single-field
// StructLit values of Fields when collapsing the chain would be safe -
// i.e. no attrs or comments would be lost or misplaced.
//
// [ASTStyle.Labels] rewrites string labels to identifier labels where no
// reference in the same scope would bind to a different value. A label
// like `"foo"` becomes `foo` when exposing it as an identifier
// preserves the semantics. It also rewrites a pattern constraint
// matching a single string, like `["foo"]: v`, as the equivalent
// optional field `foo?: v`.
//
// [ASTStyle.Ellipsis] defers and merges `...` / `[string]: _` / `[_]: _`
// patterns within each struct body, so multiple equivalent "open"
// markers collapse to a single trailing `...`.
//
// [ASTStyle.ClearPositions] and [ASTStyle.ClearComments] wipe, respectively,
// every relative-position layout hint and every comment from the tree.
// They run after Labels and before the other rewrites, so the remaining
// passes see a clean slate.
//
// # RelPos heuristics
//
// The RelPos pass visits every body of declarations - the
// [*ast.File]'s Decls list and every [*ast.StructLit]'s Elts list
// found anywhere in the tree. We examine successive (prev, curr) pairs
// and "upgrade" curr's leading RelPos to the strongest applicable
// target. The "leading RelPos" is the first doc-position comment's
// Slash RelPos if curr has one, otherwise curr's own Pos RelPos - see
// [pretty.LeadingRelPos].
//
// Group A - blank lines (target: [token.NewSection]):
//   - A1: curr follows a [*ast.Package] decl.
//   - A2: curr follows an [*ast.ImportDecl] and is not one itself.
//     Consecutive ImportDecls keep their source layout, and A4 does
//     not apply between them either.
//   - A3: curr follows a standalone [*ast.CommentGroup] decl.
//   - A4: curr has doc comments AND prev is either a Definition
//     [*ast.Field] (label starts with `#`) or any non-Field decl
//     (other than a CommentGroup, which falls under A3).
//
// Group B - hard newlines (target: [token.Newline]):
//   - B1: every curr (the default), so each decl starts on its own
//     line.
//   - B2: curr is a [*ast.LetClause], [*ast.EmbedDecl],
//     [*ast.Comprehension], or [*ast.Alias]. These decl types always
//     start on their own line. Their target coincides with B1's
//     default, so the rule is redundant today; we keep it here so a
//     future change - e.g. promoting them to NewSection - stays local.
//   - B3: for an [*ast.ImportDecl] with a valid Lparen, the closing
//     Rparen sits on its own line. When such an import group holds two
//     or more specs, we place each spec on its own line too; we leave
//     a single-spec parenthesised import alone so it may render
//     compactly as `import ("foo")`.
//
// The strongest applicable rule wins. We never weaken an existing
// RelPos: if curr's leading position already carries NewSection, a
// Newline-targeting rule leaves it alone.
//
// A braced struct body of two or more decls also breaks after its
// opening brace and before its closing one, unless its decls are all
// on one line, as in `{a: 1, b: 2}`.
//
// # Interpolations that span lines
//
// Once the other RelPos rules have run, the RelPos pass rewrites a
// single-line string or bytes interpolation whose interpolated
// expressions still span lines as a multiline literal with the same
// value: its opening quote becomes three quotes and a line break, its
// closing quote a line break and three quotes, and any #s stay. This is
// the one change the pass makes to a literal; its text is left as is.
// Each interpolated expression that spans lines then goes on lines of
// its own, between the `\(` and the `)`. An interpolation in a field
// label is left as written.
//
// # Order
//
// When several flags are enabled in one [ASTStyle.Apply] call, we run
// the rewrites in this order:
//
//  1. Labels: single-string patterns become optional fields, and
//     BasicLit labels become Idents where safe.
//  2. ClearPositions / ClearComments: a single pass wipes layout hints
//     and/or comments from the whole tree.
//  3. Ellipsis: open-marker patterns collapse to a trailing `...`.
//  4. InlineStructs: synthesised braces are stripped from single-Field
//     StructLit values.
//  5. RelPos: layout RelPos hints are set on inter-decl positions.
//
// The order matters: each later pass would otherwise see a stale view
// of the body. The clearing pass runs before RelPos in particular so
// that RelPos can add the house style afresh on a wiped tree (and so its
// hints are not themselves wiped); and RelPos's pair-iteration depends
// on the final decl list after Ellipsis has merged and InlineStructs has
// potentially exposed new chain shapes.
type ASTStyle struct {
	// RelPos applies the layout heuristics described above -
	// blank lines after Package and ImportDecl, one decl per
	// line, and so on. We only set RelPos on existing nodes and never
	// alter structure.
	RelPos bool

	// InlineStructs strips the Lbrace / Rbrace of a single-Field
	// StructLit value of a Field, collapsing it to the chain shape
	// `outer: inner`, when no side data would be lost or misplaced.
	//
	// We treat a struct as eligible to inline only when all of the
	// following hold:
	//
	//   - the outer node is an [*ast.Field] (the chain is only valid
	//     at a field-value position);
	//   - the StructLit has exactly one element, and that element is
	//     itself an [*ast.Field];
	//   - the outer Field has no attributes;
	//   - the outer Field has no doc comments;
	//   - the inner Field has no attributes;
	//   - the inner Field has no comments;
	//   - the StructLit itself has no comments.
	//
	// We recurse: after stripping the outer's braces, we inspect the
	// inner Field's value and may strip again.
	InlineStructs bool

	// Labels rewrites string labels to identifier labels where the
	// identifier would not collide with any in-scope reference.
	// Beforehand, it rewrites a pattern constraint whose pattern is a
	// single string literal, like `["foo"]: v`, as the optional field
	// `"foo"?: v`.
	Labels bool

	// Ellipsis defers and merges `...` / `[string]: _` / `[_]: _`
	// patterns within each struct body. We remove the intermediate
	// patterns and append a single fresh [*ast.Ellipsis] at the end of
	// the body, carrying the comments of every removed marker, in source
	// order.
	Ellipsis bool

	// ClearPositions discards every relative-position layout hint in the
	// tree (the [token.RelPos] of each node and of its structural tokens
	// such as braces and commas). With the hints gone the formatter
	// treats the node as programmatic and lays it out using its
	// width-driven heuristics rather than reproducing an authored layout.
	//
	// It runs after Labels and before the other passes, so it composes
	// with RelPos: enable both to wipe any authored layout and then apply
	// the house style afresh.
	ClearPositions bool

	// ClearComments removes every comment in the tree, including the
	// standalone [*ast.CommentGroup] declarations. This is useful
	// alongside ClearPositions, where line comments would otherwise force
	// line breaks that defeat the compact layout.
	ClearComments bool
}

// Apply applies the transformations selected by s to n, mutating the
// AST nodes in place. With the zero ASTStyle, Apply is a no-op.
func (s ASTStyle) Apply(n ast.Node) {
	s.apply(n, true)
}

// WouldMutate reports whether [ASTStyle.Apply] would change n. It
// leaves n untouched.
func (s ASTStyle) WouldMutate(n ast.Node) bool {
	return s.apply(n, false)
}

// apply implements [ASTStyle.Apply] and [ASTStyle.WouldMutate],
// reporting whether it changed - or, when allowChanges is false, would
// have changed - anything.
//
// With allowChanges false nothing is written to the tree: every rewrite
// asks [walker.tryMutate] for permission first, and the first one to be
// refused stops the passes, since the answer is settled by then.
func (cfg ASTStyle) apply(n ast.Node, allowChanges bool) bool {
	if n == nil || cfg == (ASTStyle{}) {
		return false
	}
	w := walker{cfg: cfg, allowChanges: allowChanges, root: n}

	if cfg.Labels {
		w.simplifyLabels(n)
	}

	// Wipe authored layout and/or comments first, in a full pass, so the
	// house-style passes below start from a clean slate: a RelPos pass
	// then adds only its own layout hints rather than mixing with (or
	// being undone by) the authored ones.
	if cfg.ClearPositions || cfg.ClearComments {
		ast.Walk(n, func(node ast.Node) bool {
			if w.stopped {
				return false
			}
			if cfg.ClearPositions {
				w.clearPositions(node)
			}
			if cfg.ClearComments {
				if len(ast.Comments(node)) > 0 && w.tryMutate() {
					ast.SetComments(node, nil)
				}
				switch node := node.(type) {
				case *ast.File:
					w.removeCommentDecls(&node.Decls)
				case *ast.StructLit:
					w.removeCommentDecls(&node.Elts)
				}
			}
			return !w.stopped
		}, nil)
	}

	if !cfg.RelPos && !cfg.InlineStructs && !cfg.Ellipsis {
		return w.changed
	}

	ast.Walk(n, w.visit, nil)
	if cfg.RelPos && !w.stopped {
		w.multilineInterpolations(n)
	}
	return w.changed
}

// walker shares a single ast.Walk across the InlineStructs, Ellipsis,
// and RelPos passes. We dispatch from visit to the per-node hooks for
// each enabled flag. It also carries the mutation permission that
// [ASTStyle.WouldMutate] withholds; see [walker.tryMutate].
type walker struct {
	cfg ASTStyle

	// allowChanges reports whether the passes may write to the tree.
	// It is false for [ASTStyle.WouldMutate], which only asks whether
	// they would.
	allowChanges bool

	// changed reports whether any rewrite has been made, or - when
	// allowChanges is false - would have been made.
	changed bool

	// stopped reports whether a rewrite was refused, which happens only
	// when allowChanges is false. The passes then have nothing left to
	// learn and unwind.
	stopped bool

	// root is the node being rewritten.
	root ast.Node

	// stringBound caches whether root binds the name string,
	// once scannedString reports that it is known.
	scannedString bool
	stringBound   bool
}

// tryMutate reports whether the caller may carry out a rewrite it has
// decided on, and records that the tree is (or would be) changed. When
// changes are not allowed it refuses and stops the remaining passes.
//
// Every rewrite must be guarded by it, and only once the rewrite is
// certain to happen: a call is what makes [ASTStyle.WouldMutate] answer
// true.
func (w *walker) tryMutate() bool {
	w.changed = true
	if !w.allowChanges {
		w.stopped = true
		return false
	}
	return true
}

func (w *walker) visit(n ast.Node) bool {
	if w.stopped {
		return false
	}
	w.mergeDocComments(n)
	w.sectionSeparateDocComments(n)
	switch n := n.(type) {
	case *ast.File:
		if w.cfg.Ellipsis {
			w.mergeEllipsisDecls(&n.Decls)
		}
		if w.cfg.RelPos {
			w.annotateBody(n.Decls, false, false, true)
		}
	case *ast.Comprehension:
		if w.cfg.RelPos {
			// House style: a comprehension body always breaks after the
			// opening brace, with the closer on its own line - even a
			// single-element body, where a plain struct would stay inline.
			// The same goes for the else/otherwise fallback body.
			if body, ok := n.Value.(*ast.StructLit); ok {
				w.breakComprehensionBody(body)
			}
			if n.Fallback != nil {
				w.breakComprehensionBody(n.Fallback.Body)
			}
		}
	case *ast.StructLit:
		if w.cfg.Ellipsis {
			w.mergeEllipsisDecls(&n.Elts)
		}
		if w.cfg.RelPos {
			// Only authored (braced) StructLits participate in the
			// first-elt rule. A braceless StructLit has Lbrace == NoPos,
			// which makes [ast.StructLit.Pos] fall back to Elts[0].Pos();
			// upgrading the first elt would then shift the effective
			// leading position of the enclosing field as well - never what
			// the rule intends, since it is scoped to the bracket boundary.
			if w.annotateBody(n.Elts, n.Lbrace.IsValid(), false, false) {
				// The first-elt upgrade fired, so this struct body breaks
				// vertically. We promote the closing brace's RelPos to at
				// least Newline so it lands on its own line and matches the
				// opener.
				if n.Rbrace.RelPos() < token.Newline && w.tryMutate() {
					n.Rbrace = n.Rbrace.WithRel(token.Newline)
				}
			}
		}
	case *ast.Field:
		if w.cfg.InlineStructs {
			w.inlineStructValue(n)
		}
	case *ast.ImportDecl:
		if w.cfg.RelPos {
			w.annotateImport(n)
		}
	case *ast.Interpolation:
		if w.cfg.RelPos {
			w.annotateInterpolation(n)
		}
	}
	return !w.stopped
}

// joinLines discards the line breaks before n and before every
// [token.Pos] it embeds, such as a closing brace or bracket, keeping their
// other layout hints, such as the commas between the fields of a struct.
func (w *walker) joinLines(n ast.Node) {
	if n.Pos().RelPos() >= token.Newline {
		if !w.tryMutate() {
			return
		}
		ast.SetRelPos(n, token.NoRelPos)
	}
	v := reflect.ValueOf(n)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	// Do not range over v.Fields, which allocates for every node.
	for i := range v.NumField() {
		f := v.Field(i)
		if f.Type() != posType || !f.CanSet() {
			continue
		}
		pos, _ := reflect.TypeAssert[token.Pos](f)
		if pos.RelPos() < token.Newline {
			continue
		}
		if !w.tryMutate() {
			return
		}
		f.Set(reflect.ValueOf(pos.WithRel(token.NoRelPos)))
	}
}

// clearPositions discards the relative-position layout hints on n itself
// and on every [token.Pos] it embeds (struct braces, list brackets,
// commas, and so on).
func (w *walker) clearPositions(n ast.Node) {
	if cg, ok := n.(*ast.CommentGroup); ok && cg.Line {
		if !w.tryMutate() {
			return
		}
		cg.Line = false
	}
	v := reflect.ValueOf(n)
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	// Do not range over v.Fields, which allocates for every node.
	for i := range v.NumField() {
		f := v.Field(i)
		if f.Type() != posType || !f.CanSet() {
			continue
		}
		pos, _ := reflect.TypeAssert[token.Pos](f)
		newPos := pos.WithRel(token.NoRelPos).WithComma(false).WithScanned(false)
		if newPos == pos {
			continue
		}
		if !w.tryMutate() {
			return
		}
		f.Set(reflect.ValueOf(newPos))
	}
}

var posType = reflect.TypeFor[token.Pos]()

// removeCommentDecls removes the standalone [*ast.CommentGroup]
// declarations from a body, which programmatic ASTs may hold alongside
// the comments attached to nodes.
func (w *walker) removeCommentDecls(decls *[]ast.Decl) {
	if !slices.ContainsFunc(*decls, isCommentDecl) || !w.tryMutate() {
		return
	}
	*decls = slices.DeleteFunc(*decls, isCommentDecl)
}

func isCommentDecl(d ast.Decl) bool {
	_, ok := d.(*ast.CommentGroup)
	return ok
}

// annotateInterpolation applies the house style to a string
// interpolation, treating it as multi-line when a literal fragment (the
// `"""..."""` body) contains a newline.
//
// In a single-line string, a newline inside the `\(...)` expressions is
// removed so the string stays on one line (`"\(1 +\n\t2)"` -> `"\(1 + 2)"`),
// also before a closing brace, bracket or parenthesis
// (`"\({x: 1\n}.x)"` -> `"\({x: 1}.x)"`).
//
// In a multi-line string, the newlines surrounding each `\(...)` are
// balanced: if either the `\(` or the `)` sits on its own line, both do,
// mirroring a struct's closing brace following an opener that broke (the
// StructLit case in [walker.visit]). A newline inside the interpolated
// expression is left untouched.
func (w *walker) annotateInterpolation(x *ast.Interpolation) {
	multiLine := false
	for _, e := range x.Elts {
		if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING &&
			strings.Contains(lit.Value, "\n") {
			multiLine = true
			break
		}
	}

	if !multiLine {
		// Elts[0] is the leading fragment; its position is the string's
		// own, so clear only the elements after it.
		for _, e := range x.Elts[1:] {
			ast.Walk(e, func(n ast.Node) bool {
				if w.stopped {
					return false
				}
				if n != nil {
					w.joinLines(n)
				}
				return !w.stopped
			}, nil)
		}
		return
	}

	// Elts alternate fragment, expression, fragment, ...: the expression at
	// each odd index has the break after `\(` as its leading position, and
	// the following fragment the break before `)`. If either breaks,
	// promote both to at least Newline.
	for i := 1; i < len(x.Elts); i += 2 {
		expr := x.Elts[i]
		var closer ast.Expr
		if i+1 < len(x.Elts) {
			closer = x.Elts[i+1]
		}
		exprBreaks := expr.Pos().RelPos() >= token.Newline
		closerBreaks := closer != nil && closer.Pos().RelPos() >= token.Newline
		if !exprBreaks && !closerBreaks {
			continue
		}
		if !exprBreaks && w.tryMutate() {
			ast.SetRelPos(expr, token.Newline)
		}
		if closer != nil && !closerBreaks && w.tryMutate() {
			ast.SetRelPos(closer, token.Newline)
		}
	}
}

// multilineInterpolations rewrites, in n, each single-line interpolation
// whose expressions span lines as a multiline one; see "Interpolations
// that span lines" in [ASTStyle]. It visits inner interpolations first,
// as an inner one that becomes multiline makes the outer one span lines.
func (w *walker) multilineInterpolations(n ast.Node) {
	var before func(ast.Node) bool
	before = func(n ast.Node) bool {
		if w.stopped {
			return false
		}
		if f, ok := n.(*ast.Field); ok {
			// Skip the label, which may not be a multiline literal.
			ast.Walk(f.Value, before, w.multilineInterpolation)
			return false
		}
		return true
	}
	ast.Walk(n, before, w.multilineInterpolation)
}

// multilineInterpolation rewrites n as a multiline literal if it is a
// single-line interpolation whose expressions span lines.
func (w *walker) multilineInterpolation(n ast.Node) {
	x, ok := n.(*ast.Interpolation)
	if !ok || w.stopped || len(x.Elts) < 3 {
		return
	}
	first, ok1 := x.Elts[0].(*ast.BasicLit)
	last, ok2 := x.Elts[len(x.Elts)-1].(*ast.BasicLit)
	if !ok1 || !ok2 {
		return
	}
	q, nStart, nEnd, err := literal.ParseQuotes(first.Value, last.Value)
	if err != nil || q.IsMulti() {
		return
	}

	// The expressions at the odd indices that span lines.
	var spanning []int
	for i := 1; i < len(x.Elts)-1; i += 2 {
		if interpolationSpansLines(x.Elts[i-1], x.Elts[i], x.Elts[i+1]) {
			spanning = append(spanning, i)
		}
	}
	if len(spanning) == 0 || !w.tryMutate() {
		return
	}

	// The opening is the #s and one quote, the closing one quote and the
	// #s. The indentation is replaced by the printer's own.
	const indent = "\t"
	hashes := first.Value[:nStart-1]
	triple := strings.Repeat(first.Value[nStart-1:nStart], 3)
	first.Value = hashes + triple + "\n" + indent + first.Value[nStart:]
	last.Value = last.Value[:len(last.Value)-nEnd] + "\n" + indent + triple + hashes

	// Put each expression that spans lines on lines of its own, as the
	// RelPos pass balances them in a multiline literal.
	for _, i := range spanning {
		for _, e := range x.Elts[i : i+2] {
			if e.Pos().RelPos() < token.Newline {
				ast.SetRelPos(e, token.Newline)
			}
		}
	}
}

// interpolationSpansLines reports whether the interpolated expression
// expr, between the string fragments before and after it, is printed
// across lines in a single-line literal. A comment beside the `\(` or the
// `)` around expr puts a line break next to it. The parser attaches such
// a comment to the fragment that holds the delimiter, the `\(` ending
// before and the `)` starting after, and the printer places a fragment's
// comments up to [pretty.PosPrefix] before its `)`, the others after its
// `\(`.
func interpolationSpansLines(before, expr, after ast.Expr) bool {
	for _, cg := range ast.Comments(before) {
		if cg.Position > pretty.PosPrefix {
			return true
		}
	}
	for _, cg := range ast.Comments(after) {
		if cg.Position <= pretty.PosPrefix {
			return true
		}
	}
	x := &ast.Interpolation{Elts: []ast.Expr{
		&ast.BasicLit{Kind: token.STRING, Value: `"\(`},
		expr,
		&ast.BasicLit{Kind: token.STRING, Value: `)"`},
	}}
	b, _ := (&pretty.Config{}).Node(x)
	return bytes.IndexByte(b, '\n') >= 0
}

// breakComprehensionBody applies the comprehension-body house style to
// body: we ensure the body is braced and force a break after the
// opening brace, with the closer on its own line - even a
// single-element body, where a plain struct would stay inline.
//
// When a body is emitted without brace positions, we materialise its
// absent opening brace with a Blank RelPos so `{` stays on the clause
// line; otherwise [ast.StructLit.Pos] would fall back to the first
// element and breaking that element would push the brace down (`for x
// in y\n{`). annotateBody's anyInlineHint guard leaves authored compact
// bodies untouched.
func (w *walker) breakComprehensionBody(body *ast.StructLit) {
	if body == nil {
		return
	}
	// The value's opening brace hugs the final clause - it never sits on
	// its own line. A braceless (programmatic) value gets a synthesised
	// Blank-positioned brace; a parsed brace that begins on its own line
	// (Newline / NewSection) we downgrade to Blank so the value hugs
	// (e.g. `if x > 9\n{x}` renders as `if x > 9 {x}`).
	switch {
	case !body.Lbrace.IsValid():
		if w.tryMutate() {
			body.Lbrace = token.NoPos.WithRel(token.Blank)
		}
	case body.Lbrace.RelPos() >= token.Newline:
		if w.tryMutate() {
			body.Lbrace = body.Lbrace.WithRel(token.Blank)
		}
	}
	if w.annotateBody(body.Elts, true, true, false) {
		if body.Rbrace.RelPos() < token.Newline && w.tryMutate() {
			body.Rbrace = body.Rbrace.WithRel(token.Newline)
		}
	}
}

// annotateBody applies the RelPos inter-decl rules (Group A and Group
// B, except B3) to a slice of declarations. The first decl is the
// anchor; we upgrade every later decl to the target RelPos computed for
// it whenever that target is stronger than its existing leading RelPos.
//
// When isStructBody is true (the body is the Elts of a [*ast.StructLit],
// not the Decls of a [*ast.File]), the body has two or more decls, and
// no decl carries an explicit "stay inline" hint (Blank / NoSpace
// RelPos), we also upgrade the first decl to Newline so the body breaks
// after the opening brace. A Blank/NoSpace on any decl signals an
// authored compact body (e.g. `{a: 1, b: 2}`), so we suppress this
// openFirst upgrade, unless a decl after the first starts a new line.
//
// We exclude file bodies from openFirst because their first decl's
// leading RelPos describes placement relative to BOF / leading
// file-level comments, not an enclosing bracket. We exclude
// single-element struct bodies so single-field chain shapes (a: b: c)
// and single-element hug (`[{...}]`) survive - unless alwaysOpenFirst is
// set, which fires openFirst at one-or-more elements (used for
// comprehension bodies, which always break after the opening brace).
//
// We return whether the first-elt Newline upgrade fired, so the
// StructLit caller knows it must also break before the closing `}`.
func (w *walker) annotateBody(decls []ast.Decl, isStructBody, alwaysOpenFirst, isFile bool) (openFirstFired bool) {
	anyInlineHint := false
	anyComment := false
	multiLine := false
	for i, d := range decls {
		// An explicit Blank/NoSpace RelPos on a decl is the AST builder's
		// "stay inline" signal: it means the decl was authored on the same
		// line as its predecessor (e.g. a comma-separated body like `{a:
		// 1, b: 2}`). When any decl carries that hint, we take the body to
		// be authored compact and leave inter-decl RelPos alone for the
		// whole body - openFirst stays false, and we also skip the
		// B1/B2/A4 upgrades below.
		r := pretty.LeadingRelPos(d)
		if r == token.Blank || r == token.NoSpace {
			anyInlineHint = true
		}
		// A later decl on a new line means the body is not compact.
		if i > 0 && r >= token.Newline {
			multiLine = true
		}
		// A `//` comment on a decl makes a compact body impossible: CUE
		// line comments run to end-of-line, so a leading (doc) comment
		// would swallow the decl it precedes and a trailing one would
		// swallow the inter-decl `, ` separator and the closing brace.
		// Either way the body must break, defeating the authored-compact
		// heuristic below. Such a body only arises programmatically (the
		// parser already forces an own-line break around any comment), so
		// we reshape only programmatic bodies here.
		if endsWithLineComment(d) || hasLeadingDocComment(d) {
			anyComment = true
		}
	}
	// The "authored compact body" heuristic only makes sense for a struct
	// body, which can legitimately render inline as `{a: 1, b: 2}`. The
	// file's top-level decls are never comma-joined, so a Blank/NoSpace
	// RelPos there (e.g. an EmbedDecl whose ast.NewStruct value carries a
	// NoSpace Lbrace) is not an inline hint - honouring it would skip the
	// blank-line-after-import (A2) and one-decl-per-line (B1) rules and
	// leave the converter to emit `import "x", {...}`.
	if anyInlineHint && !multiLine && !anyComment && !isFile {
		return false
	}
	// A comprehension body (alwaysOpenFirst) breaks after the opening
	// brace even when it has a single element, unlike a plain struct
	// body, which keeps `{x: 1}` inline. The anyInlineHint check above
	// still applies, so we leave an authored compact body alone - this
	// only affects programmatic bodies.
	openFirst := isStructBody && (alwaysOpenFirst || len(decls) >= 2)

	var prev ast.Decl
	for _, curr := range decls {
		if prev == nil {
			// First decl. Inside a multi-element StructLit body it gets
			// Newline so the opener brace is followed by a line break;
			// otherwise we leave it alone, since its leading RelPos
			// describes spacing from BOF or leading file-level comments.
			//
			// A leading doc comment on the first element also forces the
			// open break, even when openFirst wouldn't otherwise fire (a
			// single-element or programmatic struct): a `//` comment must
			// sit on its own line, so the opener cannot share it. We scope
			// this to struct bodies (!isFile) - a file's first decl sits at
			// BOF with no opener to break after.
			if openFirst || (!isFile && hasLeadingDocComment(curr)) {
				w.upgradeLeading(curr, token.Newline)
				openFirstFired = true
			}
			prev = curr
			continue
		}
		target := bodyTarget(prev, curr)
		w.upgradeLeading(curr, target)
		prev = curr
	}
	return openFirstFired
}

// bodyTarget returns the strongest target RelPos any rule in Group A or
// Group B (except B3) prescribes for curr given its predecessor prev.
// The returned value is what the upgrade aims for; the upgrade itself is
// conditional on the existing RelPos being weaker (see
// [walker.upgradeLeading]).
func bodyTarget(prev, curr ast.Decl) token.RelPos {
	// Start from B1 (one decl per line). B2's targets all coincide with
	// B1's Newline, so they are subsumed; we keep the switch for
	// documentation and future divergence.
	target := token.Newline
	switch curr.(type) {
	case *ast.LetClause, *ast.EmbedDecl, *ast.Comprehension, *ast.Alias:
		// B2: explicit floor of Newline.
	}

	// Consecutive ImportDecls keep their source layout, like in Go.
	_, prevImport := prev.(*ast.ImportDecl)
	_, currImport := curr.(*ast.ImportDecl)
	if prevImport && currImport {
		return target
	}

	// A4: doc comments on curr promote to NewSection when prev is a
	// Definition Field or any non-Field decl that is not itself a
	// CommentGroup (the CommentGroup case falls under A3 below).
	if pretty.HasDocComment(curr) {
		switch p := prev.(type) {
		case *ast.Field:
			if internal.IsDefinition(p.Label) {
				target = max(target, token.NewSection)
			}
		case *ast.CommentGroup:
			// A3 covers this below.
		default:
			target = max(target, token.NewSection)
		}
	}

	// A1 / A2 / A3: NewSection after Package, ImportDecl, or a
	// standalone CommentGroup. These dominate B1/B2.
	switch prev.(type) {
	case *ast.Package, *ast.ImportDecl, *ast.CommentGroup:
		target = max(target, token.NewSection)
	}

	return target
}

// annotateImport applies B3 to an ImportDecl with a valid Lparen: its
// closing Rparen sits on its own line. We leave single-line, paren-less
// imports (`import "foo"`) untouched.
func (w *walker) annotateImport(d *ast.ImportDecl) {
	// A single-spec ImportDecl without Lparen renders as the compact
	// `import "X"` form and never grows parens, so neither rule below
	// applies. Multi-spec ImportDecls always render parenthesised (the
	// renderer synthesises the parens when Lparen is unset), so we treat
	// them as parenthesised for layout purposes whether or not the AST
	// already carries a Lparen position.
	if !d.Lparen.IsValid() && len(d.Specs) <= 1 {
		return
	}
	// Rparen on its own line (B3).
	if d.Rparen.RelPos() < token.Newline && w.tryMutate() {
		d.Rparen = d.Rparen.WithRel(token.Newline)
	}
	// When the import group holds more than one spec, we place every spec
	// on its own line. We leave a single-spec parenthesised import alone
	// so it can render flat as `import ("foo")` if RelPos hints don't push
	// it onto multiple lines.
	if len(d.Specs) > 1 {
		for _, s := range d.Specs {
			w.upgradeLeading(s, token.Newline)
		}
	}
}

// upgradeLeading sets the leading RelPos of n to target if and only if
// target is stronger than the currently effective leading RelPos. The
// "effective" position here is the one [pretty.LeadingRelPos] reads:
// the doc-comment Slash when a doc comment is present, otherwise the
// node's own Pos.
func (w *walker) upgradeLeading(n ast.Node, target token.RelPos) {
	if target == 0 {
		return
	}
	if pretty.LeadingRelPos(n) >= target {
		return
	}
	if !w.tryMutate() {
		return
	}
	if cg := pretty.FirstCommentAt(n, pretty.PosDoc); cg != nil {
		setCommentRelPos(cg, target)
	} else if s := leadingBracelessStruct(n); s != nil {
		// The leading token resolves into a braceless struct's first
		// element. We materialise the absent opening brace and put the
		// RelPos there, so the renderer reads it as "break before the
		// struct" rather than "break after the opening brace".
		s.Lbrace = token.NoPos.WithRel(target)
	} else {
		ast.SetRelPos(n, target)
	}
}

// leadingBracelessStruct returns the braceless [*ast.StructLit] that
// sits at n's leading edge - the struct whose elided opening brace is
// the token an [ast.SetRelPos] on n would otherwise target - or nil
// when n's leading token is a real token (a brace, an identifier, an
// operator) that can carry the RelPos directly.
//
// A node's leading position is transparent through wrappers that have no
// token of their own: an [*ast.EmbedDecl] reports its Expr's position
// and an [*ast.BinaryExpr] its left operand's. When that leading operand
// is a braceless struct it has no `{`, so [ast.StructLit.Pos] falls
// through to its first element and a leading RelPos written via
// [ast.SetRelPos] would land inside the struct ("break after the opening
// brace") instead of before it. Returning the struct lets the RelPos
// attach to a materialised brace instead.
func leadingBracelessStruct(n ast.Node) *ast.StructLit {
	for {
		switch x := n.(type) {
		case *ast.EmbedDecl:
			n = x.Expr
		case *ast.BinaryExpr:
			n = x.X
		case *ast.StructLit:
			if x.Lbrace.IsValid() {
				return nil
			}
			return x
		default:
			return nil
		}
	}
}

// hasLeadingDocComment reports whether d renders with a leading
// doc-position comment. The comment may sit on d itself or, for an
// EmbedDecl, on the embedded expression (the parser and AST builders
// attach an embed's doc comment to its Expr, not to the EmbedDecl),
// in which case it still renders before the embed.
func hasLeadingDocComment(d ast.Decl) bool {
	if pretty.HasDocComment(d) {
		return true
	}
	if ed, ok := d.(*ast.EmbedDecl); ok {
		return pretty.HasDocComment(ed.Expr)
	}
	return false
}

// mergeDocComments canonicalises a node that carries more than one
// doc-position (Position 0, Doc) comment group into a single group,
// joining the originals with an empty `//` line. The merged group keeps
// the first group's leading position. [*ast.File] and [*ast.Package]
// are exempt (see below).
//
// Joining with a `//` line keeps both blocks as doc comments, visually
// separated, and makes the output reparse to exactly this shape:
// rendering the groups adjacent would fold them into one group on
// reparse, and blank-separating them would detach the first to the
// enclosing scope. File and package leading comments are exempt
// because they sit at the top of the file with nothing to detach to,
// so they round-trip fine blank-separated and must keep their section
// breaks.
func (w *walker) mergeDocComments(n ast.Node) {
	switch n.(type) {
	case *ast.File, *ast.Package:
		return
	}
	all := ast.Comments(n)
	var docs []*ast.CommentGroup
	for _, cg := range all {
		if cg.Position == pretty.PosDoc && cg.Doc {
			docs = append(docs, cg)
		}
	}
	if len(docs) < 2 || !w.tryMutate() {
		return
	}

	var list []*ast.Comment
	for i, cg := range docs {
		if i > 0 {
			list = append(list, &ast.Comment{
				Slash: token.NoPos.WithRel(token.Newline),
				Text:  "//",
			})
		}
		list = append(list, cg.List...)
	}
	merged := &ast.CommentGroup{Doc: true, Position: 0, List: list}

	rebuilt := make([]*ast.CommentGroup, 0, len(all))
	inserted := false
	for _, cg := range all {
		if cg.Position == pretty.PosDoc && cg.Doc {
			if !inserted {
				rebuilt = append(rebuilt, merged)
				inserted = true
			}
			continue
		}
		rebuilt = append(rebuilt, cg)
	}
	ast.SetComments(n, rebuilt)
}

// sectionSeparateDocComments is the [*ast.File] / [*ast.Package]
// counterpart to [mergeDocComments]: rather than folding multiple
// doc-position comment groups together, it keeps them apart with blank
// lines, promoting every group after the first to NewSection so the
// section breaks between top-level blocks (license header, package
// banner, package doc) are restored. It never weakens an existing
// RelPos. Other node types are left alone.
func (w *walker) sectionSeparateDocComments(n ast.Node) {
	switch n.(type) {
	case *ast.File, *ast.Package:
	default:
		return
	}
	seen := false
	for _, cg := range ast.Comments(n) {
		if cg.Position != pretty.PosDoc || !cg.Doc {
			continue
		}
		if seen && cg.Pos().RelPos() < token.NewSection {
			if !w.tryMutate() {
				return
			}
			setCommentRelPos(cg, token.NewSection)
		}
		seen = true
	}
}

// endsWithLineComment reports whether n's rendered output ends with a
// `//` comment. CUE has only `//` line comments, which run to
// end-of-line, so a node that ends with one cannot be followed on the
// same line by another token. The check follows the rightmost-rendered
// child of non-bracketed nodes.
//
// This is an independent approximation of the pretty converter's
// endsWithLineComment flag; the two predicates differ at the edges and
// need not agree. Either miss direction is safe: a false negative
// leaves a compact body alone (the converter's declSep still breaks
// the separator when the previous decl ends with a `//`), and a false
// positive merely annotates the body one-decl-per-line.
func endsWithLineComment(n ast.Node) bool {
	if hasTrailingComment(n) {
		return true
	}
	if c := rightmostChild(n); c != nil {
		return endsWithLineComment(c)
	}
	return false
}

// hasTrailingComment reports whether n carries a comment that renders
// after its content: a trailing-position comment (Position >=
// [pretty.PosTrailingMin]) or a same-line comment that is not a doc
// comment.
func hasTrailingComment(n ast.Node) bool {
	for _, cg := range ast.Comments(n) {
		if cg.Position >= pretty.PosTrailingMin {
			return true
		}
		if cg.Line && cg.Position != pretty.PosDoc {
			return true
		}
	}
	return false
}

// rightmostChild returns the sub-node whose rendered output forms the
// tail of n, or nil when n ends with a closing bracket or is a leaf.
// The set mirrors the nodes the pretty converter propagates a
// trailing-comment tail through; bracketed nodes (StructLit, ListLit,
// CallExpr, ...) are deliberately omitted because their closing bracket
// terminates the output.
func rightmostChild(n ast.Node) ast.Node {
	switch x := n.(type) {
	case *ast.Field:
		return x.Value
	case *ast.EmbedDecl:
		return x.Expr
	case *ast.Alias:
		return x.Expr
	case *ast.LetClause:
		return x.Expr
	case *ast.BinaryExpr:
		return x.Y
	case *ast.UnaryExpr:
		return x.X
	}
	return nil
}

// setCommentRelPos updates the Slash position of a CommentGroup's
// first comment so that its effective RelPos becomes rel. A
// CommentGroup itself has no separate position; its Pos derives from
// its first comment's Slash.
func setCommentRelPos(cg *ast.CommentGroup, rel token.RelPos) {
	if len(cg.List) == 0 {
		return
	}
	cg.List[0].Slash = cg.List[0].Slash.WithRel(rel)
}
