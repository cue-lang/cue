// Copyright 2020 CUE Authors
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

package export

import (
	"cmp"
	"slices"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/walk"
	"cuelang.org/go/internal/cueexperiment"
)

const debug = false

type Profile struct {
	Simplify bool

	// Final reports incomplete errors as errors.
	Final bool

	// Concrete reports non-concrete values as errors, outside of
	// definitions. It is meant to be used along with Final.
	Concrete bool

	// TakeDefaults is used in Value mode to drop non-default values.
	TakeDefaults bool

	ShowOptional    bool
	ShowDefinitions bool

	// ShowHidden forces the inclusion of hidden fields when these would
	// otherwise be omitted. Only hidden fields from the current package are
	// included.
	ShowHidden     bool
	ShowDocs       bool
	ShowAttributes bool

	// ShowErrors treats errors as values and will not percolate errors up.
	//
	// TODO: convert this option to an error level instead, showing only
	// errors below a certain severity.
	ShowErrors bool

	// Use unevaluated conjuncts for these error types
	// IgnoreRecursive

	// SelfContained exports a schema such that it does not rely on any imports.
	SelfContained bool

	// Fragment disables printing a value as self contained. To successfully
	// parse a fragment, the compiler needs to be given a scope with the value
	// from which the fragment was extracted.
	Fragment bool

	// AddPackage causes a package clause to be added.
	AddPackage bool

	// InlineImports expands references to non-builtin packages.
	InlineImports bool

	// ExpandReferences causes all references to be expanded inline. This
	// disables the ability to prevent billion laughs attacks, so use with care.
	ExpandReferences bool

	// TargetLanguageVersion holds the language version that the exported
	// syntax must be valid at. The empty string means the current one.
	//
	// It matters wherever a spelling changed between versions: an alias is
	// written in the postfix form from v0.18.0 on, and in the prefix form
	// before it.
	TargetLanguageVersion string
}

var Simplified = &Profile{
	Simplify: true,
	ShowDocs: true,
}

var Final = &Profile{
	Simplify:     true,
	TakeDefaults: true,
	Final:        true,
}

var Raw = &Profile{
	ShowOptional:    true,
	ShowDefinitions: true,
	ShowHidden:      true,
	ShowDocs:        true,
	AddPackage:      true,
}

var All = &Profile{
	Simplify:        true,
	ShowOptional:    true,
	ShowDefinitions: true,
	ShowHidden:      true,
	ShowDocs:        true,
	ShowAttributes:  true,
	AddPackage:      true,
}

// Concrete

// Def exports v as a definition.
// It resolves references that point outside any of the vertices in v.
func Def(r adt.Runtime, pkgID string, v *adt.Vertex) (*ast.File, errors.Error) {
	return All.Def(r, pkgID, v)
}

// Def exports v as a definition.
// It resolves references that point outside any of the vertices in v.
func (p *Profile) Def(r adt.Runtime, pkgID string, v *adt.Vertex) (f *ast.File, err errors.Error) {
	e := newExporter(p, adt.NewContext(r, v), pkgID, v)
	defer adt.AddStats(e.ctx)
	e.initPivot(v)

	isDef := v.IsRecursivelyClosed()
	if isDef {
		e.inDefinition++
	}

	expr := e.expr(nil, v)

	switch isDef {
	case true:
		e.inDefinition--

		// This eliminates the need to wrap in _#def in the most common cases,
		// while ensuring only one level of _#def wrapping is ever used.
		if st, ok := expr.(*ast.StructLit); ok {
			for _, elem := range st.Elts {
				if d, ok := elem.(*ast.EmbedDecl); ok {
					if isDefinitionReference(d.Expr) {
						return e.finalize(v, expr)
					}
				}
			}
		}

		// TODO: embed an empty definition instead once we verify that this
		// preserves semantics.
		if v.Kind() == adt.StructKind && !p.Fragment {
			expr = ast.NewStruct(
				ast.Embed(ast.NewIdent("_#def")),
				ast.NewIdent("_#def"), expr,
			)
		}
	}

	return e.finalize(v, expr)
}

func isDefinitionReference(x ast.Expr) bool {
	switch x := x.(type) {
	case *ast.Ident:
		if internal.IsDef(x.Name) {
			return true
		}
	case *ast.SelectorExpr:
		if internal.IsDefinition(x.Sel) {
			return true
		}
		return isDefinitionReference(x.X)
	case *ast.IndexExpr:
		return isDefinitionReference(x.X)
	}
	return false
}

// toFile also returns the number of experiment attributes at the top of the
// file.
func (e *exporter) toFile(v *adt.Vertex, x ast.Expr) (*ast.File, int) {
	fout := &ast.File{}
	var pkgName string
	if e.cfg.AddPackage {
		pkgName = packageName(v)
	}

	// Experiment attributes go before the package clause, or at the top of a
	// struct whose declarations become the file's: those the value declares
	// itself, as they are, then one for each other experiment. A bare
	// expression gets none unless it declares some, as wrapping it in a
	// struct would change its form.
	_, isStruct := x.(*ast.StructLit)
	if isStruct || pkgName != "" || len(e.ownExperiments) > 0 {
		var named []string
		for i, own := range e.ownExperiments {
			if containsAttr(e.ownExperiments[:i], own) {
				continue
			}
			fout.Decls = append(fout.Decls, ast.Clone(own))
			_, body := own.Split()
			for name := range strings.SplitSeq(body, ",") {
				named = append(named, strings.TrimSpace(name))
			}
		}
		for _, exp := range e.fileExperiments {
			if !slices.Contains(named, exp) {
				fout.Decls = append(fout.Decls, &ast.Attribute{Text: "@experiment(" + exp + ")"})
			}
		}
	}
	attrsEnd := len(fout.Decls)

	if e.cfg.AddPackage {
		pkg := &ast.Package{
			// prevent the file comment from attaching to pkg when there is no pkg comment
			PackagePos: token.NoPos.WithRel(token.NewSection),
		}
		for c := range v.LeafConjuncts() {
			f, _ := c.Source().(*ast.File)
			if f == nil {
				continue
			}

			if e.cfg.ShowDocs {
				// Copy the comments, as they belong to the source.
				pkgComments, fileComments := internal.FileComments(f)
				pkgComments = cloneComments(pkgComments)
				fileComments = cloneComments(fileComments)

				for _, c := range pkgComments {
					// add a newline between previous file comment and the pkg comments
					setLeadingRelPos(c, token.NewSection)
					ast.AddComment(pkg, c)
				}
				for _, c := range fileComments {
					ast.AddComment(fout, c)
				}
			}
		}

		if pkgName != "" {
			pkg.Name = ast.NewIdent(pkgName)
			fout.Decls = append(fout.Decls, pkg)
			ast.SetComments(pkg, mergeDocs(ast.Comments(pkg)))
		} else {
			for _, c := range ast.Comments(fout) {
				ast.AddComment(pkg, c)
			}
			ast.SetComments(fout, mergeDocs(ast.Comments(pkg)))
		}
	}

	switch st := x.(type) {
	case nil:
		panic("null input")

	case *ast.StructLit:
		fout.Decls = append(fout.Decls, st.Elts...)

	default:
		fout.Decls = append(fout.Decls, &ast.EmbedDecl{Expr: x})
	}

	// A blank line sets the attributes apart from what follows.
	if attrsEnd > 0 && len(fout.Decls) > attrsEnd {
		ast.SetRelPos(fout.Decls[attrsEnd], token.NewSection)
	}

	return fout, attrsEnd
}

// packageName returns the name of the package that v is defined in, if any.
func packageName(v *adt.Vertex) string {
	for c := range v.LeafConjuncts() {
		if f, _ := c.Source().(*ast.File); f != nil && f.PackageName() != "" {
			return f.PackageName()
		}
	}
	return ""
}

// mergeDocs merges multiple doc comments into one single doc comment.
// The comments must belong to the output, as they may be modified.
func mergeDocs(comments []*ast.CommentGroup) []*ast.CommentGroup {
	if len(comments) <= 1 || !hasDocComment(comments) {
		return comments
	}

	comments1 := make([]*ast.CommentGroup, 0, len(comments))
	comments1 = append(comments1, nil)
	var docComment *ast.CommentGroup
	for _, c := range comments {
		switch {
		case !c.Doc:
			comments1 = append(comments1, c)
		case docComment == nil:
			docComment = c
		default:
			docComment.List = append(docComment.List, &ast.Comment{Text: "//"})
			docComment.List = append(docComment.List, c.List...)
		}
	}
	comments1[0] = docComment
	return comments1
}

func hasDocComment(comments []*ast.CommentGroup) bool {
	for _, c := range comments {
		if c.Doc {
			return true
		}
	}
	return false
}

// Vertex exports evaluated values (data mode).
// It resolves incomplete references that point outside the current context.
func (p *Profile) Vertex(r adt.Runtime, pkgID string, n *adt.Vertex) (f *ast.File, err errors.Error) {
	e := newExporter(p, adt.NewContext(r, n), pkgID, n)
	defer adt.AddStats(e.ctx)
	e.initPivot(n)

	// Errors created while exporting report paths relative to n,
	// even when n is structure-shared.
	defer e.popArc(e.pushArc(n))
	v := e.value(n, n.Conjuncts...)
	return e.finalize(n, v)
}

// Value exports evaluated values (data mode).
// It does not resolve references that point outside the given Value.
func Value(ctx *adt.OpContext, pkgID string, n adt.Value) (ast.Expr, errors.Error) {
	return Simplified.Value(ctx, pkgID, n)
}

// Value exports evaluated values (data mode).
// It does not resolve references that point outside the given Value.
// Unlike [Profile.Def] and [Profile.Vertex], it exports
// within ctx, whose stats remain the caller's to add to the totals.
func (p *Profile) Value(ctx *adt.OpContext, pkgID string, n adt.Value) (ast.Expr, errors.Error) {
	e := newExporter(p, ctx, pkgID, n)
	// An expression keeps the attributes it declares, and the discarded file
	// gets none: finalize edits v in place via the shared StructLit Elts, and
	// would set its first element apart from them.
	e.fileExperiments, e.ownExperiments = nil, nil
	v := e.value(n)
	if vx, ok := n.(*adt.Vertex); ok {
		if _, err := e.finalize(vx, v); err != nil {
			return v, errors.Append(e.errs, err)
		}
	}
	return v, e.errs
}

type exporter struct {
	cfg  *Profile // Make value todo
	errs errors.Error

	ctx *adt.OpContext

	index adt.StringIndexer

	// isInjectionKind reports whether an attribute name is a registered
	// injection kind, such as "embed"; see [exporter.exportAttrs].
	isInjectionKind func(name string) bool

	// For resolving references.
	stack []*frame

	inDefinition int // for close() wrapping.
	inExpression int // for inlining decisions.

	// hidden label handling
	pkgID string
	// pkgHash is used when mangling hidden identifiers of packages that are
	// inlined.
	pkgHash map[string]string

	// If a used feature maps to an expression, it means it is assigned to a
	// unique let expression.
	usedFeature map[adt.Feature]adt.Expr
	// names picks the names which [exporter.uniqueFeature] adds to
	// [exporter.usedFeature].
	names      astinternal.UniqueNamer
	labelAlias map[adt.Expr]adt.Feature
	// valueAlias maps a source value alias to the name it is bound to in the
	// output, where a let clause naming "self" takes its place.
	valueAlias map[*ast.Alias]string
	// experiments are those of cfg.TargetLanguageVersion plus any of
	// [carriedExperiments], resolved once in [newExporter] as they are fixed
	// for the exporter's lifetime, along with the error from resolving them
	// and the one decision taken from them.
	experiments    *cueexperiment.File
	experimentsErr error
	postfixAliases bool
	// fileExperiments and ownExperiments are the results of
	// [carriedExperiments], for [exporter.toFile] to write.
	fileExperiments []string
	ownExperiments  []*ast.Attribute

	// envFrame maps each environment created by the exporter for a struct
	// literal to the frame exporting it, so that a reference can be linked
	// to the field it refers to; see [exporter.fieldsOf].
	envFrame map[*adt.Environment]*frame

	pivotter *pivotter
}

// fieldsOf returns the fields of the frame exporting the struct literal which
// is upCount environments up from env, or nil if the exporter did not create
// that environment, as for the conjuncts of a vertex exported from its arcs.
func (e *exporter) fieldsOf(env *adt.Environment, upCount int32) map[adt.Feature]entry {
	for ; upCount > 0 && env != nil; upCount-- {
		env = env.Up
	}
	if f := e.envFrame[env]; f != nil {
		return f.fields
	}
	return nil
}

// newEnv returns an environment for a struct literal or comprehension clause
// exported in the top frame, and records it for [exporter.fieldsOf].
//
// TODO: ensure e.node() is set in more cases. Right now it is not always set
// in mergeValues, even in cases where it could be. Better to be conservative
// for now, though.
func (e *exporter) newEnv(env *adt.Environment) *adt.Environment {
	env = &adt.Environment{Up: env, Vertex: e.node()}
	e.envFrame[env] = e.top()
	return env
}

// newExporter creates and initializes an exporter.
func newExporter(p *Profile, ctx *adt.OpContext, pkgID string, v adt.Value) *exporter {
	n, _ := v.(*adt.Vertex)
	// The experiments of the target language version decide which spellings
	// the output may use; aliasv2 is the one that enables postfix aliases.
	// finalize records them on the file it builds, so resolve them once here.
	// Experiments carried into the output enable their syntax there too.
	// One invalid at the target language version is left out, so that the
	// others still apply; its attribute is copied regardless, and the output
	// reports it just like the source would at that version.
	carried, own := carriedExperiments(p, n)
	valid := slices.DeleteFunc(slices.Clone(carried), func(exp string) bool {
		_, err := cueexperiment.NewFile(p.TargetLanguageVersion, exp)
		return err != nil
	})
	exp, err := cueexperiment.NewFile(p.TargetLanguageVersion, valid...)
	e := &exporter{
		cfg:   p,
		ctx:   ctx,
		index: ctx.Runtime,
		pkgID: pkgID,

		experiments:     exp,
		experimentsErr:  err,
		postfixAliases:  exp != nil && exp.AliasV2,
		fileExperiments: carried,
		ownExperiments:  own,
		envFrame:        map[*adt.Environment]*frame{},
	}

	if r, ok := ctx.Runtime.(interface{ IsInjectionKind(string) bool }); ok {
		e.isInjectionKind = r.IsInjectionKind
	}

	e.markUsedFeatures(v)

	return e
}

// carriedExperiments returns the sorted, deduplicated experiments enabled by
// the files of the root of n, which an export of n carries into its output.
// own holds the @experiment attributes which n declares itself: those leading
// a file of the root without a preamble; see [ast.File.Preamble].
func carriedExperiments(p *Profile, n *adt.Vertex) (experiments []string, own []*ast.Attribute) {
	if !p.ShowAttributes || n == nil {
		return nil, nil
	}
	root := n
	for root.Parent != nil {
		root = root.Parent
	}
	for c := range root.LeafConjuncts() {
		f, _ := c.Source().(*ast.File)
		if f == nil {
			continue
		}
		exp := f.Experiment()
		experiments = append(experiments, exp.Experiments()...)
		if n != root || len(f.Preamble()) > 0 {
			continue
		}
	leading:
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.CommentGroup:
			case *ast.Attribute:
				if d.Name() == "experiment" {
					own = append(own, d)
				}
			default:
				break leading
			}
		}
	}
	slices.Sort(experiments)
	return slices.Compact(experiments), own
}

// initPivot initializes the pivotter to allow aligning a configuration around
// a new root, if needed.
func (e *exporter) initPivot(n *adt.Vertex) {
	switch {
	case e.cfg.SelfContained, e.cfg.InlineImports:
		// Explicitly enabled.
	case n.Parent == nil, e.cfg.Fragment, e.cfg.ExpandReferences:
		return
	}
	e.initPivotter(n)
}

// finalize finalizes the result of an export. It is only needed for use cases
// that require conversion to a File, Sanitization, and self containment.
func (e *exporter) finalize(n *adt.Vertex, v ast.Expr) (f *ast.File, err errors.Error) {
	f, numExps := e.toFile(n, v)
	exps := slices.Clone(f.Decls[:numExps])

	// The file is built rather than parsed, so nothing in it records which
	// language version it is written for. Say so, both for the passes below
	// and for whoever receives the file.
	if e.experimentsErr != nil {
		return f, errors.Append(e.errs,
			errors.Promote(e.experimentsErr, "export"))
	}
	f.SetExperiments(e.experiments)

	e.completePivot(f)

	if err := astutil.SanitizeFiles([]*ast.File{f}); err != nil {
		err := errors.Promote(err, "export")
		return f, errors.Append(e.errs, err)
	}

	if len(exps) > 0 && f.PackageName() == "" {
		// Only the attributes at the very top of a file without a package
		// clause, before any let clause or import, enable experiments.
		rest := slices.DeleteFunc(slices.Clone(f.Decls), func(d ast.Decl) bool {
			return slices.Contains(exps, d)
		})
		f.Decls = append(exps, rest...)
	}

	return f, nil
}

// markUsedFeatures walks x to record features in usedFeature,
// so that uniqueFeature can avoid generating colliding names.
// It may be called multiple times to accumulate features from different expressions.
func (e *exporter) markUsedFeatures(x adt.Expr) {
	if e.usedFeature == nil {
		e.usedFeature = make(map[adt.Feature]adt.Expr)
	}
	w := &walk.Visitor{}
	w.Before = func(n adt.Node) bool {
		switch x := n.(type) {
		case *adt.Vertex:
			if !x.IsData() {
				for c := range x.LeafConjuncts() {
					w.Elem(c.Elem())
				}
			}

		case *adt.DynamicReference:
			if e.labelAlias == nil {
				e.labelAlias = make(map[adt.Expr]adt.Feature)
			}
			// TODO: add preferred label.
			e.labelAlias[x.Label] = adt.InvalidLabel

		case *adt.LabelReference:
		}
		return true
	}

	w.Feature = func(f adt.Feature, src adt.Node) {
		_, ok := e.usedFeature[f]

		switch x := src.(type) {
		case *adt.LetReference:
			if !ok {
				e.usedFeature[f] = x.X
			}

		case *adt.SelectorExpr:
			// A selected name is looked up in the value it selects from,
			// never in scope, so no name bound in scope can capture it.

		default:
			e.usedFeature[f] = nil
		}
	}

	w.Elem(x)
}

// isNonBlank reports whether ident binds a name that can be referenced.
// Either half of an [ast.PostfixAlias] may be absent or blank.
func isNonBlank(ident *ast.Ident) bool {
	return ident != nil && ident.Name != "_"
}

// setValueAlias binds name to f's own value, unless f already binds it to one.
// The label alias, if any, is left alone.
func (e *exporter) setValueAlias(f *ast.Field, name string) {
	if _, ok := valueAliasName(f); ok {
		return
	}
	if e.postfixAliases {
		if f.Alias == nil {
			f.Alias = &ast.PostfixAlias{}
		}
		f.Alias.Field = ast.NewIdent(name)
		return
	}
	label := f.Label.(ast.Expr)
	f.Label = &ast.Alias{Ident: ast.NewIdent(name), Expr: label}
	// Move formatting and comments from the label to the alias.
	ast.SetComments(f.Label, ast.Comments(label))
	ast.SetComments(label, nil)
	// TODO: move position information.
}

// setLabelAlias binds name to f's concrete label, unless f already binds it to
// one. f must be a pattern constraint, as only those bind a label.
func (e *exporter) setLabelAlias(f *ast.Field, name string) {
	if _, ok := labelAliasName(f); ok {
		return
	}
	list, ok := f.Label.(*ast.ListLit)
	if !ok || len(list.Elts) != 1 {
		panic("label alias on a field that is not a pattern constraint")
	}
	if !e.postfixAliases {
		list.Elts[0] = &ast.Alias{Ident: ast.NewIdent(name), Expr: list.Elts[0]}
		return
	}
	if f.Alias == nil {
		f.Alias = &ast.PostfixAlias{}
	}
	f.Alias.Label = ast.NewIdent(name)
	// Only the dual form binds a label, so force it with a blank field alias.
	if f.Alias.Field == nil {
		f.Alias.Field = ast.NewIdent("_")
	}
}

// labelAliasName reports the name that f binds to its matched label, if any.
// It reads both the postfix form (a~(_,X)) and the prefix form ([X=a]), as
// either may be what the source or the exporter itself used.
func labelAliasName(f *ast.Field) (name string, ok bool) {
	if a := f.Alias; a != nil && isNonBlank(a.Label) {
		return a.Label.Name, true
	}
	if list, ok := f.Label.(*ast.ListLit); ok && len(list.Elts) == 1 {
		if a, ok := list.Elts[0].(*ast.Alias); ok {
			return a.Ident.Name, true
		}
	}
	return "", false
}

// valueAliasName reports the name that f binds to its own value, if any. It
// reads both the postfix form (a~X) and the prefix form (X=a), as either may
// be what the source or the exporter itself used.
func valueAliasName(f *ast.Field) (name string, ok bool) {
	if f == nil {
		return "", false
	}
	if a := f.Alias; a != nil && isNonBlank(a.Field) {
		return a.Field.Name, true
	}
	if a, ok := f.Label.(*ast.Alias); ok {
		return a.Ident.Name, true
	}
	return "", false
}

// aliasedLabel reports the label f gives its field, looking through a prefix
// alias, which wraps the label rather than sitting beside it.
func aliasedLabel(f *ast.Field) ast.Label {
	if a, ok := f.Label.(*ast.Alias); ok {
		label, _ := a.Expr.(ast.Label)
		return label
	}
	return f.Label
}

func (e *exporter) getFieldAlias(f *ast.Field, name string) string {
	if name, ok := valueAliasName(f); ok {
		return name
	}
	name = e.uniqueAlias(name)
	e.setValueAlias(f, name)
	return name
}

// bindValueAlias returns value with name bound to it. The postfix syntax has
// no value alias, so a let clause naming the predeclared "self" stands in for
// it, wrapping value in a struct literal when it cannot hold one itself.
func (e *exporter) bindValueAlias(name string, value ast.Expr) ast.Expr {
	if !e.postfixAliases {
		return &ast.Alias{Ident: ast.NewIdent(name), Expr: value}
	}
	s, _, _ := internal.BindSelfAlias(ast.NewIdent(name), value)
	return s
}

// markLets marks the lets and field aliases of struct literals which are
// merged into scope. Any other struct literal, such as a list element or
// a call argument, is exported with its own scope.
func (e *exporter) markLets(n ast.Node) {
	switch x := n.(type) {
	case *ast.StructLit:
		e.markLetDecls(x.Elts, false)
	case *ast.File:
		e.markLetDecls(x.Decls, true)
	case *ast.ParenExpr:
		e.markLets(x.X)
	case *ast.BinaryExpr:
		if x.Op == token.AND {
			e.markLets(x.X)
			e.markLets(x.Y)
		}
	}
}

// markLetDecls marks the lets and field aliases of decls, which are those at
// the top level of a file if topLevel is set, or those of a struct literal.
func (e *exporter) markLetDecls(decls []ast.Decl, topLevel bool) {
	for _, d := range decls {
		switch x := d.(type) {
		case *ast.Field:
			e.prepareAliasedField(x, topLevel)
		case *ast.LetClause:
			e.markLetAlias(x)
		case *ast.EmbedDecl:
			e.markLets(x.Expr)
		}
	}
}

// prepareAliasField creates an aliased ast.Field. It is done so before
// recursively processing any of the fields so that a processed field that
// occurs earlier in a struct can already refer to it.
//
// It is assumed that the same alias names can be used. We rely on Sanitize
// to do any renaming of aliases in case of shadowing, except where files are
// merged into one scope; see [exporter.fileAliasName].
func (e *exporter) prepareAliasedField(f *ast.Field, topLevel bool) {
	top := e.top()
	if _, ok := top.fieldAlias[f]; ok {
		return
	}

	name, ok := valueAliasName(f)
	if !ok {
		return // not aliased
	}
	// Only the aliases of fields with a fixed label are referenced via
	// fieldAlias; the others are named as they are referenced.
	label := aliasedLabel(f)
	switch label.(type) {
	case *ast.Ident, *ast.BasicLit:
	default:
		return
	}
	name = e.fileAliasName(topLevel, name)
	// Copy the label, as it belongs to the source.
	field := &ast.Field{Label: ast.Clone(label)}
	e.setValueAlias(field, name)

	if top.fieldAlias == nil {
		top.fieldAlias = make(map[*ast.Field]*ast.Field)
	}

	top.fieldAlias[f] = field
}

// lookupFieldAlias returns the aliased field prepared for the source field f
// by the innermost struct being exported that declares it, and the scope of
// that struct. It returns a nil field if there is none.
func (e *exporter) lookupFieldAlias(f *ast.Field) (field *ast.Field, scope *ast.StructLit) {
	for i := len(e.stack) - 1; i >= 0; i-- {
		if field, ok := e.stack[i].fieldAlias[f]; ok {
			return field, e.stack[i].scope
		}
	}
	return nil, nil
}

// mergesFiles reports whether a, the conjuncts of a struct, holds more than
// one file.
func mergesFiles(a []conjunct) bool {
	n := 0
	for _, c := range a {
		if _, ok := c.c.Expr().Source().(*ast.File); ok {
			n++
		}
	}
	return n > 1
}

// fileAliasName returns the name to give an alias named name, which is at
// the top level of a file if topLevel is set, or nested in one.
//
// An alias may not be named like a field, or any other declaration, in any
// enclosing scope. Once files are merged into one scope, an alias at the top
// level of a file is also in scope for the other files, so it is given a name
// which is not used anywhere. A nested alias is renamed if it is named like a
// field at the top level of the files.
func (e *exporter) fileAliasName(topLevel bool, name string) string {
	var merged *adt.Vertex
	for i := len(e.stack) - 1; i >= 0; i-- {
		if f := e.stack[i]; f.mergesFiles {
			merged = f.node
			break
		}
	}
	if merged == nil || !topLevel && merged.Lookup(e.identFeature(name)) == nil {
		return name
	}
	return e.uniqueAlias(name)
}

func (e *exporter) getFixedField(f *adt.Field) *ast.Field {
	if f.Src != nil {
		if field, _ := e.lookupFieldAlias(f.Src); field != nil {
			return field
		}
	}
	return &ast.Field{
		Label: e.stringLabel(f.Label),
	}
}

// markLetAlias inserts an uninitialized let clause into the current scope.
// It gets initialized upon first usage.
func (e *exporter) markLetAlias(x *ast.LetClause) {
	top := e.top()
	if _, ok := top.letAlias[x]; ok {
		return
	}
	// The created let clause is initialized upon first usage, and removed
	// later if never referenced.
	let := &ast.LetClause{}

	if top.letAlias == nil {
		top.letAlias = make(map[*ast.LetClause]*ast.LetClause)
	}
	top.letAlias[x] = let

	top.scope.Elts = append(top.scope.Elts, let)
}

// filterUnusedLets drops the unused let clauses in s, and reports whether
// any remain. In value mode, lets are only used if there wasn't an error.
func filterUnusedLets(s *ast.StructLit) (hasLets bool) {
	s.Elts = slices.DeleteFunc(s.Elts, func(d ast.Decl) bool {
		let, ok := d.(*ast.LetClause)
		if ok && let.Expr != nil {
			hasLets = true
		}
		return ok && let.Expr == nil
	})
	return hasLets
}

// lookupLetAlias returns the let clause added for the source let clause x by
// the innermost struct being exported that declares it, and the index of its
// frame. A let clause is only in scope while exporting such a struct: the same
// source clause is not declared where the struct is reached through a
// reference, for instance.
func (e *exporter) lookupLetAlias(x *ast.LetClause) (*ast.LetClause, int) {
	for i := len(e.stack) - 1; i >= 0; i-- {
		if let, ok := e.stack[i].letAlias[x]; ok {
			return let, i
		}
	}
	return nil, -1
}

// resolveLet actually parses the let expression.
// If there was no recorded let expression, it expands the expression in place.
func (e *exporter) resolveLet(env *adt.Environment, x *adt.LetReference) ast.Expr {
	letClause, _ := x.Src.Node.(*ast.LetClause)
	let, depth := e.lookupLetAlias(letClause)

	switch {
	case let == nil:
		ref, _ := e.ctx.Lookup(env, x)
		c, n := ref.SingleConjunct()
		if n == 0 {
			// This can happen if x.X does not resolve to a valid value, or if
			// a let bound to self resolves to a placeholder vertex, as used by
			// dependency analysis for struct literals. At this point we will
			// not get a valid configuration.

			// TODO: get rid of the use of x.X.
			// str := x.Label.IdentString(e.ctx)
			// ident := ast.NewIdent(str)
			// return ident

			return e.expr(env, x.X)
		}
		if x.ValueBinding() != nil {
			// The vertex it denotes may have many conjuncts.
			return e.expr(nil, ref)
		}
		return e.expr(c.EnvExpr())

	case let.Expr == nil:
		label := e.uniqueLetIdent(x.Label, x.X)

		let.Ident = e.ident(label)

		// The let clause is exported where it is first referenced, but its
		// expression must be exported in the scope declaring it.
		for range x.UpCount {
			env = env.Up
		}
		saved := e.stack
		e.stack = slices.Clip(e.stack[:depth+1])
		let.Expr = e.expr(env, x.X)
		e.stack = saved
	}

	ident := ast.NewIdent(let.Ident.Name)
	ident.Node = let
	// TODO: set scope?
	return ident
}

func (e *exporter) uniqueLetIdent(f adt.Feature, x adt.Expr) adt.Feature {
	if e.usedFeature[f] == x {
		return f
	}

	f, _ = e.uniqueFeature(f.IdentString(e.ctx))
	e.usedFeature[f] = x
	return f
}

func (e *exporter) uniqueAlias(name string) string {
	_, name = e.uniqueFeature(name)
	return name
}

// identFeature returns the feature of an identifier named s, which, if hidden,
// belongs to the package being exported.
func (e *exporter) identFeature(s string) adt.Feature {
	return adt.MakeIdentLabel(e.ctx, s, cmp.Or(e.pkgID, "_"))
}

// uniqueFeature returns the first name from [astinternal.UniqueNamer.Name]
// which is not in [exporter.usedFeature], with its feature, and marks it as
// used.
func (e *exporter) uniqueFeature(base string) (f adt.Feature, name string) {
	name = e.names.Name(base, func(name string) bool {
		f = e.identFeature(name)
		_, ok := e.usedFeature[f]
		return ok
	})
	e.usedFeature[f] = nil
	return f, name
}

type frame struct {
	node *adt.Vertex

	scope *ast.StructLit

	docSources []adt.Conjunct

	// For resolving pattern constraints  fields labels
	field     *ast.Field
	labelExpr ast.Expr

	dynamicFields []*entry

	// for off-by-one handling
	upCount int32

	// labeled fields, shared with the enclosing frame if spliced
	fields map[adt.Feature]entry

	// letAlias maps the source let clauses declared in this scope to the
	// ones in the output.
	letAlias map[*ast.LetClause]*ast.LetClause

	// fieldAlias maps the source fields with an alias declared in this scope
	// to the ones in the output.
	fieldAlias map[*ast.Field]*ast.Field

	// spliced reports whether the declarations of this frame are spliced into
	// the struct of the enclosing frame, rather than embedded in it.
	spliced bool

	// mergesFiles reports whether more than one file is merged into the
	// scope of this frame.
	mergesFiles bool
}

// entry records a field or clause variable declared in the output of a frame,
// and the references to it there, which are linked to it as the frame is
// popped for [astutil.Sanitize] to see which ones are shadowed.
type entry struct {
	alias string
	field *ast.Field
	// ident declares a clause variable, when field is nil.
	ident      *ast.Ident
	references []*ast.Ident
}

// addField records f as declaring label in the top frame.
func (e *exporter) addField(label adt.Feature, f *ast.Field) {
	frame := e.top()
	entry := frame.fields[label]
	entry.field = f
	frame.fields[label] = entry
}

func (e *exporter) addEmbed(x ast.Expr) {
	frame := e.top()
	frame.scope.Elts = append(frame.scope.Elts, x)
}

func (e *exporter) pushFrame(src *adt.Vertex, conjuncts []adt.Conjunct) (s *ast.StructLit, saved []*frame) {
	saved = e.stack
	s = &ast.StructLit{}
	f := &frame{
		node:       src,
		scope:      s,
		fields:     map[adt.Feature]entry{},
		docSources: conjuncts,
	}
	e.stack = append(e.stack, f)
	return s, saved
}

func (e *exporter) popFrame(saved []*frame) {
	top := e.top()

	// The fields of a spliced frame are linked by the enclosing frame.
	if top.spliced {
		e.stack = saved
		return
	}
	for _, f := range top.fields {
		var node ast.Node
		switch {
		case f.field == nil && f.ident == nil:
			continue
		case f.field == nil:
			node = f.ident
		case f.alias != "":
			e.setValueAlias(f.field, f.alias)
			node = f.field
		default:
			// Link past a value alias, as Resolve does.
			node = f.field.Value
			if a, ok := node.(*ast.Alias); ok {
				node = a.Expr
			}
		}
		for _, r := range f.references {
			r.Node = node
		}
	}

	e.stack = saved
}

func (e *exporter) top() *frame {
	return e.stack[len(e.stack)-1]
}

func (e *exporter) node() *adt.Vertex {
	if len(e.stack) == 0 {
		return empty
	}
	n := e.stack[len(e.stack)-1].node
	if n == nil {
		return empty
	}
	return n
}

// frame returns the frame at the given upCount. If needField is true,
// it skips frames that don't have field set, to resolve LabelReferences
// past intermediate frames created by nested field processing.
func (e *exporter) frame(upCount int32, needField bool) *frame {
	for i := len(e.stack) - 1; i >= 0; i-- {
		f := e.stack[i]
		if upCount <= (f.upCount-1) && (!needField || f.field != nil) {
			return f
		}
		upCount -= f.upCount
	}
	if debug {
		// This may be valid when exporting incomplete references. These are
		// not yet handled though, so find a way to catch them when debugging
		// printing of values that are supposed to be complete.
		panic("unreachable reference")
	}

	return &frame{}
}

func (e *exporter) setDocs(x adt.Node) {
	e.top().docSources = []adt.Conjunct{adt.MakeRootConjunct(nil, x)}
}
