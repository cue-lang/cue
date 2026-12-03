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

package compile

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/mod/semver"
)

// A Scope represents a nested scope of Vertices.
type Scope interface {
	Parent() Scope
	Vertex() *adt.Vertex
}

// Config configures a compilation.
type Config struct {
	// Scope specifies a node in which to look up unresolved references. This
	// is useful for evaluating expressions within an already evaluated
	// configuration.
	Scope Scope

	// Imports allows unresolved identifiers to resolve to imports.
	//
	// Under normal circumstances, identifiers bind to import specifications,
	// which get resolved to an ImportReference. Use this option to
	// automatically resolve identifiers to imports.
	Imports func(x *ast.Ident) string

	// pkgPath is used to qualify the scope of hidden fields. The default
	// scope is "_".
	pkgPath string
}

// Files is a convenience method that wraps [Instance].
func Files(cfg *Config, r adt.Runtime, pkgID string, files ...*ast.File) (*adt.Vertex, errors.Error) {
	return Instance(cfg, r, &build.Instance{
		ImportPath: pkgID,
		Files:      files,
	})
}

// Instance compiles the given instance.
//
// Files may return a completed parse even if it has errors.
func Instance(cfg *Config, r adt.Runtime, inst *build.Instance) (*adt.Vertex, errors.Error) {
	c := newCompiler(cfg, inst, r)

	v := c.compileFiles(inst.Files) // TODO use inst.BuildFiles?

	if c.errs != nil {
		return v, c.errs
	}
	return v, nil
}

// Expr compiles the given expression into a conjunct. The pkgID must be a
// unique identifier for a package in a module, for instance as obtained from
// build.Instance.ID.
func Expr(cfg *Config, r adt.Runtime, pkgPath string, x ast.Expr) (adt.Conjunct, errors.Error) {
	// An expression has no instance, and so no imports to look up.
	c := newCompiler(cfg, nil, r)
	c.Config.pkgPath = cmp.Or(pkgPath, "_") // as [build.Instance.ID]

	v := c.compileExpr(x)

	if c.errs != nil {
		return v, c.errs
	}
	return v, nil
}

func newCompiler(cfg *Config, inst *build.Instance, r adt.Runtime) *compiler {
	c := &compiler{
		inst:  inst,
		index: r,
	}
	if cfg != nil {
		c.Config = *cfg
	}
	if inst != nil {
		c.Config.pkgPath = inst.ID()
	}
	return c
}

type compiler struct {
	Config

	// inst holds the build instance being compiled, used to resolve
	// imports to instances. It is nil when compiling a lone expression.
	inst *build.Instance

	upCountOffset int32 // 1 for files; 0 for expressions

	index adt.StringIndexer

	experiments cueexperiment.File

	stack []frame

	// refersToForVariable tracks whether an expression refers to a key or
	// value produced by a for comprehension embedded within a struct.
	// An Environment associated with such a comprehension value is collapsed
	// onto the destination.
	// Tracking this is necessary for let fields, which should not be unified
	// into the destination when referring to such values.
	// See https://cuelang.org/issue/2218.
	// TODO(perf): use this to compute when a field can be structure shared
	// across different iterations of the same field.
	refersToForVariable bool

	// inTryContext tracks the nesting depth of try clauses. The ? marker on
	// references is only valid when inTryContext > 0. In the future, this may
	// also be set by other comprehension-like constructs.
	inTryContext int

	// callee is the identifier being compiled as the function of a call,
	// if any; see [compiler.usePredeclared].
	callee *ast.Ident

	fileScope map[adt.Feature]bool

	num literal.NumInfo

	errs errors.Error
}

func (c *compiler) errf(n ast.Node, format string, args ...interface{}) *adt.Bottom {
	err := &compilerError{
		n:       n,
		path:    c.path(),
		Message: errors.NewMessagef(format, args...),
	}
	c.errs = errors.Append(c.errs, err)
	return &adt.Bottom{Err: err}
}

func (c *compiler) path() []string {
	a := []string{}
	for _, f := range c.stack {
		if f.label != nil {
			a = append(a, f.label.labelString())
		}
	}
	return a
}

type frame struct {
	label labeler  // path name leading to this frame.
	scope ast.Node // *ast.File or *ast.Struct
	field ast.Decl
	// scope   map[ast.Node]bool
	upCount int32 // 1 for field, 0 for embedding.

	// isComprehensionVar indicates that this scope refers to a for clause
	// that is part of a comprehension embedded in a struct.
	isComprehensionVar bool

	// forClause is the clause of a for scope, to record whether its key is used.
	forClause *adt.ForClause

	aliases map[string]aliasEntry
}

type aliasEntry struct {
	label   labeler
	srcExpr ast.Expr
	expr    adt.Expr
	source  ast.Node
	feature adt.Feature // For let declarations
	used    bool
}

func (c *compiler) insertAlias(id *ast.Ident, a aliasEntry) *adt.Bottom {
	k := len(c.stack) - 1
	m := c.stack[k].aliases
	if m == nil {
		m = map[string]aliasEntry{}
		c.stack[k].aliases = m
	}

	if id == nil || !ast.IsValidIdent(id.Name) {
		return c.errf(a.source, "invalid identifier name")
	}

	if e, ok := m[id.Name]; ok {
		return c.errf(a.source,
			"alias %q already declared; previous declaration at %s",
			id.Name, e.source.Pos())
	}
	if id.Name == "_" {
		return c.errf(id, "cannot use _ as alias or let clause")
	}

	m[id.Name] = a
	return nil
}

func (c *compiler) updateAlias(id *ast.Ident, expr adt.Expr) {
	k := len(c.stack) - 1
	m := c.stack[k].aliases

	x := m[id.Name]
	x.expr = expr
	x.label = nil
	x.srcExpr = nil
	m[id.Name] = x
}

// lookupAlias looks up an alias with the given name at the k'th stack position.
func (c *compiler) lookupAlias(k int, id *ast.Ident) aliasEntry {
	m := c.stack[k].aliases
	name := id.Name
	entry, ok := m[name]

	if !ok {
		err := c.errf(id,
			"could not find let or alias associated with identifier %q", name)
		return aliasEntry{expr: err}
	}

	switch {
	case entry.label != nil:
		// TODO: allow cyclic references in let expressions once these can be
		// encoded as a ValueReference.
		if entry.srcExpr == nil {
			entry.expr = c.errf(id, "cyclic references in let clause or alias")
			break
		}

		src := entry.srcExpr
		entry.srcExpr = nil // mark to allow detecting cycles
		m[name] = entry

		entry.expr = c.labeledExprAt(k, nil, entry.label, src)
		entry.label = nil
	}

	entry.used = true
	m[name] = entry
	return entry
}

func (c *compiler) pushScope(n labeler, upCount int32, id ast.Node) *frame {
	c.stack = append(c.stack, frame{
		label:   n,
		scope:   id,
		upCount: upCount,
	})
	return &c.stack[len(c.stack)-1]
}

func (c *compiler) popScope() {
	k := len(c.stack) - 1
	f := c.stack[k]
	var unused []string
	for name, v := range f.aliases {
		if !v.used {
			unused = append(unused, name)
		}
	}
	// Report the errors in source order rather than map order.
	slices.SortFunc(unused, func(a, b string) int {
		return cmp.Or(
			f.aliases[a].source.Pos().Compare(f.aliases[b].source.Pos()),
			cmp.Compare(a, b),
		)
	})
	for _, name := range unused {
		c.errf(f.aliases[name].source, "unreferenced alias or let clause %s", name)
	}
	c.stack = c.stack[:k]
}

func (c *compiler) compileFiles(a []*ast.File) *adt.Vertex { // Or value?
	c.fileScope = map[adt.Feature]bool{}
	c.upCountOffset = 1

	// TODO(resolve): this is also done in the runtime package, do we need both?

	// Populate file scope to handle unresolved references.
	// Excluded from cross-file resolution are:
	// - import specs
	// - aliases
	// - let declarations
	// - anything in an anonymous file
	//
	for _, f := range a {
		if f.PackageName() == "" {
			continue
		}

		for _, d := range f.Decls {
			if f, ok := d.(*ast.Field); ok {
				label := f.Label
				if a, ok := label.(*ast.Alias); ok {
					label, _ = a.Expr.(ast.Label)
				}
				if id, ok := label.(*ast.Ident); ok {
					c.fileScope[c.label(id)] = true
				}
			}
		}
	}

	// TODO: set doc.
	res := &adt.Vertex{}

	// env := &adt.Environment{Vertex: nil} // runtime: c.runtime

	env := &adt.Environment{}
	top := env

	for p := c.Config.Scope; p != nil; p = p.Parent() {
		top.Vertex = p.Vertex()
		top.Up = &adt.Environment{}
		top = top.Up
	}

	for _, file := range a {
		// Ask the file rather than its position: a file a generator
		// assembled carries experiments of its own, which the positions of
		// its declarations know nothing about.
		c.setExperiments(file.Experiment())

		c.pushScope(nil, 0, file) // File scope
		v := &adt.StructLit{Src: file}
		c.addDecls(v, file.Decls)
		res.InsertConjunct(adt.MakeRootConjunct(env, v))
		c.popScope()
	}

	return res
}

func (c *compiler) compileExpr(x ast.Expr) adt.Conjunct {
	// A standalone expression carries no experiments itself; its positions
	// report those of the source it was parsed from, if any.
	c.setExperiments(x.Pos().Experiment())

	expr := c.expr(x)

	env := &adt.Environment{}
	top := env

	for p := c.Config.Scope; p != nil; p = p.Parent() {
		top.Vertex = p.Vertex()
		top.Up = &adt.Environment{}
		top = top.Up
	}

	return adt.MakeRootConjunct(env, expr)
}

// setExperiments records the experiments to compile with, assuming the
// defaults of the current language version for source that carries none.
// This covers the compiler's gates only; evaluation-time gates that resolve
// experiments from positions on their own still see none for such source.
func (c *compiler) setExperiments(exp cueexperiment.File) {
	if exp.LanguageVersion() == "" {
		exp = cueexperiment.Default()
	}
	c.experiments = exp
}

// usePredeclared returns p, which the predeclared identifier n resolves to,
// for this use of n. A builtin is positioned at n, as it is otherwise shared
// between all uses and carries no source.
//
// A builtin which is called stays shared: nearly every use of a builtin is
// a call, which has the position of its function, and a clone per call
// would cost more memory than the call itself.
func (c *compiler) usePredeclared(n *ast.Ident, p adt.Expr) adt.Expr {
	p = c.verifyVersion(n, p)
	if b, ok := p.(*adt.Builtin); ok && n != c.callee {
		return b.WithSource(n)
	}
	return p
}

// verifyVersion checks whether n is a Builtin and then checks whether the
// Added version is compatible with the file version registered in c.
func (c *compiler) verifyVersion(src ast.Node, n adt.Expr) adt.Expr {
	var kind, name, added string
	switch x := n.(type) {
	default:
		return n

	case *adt.Builtin:
		if x.Added == "" {
			// No version check needed.
			return n
		}

		kind = "builtin"
		name = x.Name
		added = x.Added

	case *adt.ValueReference:
		// NOTE: this is always self or __self.
		kind = "predeclared identifier"
		name = x.Src.Name
		// Check if Self experiment is enabled
		if !c.experiments.AliasV2 {
			return c.errf(src, "%s %q requires language version v0.18.0 or @experiment(aliasv2)", kind, name)
		}
		x.Label = adt.MakeStringLabel(c.index, name)
		return n
	}

	v := c.experiments.LanguageVersion()
	if semver.Compare(added, v) <= 0 {
		// The feature is available in the file version.
		return n
	}

	// The feature is not available in the file version.
	// NonConcrete builtins are not allowed in older versions.
	return c.errf(src, "%s %q is not available in version %v; "+
		"it was added in version %q", kind, name, v, added)
}

// resolve assumes that all existing resolutions are legal. Validation should
// be done in a separate step if required.
//
// TODO: collect validation pass to verify that all resolutions are
// legal?
func (c *compiler) resolve(n *ast.Ident) adt.Expr {
	// X in import "path/X"
	// X in import X "path"
	if imp, ok := n.Node.(*ast.ImportSpec); ok {
		importPath := c.label(imp.Path)
		importPathStr := importPath.StringValue(c.index)
		var inst *build.Instance
		if c.inst != nil {
			inst = c.inst.LookupImport(importPathStr)
		}
		if inst == nil && !isStdlibPackage(importPathStr) {
			// It's an external package, which should be mentioned in [build.Instance.Imports].
			c.errf(n, "import %q not found", importPathStr)
		}
		return &adt.ImportReference{
			Src:        n,
			ImportPath: c.label(imp.Path),
			Instance:   inst,
			Label:      c.label(n),
		}
	}

	label := c.label(n)

	if label == adt.InvalidLabel { // `_`
		return &adt.Top{Src: n}
	}

	// Predeclared name references created via [ast.NewPredeclared].
	if n.IsPredeclared() {
		p := predeclared(n)
		if p == nil {
			p = c.experimentPredeclared(n)
		}
		if p == nil {
			return c.errf(n, "predeclared name %q not found", n.Name)
		}
		return c.usePredeclared(n, p)
	}

	// Unresolved field.
	if n.Node == nil {
		upCount := int32(0)
		for _, c := range c.stack {
			upCount += c.upCount
		}
		if c.fileScope[label] {
			return &adt.FieldReference{
				Src:     n,
				UpCount: upCount,
				Label:   label,
			}
		}
		upCount += c.upCountOffset
		for p := c.Scope; p != nil; p = p.Parent() {
			for _, a := range p.Vertex().Arcs {
				switch {
				case a.Label.IsLet() && a.Label.IdentString(c.index) == n.Name:
					label = a.Label
				case a.Label == label:
					return &adt.FieldReference{
						Src:     n,
						UpCount: upCount,
						Label:   label,
					}
				}
			}
			upCount++
		}

		if c.Config.Imports != nil {
			if pkgPath := c.Config.Imports(n); pkgPath != "" {
				// Note: Config.Imports is (currently) only used for stdlib
				// imports, so we can leave the Instance field nil.
				return &adt.ImportReference{
					Src:        n,
					ImportPath: adt.MakeStringLabel(c.index, pkgPath),
					Label:      c.label(n),
				}
			}
		}

		// Predeclared name references created without [ast.NewPredeclared].
		if p := predeclared(n); p != nil {
			return c.usePredeclared(n, p)
		}
		if p := c.experimentPredeclared(n); p != nil {
			return c.usePredeclared(n, p)
		}

		return c.errf(n, "reference %q not found", n.Name)
	}

	//   X in [X=x]: y  Scope: Field  Node: Expr (x)
	//   X in X=[x]: y  Scope: Field  Node: Field
	//   X in x: X=y    Scope: Field  Node: Alias
	if f, ok := n.Scope.(*ast.Field); ok {
		upCount := int32(0)

		k := len(c.stack) - 1
		for ; k >= 0; k-- {
			if c.stack[k].field == f {
				break
			}
			upCount += c.stack[k].upCount
		}

		label := &adt.LabelReference{
			Src:     n,
			UpCount: upCount,
		}

		switch x := n.Node.(type) {
		case *ast.Ident:
			// If the identifier refers to a label alias, we link to that.
			if f.Alias != nil && f.Alias.Label == x {
				switch lab := f.Label.(type) {
				case *ast.Ident:
					if internal.IsDefOrHidden(lab.Name) {
						return c.errf(x, "label alias cannot reference definition or hidden field")
					}
					return c.expr(ast.NewString(lab.Name))
				case *ast.BasicLit:
					return c.expr(lab)
				}
			}
		case *ast.Field:
			var ident *ast.Ident
			if alias, _ := x.Label.(*ast.Alias); alias != nil {
				if x.Alias != nil {
					return c.errf(x,
						"field has both label alias and postfix alias")
				}
				ident = alias.Ident
			} else if x.Alias != nil {
				ident = x.Alias.Field
			} else {
				return c.errf(x, "label reference has no alias")
			}

			_ = c.lookupAlias(k, ident) // mark as used
			// The expression of field Label is always done in the same
			// Environment as pointed to by the UpCount of the DynamicReference
			// and the evaluation of a DynamicReference assumes this.
			// We therefore set the UpCount of the LabelReference to 0.
			label.UpCount = 0
			return &adt.DynamicReference{
				Src:     n,
				UpCount: upCount,
				Label:   label,
			}

		case *ast.Alias:
			_ = c.lookupAlias(k, x.Ident) // mark as used
			return &adt.ValueReference{
				Src:     n,
				UpCount: upCount,
				Label:   c.label(x.Ident),
			}
		}
		return label
	}

	upCount := int32(0)

	k := len(c.stack) - 1
	for ; k >= 0; k-- {
		if f := c.stack[k]; f.scope == n.Scope {
			if f.isComprehensionVar {
				c.refersToForVariable = true
			}
			if fc := f.forClause; fc != nil && fc.Syntax.Key != nil && fc.Syntax.Key.Name == n.Name {
				fc.KeyUnused = false
			}
			break
		}
		upCount += c.stack[k].upCount
	}
	if k < 0 {
		// This is a programmatic error and should never happen if the users
		// just builds with the cue command or if astutil.Resolve is used
		// correctly.
		c.errf(n, "reference %q set to unknown node in AST; "+
			"this can result from incorrect API usage or a compiler bug",
			n.Name)
	}

	if n.Scope == nil {
		// Package.
		// Should have been handled above.
		return c.errf(n, "unresolved identifier %v", n.Name)
	}

	switch f := n.Node.(type) {
	// Local expressions
	case *ast.LetClause:
		entry := c.lookupAlias(k, n)
		if entry.expr == nil {
			panic("unreachable")
		}
		label = entry.feature

		// let x = y
		return &adt.LetReference{
			Src:     n,
			UpCount: upCount,
			Label:   label,
			X:       entry.expr, // TODO: remove usage
		}

	case *ast.FuncParam:
		return &adt.FieldReference{
			Src:     n,
			UpCount: upCount,
			Label:   c.funcParamLocal(f),
		}

	// Handle new-style postfix aliases: a~X or a~(K,V)
	case *ast.Field:
		var ident *ast.Ident
		lab := f.Label
		// Old-style label aliases: X=x: y, X=(x): y, X="\(x)":

		if a, ok := f.Label.(*ast.Alias); ok {
			ident = a.Ident
			if f.Alias != nil {
				return c.errf(f, "field has both label alias and postfix alias")
			}
			label, ok := a.Expr.(ast.Label)
			if !ok {
				return c.errf(a.Expr, "invalid label expression")
			}
			lab = label
		} else if f.Alias != nil {
			// Check if this identifier refers to the Field alias or Label alias
			// The Field alias (X or V) is the value reference
			// The Label alias (K) in dual form is a string reference
			if f.Alias.Field == nil {
				return c.errf(f, "postfix alias must have field component")
			}
			ident = f.Alias.Field
		} else {
			return c.errf(n, "illegal reference %s", n.Name)
		}

		aliasInfo := c.lookupAlias(k, ident) // marks alias as used.

		name, _, err := ast.LabelName(lab)
		switch {
		case errors.Is(err, ast.ErrIsExpression):
			if aliasInfo.expr == nil {
				// This can happen when we have a cyclic reference like (x)~x: 3
				// where the label expression references the alias being defined.
				return c.errf(n, "cyclic reference in field alias")
			}
			return &adt.DynamicReference{
				Src:     n,
				UpCount: upCount,
				Label:   aliasInfo.expr,
			}

		case err != nil:
			return c.errf(n, "invalid label: %v", err)

		case name != "":
			label = c.label(lab)

		default:
			return c.errf(n, "unsupported field alias %q", name)
		}
	}

	return &adt.FieldReference{
		Src:     n,
		UpCount: upCount,
		Label:   label,
	}
}

func (c *compiler) addDecls(st *adt.StructLit, a []ast.Decl) {
	for _, d := range a {
		c.markAlias(d)
	}
	for _, d := range a {
		c.addLetDecl(d)
	}
	for i, d := range a {
		if x := c.decl(d); x != nil {
			if st.Decls == nil {
				// The remaining declarations bound the final length.
				st.Decls = make([]adt.Decl, 0, len(a)-i)
			}
			st.Decls = append(st.Decls, x)
		}
	}
}

func isNonBlank(a *ast.Ident) bool {
	return a != nil && a.Name != "_"
}

func (c *compiler) markAlias(d ast.Decl) {
	switch x := d.(type) {
	case *ast.Field:
		lab := x.Label
		if a, ok := lab.(*ast.Alias); ok {
			if _, ok = a.Expr.(ast.Label); !ok {
				c.errf(a, "alias expression is not a valid label")
			}

			e := aliasEntry{source: a}

			c.insertAlias(a.Ident, e)
		}

		// Register postfix aliases for regular fields (not pattern constraints)
		// Pattern constraints register aliases in value scope only
		// Regular field: register in parent scope
		// Store the Field in the label so we can find it later
		// Skip _ (blank identifier)
		if a := x.Alias; a != nil && isNonBlank(a.Field) {
			c.insertAlias(a.Field, aliasEntry{source: a})
		}

	case *ast.LetClause:
		a := aliasEntry{
			label:   (*letScope)(x),
			srcExpr: x.Expr,
			source:  x,
			feature: adt.MakeLetLabel(c.index, x.Ident.Name),
		}
		c.insertAlias(x.Ident, a)

	case *ast.Alias:
		c.errf(x, "old-style alias no longer supported: use let clause; use cue fix to update.")
	}
}

func (c *compiler) decl(d ast.Decl) adt.Decl {
	switch x := d.(type) {
	case *ast.BadDecl:
		return c.errf(d, "")

	case *ast.Field:
		lab := x.Label
		if a, ok := lab.(*ast.Alias); ok {
			if lab, ok = a.Expr.(ast.Label); !ok {
				return c.errf(a, "alias expression is not a valid label")
			}
		}

		v := x.Value
		var value adt.Expr

		// Handle value aliases. Deprecated in new aliases.
		if a, ok := v.(*ast.Alias); ok {
			c.pushScope(nil, 0, a)
			c.insertAlias(a.Ident, aliasEntry{source: a})
			value = c.labeledExpr(x, (*fieldLabel)(x), a.Expr)
			c.popScope()
		} else {
			value = c.labeledExpr(x, (*fieldLabel)(x), v)
		}

		switch l := lab.(type) {
		case *ast.Ident, *ast.BasicLit:
			label := c.label(lab)

			if label == adt.InvalidLabel {
				return c.errf(x, "cannot use _ as label")
			}

			return &adt.Field{
				Src:     x,
				Label:   label,
				ArcType: adt.ConstraintFromToken(x.Constraint),
				Value:   value,
			}

		case *ast.ListLit:
			if len(l.Elts) != 1 {
				// error
				return c.errf(x, "list label must have one element")
			}
			var label adt.Feature
			elem := l.Elts[0]
			// TODO: record alias for error handling? In principle it is okay
			// to have duplicates, but we do want it to be used.
			if a, ok := elem.(*ast.Alias); ok {
				label = c.label(a.Ident)
				elem = a.Expr
			}

			// For postfix aliases, use the Field identifier (X or V)
			// For dual form ~(K,V), we use V as the primary label
			if a := x.Alias; a != nil && isNonBlank(a.Label) {
				label = c.label(a.Label)
			}

			return &adt.BulkOptionalField{
				Src:    x,
				Filter: c.expr(elem),
				Value:  value,
				Label:  label,
			}

		case *ast.ParenExpr:
			return &adt.DynamicField{
				Src:     x,
				Key:     c.expr(l),
				ArcType: adt.ConstraintFromToken(x.Constraint),
				Value:   value,
			}

		case *ast.Interpolation:
			return &adt.DynamicField{
				Src:     x,
				Key:     c.expr(l),
				ArcType: adt.ConstraintFromToken(x.Constraint),
				Value:   value,
			}
		}

	case *ast.LetClause:
		m := c.stack[len(c.stack)-1].aliases
		entry := m[x.Ident.Name]

		// A reference to the let should, in principle, be interpreted as a
		// value reference, not field reference:
		// - this is syntactically consistent for the use of =
		// - this is semantically the only valid interpretation
		// In practice this amounts to the same thing, as let expressions cannot
		// be addressed from outside their scope. But it will matter once
		// expressions may refer to a let from within the let.

		savedUses := c.refersToForVariable
		c.refersToForVariable = false
		value := c.labeledExpr(x, (*letScope)(x), x.Expr)
		refsCompVar := c.refersToForVariable
		c.refersToForVariable = savedUses || refsCompVar

		return &adt.LetField{
			Src:     x,
			Label:   entry.feature,
			IsMulti: refsCompVar,
			Value:   value,
		}

	case *ast.CommentGroup:
		// Nothing to do for a free-floating comment group.

	case *ast.Attribute:
		// Nothing to do for now for an attribute declaration.

	case *ast.Ellipsis:
		return &adt.Ellipsis{
			Src:   x,
			Value: c.expr(x.Type),
		}

	case *ast.Comprehension:
		return c.comprehension(x, false)

	case *ast.EmbedDecl: // Deprecated
		return c.expr(x.Expr)

	case ast.Expr:
		return c.expr(x)
	}
	return nil
}

func (c *compiler) addLetDecl(d ast.Decl) {
	switch x := d.(type) {
	case *ast.Field:
		lab := x.Label
		var ident *ast.Ident
		if a, ok := lab.(*ast.Alias); ok {
			if x.Alias != nil {
				c.errf(x, "field has both label alias and postfix alias")
				return
			}

			if lab, ok = a.Expr.(ast.Label); !ok {
				// error reported elsewhere
				return
			}
			ident = a.Ident

		} else if a := x.Alias; a != nil && isNonBlank(a.Field) {
			ident = x.Alias.Field
		} else {
			break
		}

		switch lab.(type) {
		case *ast.Ident, *ast.BasicLit, *ast.ListLit:
			// Even though we won't need the alias, we still register it
			// for duplicate and failed reference detection.
		default:
			c.updateAlias(ident, c.expr(lab.(ast.Expr)))
		}

	case *ast.Alias:
		c.errf(x, "old-style alias no longer supported: use let clause; use cue fix to update.")
	}
}

func (c *compiler) elem(n ast.Expr) adt.Elem {
	switch x := n.(type) {
	case *ast.Ellipsis:
		return &adt.Ellipsis{
			Src:   x,
			Value: c.expr(x.Type),
		}

	case *ast.Comprehension:
		return c.comprehension(x, true)

	case ast.Expr:
		return c.expr(x)
	}
	return nil
}

func (c *compiler) comprehension(x *ast.Comprehension, inList bool) adt.Elem {
	var a []adt.Yielder
	hasTry := false
	// The scope depth before any clause pushes its own; the fallback body is
	// compiled at this depth. The clauses below only ever pop via defer, so
	// their scopes are all still on the stack when the fallback is compiled.
	outerDepth := len(c.stack)
	for _, v := range x.Clauses {
		switch x := v.(type) {
		case *ast.ForClause:
			var key adt.Feature
			if x.Key != nil {
				key = c.label(x.Key)
			}
			y := &adt.ForClause{
				Syntax:    x,
				Key:       key,
				KeyUnused: x.Key != nil,
				Value:     c.label(x.Value),
				Src:       c.expr(x.Source),
			}
			f := c.pushScope((*forScope)(x), 1, v)
			defer c.popScope()
			f.isComprehensionVar = !inList
			f.forClause = y
			a = append(a, y)

		case *ast.IfClause:
			y := &adt.IfClause{
				Src:       x,
				Condition: c.expr(x.Condition),
			}
			a = append(a, y)

		case *ast.LetClause:
			// Check if any references in the expression refer to a for
			// comprehension.
			savedUses := c.refersToForVariable
			c.refersToForVariable = false
			expr := c.expr(x.Expr)
			refsCompVar := c.refersToForVariable
			c.refersToForVariable = savedUses || refsCompVar

			y := &adt.LetClause{
				Src:   x,
				Label: c.label(x.Ident),
				Expr:  expr,
			}
			f := c.pushScope((*letScope)(x), 1, v)
			defer c.popScope()
			f.isComprehensionVar = !inList && refsCompVar
			a = append(a, y)

		case *ast.TryClause:
			// Check experiment flag
			if !c.experiments.Try {
				return c.errf(x, "try clause requires the try experiment (language version v0.16.0 or later)")
			}
			y := &adt.TryClause{Src: x}
			if x.Ident == nil {
				// Struct form: try { ... }
				hasTry = true
			} else {
				// Bind form try x = expr
				savedUses := c.refersToForVariable
				c.refersToForVariable = false

				// Enable try context for the expression
				c.inTryContext++
				expr := c.expr(x.Expr)
				c.inTryContext--

				refsCompVar := c.refersToForVariable
				c.refersToForVariable = savedUses || refsCompVar

				y.Label = c.label(x.Ident)
				y.Expr = expr

				// Push a scope for the identifier binding.
				f := c.pushScope((*tryScope)(x), 1, v)
				defer c.popScope()
				f.isComprehensionVar = !inList && refsCompVar
			}
			// Struct form: body is in Comprehension.Value, compiled with try context
			a = append(a, y)
		}

		if _, ok := a[0].(*adt.LetClause); ok {
			return c.errf(x,
				"first comprehension clause must be 'if' or 'for'")
		}

		// Check that struct-form try (without assignment) is the last clause.
		// It gets its body from Comprehension.Value, so it must be last.
		for i, clause := range a[:len(a)-1] {
			if tc, ok := clause.(*adt.TryClause); ok && tc.Expr == nil {
				return c.errf(x.Clauses[i],
					"struct-form try clause must be the last clause in a comprehension")
			}
		}
	}

	// TODO: make x.Value an *ast.StructLit and this is redundant.
	if y, ok := x.Value.(*ast.StructLit); !ok {
		return c.errf(x.Value,
			"comprehension value must be struct, found %T", y)
	}

	// Enable try context for struct form try clause body
	if hasTry {
		c.inTryContext++
	}
	y := c.expr(x.Value)
	if hasTry {
		c.inTryContext--
	}

	st, ok := y.(*adt.StructLit)
	if !ok {
		// Error must have been generated.
		return y
	}

	if len(a) == 0 {
		return c.errf(x, "comprehension value without clauses")
	}

	comp := &adt.Comprehension{
		Syntax:  x,
		Clauses: a,
		Value:   st,
	}

	// Compile fallback clause in the outer scope (before comprehension variables).
	// The fallback clause should NOT have access to for/let variables.
	if x.Fallback != nil {
		// Both 'else' (with if) and 'fallback' (with for) require the try experiment.
		if !c.experiments.Try {
			// Use appropriate keyword in error message based on clause type.
			keyword := "fallback"
			if len(x.Clauses) == 1 {
				switch x.Clauses[0].(type) {
				case *ast.IfClause, *ast.TryClause:
					keyword = "else"
				}
			}
			return c.errf(x.Fallback, "%s clause requires the try experiment (language version v0.16.0 or later)", keyword)
		}

		// Pop all comprehension scopes temporarily to compile fallback in outer scope.
		// We need to compile the fallback body outside the comprehension's scope chain.
		savedStack := c.stack
		// Limit the capacity so that a scope pushed while compiling the
		// fallback body does not overwrite the clause scopes, which the
		// pending popScope calls still read.
		c.stack = savedStack[:outerDepth:outerDepth]
		fallbackBody := c.expr(x.Fallback.Body)
		c.stack = savedStack // Restore full stack
		if fallbackSt, ok := fallbackBody.(*adt.StructLit); ok {
			comp.Fallback = fallbackSt
		}
	}

	return comp
}

func (c *compiler) labeledExpr(f ast.Decl, lab labeler, expr ast.Expr) adt.Expr {
	k := len(c.stack) - 1
	return c.labeledExprAt(k, f, lab, expr)
}

func (c *compiler) labeledExprAt(k int, f ast.Decl, lab labeler, expr ast.Expr) adt.Expr {
	saved := c.stack[k]
	savedStack := c.stack

	c.stack[k].label = lab
	c.stack[k].field = f

	if k < len(c.stack)-1 {
		// Limit the capacity, so that if there is growth, we don't overwrite
		// any values we need to restore later. This shouldn't happen too often,
		// as this will result in a non-reclaimable allocation.
		c.stack = c.stack[: k+1 : k+1]
	}

	value := c.expr(expr)

	c.stack = savedStack
	c.stack[k] = saved
	return value
}

func (c *compiler) funcParamLocal(p *ast.FuncParam) adt.Feature {
	if p == nil {
		return adt.InvalidLabel
	}
	if p.Alias != nil && isNonBlank(p.Alias.Field) {
		return c.label(p.Alias.Field)
	}
	if p.Label != nil {
		return c.label(p.Label)
	}
	return adt.InvalidLabel
}

// funcParam compiles the i-th parameter of a function literal. The constraint
// and the default are compiled in the current, closure scope: only the body of
// a function literal gets a parameter scope.
func (c *compiler) funcParam(i int, p *ast.FuncParam) adt.FuncParam {
	if p == nil {
		return adt.FuncParam{
			Label:      adt.InvalidLabel,
			Local:      adt.InvalidLabel,
			Positional: true,
		}
	}
	param := adt.FuncParam{
		Src:        p,
		Label:      adt.InvalidLabel,
		Local:      c.funcParamLocal(p),
		Positional: true,
	}
	if p.Alias != nil && p.Alias.Label != nil {
		param.Value = c.errf(p.Alias, "dual postfix alias not supported in function parameters")
		return param
	}
	if p.Label != nil {
		param.Label = c.label(p.Label)
	}
	param.Value = c.expr(p.Value)
	if p.Default != nil {
		param.Default = c.expr(p.Default)
	}
	if err := c.checkFuncParamMarks(i, p, &param); err != nil {
		param.Value = err
		param.Default = nil
		return param
	}
	param.ArcType = adt.ConstraintFromToken(p.Constraint)
	if param.ArcType != adt.ArcMember {
		param.Positional = false
	}
	if param.Label == adt.InvalidLabel && param.Local == adt.InvalidLabel {
		param.Positional = true
	}
	return param
}

// funcParamName names a parameter in a diagnostic: its callable label, else
// its body-local name, else its 1-based position.
func (c *compiler) funcParamName(i int, param *adt.FuncParam) string {
	switch {
	case param.Label != adt.InvalidLabel:
		return param.Label.SelectorString(c.index)
	case param.Local != adt.InvalidLabel:
		return param.Local.SelectorString(c.index)
	}
	return strconv.Itoa(i + 1)
}

// checkFuncParamMarks reports a default mark (*) written directly in a
// parameter's constraint or default. Whether a call may omit a parameter is
// decided by a declared default alone, so a mark in a constraint would be
// inert, and it is most likely the retired idiom for declaring a parameter
// default; a mark inside a default is meaningless. Only the outermost
// disjunction of the expression is inspected: a mark nested inside a struct
// or list literal compiles inside its own node, and a default reached through
// a reference is an ordinary part of the parameter's value.
func (c *compiler) checkFuncParamMarks(i int, p *ast.FuncParam, param *adt.FuncParam) *adt.Bottom {
	name := c.funcParamName(i, param)
	if d, ok := param.Value.(*adt.DisjunctionExpr); ok && d.HasDefaults {
		var others []string
		var def string
		var pos ast.Node = p
		for _, v := range d.Values {
			s := "_"
			src := v.Val.Source()
			if src != nil {
				s = astinternal.DebugStr(src)
			}
			switch {
			case !v.Default:
				others = append(others, s)
			case def == "":
				def = s
				if src != nil {
					pos = src
				}
			}
		}
		suggestion := strings.Join(others, " | ") + " = " + def
		if p.Label != nil {
			suggestion = name + ": " + suggestion
		}
		return c.errf(pos, "parameter %s: default mark not allowed in a constraint; write %s instead", name, suggestion)
	}
	if d, ok := param.Default.(*adt.DisjunctionExpr); ok && d.HasDefaults {
		var pos ast.Node = p.Default
		for _, v := range d.Values {
			if v.Default {
				if src := v.Val.Source(); src != nil {
					pos = src
				}
				break
			}
		}
		return c.errf(pos, "parameter %s: a default cannot itself carry a default mark", name)
	}
	return nil
}

func (c *compiler) expr(expr ast.Expr) adt.Expr {
	switch n := expr.(type) {
	case nil:
		return nil
	case *ast.Ident:
		return c.resolve(n)

	case *ast.Func:
		if !c.experiments.Functions {
			return c.errf(n, "function syntax requires @experiment(functions)")
		}
		if n.Ellipsis != token.NoPos && n.Body != nil {
			return c.errf(n, "open function signature cannot have a body")
		}
		fn := &adt.Function{Src: n, Open: n.Ellipsis != token.NoPos}
		seenCallableName := false
		params := n.Parameters()
		seenParamName := map[adt.Feature]ast.Node{}
		seenCallName := map[adt.Feature]ast.Node{}
		seenNameOnly := false
		for i, p := range params {
			param := c.funcParam(i, p)
			if (seenCallableName && param.Label == adt.InvalidLabel) ||
				(seenNameOnly && param.Positional) {
				return c.errf(p, "positional parameter after named parameter")
			}
			if param.Label != adt.InvalidLabel {
				seenCallableName = true
				if !param.Positional {
					seenNameOnly = true
				}
				// The callable name must be unique even when the parameters
				// declare distinct local aliases: a labeled argument would
				// otherwise bind to multiple parameters.
				if prev := seenCallName[param.Label]; prev != nil {
					return c.errf(p, "parameter %s redeclared in same scope", param.Label.SelectorString(c.index))
				}
				seenCallName[param.Label] = p
			}
			if param.Local != adt.InvalidLabel {
				if prev := seenParamName[param.Local]; prev != nil {
					return c.errf(p, "parameter %s redeclared in same scope", param.Local.SelectorString(c.index))
				}
				seenParamName[param.Local] = p
			}
			fn.Params = append(fn.Params, param)
		}
		// Parameter constraints and return values are compiled in the closure
		// scope. Only the implementation body gets a function-parameter scope.
		fn.Ret = c.expr(n.Ret)
		c.pushScope(nil, 1, n)
		fn.Body = c.expr(n.Body)
		c.popScope()
		return fn

	case *ast.StructLit:
		c.pushScope(nil, 1, n)
		v := &adt.StructLit{Src: n}
		c.addDecls(v, n.Elts)
		c.popScope()
		return v

	case *ast.ListLit:
		c.pushScope(nil, 1, n)
		v := &adt.ListLit{Src: n}
		elts, ellipsis := listEllipsis(n)
		for i, d := range elts {
			elem := c.elem(d)

			switch x := elem.(type) {
			case nil:
			case adt.Elem:
				if v.Elems == nil {
					// The remaining elements and any ellipsis bound the final length.
					size := len(elts) - i
					if ellipsis != nil {
						size++
					}
					v.Elems = make([]adt.Elem, 0, size)
				}
				v.Elems = append(v.Elems, x)
			default:
				c.errf(d, "type %T not allowed in ListLit", d)
			}
		}
		if ellipsis != nil {
			d := &adt.Ellipsis{
				Src:   ellipsis,
				Value: c.expr(ellipsis.Type),
			}
			v.Elems = append(v.Elems, d)
		}
		c.popScope()
		return v

	case *ast.SelectorExpr:
		x := c.expr(n.X)
		// TODO: check if x is an ImportReference, and if so, check if it a
		// standard library, look up the builtin, and check its version. The
		// index of standard libraries is available in c.index, which is really
		// an adt.Runtime under the hood.
		return &adt.SelectorExpr{
			Src: n,
			X:   x,
			Sel: c.label(n.Sel),
		}

	case *ast.IndexExpr:
		return &adt.IndexExpr{
			Src:   n,
			X:     c.expr(n.X),
			Index: c.expr(n.Index),
		}

	case *ast.SliceExpr:
		slice := &adt.SliceExpr{Src: n, X: c.expr(n.X)}
		if n.Low != nil {
			slice.Lo = c.expr(n.Low)
		}
		if n.High != nil {
			slice.Hi = c.expr(n.High)
		}
		return slice

	case *ast.BottomLit:
		return &adt.Bottom{
			Src:  n,
			Code: adt.LegacyUserError,
			Err:  errors.Newf(n.Pos(), "explicit error (_|_ literal) in source"),
		}

	case *ast.BadExpr:
		return c.errf(n, "invalid expression")

	case *ast.BasicLit:
		return c.parse(n)

	case *ast.Interpolation:
		if len(n.Elts) == 1 {
			return c.expr(n.Elts[0])
		}
		first, last := n.Quotes()
		lit := &adt.Interpolation{Src: n}
		info, prefixLen, _, err := literal.ParseQuotes(first.Value, last.Value)
		if err != nil {
			return c.errf(n, "invalid interpolation: %v", err)
		}
		if info.IsDouble() {
			lit.K = adt.StringKind
		} else {
			lit.K = adt.BytesKind
		}
		prefix := ""
		for i := 0; i < len(n.Elts); i += 2 {
			l, ok := n.Elts[i].(*ast.BasicLit)
			if !ok {
				return c.errf(n, "invalid interpolation")
			}
			s := l.Value
			if !strings.HasPrefix(s, prefix) {
				return c.errf(l, "invalid interpolation: unmatched ')'")
			}
			s = l.Value[prefixLen:]
			x := parseString(c, l, info, s)
			lit.Parts = append(lit.Parts, x)
			if i+1 < len(n.Elts) {
				lit.Parts = append(lit.Parts, c.expr(n.Elts[i+1]))
			}
			prefix = ")"
			prefixLen = 1
		}
		return lit

	case *ast.ParenExpr:
		return c.expr(n.X)

	case *ast.CallExpr:
		call := &adt.CallExpr{Src: n, Partial: n.Ellipsis != token.NoPos}
		c.callee, _ = n.Fun.(*ast.Ident)
		call.Fun = c.expr(n.Fun)
		c.callee = nil
		seenLabel := false
		if len(n.Args) > 0 {
			call.Args = make([]adt.Expr, 0, len(n.Args))
		}
		for i, a := range n.Args {
			call.Args = append(call.Args, c.expr(a))
			if n.ArgLabels != nil {
				var label ast.Label
				if i < len(n.ArgLabels) {
					label = n.ArgLabels[i]
				}
				if label != nil {
					seenLabel = true
					call.ArgLabels = append(call.ArgLabels, c.label(label))
				} else {
					if seenLabel {
						return c.errf(a, "positional argument after labeled argument")
					}
					call.ArgLabels = append(call.ArgLabels, adt.InvalidLabel)
				}
			}
		}
		return call

	case *ast.UnaryExpr:
		switch n.Op {
		case token.NOT, token.ADD, token.SUB:
			return &adt.UnaryExpr{
				Src: n,
				Op:  adt.OpFromToken(n.Op),
				X:   c.expr(n.X),
			}
		case token.EQL:
			if !c.experiments.StructCmp {
				return c.errf(n, "unsupported unary operator %q", n.Op)
			}
			fallthrough
		case token.GEQ, token.GTR, token.LSS, token.LEQ,
			token.NEQ, token.MAT, token.NMAT:
			return &adt.BoundExpr{
				Src:  n,
				Op:   adt.OpFromToken(n.Op),
				Expr: c.expr(n.X),
			}

		case token.MUL:
			return c.errf(n, "preference mark not allowed at this position")
		default:
			return c.errf(n, "unsupported unary operator %q", n.Op)
		}

	case *ast.BinaryExpr:
		switch n.Op {
		case token.OR:
			d := &adt.DisjunctionExpr{Src: n}
			c.addDisjunctionElem(d, n.X, false)
			c.addDisjunctionElem(d, n.Y, false)
			return d

		default:
			op := adt.OpFromToken(n.Op)
			x := c.expr(n.X)
			y := c.expr(n.Y)
			if op != adt.AndOp {
				c.assertConcreteIsPossible(n.X, op, x)
				c.assertConcreteIsPossible(n.Y, op, y)
			}
			// return updateBin(c,
			return &adt.BinaryExpr{Src: n, Op: op, X: x, Y: y} // )
		}

	case *ast.PostfixExpr:
		switch n.Op {
		case token.ELLIPSIS:
			if !c.experiments.ExplicitOpen {
				// TODO: consider not returning.
				return c.errf(n, "postfix ... operator requires language version v0.18.0 or @experiment(explicitopen)")
			}

			// TODO(explicitopen): applying ... to a non-struct, non-list
			// value is a no-op; the intended future behavior is an error,
			// which needs the fixer to know resolved types.
			return &adt.OpenExpr{
				Src: n,
				X:   c.expr(n.X),
			}

		case token.OPTION:
			if !c.experiments.Try {
				c.errf(n, "optional marker (?) requires the try experiment (language version v0.16.0 or later)")
			} else if c.inTryContext == 0 {
				c.errf(n, "optional marker (?) is only valid within a try clause")
			}

			// Compile the inner expression first, then validate.
			// This gives better error output by showing the reference.
			x := c.expr(n.X)
			switch r := x.(type) {
			case *adt.FieldReference:
				r.Optional = true
				return r
			case *adt.SelectorExpr:
				r.Optional = true
				return r
			case *adt.IndexExpr:
				r.Optional = true
				return r
			case *adt.Bottom:
				return r
			default:
				// NOTE: as the parser already enforces correct use of ?, this
				// can only happen if a user builds an incorrect AST
				// programmatically. We do not generate errors for invalid
				// references as this just leads to distracting additional error
				// messages.
				return c.errf(n, "optional marker (?) can only be used on references")
			}
		default:
			return c.errf(n, "unsupported postfix operator %s", n.Op)
		}

	default:
		return c.errf(n, "%s values not allowed in this position", ast.Name(n))
	}
}

// listEllipsis reports the list type and remaining elements of a list. If we
// ever relax the usage of ellipsis, this function will likely change. Using
// this function will ensure keeping correct behavior or causing a compiler failure.
func listEllipsis(n *ast.ListLit) (elts []ast.Expr, e *ast.Ellipsis) {
	elts = n.Elts
	if n := len(elts); n > 0 {
		var ok bool
		if e, ok = elts[n-1].(*ast.Ellipsis); ok {
			elts = elts[:n-1]
		}
	}
	return elts, e
}

func (c *compiler) assertConcreteIsPossible(src ast.Node, op adt.Op, x adt.Expr) {
	if !adt.AssertConcreteIsPossible(op, x) {
		str := astinternal.DebugStr(src)
		c.errf(src, "invalid operand %s ('%s' requires concrete value)", str, op)
	}
}

func (c *compiler) addDisjunctionElem(d *adt.DisjunctionExpr, n ast.Expr, mark bool) {
	switch x := n.(type) {
	case *ast.BinaryExpr:
		if x.Op == token.OR {
			c.addDisjunctionElem(d, x.X, mark)
			c.addDisjunctionElem(d, x.Y, mark)
			return
		}
	case *ast.UnaryExpr:
		if x.Op == token.MUL {
			d.HasDefaults = true
			c.addDisjunctionElem(d, x.X, true)
			return
		}
	}
	d.Values = append(d.Values, adt.Disjunct{Val: c.expr(n), Default: mark})
}

// TODO(perf): validate that regexps are cached at the right time.

func (c *compiler) parse(l *ast.BasicLit) (n adt.Expr) {
	s := l.Value
	if s == "" {
		return c.errf(l, "invalid literal %q", s)
	}
	switch l.Kind {
	case token.STRING:
		info, nStart, _, err := literal.ParseQuotes(s, s)
		if err != nil {
			return c.errf(l, "%s", err.Error())
		}
		s := s[nStart:]
		return parseString(c, l, info, s)

	case token.FLOAT, token.INT:
		err := literal.ParseNum(s, &c.num)
		if err != nil {
			return c.errf(l, "parse error: %v", err)
		}
		kind := adt.FloatKind
		if c.num.IsInt() {
			kind = adt.IntKind
		}
		n := &adt.Num{Src: l, K: kind}
		if err = c.num.Decimal(&n.X); err != nil {
			return c.errf(l, "error converting number to decimal: %v", err)
		}
		return n

	case token.TRUE:
		return &adt.Bool{Src: l, B: true}

	case token.FALSE:
		return &adt.Bool{Src: l, B: false}

	case token.NULL:
		return &adt.Null{Src: l}

	default:
		return c.errf(l, "unknown literal type")
	}
}

// parseString decodes a string without the starting and ending quotes.
func parseString(c *compiler, node ast.Expr, q literal.QuoteInfo, s string) (n adt.Expr) {
	str, err := q.Unquote(s)
	if err != nil {
		return c.errf(node, "invalid string: %v", err)
	}
	if q.IsDouble() {
		return &adt.String{Src: node, Str: str}
	}
	return &adt.Bytes{Src: node, B: []byte(str)}
}

// isStdlibPackage reports whether the given import
// path looks like an import path in the standard library.
func isStdlibPackage(pkgPath string) bool {
	firstElem, _, _ := strings.Cut(pkgPath, "/")
	return !strings.Contains(firstElem, ".")
}
