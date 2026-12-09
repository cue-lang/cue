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

// Package fix contains functionality for writing CUE files with legacy
// syntax to newer ones.
//
// Note: the transformations that are supported in this package will change
// over time.
package fix

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/mod/semver"
)

type Option func(*options)

type options struct {
	simplify         bool
	exps             []string
	upgradeVersion   string
	removeListCommas bool
}

// Simplify enables fixes that simplify the code, but are not strictly
// necessary.
func Simplify() Option {
	return func(o *options) { o.simplify = true }
}

// Experiments enables fixes for specific experiments. Depending on the version
// of the module, this may result in adding an @experiment attribute to the
// top of the file for the given experiment.
func Experiments(experiment ...string) Option {
	return func(o *options) {
		// Deduplicate experiments to avoid running the same fix twice
		for _, exp := range experiment {
			if !slices.Contains(o.exps, exp) {
				o.exps = append(o.exps, exp)
			}
		}
	}
}

// RemoveListCommas removes explicit commas from multiline list elements,
// converting to the v0.17.0+ comma-free style.
func RemoveListCommas() Option {
	return func(o *options) { o.removeListCommas = true }
}

// UpgradeVersion enables upgrade fixes to the specified language version,
// applying all accepted experiments up to that version.
func UpgradeVersion(version string) Option {
	return func(o *options) {
		o.upgradeVersion = version
	}
}

// namedOnly lists the experiments whose rewrite is applied only when the
// experiment is asked for by name: neither the "all" shorthand nor an upgrade
// implies them. Such a rewrite can change what a configuration means in a
// way that cannot be told from the syntax, so applying it is left as a
// deliberate step.
//
// The predicates rewrite turns x != _|_ into isValid(x). The two differ for
// a value that is declared but not concrete; see [fixPredicates].
var namedOnly = []string{"predicates"}

// resolveExperiments returns the experiments to apply to a file whose language
// version is version, together with the version to rewrite it for: the
// experiments requested by [Experiments], plus those which [UpgradeVersion]
// implies, with the "all" shorthand expanded. Neither of the latter two
// includes the experiments in [namedOnly]. It fails when any of them cannot
// be applied at version.
func (o options) resolveExperiments(version string) ([]string, string, errors.Error) {
	targetVersion := version
	exps := slices.Clone(o.exps)
	if o.upgradeVersion != "" {
		targetVersion = o.upgradeVersion

		// Add accepted experiments for the target version to the experiment list
		for _, exp := range cueexperiment.GetUpgradable(version, targetVersion) {
			// Only add if not already in the list
			if !slices.Contains(exps, exp) && !slices.Contains(namedOnly, exp) {
				exps = append(exps, exp)
			}
		}
	}

	// Handle --exp=all (only valid as a lone argument)
	if slices.Equal(exps, []string{"all"}) {
		exps = slices.DeleteFunc(cueexperiment.GetActive(version, targetVersion), func(exp string) bool {
			return slices.Contains(namedOnly, exp)
		})
	}

	for _, exp := range exps {
		if err := cueexperiment.CanApplyFix(exp, version, targetVersion); err != nil {
			return nil, "", errors.Newf(token.NoPos, "fix: %v", err)
		}
	}
	return exps, targetVersion, nil
}

// File applies fixes to f and returns it. It alters the original f.
//
// File knows f alone: where another file of f's package declares a top-level
// field with the name of a predeclared identifier, such as int, File takes
// f's references to it for the predeclared one. Use [Instances] to fix the
// files of a package together.
func File(f *ast.File, o ...Option) *ast.File {
	f, err := file(f, "", false, nil, o...)
	// TODO: this File method is public, and its signature was fixed
	// before we started calling Sanitize. Ideally, we want to return
	// this error, but that would require deprecating this File method,
	// and creating a new one, which might happen in due course if we
	// also discover that we need to be a bit more flexible than just
	// accepting a File.
	if err != nil {
		panic(err)
	}
	if err := astutil.SanitizeFiles([]*ast.File{f}); err != nil {
		panic(err)
	}
	return f
}

// file applies fixes to f, judged at its own version, falling back to version.
// If outsideModule, f belongs to no module, and a @version attribute records
// the version at which any experiment added to it was applied. pkgNames is as
// in [explicitOpenFixer].
func file(f *ast.File, version string, outsideModule bool, pkgNames []map[string]bool, o ...Option) (*ast.File, errors.Error) {
	// A parsed file carries its experiments on its positions; one that was
	// built, or rewritten before, carries them itself.
	existingExps := f.Experiment()
	version = cmp.Or(existingExps.LanguageVersion(), version)

	options := options{}
	for _, f := range o {
		f(&options)
	}

	exps, targetVersion, expErr := options.resolveExperiments(version)
	if expErr != nil {
		return nil, expErr
	}
	options.exps = exps

	// The file keeps the experiments it enables itself, less those the
	// target version makes stable, whose attributes are removed below. They
	// are part of the state the output is written for: an operator the file
	// already uses under its own attribute stays valid only if that state
	// says so.
	keep := slices.Clone(options.exps)
	for _, exp := range existingExps.Experiments() {
		if !cueexperiment.IsStable(exp, targetVersion) && !slices.Contains(keep, exp) {
			keep = append(keep, exp)
		}
	}

	// TODO: should this error be wrapped better to not panic?
	wantExps, err := cueexperiment.NewFile(targetVersion, keep...)
	if err != nil {
		return nil, errors.Wrapf(err, token.NoPos, "fix: invalid experiment")
	}

	// added is the first @experiment attribute added to f, if any.
	var added *ast.Attribute
	fix := func(fn func(*ast.File) (*ast.File, bool), exp string) {
		var a *ast.Attribute
		f, a = fixExperiment(fn, f, exp, targetVersion)
		added = cmp.Or(added, a)
	}
	if wantExps.ExplicitOpen && !existingExps.ExplicitOpen {
		fix((&explicitOpenFixer{pkgNames: pkgNames}).fixExplicitOpen, "explicitopen")
	}
	if wantExps.AliasV2 && !existingExps.AliasV2 {
		fix(fixAliasV2, "aliasv2")
	}
	if wantExps.OpenLists && !existingExps.OpenLists {
		fix(fixOpenLists, "openlists")
	}
	if wantExps.Predicates && !existingExps.Predicates {
		fix(fixPredicates, "predicates")
	}
	// Experiments can change while in preview, so a file outside any module,
	// where nothing else records it, notes the version at which an
	// experiment was applied to it.
	if outsideModule && added != nil && internal.VersionAttr(f) == nil {
		at := slices.Index(f.Decls, ast.Decl(added))
		versionAttr := &ast.Attribute{Text: fmt.Sprintf("@version(%s)", targetVersion)}
		f.Decls = slices.Insert(f.Decls, at, ast.Decl(versionAttr))
	}

	removeStableExperiments(f, targetVersion)

	// Three unescaped quotes in the text of a multiline string are an error
	// from language version v0.19.0. The escape keeps the value of the
	// string at every version, so it is added whatever the version, and an
	// upgrade to v0.19.0 or later leaves no such quotes behind.
	escapeMultilineQuotes(f)

	// Make sure we use the "after" function, and not the "before",
	// because "before" will stop recursion early which creates
	// problems with nested expressions.
	f = astutil.Apply(f, nil, func(c astutil.Cursor) bool {
		n := c.Node()
		switch n := n.(type) {
		case *ast.BinaryExpr:
			switch n.Op {
			case token.ADD, token.MUL:
				// The fix here only works when at least one argument is a
				// literal list. It would be better to be able to use CUE
				// to infer type information, and then apply the fix to
				// all places where we infer a list argument.
				x, y := n.X, n.Y
				_, xIsList := x.(*ast.ListLit)
				_, yIsList := y.(*ast.ListLit)
				_, xIsConcat := concatCallArgs(x)
				_, yIsConcat := concatCallArgs(y)

				if n.Op == token.ADD {
					if !(xIsList || xIsConcat || yIsList || yIsConcat) {
						break
					}
					// Rewrite list addition to use list.Concat
					exprs := expandConcats(x, y)
					ast.SetRelPos(x, token.NoSpace)
					c.Replace(ast.NewCall(
						ast.NewSel(&ast.Ident{
							Name: "list",
							Node: ast.NewImport(nil, "list"),
						}, "Concat"), ast.NewList(exprs...)),
					)

				} else {
					if !(xIsList || yIsList) {
						break
					}
					// Rewrite list multiplication to use list.Repeat
					if !xIsList {
						x, y = y, x
					}
					ast.SetRelPos(x, token.NoSpace)
					c.Replace(ast.NewCall(
						ast.NewSel(&ast.Ident{
							Name: "list",
							Node: ast.NewImport(nil, "list"),
						}, "Repeat"), x, y),
					)
				}
			}
		}
		return true
	}).(*ast.File)

	if options.removeListCommas && (version == "" || semver.Compare(version, "v0.17.0") >= 0) {
		fixListCommas(f)
	}

	if options.simplify {
		f = simplify(f)
	}

	// The file is now written for the target version and the experiments
	// the rewrite applied. Record that, so that whatever is inserted into
	// it afterwards, such as an alias the sanitizer binds a shadowed field
	// to, takes the form that version accepts.
	f.SetExperiments(wantExps)

	return f, nil
}

// fixListCommas removes explicit commas from list elements by clearing the
// HasComma bit on element positions. The formatter then uses the comma-free
// style for multiline lists. Single-line lists are unaffected because the
// formatter always prints commas between inline elements regardless of
// HasComma bits.
func fixListCommas(f *ast.File) {
	ast.Walk(f, func(n ast.Node) bool {
		list, ok := n.(*ast.ListLit)
		if !ok {
			return true
		}
		for _, elt := range list.Elts {
			p := elt.Pos()
			if p.HasComma() {
				ast.SetPos(elt, p.WithComma(false))
			}
		}
		if list.Rbrack.HasComma() {
			list.Rbrack = list.Rbrack.WithComma(false)
		}
		return true
	}, nil)
}

// escapeMultilineQuotes escapes the quotes in the text of the multiline
// string and bytes literals within n that look like the literal's closing
// delimiter: runs of three or more quotes followed by the literal's #s, which
// [multilineQuoteRuns] reports. The first quote of each group of three,
// counted from the end of a run, gets the literal's escape, as cue/literal
// writes it, so that the run is no longer read as a delimiter and its value
// stays the same: three quotes become \""", five become ""\""", and in a raw
// literal with one # the three quotes of """# become \#"""#.
func escapeMultilineQuotes(n ast.Node) {
	ast.Walk(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if quote, numHash, ok := multilineDelimiter(n.Value); ok && n.Kind == token.STRING {
				n.Value = escapeQuoteRuns(n.Value, quote, numHash)
			}
		case *ast.Interpolation:
			// The fragments take the quote and #s of the first; their
			// interpolated expressions may hold literals of their own.
			var quote byte
			var numHash int
			ok := false
			if len(n.Elts) > 0 {
				if first, isLit := n.Elts[0].(*ast.BasicLit); isLit {
					quote, numHash, ok = multilineDelimiter(first.Value)
				}
			}
			for i, elt := range n.Elts {
				if lit, isLit := elt.(*ast.BasicLit); isLit && i%2 == 0 {
					if ok {
						lit.Value = escapeQuoteRuns(lit.Value, quote, numHash)
					}
					continue
				}
				escapeMultilineQuotes(elt)
			}
			return false
		}
		return true
	}, nil)
}

// escapeQuoteRuns returns lit with the escape of a literal with quote and
// numHash #s inserted before the first quote of each group of three, counted
// from the end of each run that [multilineQuoteRuns] reports.
func escapeQuoteRuns(lit string, quote byte, numHash int) string {
	runs := multilineQuoteRuns(lit, quote, numHash)
	if len(runs) == 0 {
		return lit
	}
	escape := `\` + strings.Repeat("#", numHash)
	var b strings.Builder
	last := 0
	for _, r := range runs {
		for i := r.Len % 3; i < r.Len; i += 3 {
			b.WriteString(lit[last : r.Offset+i])
			b.WriteString(escape)
			last = r.Offset + i
		}
	}
	b.WriteString(lit[last:])
	return b.String()
}

func expandConcats(exprs ...ast.Expr) (result []ast.Expr) {
	for _, expr := range exprs {
		list, ok := concatCallArgs(expr)
		if ok {
			result = append(result, expandConcats(list.Elts...)...)
		} else {
			result = append(result, expr)
		}
	}
	return result
}

func concatCallArgs(expr ast.Expr) (*ast.ListLit, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	name, ok := sel.X.(*ast.Ident)
	if !ok || name.Name != "list" {
		return nil, false
	}
	name, ok = sel.Sel.(*ast.Ident)
	if !ok || name.Name != "Concat" {
		return nil, false
	}
	if len(call.Args) != 1 {
		return nil, false
	}
	list, ok := call.Args[0].(*ast.ListLit)
	if !ok {
		return nil, false
	}
	return list, true
}

// removeStableExperiments drops the names of experiments which version makes
// stable from the file's preamble @experiment attributes, as naming them has
// no effect, and drops an attribute left with no names at all.
func removeStableExperiments(f *ast.File, version string) {
	var dropped []ast.Decl
	for _, d := range f.Decls {
		// Only the attributes preceding the package clause configure
		// experiments; see the preamble loop in the parser's parseFile.
		a, ok := d.(*ast.Attribute)
		if !ok {
			if _, ok := d.(*ast.CommentGroup); ok {
				continue
			}
			break
		}
		name, body := a.Split()
		if name != "experiment" {
			continue
		}
		var keep []string
		n := 0
		for exp := range strings.SplitSeq(body, ",") {
			n++
			if exp = strings.TrimSpace(exp); !cueexperiment.IsStable(exp, version) {
				keep = append(keep, exp)
			}
		}
		switch {
		case len(keep) == n:
		case len(keep) == 0:
			// Nothing is left to declare, so the attribute goes.
			dropped = append(dropped, d)
		default:
			a.Text = fmt.Sprintf("@experiment(%s)", strings.Join(keep, ","))
		}
	}
	if len(dropped) == 0 {
		return
	}
	first := f.Decls[0]
	f.Decls = slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
		return slices.Contains(dropped, d)
	})
	if len(f.Decls) == 0 {
		return
	}
	// The comments of a dropped attribute belong to whichever declaration
	// now comes first, which also inherits its position: a section break
	// left on the new first declaration would print as a leading blank
	// line.
	if d := f.Decls[0]; d != first && d.Pos().RelPos() == token.NewSection {
		ast.SetRelPos(d, token.NoRelPos)
	}
	for _, d := range dropped {
		for _, cg := range ast.Comments(d) {
			ast.AddComment(f.Decls[0], cg)
		}
	}
}

// fixExperiment applies fn, the fix for experiment exp, to f, and returns the
// result and the @experiment attribute it added, if any.
func fixExperiment(fn func(*ast.File) (*ast.File, bool), f *ast.File, exp, version string) (*ast.File, *ast.Attribute) {
	result, hasChanges := fn(f)
	var expAttr *ast.Attribute

	// If we made any changes, add the @experiment(explicitopen) attribute at the top
	if hasChanges {
		// A @version attribute must stay the first file attribute, so the
		// new attribute goes after it.
		at := 0
		if a := internal.VersionAttr(result); a != nil {
			at = slices.Index(result.Decls, ast.Decl(a)) + 1
		}
		// there must be at least one decl for there to be any changes.
		if at < len(result.Decls) {
			ast.SetRelPos(result.Decls[at], token.NewSection)
		}

		if !cueexperiment.IsStable(exp, version) {
			expAttr = &ast.Attribute{Text: fmt.Sprintf("@experiment(%s)", exp)}

			// Insert the attribute as the first declaration after any
			// @version attribute.
			result.Decls = slices.Insert(result.Decls, at, ast.Decl(expAttr))
		}
	}

	return result, expAttr
}

func fixAliasV2(f *ast.File) (result *ast.File, hasChanges bool) {
	// Run multiple passes until no more changes are made, to handle nested aliases
	for {
		var changed bool
		result, changed = fixAliasV2Pass(f)
		if changed {
			hasChanges = true
			f = result
		} else {
			break
		}
	}
	return result, hasChanges
}

func fixAliasV2Pass(f *ast.File) (result *ast.File, hasChanges bool) {
	// relink maps nodes that references resolved against (per the scope
	// registration in [astutil.Resolve]) to their replacements. It is
	// applied file-wide after the rewrite so that Sanitize does not see
	// those references as rebound and preserve their binding through a
	// unique-name let indirection.
	relink := map[ast.Node]ast.Node{}
	result = astutil.Apply(f, func(c astutil.Cursor) bool {
		n, ok := c.Node().(*ast.Field)
		if !ok {
			return true
		}

		// Check if this field has an old-style alias in the label.
		// The parser only produces label aliases whose Expr is a Label;
		// skip anything else rather than claim a change we cannot make,
		// which would loop forever in [fixAliasV2].
		if alias, ok := n.Label.(*ast.Alias); ok {
			if label, ok := alias.Expr.(ast.Label); ok {
				hasChanges = true

				// Convert old-style alias (X=label) to new postfix alias (label~X).
				// The label now starts the field, so it takes over the position
				// the alias held; without that a field on its own line would
				// join the line before it.
				relPos := alias.Pos().RelPos()

				// A blank alias binds nothing that can be referenced, so drop it.
				if alias.Ident.Name != "_" {
					n.Alias = &ast.PostfixAlias{
						Field: alias.Ident,
					}
					ast.SetRelPos(alias.Ident, token.NoSpace)
				}

				n.Label = label
				ast.SetRelPos(label, relPos)
			}
		}

		if list, ok := n.Label.(*ast.ListLit); ok && len(list.Elts) == 1 {
			if alias, ok := list.Elts[0].(*ast.Alias); ok {
				hasChanges = true
				// A blank alias, as in [_=string], binds nothing that can be
				// referenced, so drop it rather than emit a blank postfix alias.
				if alias.Ident.Name != "_" {
					if n.Alias == nil {
						n.Alias = &ast.PostfixAlias{
							Field: ast.NewIdent("_"),
						}
					}
					n.Alias.Label = alias.Ident
					ast.SetRelPos(alias.Ident, token.NoSpace)
				}
				list.Elts[0] = alias.Expr
				ast.SetRelPos(alias.Expr, token.NoRelPos)
			}
		}

		// Check if this field has an old-style value alias in the value
		// e.g., foo: X={x: X.a} should become foo: {let X = self; x: X.a}
		if alias, ok := n.Value.(*ast.Alias); ok {
			hasChanges = true

			// A blank alias binds nothing that can be referenced, so drop it
			// rather than emit an invalid "let _ = self".
			if alias.Ident.Name == "_" {
				n.Value = alias.Expr
				return true
			}

			// The value alias binds the alias identifier to self
			// Convert: foo: X={x: X.a, y: 1}
			// To: foo: {let X = self; x: X.a; y: 1}

			// A value that is not a StructLit, as in V=[{a?: V}], is wrapped
			// in one: {let V = self, [{a?: V}]}. References to the enclosing
			// field resolved against the original value node, so point them
			// at the wrapper instead.
			s, letClause, wrapped := internal.BindSelfAlias(alias.Ident, alias.Expr)
			if wrapped {
				relink[alias.Expr] = s
			}

			n.Value = s

			// References to the alias ident now resolve to the let clause.
			relink[alias] = letClause
		}
		return true
	}, nil).(*ast.File)

	if len(relink) > 0 {
		ast.Walk(result, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if r, ok := relink[id.Node]; ok {
					id.Node = r
				}
			}
			return true
		}, nil)
	}

	return result, hasChanges
}
