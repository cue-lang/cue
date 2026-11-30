// Copyright 2022 CUE Authors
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
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/dep"
)

// This file contains the algorithm to contain a self-contained CUE file.

// TODO:
// - Handle a reference to the root of the exported main tree itself, which
//   dependency analysis does not report, and references into it without
//   aliasv2; see [pivotter.linkDependencies].
// - Inline smallish structs that themselves do not have outside
//   references.
// - Overall better inlining.
// - Consider a shorthand for the `let X = { #x: foo }` annotation. Possibly
//   allow `#{}`, or allow "let definitions", like `let #X = {}`.
// - Make doc comment of root the file comment.

// initPivotter initializes a selfContainedCloser if either a subtree
// is exported or imports need to be removed. It will not initialize one if
// neither is the case.
func (e *exporter) initPivotter(v *adt.Vertex) {
	s := &pivotter{}
	e.pivotter = s
	s.x = e

	s.depsMap = map[*adt.Vertex]*depData{}
	s.refMap = map[adt.Resolver]*refData{}

	s.linkDependencies(v)
}

func (e *exporter) completePivot(f *ast.File) {
	s := e.pivotter
	if s == nil || f == nil {
		return
	}
	// Use a fixpoint loop because exporting one external's body (in
	// addExternal) may set needTopLevel on deps earlier in the list.
	for {
		progress := false
		for _, d := range s.deps {
			if d.exported || !d.isExternalRoot() || !d.needTopLevel {
				continue
			}
			d.exported = true
			progress = true
			s.addExternal(d)
		}
		if !progress {
			break
		}
	}
	if r := s.root; r.needTopLevel && len(r.path) > 0 {
		// The exported value is the top level of the file, which self
		// refers to there; see [pivotter.linkDependencies].
		let := &ast.LetClause{
			Ident: s.x.ident(r.path[0]),
			Expr:  ast.NewPredeclared("self"),
		}
		ast.SetRelPos(let, token.NewSection)
		f.Decls = append(f.Decls, let)
	}
	f.Decls = append(f.Decls, s.decls...)
}

// A pivotter pivots a graph around a new root.
//
// Given a Vertex that itself is not the root of a configuration, the pivotter
// recomputes the configuration to have that node as a root instead.
//
// TODO: although this is currently part of Package export, it could be its own
// package down the line, if there is a proven need for it.
type pivotter struct {
	x *exporter

	deps    []*depData
	depsMap map[*adt.Vertex]*depData

	refs   []*refData
	refMap map[adt.Resolver]*refData

	// inlining tracks vertices currently being inlined by refExpr to prevent
	// infinite recursion on recursive definitions like [string]: #c.
	inlining map[*adt.Vertex]bool

	// exporting is the dep currently being exported by addExternal, used to
	// detect self-referential lets; see [pivotter.selfLabel].
	exporting *depData

	// def is the result of [pivotter.defLabel].
	def adt.Feature

	// root is the value being exported. Its path, if any, is a let bound to
	// it; see [pivotter.linkDependencies].
	root *depData

	decls []ast.Decl
}

type depData struct {
	parent *depData

	dstNode   *adt.Vertex
	dstImport *adt.ImportReference

	ident adt.Feature
	path  []adt.Feature

	// wrap is the field wrapping the hoisted value within its let, if any:
	// the definition at the end of path, or else the hidden field of
	// [pivotter.selfLabel]. selfRefs are the references to it from within
	// the value.
	wrap     adt.Feature
	selfRefs []*ast.Ident

	useCount     int // Other reference using this vertex
	included     bool
	needTopLevel bool
	exported     bool // already processed by addExternal in the fixpoint loop
}

// isExternalRoot reports whether d is an external node (a node referenced
// outside main exported tree) that has no further parent nodes that are
// referenced.
func (d *depData) isExternalRoot() bool {
	return d.ident != 0
}

func (d *depData) usageCount() int {
	return getParent(d).useCount
}

type refData struct {
	dst *depData
}

func (v *depData) node() *adt.Vertex {
	return v.dstNode
}

func (p *pivotter) linkDependencies(v *adt.Vertex) {
	p.markDeps(v, nil)

	// Explicitly add the root of the configuration.
	p.markIncluded(v)
	p.root = p.depsMap[v]

	// Link one parent up
	for _, d := range p.depsMap {
		p.markParentsPass1(d)
	}

	// Get transitive closure of parents.
	for _, d := range p.depsMap {
		if d.parent != nil {
			d.parent = getParent(d)
			d.parent.useCount++
		}
	}

	// Mark features used in dependency vertices so that generated let
	// variable names (from makeParentPath/uniqueFeature) don't collide
	// with field names in the exported external values.
	for _, d := range p.deps {
		if d.dstNode != nil {
			p.x.markUsedFeatures(d.dstNode)
		}
	}

	// Compute the paths for the parent nodes.
	for _, d := range p.deps {
		if d.parent == nil {
			p.makeParentPath(d)
		}
	}

	// A field of the exported value need not be declared where a reference
	// could see it, and may be shadowed there, so refer to it through a let
	// bound to self, which aliasv2 enables.
	//
	// TODO: without aliasv2, a field is referred to by its name, which fails
	// in those cases. Language versions v0.15.0 to v0.17.x can enable aliasv2
	// with an attribute, which the output then carries, but turning it on
	// for every export which refers into the exported value would change
	// the syntax of much output which already works.
	if p.x.postfixAliases {
		f, _ := p.x.uniqueFeature("ROOT")
		p.root.path = []adt.Feature{f}
	}
}

func getParent(d *depData) *depData {
	for ; d.parent != nil; d = d.parent {
	}
	return d
}

func (p *pivotter) markDeps(v *adt.Vertex, pkg *adt.ImportReference) {
	// TODO: sweep all child nodes and mark as no need for recursive checks.

	cfg := &dep.Config{
		Descend: true,
		Pkg:     pkg,
	}
	dep.Visit(cfg, p.x.ctx, v, func(d dep.Dependency) error {
		node := d.Node

		switch {
		case p.refMap[d.Reference] != nil:
			// Already done.
			return nil

		case d.Import() != nil:
			// Only record nodes within import if we want to expand imports.
			if !p.x.cfg.InlineImports {
				return nil
			}

			// Never resolve core packages. Reasons:
			// - most of them are builtins
			// - they are available anyway
			// - some of the types have special meaning, which would be lost
			//   by rewriting to their underlying type.
			// TODO: support marking non-CUE packages as "special". This could
			// be done, for instance, by marking them as "core" in the runtime
			// and using a Runtime method to determine whether something is
			// a core package, rather than relying on the presence of a dot.
			path := d.Import().ImportPath.StringValue(p.x.ctx)
			if !strings.ContainsRune(path, '.') {
				return nil
			}
		}

		// The dependency analysis reports nodes as they are.
		node.Unify(p.x.ctx, adt.FinalizeWithoutTypoCheck)
		if node.IsUnprocessed() {
			// This may happen for DynamicReferences.
			return nil
		}

		data, ok := p.depsMap[node]
		if !ok {
			data = &depData{
				dstNode:   node,
				dstImport: d.Import(),
			}
			p.depsMap[node] = data
			p.deps = append(p.deps, data)
		}
		data.useCount++

		ref := &refData{dst: data}
		p.refs = append(p.refs, ref)
		p.refMap[d.Reference] = ref

		if !ok {
			d.Recurse()
		}

		return nil
	})
}

// markIncluded marks all referred nodes that are within the normal tree to be
// exported.
func (p *pivotter) markIncluded(v *adt.Vertex) {
	d, ok := p.depsMap[v]
	if !ok {
		d = &depData{dstNode: v}
		p.depsMap[v] = d
	}
	d.included = true

	for _, a := range v.Arcs {
		p.markIncluded(a)
	}
}

// markParentPass1 marks the furthest ancestor node for which there is a
// dependency as its parent. Only dependencies that do not have a parent
// will be assigned to hidden reference.
func (p *pivotter) markParentsPass1(d *depData) {
	for n := d.node().Parent; n != nil; n = n.Parent {
		if v, ok := p.depsMap[n]; ok {
			d.parent = v
		}
	}
}

func (p *pivotter) makeParentPath(d *depData) {
	if d.parent != nil {
		panic("not a parent")
	}

	if d.included || d.isExternalRoot() {
		return
	}

	var f adt.Feature

	if path := d.dstNode.Path(); len(path) > 0 {
		f = path[len(path)-1]
	} else if imp := d.dstImport; imp != nil {
		f = imp.Label
	} else {
		// This may legitimately happen for internal vertices, such as
		// comprehension scopes.
		return
	}

	var str string
	if f.IsInt() {
		str = fmt.Sprintf("Index%d", f.Index())
	} else {
		// A string label need not be a valid identifier.
		str = strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '$' {
				return r
			}
			return '_'
		}, f.IdentString(p.x.ctx))
		str = strings.ToUpper(strings.TrimLeft(str, "_"))
		if !ast.IsValidIdent(str) {
			// Empty, or starting with a digit.
			str = "X" + str
		}
	}
	uf, _ := p.x.uniqueFeature(str)

	d.path = []adt.Feature{uf}
	d.ident = uf

	// Make it a definition if we need it.
	if d.dstNode.IsRecursivelyClosed() {
		d.wrap = p.defLabel()
		d.path = append(d.path, d.wrap)
	}
}

// defLabel returns the definition which wraps a closed hoisted value, named
// apart from any name in use.
func (p *pivotter) defLabel() adt.Feature {
	if p.def == 0 {
		p.def, _ = p.x.uniqueFeature("#x")
	}
	return p.def
}

// makeAlternativeReference computes the alternative path for the reference.
func (p *pivotter) makeAlternativeReference(ref *refData, r adt.Resolver) ast.Expr {
	d := ref.dst

	// Determine if the reference can be inline.

	var path []adt.Feature
	if d.parent == nil {
		// Get canonical vertexData.
		path = p.basePath(d)
	} else {
		pathLen, pkgRef := relPathLength(r)
		path = d.node().Path()
		count := d.stepsToParent()

		switch {
		case ref.dst.included:
			// Inside main tree.
			if count > pathLen {
				// Cannot refer to root, so cannot use >=
				return nil
			}

		case pkgRef:

		default:
			// Inside hoisted value.
			if count >= pathLen {
				return nil
			}
		}

		path = path[len(path)-count:]
		path = slices.Concat(p.basePath(d.parent), path)
	}

	if len(path) == 0 {
		// Only a dependency without a path, such as an internal vertex,
		// gets here. Nothing binds this name, unlike the let which refers
		// to the exported value.
		path = append(path, p.x.ctx.StringLabel("ROOT"))
	}

	return p.pathExpr(path, d == p.exporting || d.parent == p.exporting)
}

// pathExpr returns a reference to path, which starts at the field wrapping
// the value being exported if self is set.
func (p *pivotter) pathExpr(path []adt.Feature, self bool) ast.Expr {
	root := p.x.ident(path[0])
	if self && p.exporting != nil {
		p.exporting.selfRefs = append(p.exporting.selfRefs, root)
	}
	var x ast.Expr = root

	for _, f := range path[1:] {
		if f.IsInt() {
			x = &ast.IndexExpr{
				X:     x,
				Index: ast.NewLit(token.INT, strconv.Itoa(f.Index())),
			}
		} else {
			x = &ast.SelectorExpr{
				X:   x,
				Sel: p.x.stringLabel(f),
			}
		}
	}

	return x
}

// instanceSelfRef exports r where it refers to the value being exported or
// one of its fields, yet refMap, keyed by the reference alone, records
// another instance of the same struct literal. If ok is set and x is nil, r
// resolves as written.
//
// TODO: key refMap by the environment as well.
func (p *pivotter) instanceSelfRef(env *adt.Environment, r adt.Resolver, ref *refData) (x ast.Expr, ok bool) {
	e := p.exporting
	if e == nil || env == nil || getParent(ref.dst) == e {
		return nil, false
	}
	w, _ := p.x.ctx.Resolve(adt.MakeConjunct(env, r, adt.CloseInfo{}), r)
	var path []adt.Feature
	for ; w != e.node(); w = w.Parent {
		if w == nil {
			return nil, false
		}
		path = append(path, w.Label)
	}
	if pathLen, _ := relPathLength(r); len(path) >= pathLen {
		return nil, true
	}
	path = append(path, p.selfLabel(e))
	slices.Reverse(path)
	return p.pathExpr(path, true), true
}

// basePath returns the path which refers to the root dependency d.
func (p *pivotter) basePath(d *depData) []adt.Feature {
	if d == p.exporting {
		return []adt.Feature{p.selfLabel(d)}
	}
	return d.path
}

// selfLabel returns the field wrapping the value of d, through which the
// value refers to itself, as a let cannot. A value which is not wrapped in a
// definition gets a hidden field.
func (p *pivotter) selfLabel(d *depData) adt.Feature {
	if d.wrap == 0 {
		d.wrap, _ = p.x.uniqueFeature("_x")
	}
	return d.wrap
}

func (d *depData) stepsToParent() int {
	parent := d.parent.node()
	count := 0
	for p := d.node(); p != parent; p = p.Parent {
		if p == nil {
			break
		}
		count++
	}
	return count
}

// rootRef returns the reference which r is rooted at, and the number of
// selectors and index expressions leading to it. The root is nil if it is any
// other kind of expression, such as a struct literal.
func rootRef(r adt.Resolver) (root adt.Resolver, steps int) {
	for ; ; steps++ {
		switch x := r.(type) {
		case *adt.SelectorExpr:
			r, _ = x.X.(adt.Resolver)
		case *adt.IndexExpr:
			r, _ = x.X.(adt.Resolver)
		default:
			return r, steps
		}
	}
}

func relPathLength(r adt.Resolver) (length int, newRoot bool) {
	root, length := rootRef(r)
	switch root.(type) {
	case *adt.FieldReference,
		*adt.DynamicReference,
		*adt.LetReference,
		*adt.ValueReference:
		length++
	case *adt.ImportReference:
		// This reference indicates a different vertex as root, but doesn't
		// increase the path length.
		return length, true
	}
	return length, false
}

// isLocal reports whether r, a reference in env, is rooted at a struct literal
// or comprehension which is being exported as written. Such a reference
// resolves as written too, whichever node dependency analysis found it to
// refer to where the same literal is unified elsewhere.
func (p *pivotter) isLocal(env *adt.Environment, r adt.Resolver) bool {
	var up int32
	root, _ := rootRef(r)
	switch x := root.(type) {
	case *adt.FieldReference:
		up = x.UpCount
	case *adt.LetReference:
		up = x.UpCount
	case *adt.DynamicReference:
		up = x.UpCount
	case *adt.ValueReference:
		// Unlike the others, it denotes the vertex of an environment rather
		// than a declaration in it.
		up = max(x.UpCount-1, 0)
	default:
		return false
	}
	return p.x.fieldsOf(env, up) != nil
}

// refExpr returns a substituted expression for a given reference in env, or
// nil if there are no changes. This function implements most of the policy to
// decide when an expression can be inlined.
func (p *pivotter) refExpr(env *adt.Environment, r adt.Resolver) ast.Expr {
	ref, ok := p.refMap[r]
	if !ok || p.isLocal(env, r) {
		return nil
	}

	if x, ok := p.instanceSelfRef(env, r, ref); ok {
		return x
	}

	dst := ref.dst
	n := dst.node()

	// Inline value, but only when this may not lead to an exponential
	// expansion. We allow inlining when a value is only used once, or when
	// it is a simple concrete scalar value.
	switch {
	case dst.included:
		// Keep references that point inside the hoisted vertex.
		// TODO: force hoisting. This would be akin to taking the interpretation
		// that references that initially point outside the included vertex
		// are external inputs too, even if they eventually point inside.
	case p.x.inDefinition == 0 && n.IsRecursivelyClosed():
		// We need to wrap the value in a definition.
	case dst.usageCount() == 0:
		// The root value itself.
	case n.IsErr():
		// Don't simplify for errors to make the position of the error clearer.
	case !n.IsConcrete() && p.x.inExpression > 0:
		// Don't simplify an expression that is known will fail.
	case p.inlining[n]:
		// Prevent infinite recursion on recursive definitions.
	case dst.usageCount() == 1 && p.x.inExpression == 0:
		// Used only once.
		fallthrough
	case n.IsConcrete() && len(n.Arcs) == 0:
		// Simple scalar value.
		if p.inlining == nil {
			p.inlining = map[*adt.Vertex]bool{}
		}
		p.inlining[n] = true
		defer delete(p.inlining, n)
		return p.x.expr(nil, n)
	}

	if r := p.makeAlternativeReference(ref, r); r != nil {
		// The reference is rooted at the top-level parent dep, so that is the
		// dep that must be emitted as a let binding.
		getParent(dst).needTopLevel = true
		return r
	}

	return nil
}

// addExternal converts a vertex for an external reference.
func (p *pivotter) addExternal(d *depData) {
	if !d.needTopLevel {
		return
	}

	p.exporting = d
	expr := p.x.expr(nil, d.node())
	p.exporting = nil

	// Link each self reference to the wrapped value, past any value alias,
	// so that Sanitize binds an alias where the wrapper is shadowed.
	var node ast.Node = expr
	if a, ok := expr.(*ast.Alias); ok {
		node = a.Expr
	}
	for _, r := range d.selfRefs {
		r.Node = node
	}

	if d.wrap != 0 {
		expr = ast.NewStruct(&ast.Field{
			Label: p.x.stringLabel(d.wrap),
			Value: expr,
		})
		if len(d.path) == 1 {
			// Select the value back out, so that d.path still refers to it.
			expr = &ast.SelectorExpr{X: expr, Sel: p.x.stringLabel(d.wrap)}
		}
	}
	let := &ast.LetClause{
		Ident: p.x.ident(d.path[0]),
		Expr:  expr,
	}

	ast.SetRelPos(let, token.NewSection)

	path := p.x.ctx.PathToString(d.node().Path())
	var msg string
	if d.dstImport == nil {
		msg = fmt.Sprintf("//cue:path: %s", path)
	} else {
		pkg := d.dstImport.ImportPath.SelectorString(p.x.ctx)
		if path == "" {
			msg = fmt.Sprintf("//cue:path: %s", pkg)
		} else {
			msg = fmt.Sprintf("//cue:path: %s.%s", pkg, path)
		}
	}
	cg := &ast.CommentGroup{
		Doc:  true,
		List: []*ast.Comment{{Text: msg}},
	}
	ast.SetRelPos(cg, token.NewSection)
	ast.AddComment(let, cg)

	p.decls = append(p.decls, let)
}
