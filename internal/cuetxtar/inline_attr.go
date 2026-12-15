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

// This file implements @test attribute parsing, AST extraction, and inline-mode
// detection. These components are self-contained and medium-risk: they parse
// CUE source and attribute syntax but do not interact with the evaluator.

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/internal"
)

// ─────────────────────────────────────────────────────────────────────────────
// Section 1: Attribute Parsing Utilities
// ─────────────────────────────────────────────────────────────────────────────

// parsedTestAttr holds the result of parsing a single @test(...) attribute.
type parsedTestAttr struct {
	// directive is the primary directive name, e.g. "eq", "err", "kind",
	// "closed", "skip", "permute", "desc".
	directive string

	// version is the optional suffix of the directive, "v3" or "todo".
	// Empty means unversioned.
	version string

	// value is the value of a key-form directive, such as "false" for
	// closed=false or "int" for kind=int. Empty for the positional form.
	value string

	// raw is the parsed internal.Attr for accessing remaining arguments.
	raw *internal.Attr

	// arg is the positional value of eq, allows, debugCheck, and debug:
	// the expected value or the selector. Nil if there is none.
	arg *internal.KeyValue

	// eqExpr is arg parsed as an expression, for eq.
	eqExpr ast.Expr

	// at is the value of at=, for eq, err, and shareID.
	at string

	// count is the count= option of permute. Nil if there is none.
	count *internal.KeyValue

	// hasSkip marks an eq directive carrying a skip or skip:v3
	// positional argument, recording a known discrepancy.
	hasSkip bool

	// For "err" directives, parsed sub-options are stored here.
	errArgs *errArgs

	// isTodo marks directives produced by the "todo" version qualifier
	// (e.g. @test(eq:todo, X)). These run as expected-to-fail: failures
	// are logged rather than reported as errors; a pass emits a warning.
	isTodo bool

	// todoPriority is the p= value from a :todo directive, e.g. "1" for p=1.
	// 0 is the highest priority; empty means no priority specified.
	todoPriority string

	// isIncorrect marks a directive carrying the "incorrect" positional flag
	// (e.g. @test(eq, 3, incorrect) or @test(err, code=eval, incorrect)).
	// Applicable to any assertion directive. The assertion documents current
	// known-incorrect behavior: a pass is suppressed (logs a NOTE), but a
	// failure still propagates as a real test failure so that changes to the
	// incorrect value are always detected.
	isIncorrect bool

	// hint is an optional message printed when the assertion fails
	// (from hint="..."). Intended as guidance for automated tools
	// such as AI assistants reviewing test failures.
	hint string

	// why is the reason given by skip and todo (from why="...").
	why string

	// srcAttr is the original AST attribute node (needed for CUE_UPDATE write-back).
	srcAttr *ast.Attribute

	// srcFileName is the archive .cue file name containing this attribute,
	// e.g. "in.cue" (needed to locate the file for CUE_UPDATE write-back).
	srcFileName string

	// baseLine is the 1-indexed source line that relative pos= specs in this
	// attribute, including those nested in an eq body, are resolved against:
	// the start of the field for a field attribute, the opening brace of the
	// enclosing struct for a decl attribute, and the attribute itself at file
	// level.
	baseLine int
}

// parseTestAttr parses the body of a @test(...) attribute node.
// It returns a parsedTestAttr for the attribute's directive.
// A single @test(...) contains exactly one directive (the first positional
// argument or the key of the first key=value pair).
func parseTestAttr(astAttr *ast.Attribute) (parsedTestAttr, error) {
	if name := astAttr.Name(); name != "test" {
		return parsedTestAttr{}, fmt.Errorf("not a @test attribute: @%s", name)
	}

	attr := internal.ParseAttr(astAttr)
	if attr.Err != nil {
		return parsedTestAttr{}, attr.Err
	}

	result := parsedTestAttr{
		raw:     attr,
		srcAttr: astAttr,
	}

	if len(attr.Fields) == 0 || (len(attr.Fields) == 1 && attr.Fields[0] == internal.KeyValue{}) {
		// @test() — empty placeholder or bare marker.
		result.directive = ""
		return result, nil
	}

	// The first field determines the directive.
	// Case 1: key=value form like desc="hello", shareID=name — directive is the key.
	// Case 2: positional form like eq, err, kind — directive is the value.
	f0 := attr.Fields[0]
	result.directive = f0.Value()
	if f0.Key() != "" {
		result.directive = f0.Key()
		result.value = f0.Value()
	}
	// Either form may have a version suffix: "eq:v3" or "shareID:v3=name".
	if name, version, ok := strings.Cut(result.directive, ":"); ok {
		if name == "" {
			return result, fmt.Errorf("@test(%s): version suffix without a directive", result.directive)
		}
		if version != "todo" && version != evalVersion {
			return result, fmt.Errorf("@test(%s): unknown version suffix; want :%s or :todo", result.directive, evalVersion)
		}
		result.directive, result.version = name, version
	}

	spec, ok := directiveSpecs[result.directive]
	if !ok {
		return result, fmt.Errorf("unknown @test directive %q", result.directive)
	}
	switch isKey := f0.Key() != ""; {
	case spec.key == keyNone && isKey:
		return result, fmt.Errorf("@test(%s=...): the directive takes no value of its own; separate its arguments with commas", result.directive)
	case spec.key == keyBool && isKey && result.value != "true" && result.value != "false":
		return result, fmt.Errorf("@test(%s=%s): the value must be true or false", result.directive, result.value)
	case spec.key == keyValue && result.value == "":
		return result, fmt.Errorf("@test(%s): missing value; write @test(%[1]s=...)", result.directive)
	}

	// Parse directive-specific sub-options.
	switch result.directive {
	case "err":
		ea, err := parseErrArgs(attr)
		if err != nil {
			return result, err
		}
		result.errArgs = &ea
	}

	// Classify the remaining arguments, rejecting any which the directive
	// does not take.
	for i := 1; i < len(attr.Fields); i++ {
		kv := &attr.Fields[i]
		switch key := kv.Key(); {
		case key == "hint":
			result.hint = kv.Value()
		case key == "p":
			// p= is a universal priority flag (e.g. p=1 on err:todo).
			result.todoPriority = kv.Value()
		case key == "at" && spec.at:
			result.at = kv.Value()
		case key == "why" && spec.why:
			result.why = kv.Value()
		case key == "":
			// Flags are bare words; a quoted "incorrect" is a value.
			switch v := strings.TrimSpace(kv.Text()); {
			case v == "incorrect":
				result.isIncorrect = true
			case v == "":
				// An empty argument after a trailing comma.
			case spec.skip && (v == "skip" || v == "skip:"+evalVersion):
				result.hasSkip = true
			case spec.skip && strings.HasPrefix(v, "skip:"):
				return result, fmt.Errorf("@test(%s, %s): unknown version suffix; want :%s", result.directive, v, evalVersion)
			case spec.arg && result.arg == nil:
				result.arg = kv
			case spec.ownArgs:
				// Validated by parseErrArgs.
			default:
				return result, fmt.Errorf("@test(%s): unexpected argument %q", result.directive, v)
			}
		case key == "count" && spec.count:
			if result.count == nil {
				result.count = kv
			}
		case !spec.ownArgs:
			return result, fmt.Errorf("@test(%s): unknown flag %q", result.directive, key)
		}
	}
	if result.directive == "eq" && result.arg != nil {
		expr, err := parseEqBody(result.arg.Text())
		if err != nil {
			return result, err
		}
		result.eqExpr = expr
	}
	return result, nil
}

// directiveSpec describes the arguments which a @test directive takes,
// besides the universal hint=, p=, and incorrect.
type directiveSpec struct {
	key      keyForm // the directive=value form
	arg      bool    // one positional argument: expected value or selector
	at       bool    // at=
	why      bool    // why=
	count    bool    // count=
	skip     bool    // skip or skip:v3 positional
	ownArgs  bool    // other arguments are validated by parseErrArgs
	eqField  bool    // allowed on a field within an @test(eq, ...) body
	eqDecl   bool    // allowed as a declaration within an @test(eq, ...) body
	topLevel bool    // has an effect outside an @test(eq, ...) body
}

// keyForm describes whether a directive is written as directive=value.
type keyForm int

const (
	keyNone  keyForm = iota // never, as in eq
	keyBool                 // optionally, with true or false, as in closed=false
	keyValue                // always, as in kind=int
)

var directiveSpecs = map[string]directiveSpec{
	"":           {topLevel: true},                                                // @test() placeholder, run as eq
	"eq":         {topLevel: true, eqDecl: true, arg: true, at: true, skip: true}, // an update writes a struct's own @test(eq) back with it
	"err":        {topLevel: true, eqField: true, eqDecl: true, at: true, ownArgs: true},
	"kind":       {topLevel: true, key: keyValue},
	"closed":     {topLevel: true, key: keyBool},
	"allows":     {topLevel: true, key: keyBool, arg: true},
	"debugCheck": {topLevel: true, arg: true},
	"debug":      {topLevel: true, arg: true},
	"skip":       {topLevel: true, why: true},
	"todo":       {topLevel: true, why: true},
	"permute":    {topLevel: true, count: true},
	"shareID":    {topLevel: true, eqField: true, eqDecl: true, key: keyValue, at: true},
	"desc":       {topLevel: true, key: keyValue},
	"final":      {eqField: true, eqDecl: true},
	"ignore":     {eqField: true},
	"checkOrder": {eqDecl: true},
}

// parseEqBody parses the expected value of an @test(eq, ...). It reports an
// error for the first @test attribute within it which fails to parse, or
// whose directive has no effect as a field or declaration attribute there,
// so that it belongs to the enclosing attribute and no todo marker can
// hide it.
func parseEqBody(body string) (ast.Expr, error) {
	expr, err := parser.ParseExpr("@test(eq)", body)
	if err != nil {
		return nil, fmt.Errorf("@test(eq, ...): cannot parse expected expression: %v", err)
	}
	if !strings.Contains(body, "@test(") {
		return expr, nil
	}
	fieldAttrs := make(map[*ast.Attribute]bool)
	ast.Walk(expr, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.Field:
			for _, a := range n.Attrs {
				fieldAttrs[a] = true
			}
		case *ast.Attribute:
			if err != nil || n.Name() != "test" {
				break
			}
			pa, perr := parseTestAttr(n)
			spec := directiveSpecs[pa.directive]
			switch {
			case perr != nil:
				err = fmt.Errorf("%s in @test(eq, ...) body: %w", n.Text, perr)
			case pa.version != "":
				// Nothing selects among the directives within a body.
				err = fmt.Errorf("%s in @test(eq, ...) body: a version suffix has no effect there", n.Text)
			case fieldAttrs[n] && !spec.eqField:
				err = fmt.Errorf("@test(%s) on a field of an @test(eq, ...) body has no effect", pa.directive)
			case !fieldAttrs[n] && !spec.eqDecl:
				err = fmt.Errorf("@test(%s) as a declaration of an @test(eq, ...) body has no effect", pa.directive)
			}
		}
		return err == nil
	}, nil)
	return expr, err
}

// logHint logs hint as an additional note following a test failure.
// Call immediately after t.Errorf when pa.hint is set.
func logHint(t testing.TB, hint string) {
	if hint != "" {
		t.Helper()
		t.Log("hint:", hint)
	}
}

// ─────────────────────────────────────────────────────────────────────────────
// Section 2: AST Extraction and Stripping
// ─────────────────────────────────────────────────────────────────────────────

// attrRecord associates a parsed @test attribute with its location in the
// evaluated CUE value.
type attrRecord struct {
	// path is the full CUE path to the field carrying this attribute.
	path cue.Path

	// parsed is the parsed directive from this attribute.
	parsed parsedTestAttr

	// parseErr is non-nil when parseTestAttr failed. The runner reports the
	// error as a test failure and skips running the directive.
	parseErr error

	// fileLevel is true when this record comes from a file-level (top-level)
	// decl attribute rather than a field attribute or struct-level decl attribute.
	// A file-level @test(eq, VALUE) checks the entire file's evaluated value.
	fileLevel bool

	// field is the field which carries the attribute, or nil for a decl
	// attribute. For @test(permute), a decl attribute means "permute all
	// fields within this struct", whereas a field attribute means "this
	// field participates in permutation within its parent struct."
	field *ast.Field

	// structLit is the struct literal which holds the attribute as a
	// declaration, or which holds the attribute's field. Nil at the top
	// level of a file.
	structLit *ast.StructLit
}

// attrExtractor holds state for the extractTestAttrs walk.
type attrExtractor struct {
	records  []attrRecord
	hidPkg   string
	fileName string
	// visited tracks all @test attribute nodes that have been seen by the
	// walker, whether or not they were added to records. Any @test attr in
	// the file that is not in visited after the walk is unreachable and is
	// reported as an error.
	visited map[*ast.Attribute]bool
}

// processAttr handles a single @test attribute: marks it visited, parses it,
// and appends an attrRecord (or an error record on parse failure).
func (ex *attrExtractor) processAttr(a *ast.Attribute, path cue.Path, sl *ast.StructLit, field *ast.Field, fileLevel bool, baseLine int) {
	ex.visited[a] = true
	pa, err := parseTestAttr(a)
	if err == nil && !directiveSpecs[pa.directive].topLevel {
		err = fmt.Errorf("@test(%s) has an effect only within an @test(eq, ...) body", pa.directive)
	}
	rec := attrRecord{
		path:      path,
		parsed:    pa,
		field:     field,
		fileLevel: fileLevel,
		structLit: sl,
	}
	if err != nil {
		rec.parsed = parsedTestAttr{srcAttr: a}
		rec.parseErr = err
	} else {
		rec.parsed.baseLine = baseLine
	}
	rec.parsed.srcFileName = ex.fileName
	ex.records = append(ex.records, rec)
}

// walkField records @test field attrs, then recurses into the field's
// struct value (if any). Attributes are NOT stripped from the AST so that
// the evaluated value is built from the original source; CUE ignores
// attributes during evaluation, so positions reference original source lines.
func (ex *attrExtractor) walkField(field *ast.Field, path cue.Path, parent *ast.StructLit) {
	fieldBaseLine := field.Pos().Line()

	for _, a := range field.Attrs {
		k, _ := a.Split()
		if k != "test" {
			continue
		}
		ex.processAttr(a, path, parent, field, false, fieldBaseLine)
	}

	expr := field.Value
	if alias, ok := expr.(*ast.Alias); ok {
		expr = alias.Expr
	}
	if sl, ok := expr.(*ast.StructLit); ok {
		ex.walkStruct(sl, path)
	}
	// Non-struct field values (e.g. binary exprs) are not recursed into.
	// Any @test attrs inside them will be caught by the unreachable-attr check.
}

// walkStruct records @test decl attrs and recurses into all sub-fields.
func (ex *attrExtractor) walkStruct(sl *ast.StructLit, path cue.Path) {
	// Use the opening brace line as the base for decl-level @test pos= specs.
	// File-level @test attrs (no braces) use their own line as baseLine (see below).
	structBaseLine := sl.Lbrace.Line()

	for _, elt := range sl.Elts {
		switch e := elt.(type) {
		case *ast.Attribute:
			k, _ := e.Split()
			if k != "test" {
				continue
			}
			ex.processAttr(e, path, sl, nil, false, structBaseLine)

		case *ast.Field:
			// A field with a dynamic label, such as (k) or a pattern
			// constraint, has no path to check an assertion at; it is not
			// walked, so the unreachable-attr check reports its @test attrs.
			if subPath := path.Append(labelSelector(e.Label, ex.hidPkg)); subPath.Err() == nil {
				ex.walkField(e, subPath, sl)
			}

			// EmbedDecl and other element types are not recursed into.
			// Any @test attrs inside them will be caught by the unreachable-attr check.
		}
	}
}

// extractTestAttrs walks ast.File and:
//  1. Collects all @test(...) attributes from field attrs, struct decl attrs,
//     and file-level decl attrs.
//  2. Reports any @test attrs not reached by the walk as errors. This catches
//     attributes in unreachable positions (e.g. inside binary-expression operands
//     or bare embedding expressions, or on or within a field with a dynamic label).
//  3. Preserves all non-@test attributes.
//
// Returns the collected records.
// File-level decl attributes produce records with an empty path and
// fileLevel=true; these check the entire file's evaluated value.
// Hidden fields are scoped to hidPkg, the ID of the instance f belongs to.
func extractTestAttrs(f *ast.File, fileName, hidPkg string) []attrRecord {
	ex := &attrExtractor{
		hidPkg:   hidPkg,
		fileName: fileName,
		visited:  make(map[*ast.Attribute]bool),
	}

	// Handle file-level decl attributes (@test as a top-level declaration).
	for _, decl := range f.Decls {
		if a, ok := decl.(*ast.Attribute); ok {
			k, _ := a.Split()
			if k == "test" {
				ex.processAttr(a, cue.Path{}, nil, nil, true, a.Pos().Line())
			}
		}
	}

	// Walk top-level fields.
	for _, decl := range f.Decls {
		if d, ok := decl.(*ast.Field); ok {
			fieldPath := cue.MakePath(labelSelector(d.Label, ex.hidPkg))
			if fieldPath.Err() == nil {
				ex.walkField(d, fieldPath, nil)
			}
		}
	}

	// Report any @test attrs in the file not visited by the walk above.
	// These are unreachable and would be silently ignored without this check.
	ast.Walk(f, func(n ast.Node) bool {
		a, ok := n.(*ast.Attribute)
		if !ok {
			return true
		}
		k, _ := a.Split()
		if k != "test" || ex.visited[a] {
			return true
		}
		ex.records = append(ex.records, attrRecord{
			path:     cue.Path{},
			parsed:   parsedTestAttr{srcAttr: a, srcFileName: fileName},
			parseErr: fmt.Errorf("@test attribute is not reachable by the test runner; @test is only valid as a field or decl attribute reached through static labels, at the top level or inside struct literals"),
		})
		return true
	}, nil)

	return ex.records
}

// labelKey returns the String form of the [cue.Selector] of a static field
// label, looking through an alias, or "" for a dynamic label. It keeps the
// quotes of a string label which needs them, such as "_x", so that it does
// not name the hidden field _x, and the whole name of a hidden label, but
// not its package.
func labelKey(label ast.Label) string {
	sel := labelSelector(label, "_")
	if cue.MakePath(sel).Err() != nil {
		return ""
	}
	return sel.String()
}

// labelSelector returns the cue.Selector for an AST label, correctly handling
// hidden fields (_foo) in two contexts:
//
//   - Source-file context: pass hidPkg = the ID of the file's instance. The
//     package scope is applied to all hidden idents.
//   - Eq-body context: pass hidPkg = "". The caller signals that the name may
//     carry a $pkg suffix (e.g. "_foo$mypkg"), which is stripped and converted
//     to ":" + pkgname. Without a suffix, "_" is used (anonymous hidden field).
func labelSelector(label ast.Label, hidPkg string) cue.Selector {
	// Unwrap field aliases (e.g. A="foo=bar" or B=bb): the alias binds a name
	// to the field value; the actual label is the aliased expression.
	if alias, ok := label.(*ast.Alias); ok {
		if l, ok := alias.Expr.(ast.Label); ok {
			label = l
		}
	}
	if ident, ok := label.(*ast.Ident); ok && internal.IsHidden(ident.Name) {
		name := ident.Name
		pkg := hidPkg
		if pkg == "" {
			if i := strings.IndexByte(name, '$'); i >= 0 {
				pkg = ":" + name[i+1:]
				name = name[:i]
			} else {
				pkg = "_"
			}
		}
		return cue.Hid(name, pkg)
	}
	return cue.Label(label)
}

// directiveKey returns the key by which a versioned directive replaces the
// unversioned ones in selectActiveDirectives. Two directives with the same
// name but different at= values, or allows directives with different
// selectors, are independent assertions, so neither replaces the other.
func directiveKey(pa parsedTestAttr) string {
	key := pa.directive
	if pa.directive == "allows" {
		key += "\x01" + allowsSelector(pa)
	}
	if pa.at != "" {
		return key + "\x00" + pa.at
	}
	return key
}

// versioned returns directive with the version suffix of pa, if any, for an
// attribute which is to be written in place of pa, so that it still replaces
// the unversioned forms. A :todo suffix is dropped, as an expectation which
// is written from the actual value holds.
func (pa parsedTestAttr) versioned(directive string) string {
	if pa.version == "" || pa.version == "todo" {
		return directive
	}
	return directive + ":" + pa.version
}

// allowsSelector returns the raw selector argument of an allows directive,
// its first positional argument after the directive itself, or "" if there
// is none.
func allowsSelector(pa parsedTestAttr) string {
	if pa.arg == nil {
		return ""
	}
	return pa.arg.RawValue()
}

// parseAtPath parses an at= selector string into a cue.Path.
// Unlike cue.ParsePath, it handles:
//   - Hidden field names with a $pkg qualifier, e.g. "_foo$pkg" →
//     cue.Hid("_foo", ":pkg"), matching the syntax used inside @test(eq, ...)
//     bodies.
//   - Hidden field names with a parenthesized, module-qualified package, e.g.
//     "_foo$(mod.test@v0:p)" → cue.Hid("_foo", "mod.test@v0:p"). The parentheses
//     let the package path contain dots, which would otherwise be taken as path
//     separators.
//   - Integer segments as list-index selectors, e.g. "items.0" →
//     [items, Index(0)].
//
// Dotted paths are split on "." (except within a parenthesized package
// qualifier) and each segment is processed independently, so "a._foo$pkg.0"
// works correctly.
func parseAtPath(at string) (cue.Path, error) {
	// Fast path: no hidden fields and no integers — delegate directly.
	if !strings.Contains(at, "_") && !strings.ContainsAny(at, "0123456789") {
		p := cue.ParsePath(at)
		return p, p.Err()
	}
	var sels []cue.Selector
	for _, seg := range splitAtSegments(at) {
		if internal.IsHidden(seg) {
			name := seg
			pkg := "_"
			if i := strings.IndexByte(name, '$'); i >= 0 {
				q, err := atPkgQualifier(name[i+1:])
				if err != nil {
					return cue.Path{}, err
				}
				pkg = q
				name = name[:i]
			}
			sels = append(sels, cue.Hid(name, pkg))
		} else if n, err := strconv.Atoi(seg); err == nil {
			sels = append(sels, cue.Index(n))
		} else {
			p := cue.ParsePath(seg)
			if err := p.Err(); err != nil {
				return cue.Path{}, err
			}
			sels = append(sels, p.Selectors()...)
		}
	}
	return cue.MakePath(sels...), nil
}

// splitAtSegments splits an at= path on "." separators, except dots within a
// parenthesized package qualifier such as _x$(mod.test@v0:p), which are kept so
// that module-qualified hidden fields can be addressed.
func splitAtSegments(at string) []string {
	var segs []string
	depth, start := 0, 0
	for i := 0; i < len(at); i++ {
		switch at[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case '.':
			if depth == 0 {
				segs = append(segs, at[start:i])
				start = i + 1
			}
		}
	}
	return append(segs, at[start:])
}

// atPkgQualifier interprets the text after "$" in a hidden-field segment. A bare
// name uses the empty-module form (":name"); a parenthesized value is taken
// verbatim, allowing a full module-qualified package path like "(mod.test@v0:p)".
// Mismatched parentheses are reported as an error.
func atPkgQualifier(q string) (string, error) {
	open, close := strings.HasPrefix(q, "("), strings.HasSuffix(q, ")")
	if open != close {
		return "", fmt.Errorf("mismatched parentheses in package qualifier %q", q)
	}
	if open {
		return q[1 : len(q)-1], nil
	}
	return ":" + q, nil
}

// applyAt applies the at= option of a @test(eq, ...) or @test(shareID=...)
// attribute to base, appending the selectors of its path. Returns base
// unchanged if no at= is present or if the at= value cannot be parsed.
func applyAt(base cue.Path, pa parsedTestAttr) cue.Path {
	if pa.at == "" {
		return base
	}
	if p, err := parseAtPath(pa.at); err == nil {
		return base.Append(p.Selectors()...)
	}
	return base
}

// ─────────────────────────────────────────────────────────────────────────────
// Section 3: Mode Detection
// ─────────────────────────────────────────────────────────────────────────────

// isInlineMode parses the CUE files in the archive (AST only) and returns true
// if any @test(...) attribute is found anywhere in any CUE file — as a field
// attribute, a decl attribute inside a struct at any nesting depth, or a
// file-level decl attribute.  No compilation is required.
func isInlineMode(archive *txtar.Archive) bool {
	for _, f := range archive.Files {
		if !strings.HasSuffix(f.Name, ".cue") {
			continue
		}
		// Use error-recovery parsing so that @test directives are detected
		// even when the file has parse errors. Without this, a parse error
		// causes us to skip the file entirely, resulting in a misleading
		// "archive has no @test directives" report.
		af, _ := parser.ParseFile(f.Name, f.Data, parser.AllErrors)
		if af == nil {
			continue
		}
		if declsHaveTestAttrs(af.Decls) {
			return true
		}
	}
	return false
}

// hasInlinetestExclude reports whether the archive comment contains a
// "#inlinetest:exclude" line, meaning the archive is explicitly excluded from
// the inline @test framework with a stated reason.
func hasInlinetestExclude(a *txtar.Archive) bool {
	for line := range strings.SplitSeq(string(a.Comment), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#inlinetest:exclude") {
			return true
		}
	}
	return false
}

// declsHaveTestAttrs recursively searches decls for any @test(...) attribute,
// descending into struct-valued fields and comprehension bodies at any depth.
func declsHaveTestAttrs(decls []ast.Decl) bool {
	for _, decl := range decls {
		switch d := decl.(type) {
		case *ast.Attribute:
			if k, _ := d.Split(); k == "test" {
				return true
			}
		case *ast.Field:
			for _, a := range d.Attrs {
				if k, _ := a.Split(); k == "test" {
					return true
				}
			}
			if sl, ok := d.Value.(*ast.StructLit); ok {
				if declsHaveTestAttrs(sl.Elts) {
					return true
				}
			}
		case *ast.Comprehension:
			if sl, ok := d.Value.(*ast.StructLit); ok {
				if declsHaveTestAttrs(sl.Elts) {
					return true
				}
			}
		}
	}
	return false
}
