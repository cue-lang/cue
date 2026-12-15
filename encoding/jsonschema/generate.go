// Copyright 2025 CUE Authors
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

package jsonschema

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"iter"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/encoding/json"
	"cuelang.org/go/internal/anyhash"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/value"
)

// GenerateConfig configures JSON Schema generation from CUE values.
type GenerateConfig struct {
	// Version specifies the version of JSON Schema to generate.
	// The supported versions are [VersionDraft2020_12] (the default),
	// [VersionDraft7], and [VersionOpenAPI] (the JSON-Schema-like dialect
	// used by OpenAPI 3.0).
	//
	// Because CUE is more expressive than any JSON Schema dialect,
	// generation is best-effort: constraints that cannot be represented
	// in the target dialect are rendered as permissively as possible
	// rather than causing an error.
	Version Version

	// NameFunc is used to determine how a reference maps to a JSON Schema
	// definition name. It is passed the root value (usually a package)
	// and the path to that value within it, as returned by [cue.Value.ReferencePath].
	//
	// If both NameFunc and NamesFunc are nil, [DefaultNamesFunc] will be used.
	//
	// Deprecated: use [GenerateConfig.NamesFunc] instead, which
	// allows all references to be named with full knowledge of all
	// the other references.
	NameFunc func(root cue.Value, path cue.Path) string

	// NamesFunc is used to determine how references map to JSON Schema
	// definition names. It is passed all the distinct references made
	// by the schema being generated. It is the responsibility of the
	// function to set a different [CUERef.Name] for each reference.
	//
	// If this is nil and [GenerateConfig.NameFunc] is also nil,
	// [DefaultNamesFunc] will be used.
	NamesFunc func(refs []*CUERef)

	// DescriptionFunc, if non-nil, returns the description to use for the
	// schema generated from the given value. When it returns the empty string
	// no description is emitted. When nil, descriptions are derived from the
	// value's doc comments.
	//
	// If this is nil, [DefaultDescription] will be used.
	DescriptionFunc func(v cue.Value) string

	// ExplicitOpen, when true, will never close a schema with `additionalProperties: false`
	// (but _will_ explicitly open a schema with `additionalProperties: true`
	// when there is an explicit `...` or universal pattern in a struct).
	//
	// By default (when ExplicitOpen is false), all structs that are closed will
	// have an `additionalProperties: false` added.
	ExplicitOpen bool
}

type closedMode byte

const (
	open = closedMode(iota)
	closed
	closedRecursively
)

// descend returns the closed mode that applies to m when
// descending one level of struct field.
func (m closedMode) descend() closedMode {
	if m == closedRecursively {
		return m
	}
	return open
}

// valueClosedMode returns the closed mode of v, or m if that is more closed.
func valueClosedMode(v cue.Value, m closedMode) closedMode {
	switch {
	case v.IsClosedRecursively():
		return closedRecursively
	case v.IsClosed():
		return max(m, closed)
	}
	return m
}

// tupleStyle describes how a dialect renders heterogeneous (tuple) lists.
type tupleStyle int

const (
	// tuplePrefixItems uses prefixItems for the known prefix and items
	// for the rest (JSON Schema 2020-12 and later).
	tuplePrefixItems tupleStyle = iota
	// tupleItemsArray uses an array-valued items keyword for the known
	// prefix and additionalItems for the rest (drafts up to and
	// including draft-07).
	tupleItemsArray
	// tupleWiden has no tuple support: the prefix and rest schemas are
	// widened into a single items schema (OpenAPI 3.0).
	tupleWiden
)

// generateDialect describes how a particular schema version renders the
// version-independent item tree built by [generator.makeItem]. All
// version-specific divergence in the generated output is expressed here.
type generateDialect struct {
	version Version

	// emitSchemaKeyword reports whether a top-level $schema keyword is
	// emitted. OpenAPI schema objects do not carry $schema.
	emitSchemaKeyword bool

	// refPrefix holds the JSON Pointer tokens identifying where
	// definitions live within the generated document, for example
	// {"$defs"}, {"definitions"} or {"components", "schemas"}. It is
	// used both to nest the definitions and to construct $ref pointers.
	refPrefix []string

	// allowTypeArray reports whether the type keyword may hold an array
	// of type names. OpenAPI 3.0 requires a single type string.
	allowTypeArray bool

	// nullViaNullable reports whether nullability is expressed with a
	// nullable: true keyword rather than including "null" in type.
	nullViaNullable bool

	// numericExclusive reports whether exclusiveMinimum/exclusiveMaximum
	// hold numbers (draft-06 and later). When false they are booleans
	// accompanying minimum/maximum (draft-04 and OpenAPI 3.0).
	numericExclusive bool

	// booleanSchemas reports whether true is a schema, which an
	// [itemUnknown] may then render as. OpenAPI 3.0 has no boolean schemas.
	booleanSchemas bool

	// supportsConst reports whether the const keyword is available.
	// When false a single-valued enum is emitted instead.
	supportsConst bool

	// tuples describes how heterogeneous lists are rendered.
	tuples tupleStyle

	// supportsContains reports whether the contains keyword is available.
	supportsContains bool

	// supportsMinMaxContains reports whether minContains/maxContains are
	// available (2019-09 and later).
	supportsMinMaxContains bool

	// supportsPatternProperties reports whether patternProperties is
	// available.
	supportsPatternProperties bool

	// supportsIfThenElse reports whether if/then/else are available
	// (draft-07 and later).
	supportsIfThenElse bool

	// refComposesWithSiblings reports whether keywords adjacent to a
	// $ref are honored. Before 2019-09 (so for draft-07 and OpenAPI 3.0)
	// a $ref causes all sibling keywords to be ignored, so they must be
	// kept out of any schema object that contains a $ref.
	refComposesWithSiblings bool

	// bytesViaContentEncoding reports whether base64-encoded binary is
	// expressed with `contentEncoding: base64` (draft-07 and later) rather
	// than the OpenAPI 3.0 `format: byte` keyword.
	bytesViaContentEncoding bool

	// numericFormats reports whether the sized numeric builtin types
	// (int32, int64, float32, float64) are expressed with a format
	// keyword rather than being expanded to their numeric bounds. This is
	// the OpenAPI convention.
	numericFormats bool
}

// Generate generates a JSON Schema for the given CUE value,
// with the returned AST representing the generated JSON result.
//
// The result is typically encoded as JSON, for example by obtaining a value via
// [cue.Context.BuildExpr] and then encoding it via [encoding/json.Marshal].
//
// The generated schema may differ from release to release as generation
// improves.
func Generate(v cue.Value, cfg *GenerateConfig) (ast.Expr, error) {
	if err := v.Validate(); err != nil {
		return nil, err
	}
	g, err := newGenerator(cfg)
	if err != nil {
		return nil, err
	}

	// Phase 1: build the item tree, collecting all references.
	rootItem := g.buildRoot(v)

	// Phase 2: assign names to all collected references before
	// generating any AST, because CUERef.generate uses the Name.
	defKeys, err := g.assignNames(rootItem)
	if err != nil {
		return nil, err
	}

	// Phase 3: optimize and generate the AST.
	st, err := g.renderRoot(rootItem, v)
	if err != nil {
		return nil, err
	}

	// Add schema version metadata and definitions.
	var fields []ast.Decl
	if g.dialect.emitSchemaKeyword {
		fields = append(fields, makeField("$schema", ast.NewString(g.cfg.Version.String())))
	}
	if len(defKeys) > 0 {
		defFields := make([]ast.Decl, 0, len(defKeys))
		for _, k := range defKeys {
			defFields = append(defFields, makeField(k.Name, g.renderDef(k)))
		}
		fields = append(fields, makeNestedField(g.dialect.refPrefix, &ast.StructLit{Elts: defFields}))
	}
	fields = append(fields, st.Elts...)

	if g.err != nil {
		return nil, g.err
	}
	// When the root schema is itself a $ref, keep it out of the same
	// schema object as $schema and the definitions for dialects that
	// would otherwise ignore those keywords.
	return isolateRef(g, makeSchemaStructLit(fields...)), nil
}

// GenerateMany is like [Generate] but generates several schemas at once,
// sharing a single pool of definitions between them.
//
// Instead of nesting a definitions block (such as $defs) inside each
// generated schema, references are emitted rooted at sharedSchemaRoot (a JSON
// Pointer such as "#/components/schemas") and the referred-to schemas are
// returned in the map, keyed by the reference name assigned by
// [GenerateConfig.NamesFunc]. Identical definitions referenced from more than
// one of the values are deduplicated into a single map entry.
//
// The returned expressions correspond one-to-one with values. They do not
// carry a $schema keyword; placing the returned schemas and shared
// definitions into a containing document is the caller's responsibility.
//
// THIS IS EXPERIMENTAL. API MIGHT CHANGE.
func GenerateMany(values []cue.Value, sharedSchemaRoot string, cfg *GenerateConfig) ([]ast.Expr, map[string]ast.Expr, error) {
	for _, v := range values {
		if err := v.Validate(); err != nil {
			return nil, nil, err
		}
	}
	g, err := newGenerator(cfg)
	if err != nil {
		return nil, nil, err
	}
	refPrefix, err := refPrefixFromRoot(sharedSchemaRoot)
	if err != nil {
		return nil, nil, err
	}
	g.dialect.refPrefix = refPrefix

	// Phase 1: build every item tree, collecting all references into the
	// single shared g.defs pool.
	rootItems := make([]internItem, len(values))
	for i, v := range values {
		rootItems[i] = g.buildRoot(v)
	}

	// Phase 2: assign names across the whole shared pool.
	defKeys, err := g.assignNames(rootItems...)
	if err != nil {
		return nil, nil, err
	}

	// Phase 3: render each root and the shared definitions.
	exprs := make([]ast.Expr, len(values))
	for i := range values {
		st, err := g.renderRoot(rootItems[i], values[i])
		if err != nil {
			return nil, nil, err
		}
		exprs[i] = isolateRef(g, makeSchemaStructLit(st.Elts...))
	}
	shared := make(map[string]ast.Expr, len(defKeys))
	for _, k := range defKeys {
		shared[k.Name] = g.renderDef(k)
	}

	if g.err != nil {
		return nil, nil, g.err
	}
	return exprs, shared, nil
}

// newGenerator returns a generator with a normalized copy of cfg.
func newGenerator(cfg *GenerateConfig) (*generator, error) {
	if cfg == nil {
		cfg = &GenerateConfig{}
	} else {
		// Prevent mutation of the argument.
		cfg = new(*cfg)
	}
	if cfg.NamesFunc == nil {
		if cfg.NameFunc != nil {
			nameFunc := cfg.NameFunc
			cfg.NamesFunc = func(refs []*CUERef) {
				for _, ref := range refs {
					ref.Name = nameFunc(ref.Inst, ref.Path)
				}
			}
		} else {
			cfg.NamesFunc = DefaultNamesFunc
		}
	}
	if cfg.Version == VersionUnknown {
		cfg.Version = VersionDraft2020_12
	}
	if cfg.DescriptionFunc == nil {
		cfg.DescriptionFunc = DefaultDescription
	}
	d, err := newGenerateDialect(cfg.Version)
	if err != nil {
		return nil, err
	}
	return &generator{
		cfg:     cfg,
		dialect: d,
		defs:    anyhash.NewMap[*CUERef, internItem](cueRefHasher{}),
		unique:  newUniqueItems(),

		describing:   make(map[any]bool),
		widenedItems: make(map[internItem]bool),
	}, nil
}

// buildRoot builds the item tree for a single root value, collecting any
// references into g.defs. It is phase 1 of generation and may be called more
// than once (by [GenerateMany]) to share a single definitions pool.
func (g *generator) buildRoot(v cue.Value) internItem {
	return g.makeItem(v, valueClosedMode(v, open))
}

// assignNames names every reference collected in g.defs which the roots
// need, returning the definition keys sorted by name. It must be called once
// after all roots have been built (phase 2). It returns a nil slice when
// there are no references.
func (g *generator) assignNames(roots ...internItem) ([]*CUERef, error) {
	g.pruneDefs(roots)
	if g.defs.Len() == 0 {
		return nil, nil
	}
	defKeys := slices.Collect(g.defs.Keys())
	slices.SortFunc(defKeys, func(k1, k2 *CUERef) int {
		return k1.Path.Compare(k2.Path)
	})
	g.cfg.NamesFunc(defKeys)
	slices.SortFunc(defKeys, func(k1, k2 *CUERef) int {
		return cmp.Compare(k1.Name, k2.Name)
	})
	if defKeys[0].Name == "" {
		return nil, fmt.Errorf("NamesFunc did not set Name field in all *CUERef values")
	}
	prev := ""
	for _, k := range defKeys {
		if k.Name == prev {
			return nil, fmt.Errorf("NamesFunc returned non-unique name %q", k.Name)
		}
		prev = k.Name
	}
	return defKeys, nil
}

// pruneDefs removes the schemas which the roots do not need.
func (g *generator) pruneDefs(roots []internItem) {
	needed := make(map[*CUERef]bool)
	g.walkItems(func(it internItem) bool {
		if k, ok := it.Value().(*CUERef); ok {
			needed[k] = true
		}
		return true
	}, roots...)
	g.defs.DeleteFunc(func(k *CUERef, _ internItem) bool {
		return !needed[k]
	})
}

// walkItems calls f once for each of the items which the roots need,
// following references, and descends into those for which f reports true.
func (g *generator) walkItems(f func(internItem) bool, roots ...internItem) {
	seen := make(map[internItem]bool)
	var visit func(internItem, *uniqueItems) internItem
	visit = func(it internItem, u *uniqueItems) internItem {
		if seen[it] {
			return it
		}
		seen[it] = true
		if !f(it) {
			return it
		}
		if k, ok := it.Value().(*CUERef); ok {
			visit(g.defs.At(k), u)
			return it
		}
		return u.apply(it, visit)
	}
	for _, root := range roots {
		visit(root, g.unique)
	}
}

// renderRoot optimizes and renders a single root item into a struct literal
// (phase 3). The value v is used only for error reporting.
func (g *generator) renderRoot(rootItem internItem, v cue.Value) (*ast.StructLit, error) {
	rootItem = optimize(rootItem, g.unique)
	expr := rootItem.Value().generate(g)

	// Check if the result is a boolean literal.
	if lit, ok := expr.(*ast.BasicLit); ok && (lit.Kind == token.TRUE || lit.Kind == token.FALSE) {
		if lit.Kind == token.FALSE {
			if g.err == nil {
				g.addError(v, fmt.Errorf("schema cannot be satisfied"))
			}
			return nil, g.err
		}
		expr = &ast.StructLit{}
	}

	st, ok := expr.(*ast.StructLit)
	if !ok {
		return nil, fmt.Errorf("expected struct literal from generate, got %T", expr)
	}
	return st, nil
}

// renderDef optimizes and renders a single shared definition.
func (g *generator) renderDef(k *CUERef) ast.Expr {
	def := optimize(g.defs.At(k), g.unique)
	return def.Value().generate(g)
}

func optimize(it internItem, u *uniqueItems) internItem {
	it = mergeAllOf(it, u)
	return enumFromConst(it, u)
}

// mergeAllOf returns the item with adjacent itemAllOf nodes
// all merged into a single itemAllOf node with all
// the conjuncts in.
func mergeAllOf(it internItem, u *uniqueItems) internItem {
	switch it1 := it.Value().(type) {
	case *itemAllOf:
		it2 := &itemAllOf{
			elems: make([]internItem, 0, len(it1.elems)),
		}
		typeIndex := -1
		var typeKind cue.Kind
		var typeSized bool
		for e := range itemConjuncts(it) {
			e = mergeAllOf(e, u)
			// Remove elements that are entirely redundant.
			if slices.Contains(it2.elems, e) {
				continue
			}
			// Every type keyword constrains the same value, so fold them
			// into the types they have in common, for example:
			// allOf(itemType(number), itemType(integer)) -> itemType(integer)
			// The CUE kinds do the work, as number is int|float.
			// A sized number folds only when the result is its own type,
			// as its format would not fit any other.
			var kind cue.Kind
			var sized bool
			switch t := e.Value().(type) {
			case *itemType:
				kind = cueKindForJSONSchemaTypes(t.kinds)
			case *itemSizedNumber:
				kind, sized = jsonSchemaTypeKinds[t.typ], true
			}
			both := typeKind & kind
			switch {
			case kind == 0:
				// Not a type keyword.
			case typeIndex < 0:
				typeIndex, typeKind, typeSized = len(it2.elems), kind, sized
			case both == 0:
				// Types with nothing in common are left as they are: the
				// conjunction already rejects everything, and collapsing it
				// to the false schema is a separate simplification.
			case typeSized && !sized && both == typeKind:
				continue
			case sized && !typeSized && both == kind:
				it2.elems[typeIndex] = e
				typeKind, typeSized = kind, true
				continue
			case !sized && !typeSized:
				typeKind = both
				it2.elems[typeIndex] = u.intern(&itemType{
					kinds: cueKindToJSONSchemaTypes(typeKind),
				})
				continue
			default:
				// A type narrowing a sized number to another type is left
				// beside it, as are two sized numbers.
			}
			it2.elems = append(it2.elems, e)
		}
		if len(it2.elems) == 1 {
			return it2.elems[0]
		}
		return u.intern(it2)
	default:
		return u.apply(it, mergeAllOf)
	}
}

func itemConjuncts(it internItem) iter.Seq[internItem] {
	return func(yield func(internItem) bool) {
		it1, ok := it.Value().(*itemAllOf)
		if !ok {
			yield(it)
			return
		}
		yieldSiblings(it1, yield)
	}
}

func yieldSiblings(it *itemAllOf, yield func(internItem) bool) bool {
	for _, e := range it.elems {
		if ae, ok := e.Value().(*itemAllOf); ok {
			if !yieldSiblings(ae, yield) {
				return false
			}
		} else {
			if !yield(e) {
				return false
			}
		}
	}
	return true
}

// enumFromConst returns the item with disjunctive
// constants replaced by itemEnum.
// For example:
//
//	anyOf(const("a"), const("b"), const("c"))
//	->
//	enum("a", "b", "c")
func enumFromConst(it0 internItem, u *uniqueItems) internItem {
	switch it := it0.Value().(type) {
	case *itemAnyOf:
		if slices.ContainsFunc(it.elems, func(it internItem) bool {
			_, ok := it.Value().(*itemConst)
			return !ok
		}) {
			// They're not all consts, so return as-is.
			return it0
		}
		// All items are const. We can make an enum from this.
		// TODO this doesn't cover cases where there are some
		// const values and some non-concrete values.
		it1 := &itemEnum{
			values: make([]ast.Expr, 0, len(it.elems)),
		}
		for _, e := range it.elems {
			it1.values = append(it1.values, e.Value().(*itemConst).value)
		}
		return u.intern(it1)
	default:
		return u.apply(it0, enumFromConst)
	}
}

type generator struct {
	cfg *GenerateConfig

	// dialect describes how the target schema version renders the
	// item tree.
	dialect generateDialect

	// err holds any errors accumulated during translation.
	err errors.Error

	// defs holds any definitions made during the course of generation,
	// indexed by the CUE reference package/path.
	defs *anyhash.Map[*CUERef, internItem]

	// unique ensures that all items are comparable with
	// simple equality.
	unique *uniqueItems

	// redirectFrom and redirectTo are set temporarily when inlining
	// a non-definition into a closed definition. References to
	// redirectFrom are resolved as redirectTo instead, so that
	// recursive self-references within the inlined body generate
	// $ref to the enclosing definition rather than the open
	// non-definition.
	//
	// When a redirect is active, other non-definitions encountered
	// in a closed context are also inlined at the property level
	// (handling mutual recursion). inliningNonDef prevents unbounded
	// recursion by limiting property-level inlining to one level deep.
	redirectFrom   *CUERef
	redirectTo     *CUERef
	inliningNonDef bool

	// describing holds the references being described in place within the
	// schema being generated, to end cycles through them: an [adt.Expr] in
	// [generator.makeEvaluatedItem], a [refPath] in [generator.makeStructItem].
	describing map[any]bool

	// widenedItems caches the answers of [generator.isWidened].
	widenedItems map[internItem]bool
}

// addError records err at the path and position of pos, keeping its positions.
func (g *generator) addError(pos cue.Value, err error) {
	e := &valueError{pos: pos.Pos()}
	for _, sel := range pos.Path().Selectors() {
		e.path = append(e.path, sel.String())
	}
	g.err = errors.Append(g.err, errors.Wrap(e, err))
}

// valueError places an error from [generator.addError] at the value at fault.
type valueError struct {
	pos  token.Pos
	path []string
	errors.Message
}

func (e *valueError) Path() []string              { return e.path }
func (e *valueError) Position() token.Pos         { return e.pos }
func (e *valueError) InputPositions() []token.Pos { return nil }

// isDefinition reports whether the given path represents a definition,
// which is indicated by a selector for a definition, hidden or not.
func isDefinition(path cue.Path) bool {
	for _, sel := range path.Selectors() {
		if sel.IsDefinition() {
			return true
		}
	}
	return false
}

func (g *generator) addErrorf(pos cue.Value, f string, a ...any) {
	g.addError(pos, fmt.Errorf(f, a...))
}

// makeItem returns an item representing the JSON Schema
// for v in naive form.
func (g *generator) makeItem(v cue.Value, mode closedMode) internItem {
	it := g.unique.intern(g.makeItem0(v, mode))

	if desc := g.cfg.DescriptionFunc(v); desc != "" {
		it = g.unique.intern(&itemDescription{description: desc, elem: it})
	}
	return it
}

func (g *generator) makeItem0(v cue.Value, mode closedMode) item {
	if b := value.Vertex(v).Bottom(); b != nil && b.CloseCheck {
		// A field which closedness forbids, such as in an evaluated
		// disjunction arm, allows no value.
		return &itemFalse{}
	}
	op, args := v.Expr()
	switch op {
	case cue.NoOp:
		if len(args) == 1 {
			// The value to describe: v itself, or the sole surviving arm of a
			// disjunction whose default the arm subsumes. In the latter case v
			// is not concrete, so it must not be inspected as a struct below.
			v = args[0]
		}
		fallthrough
	case cue.SelectorOp:
		pkg, path := v.ReferencePath()
		if !pkg.Exists() {
			break
		}
		// Check if this is a reference to a known validator function.
		// For example, list.UniqueItems (without parens) should be treated
		// the same as list.UniqueItems().
		if it := g.makeCallItem(v, []cue.Value{v}, mode); it != nil {
			return it
		}
		// It's a reference: generate a definition for it.
		// TODO Not all references need or should have a definition; we
		// could add a Config.NeedsDefinition function to determine that.
		// Lookup path directly rather than following v
		// so that we get to see the reference in isolation
		// and can follow its value even if it's a reference itself.
		v1 := pkg.LookupPath(path)
		if !v1.Exists() {
			// The path cannot be looked up when it crosses a disjunction,
			// as for a definition declared beside one and referenced from
			// an arm, so follow the reference itself instead.
			if d := cue.Dereference(v); d != v && d.Exists() {
				v1 = d
			} else {
				g.addErrorf(v, "reference %v not found", path)
			}
		}
		v = v1
		ref := &CUERef{
			Inst: pkg,
			Path: path,
		}
		if actualRef, _, ok := g.defs.Get2(ref); ok {
			if g.redirectFrom != nil && mode != open {
				if (cueRefHasher{}).Equal(ref, g.redirectFrom) {
					return g.redirectTo
				}
				if !isDefinition(path) && !g.inliningNonDef {
					g.inliningNonDef = true
					result := g.makeItem0(v, mode)
					g.inliningNonDef = false
					return result
				}
			}
			return actualRef
		}
		g.defs.Set(ref, internItem{}) // Prevent infinite loops on cycles.
		defMode := open
		if isDefinition(path) {
			defMode = closedRecursively
		}
		defItem := g.makeDefItem(v, defMode)
		if defMode != open {
			if innerRef, ok := defItem.Value().(*CUERef); ok && !isDefinition(innerRef.Path) {
				savedFrom, savedTo := g.redirectFrom, g.redirectTo
				g.redirectFrom = innerRef
				g.redirectTo = ref
				defItem = g.makeDefItem(innerRef.Inst.LookupPath(innerRef.Path), defMode)
				g.redirectFrom, g.redirectTo = savedFrom, savedTo
			}
		}
		g.defs.Set(ref, defItem)
		if g.redirectFrom != nil && mode != open && !isDefinition(path) && !g.inliningNonDef {
			g.inliningNonDef = true
			result := g.makeItem0(v, mode)
			g.inliningNonDef = false
			return result
		}
		return ref
	case cue.AndOp:
		if it := g.makeSizedNumberItem(v); it != nil {
			return it
		}
		if v.Kind() == cue.StructKind {
			// It's a conjunction of structs: we want to see all the
			// top level fields in one coherent view because JSON
			// Schema requires `additionalProperties` to be at the
			// same level as `properties`.
			return &itemAllOf{
				elems: []internItem{
					g.unique.intern(g.makeStructItem(v, mode)),
					g.unique.intern(&itemType{kinds: []string{"object"}}),
				},
			}
		}
		if v.IncompleteKind() == cue.ListKind {
			// It's a conjunction of lists: likewise, see all the
			// positional constraints in one coherent view, so that a
			// literal prefix in one arm and index patterns in another
			// (see [constraintPrefixItems]) end up in a single
			// prefixItems keyword rather than one per arm. Validator
			// calls such as list.MaxItems aren't visible in that view,
			// so they're still processed individually.
			if validators, ok := g.listValidators(args, mode); ok {
				elems := []internItem{
					g.unique.intern(g.makeListItem(v, mode, validators)),
				}
				return &itemAllOf{elems: append(elems, validators...)}
			}
		}
		// TODO technically the closedness mode should be passed down
		// through conjunctions, but we don't do that because we have the
		// case above for passing it down for struct kinds, and when the
		// kind isn't a struct kind, closedness either doesn't matter
		// (it's a scalar) or it's some kind of disjunction, in which
		// case passing it down actually makes things worse because
		// we'll push the `additionalProperties: false` down into
		// individual arms of the conjunction, resulting in rejection of
		// valid data. Better to be overly lax than too strict.
		// To fix this properly, we'd probably need to lift all the fields from
		// within the arms of the conjunction to the top level so that
		// we can apply additionalProperties to them all at once.
		return &itemAllOf{
			elems: mapSlice(args, func(v cue.Value) internItem { return g.makeItem(v, open) }),
		}
	case cue.OrOp:
		evaluated := value.Vertex(v).IsData()
		return &itemAnyOf{
			elems: mapSlice(args, func(v cue.Value) internItem {
				if evaluated {
					// Arms from makeEvaluatedItem have lost the
					// definitions which closed them.
					return g.makeItem(v, valueClosedMode(v, mode))
				}
				return g.makeItem(v, mode)
			}),
		}
	case cue.SpreadOp:
		// SpreadOp opens its operand (e.g. #T...). The struct processing
		// after this switch handles it correctly by iterating the spread's fields.
		// Note: the reason this works is because this causes the logic
		// to ignore whether the spread value is a reference or not.
	case cue.RegexMatchOp,
		cue.NotRegexMatchOp:
		re, err := args[0].String()
		if err != nil {
			g.addError(args[0], err)
			return &itemFalse{}
		}
		str := &itemType{kinds: []string{"string"}}
		re, err = ecmaRegexp(re)
		if errors.Is(err, errUnsupportedRegexp) {
			// Better to be overly lax than too strict.
			return g.widened(str)
		}
		if err != nil {
			g.addError(args[0], err)
			return &itemFalse{}
		}
		m := g.unique.intern(&itemPattern{
			regexp: re,
		})
		if op == cue.NotRegexMatchOp {
			m = g.unique.intern(&itemNot{
				elem: m,
			})
		}
		return &itemAllOf{
			elems: []internItem{g.unique.intern(str), m},
		}
	case cue.EqualOp,
		cue.NotEqualOp:
		if len(args) > 1 {
			// Binary operations can't be expressed in JSON Schema.
			break
		}
		if !args[0].IsConcrete() {
			// If it's not concrete, we can't represent it in JSON Schema
			// so accept anything.
			return &itemUnknown{}
		}
		syntax := args[0].Syntax()
		expr, ok := syntax.(ast.Expr)
		if !ok {
			g.addError(args[0], fmt.Errorf("expected expression from Syntax, got %T", syntax))
			return &itemFalse{}
		}
		it := g.unique.intern(&itemConst{
			value: expr,
		})
		if op == cue.EqualOp {
			return it.Value()
		}
		not := &itemNot{elem: it}
		if args[0].Kind() != cue.NullKind && v.IncompleteKind() != cue.TopKind {
			// The bound also restricts the kind, which the schema leaves out.
			return g.widened(not)
		}
		return not
	case cue.LessThanOp,
		cue.LessThanEqualOp,
		cue.GreaterThanOp,
		cue.GreaterThanEqualOp:
		if len(args) > 1 {
			// Binary operations can't be expressed in JSON Schema.
			break
		}
		if !args[0].IsConcrete() {
			// The bound refers to a non-concrete value (for example a
			// bound on another field), so it can't be expressed in JSON
			// Schema; accept anything.
			return &itemUnknown{}
		}
		switch kind := args[0].Kind(); kind {
		case cue.FloatKind, cue.IntKind:
			syntax := args[0].Syntax()
			n, ok := syntax.(ast.Expr)
			if !ok {
				g.addError(args[0], fmt.Errorf("expected expression from Syntax, got %T", syntax))
				return &itemFalse{}
			}
			return &itemAllOf{
				elems: []internItem{
					g.unique.intern(&itemBounds{
						constraint: op,
						n:          n,
					}),
					g.unique.intern(&itemType{
						kinds: []string{"number"},
					}),
				},
			}
		case cue.StringKind:
			// Can't express bounds on strings in JSON Schema
			return g.widened(&itemType{
				kinds: cueKindToJSONSchemaTypes(kind),
			})
		default:
			g.addError(args[0], fmt.Errorf("bad argument to unary comparison"))
			return &itemFalse{}
		}
	case cue.CallOp:
		if it := g.makeCallItem(v, args, mode); it != nil {
			return it
		}
		if v.IsConcrete() {
			// The call isn't a known validator but it evaluated to a
			// concrete value (for example hex.Encode(a)), so fall through
			// and emit that value as a const.
			break
		}
		// For unknown functions, accept anything rather than fail.
		// This allows for gradual implementation of more function types.
		return &itemUnknown{}
	}
	if ref := unfollowedRef(v); (ref != nil || op == cue.SelectorOp || op == cue.IndexOp) && !value.Vertex(v).IsData() {
		// An index, a let or an embedding like `{#A}` may hide a disjunction,
		// a validator or closedness. IsData skips its evaluated copy.
		return g.makeEvaluatedItem(v, ref, valueClosedMode(v, mode))
	}
	if !v.IsNull() {
		// We want to encode null as {type: "null"} not {const: null}
		// so then there's a possibility of collapsing it together in
		// the same type keyword.
		if e, ok := g.constExpr(v, mode); ok {
			return &itemConst{
				value: e,
			}
		}
	}
	kind := v.IncompleteKind()
	if kind == cue.BottomKind && isIncompleteStruct(v) {
		// A struct containing a comprehension whose condition cannot be
		// resolved (for example `if someBool { ... }` where someBool is
		// not concrete) reports a bottom kind even though it is
		// structurally a struct. Treat it as a struct so that its known
		// fields are still emitted rather than producing an empty schema.
		kind = cue.StructKind
	}
	exact := isExactKind(v, kind)
	if kind == cue.TopKind {
		if exact {
			return &itemTrue{}
		}
		return &itemUnknown{}
	}
	var it item // additional constraints for some known types.
	switch kind {
	case cue.StructKind:
		it = g.makeStructItem(v, mode)
	case cue.ListKind:
		it = g.makeListItem(v, mode, nil)
	case cue.BytesKind:
		it = &itemBytes{}
	}
	var elems []internItem
	if kinds := cueKindToJSONSchemaTypes(kind); len(kinds) > 0 {
		elems = append(elems, g.unique.intern(&itemType{
			kinds: kinds,
		}))
	}
	if it != nil {
		elems = append(elems, g.unique.intern(it))
	}
	if !exact {
		elems = append(elems, g.unique.intern(&itemUnknown{}))
	}
	switch len(elems) {
	case 0:
		return &itemTrue{}
	case 1:
		return elems[0].Value()
	}
	return &itemAllOf{
		elems: elems,
	}
}

// isExactKind reports whether the schema for kind describes v exactly,
// other than by the fields or elements of a struct or list.
func isExactKind(v cue.Value, kind cue.Kind) bool {
	if kind == cue.BytesKind || (kind&cue.NumberKind == cue.FloatKind) {
		// JSON has neither bytes nor a distinct type for floats.
		return false
	}
	switch adt.Unwrap(value.Vertex(v)).(type) {
	case *adt.Top, *adt.BasicType, *adt.Null, *adt.Vertex:
		return true
	}
	return false
}

// makeDefItem returns the item for the schema of a reference to v.
// The schema must not depend on where it is first referenced from,
// so the cycles being ended there do not apply to it.
func (g *generator) makeDefItem(v cue.Value, mode closedMode) internItem {
	defer func(saved map[any]bool) { g.describing = saved }(g.describing)
	g.describing = make(map[any]bool)
	return g.makeItem(v, mode)
}

// makeEvaluatedItem describes v by its evaluated value, or by an [itemUnknown]
// when v refers back to itself through ref, keeping a defer out of makeItem0.
func (g *generator) makeEvaluatedItem(v cue.Value, ref adt.Expr, mode closedMode) item {
	if ref != nil {
		if g.describing[ref] {
			return &itemUnknown{}
		}
		g.describing[ref] = true
		defer delete(g.describing, ref)
	}
	return g.makeItem0(v.Eval(), mode)
}

// unfollowedRef returns the single reference which v is defined by,
// such as an index or a let, or nil.
func unfollowedRef(v cue.Value) adt.Expr {
	c, n := value.Vertex(v).SingleConjunct()
	if n != 1 {
		return nil
	}
	e := c.Expr()
	if _, ok := e.(adt.Resolver); !ok {
		return nil
	}
	return e
}

// constExpr returns the "constant" value of a given
// cue value. There are a few possible ways to represent
// a JSON Schema const in CUE; some examples:
//
//	true
//	==true
//	close({a!: true})	// Note: this is the representation Extract uses
//	[==true]
//	[true]
//
// There's some overlap here with the unary == treatment
// in [generator.makeItem0] but in that case we know that
// the argument must be constant, and in this case we don't.
func (g *generator) constExpr(v cue.Value, mode closedMode) (ast.Expr, bool) {
	// Check for unary == operator (e.g., ==1, ==true)
	op, args := v.Expr()
	if op == cue.EqualOp && len(args) == 1 {
		// It's a unary equals: the argument must be concrete and
		// there's no need to use [generator.constExpr] any more.
		syntax := args[0].Syntax()
		expr, ok := syntax.(ast.Expr)
		return expr, ok
	}

	switch kind := v.Kind(); kind {
	case cue.BottomKind:
		return nil, false
	case cue.StructKind:
		if mode == open || v.LookupPath(cue.MakePath(cue.AnyString)).Exists() {
			// Open struct is not const.
			return nil, false
		}
		// Closed struct: all fields must be required (no optional fields)
		// and we need to recursively check all field values are const
		iter, err := v.Fields(cue.Optional(true), cue.Patterns(true))
		if err != nil {
			return nil, false
		}
		var fields []ast.Decl
		for iter.Next() {
			sel := iter.Selector()
			// All fields must be required for the struct to be const
			if sel.ConstraintType() != cue.RequiredConstraint {
				return nil, false
			}
			// Recursively check if the field value is const
			fieldExpr, ok := g.constExpr(iter.Value(), mode)
			if !ok {
				return nil, false
			}
			// Create a regular field (not required marker)
			fields = append(fields, makeField(sel.Unquoted(), fieldExpr))
		}
		return &ast.StructLit{Elts: fields}, true
	case cue.ListKind:
		if v.LookupPath(cue.MakePath(cue.AnyIndex)).Exists() {
			// Open list is not const.
			return nil, false
		}
		// Closed list: recursively check all elements are const
		iter, err := v.List()
		if err != nil {
			return nil, false
		}
		var elems []ast.Expr
		for iter.Next() {
			elemExpr, ok := g.constExpr(iter.Value(), mode)
			if !ok {
				return nil, false
			}
			elems = append(elems, elemExpr)
		}
		return &ast.ListLit{Elts: elems}, true
	}
	// For other kinds (atoms), if it's concrete, return its syntax.
	if !v.IsConcrete() {
		return nil, false
	}
	if expr, ok := v.Syntax(cue.Final()).(ast.Expr); ok {
		return expr, true
	}
	// Shouldn't happen, because for concrete atoms with Final,
	// the result should never need to be a file with imports.
	return nil, false
}

// sizedNumber describes the JSON Schema type and format used to represent a
// sized numeric builtin type in the OpenAPI dialect.
type sizedNumber struct {
	typ    string
	format string
}

// sizedNumberFormats maps the CUE sized numeric builtin types to their
// OpenAPI type and format. uint32/uint64 have no OpenAPI format and so are
// left to be expressed via their bounds.
var sizedNumberFormats = map[string]sizedNumber{
	"int32":   {"integer", "int32"},
	"int64":   {"integer", "int64"},
	"float32": {"number", "float"},
	"float64": {"number", "double"},
}

// makeSizedNumberItem returns an item representing a value that is exactly one
// of the sized numeric builtin types (int32, int64, float32, float64) when the
// dialect expresses these with a format keyword. It returns nil otherwise, so
// the value is rendered via its numeric bounds instead.
//
// The type is recognized via v.Syntax(cue.Final()), which reports the builtin
// name for a value whose bounds match one of the sized types exactly. A value
// with tighter bounds (for example int32 & <=100) is not an identifier and so
// is not matched.
func (g *generator) makeSizedNumberItem(v cue.Value) item {
	if !g.dialect.numericFormats {
		return nil
	}
	switch v.IncompleteKind() {
	case cue.IntKind, cue.FloatKind, cue.NumberKind:
	default:
		return nil
	}
	id, ok := v.Syntax(cue.Final()).(*ast.Ident)
	if !ok {
		return nil
	}
	f, ok := sizedNumberFormats[id.Name]
	if !ok {
		return nil
	}
	return &itemSizedNumber{typ: f.typ, format: f.format}
}

// stringFormatItem returns an item for a string with the given format.
func (g *generator) stringFormatItem(format string) item {
	return &itemAllOf{
		elems: []internItem{
			g.unique.intern(&itemType{kinds: []string{"string"}}),
			g.unique.intern(&itemFormat{format: format}),
		},
	}
}

func (g *generator) makeCallItem(v cue.Value, args []cue.Value, mode closedMode) item {
	if len(args) < 1 {
		// Invalid call - not enough arguments
		g.addError(v, fmt.Errorf("call operation with no function"))
		return &itemFalse{}
	}

	// Get the function name from the first argument.
	// TODO this might need rethinking if/when functions become more of
	// a first class thing within CUE.
	funcName := fmt.Sprint(args[0])
	switch funcName {
	case "error()", "error":
		// Explicit error: don't add an error to g but map it to a `false` schema.
		// See https://github.com/cue-lang/cue/issues/4133 for why
		// we include "error()" as well as "error"
		return &itemFalse{}
	case "close":
		if mode == open {
			mode = closed
		}
		return g.makeItem(args[1], mode).Value()
	case "strings.MinRunes":
		if len(args) != 2 {
			g.addError(v, fmt.Errorf("strings.MinRunes expects 1 argument, got %d", len(args)-1))
			return &itemFalse{}
		}
		n, err := args[1].Int64()
		if err != nil {
			g.addError(args[1], err)
			return &itemFalse{}
		}
		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"string"}}),
				g.unique.intern(&itemLengthBounds{constraint: cue.GreaterThanEqualOp, n: int(n)}),
			},
		}

	case "strings.MaxRunes":
		if len(args) != 2 {
			g.addError(v, fmt.Errorf("strings.MaxRunes expects 1 argument, got %d", len(args)-1))
			return &itemFalse{}
		}
		n, err := args[1].Int64()
		if err != nil {
			g.addError(args[1], err)
			return &itemFalse{}
		}
		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"string"}}),
				g.unique.intern(&itemLengthBounds{constraint: cue.LessThanEqualOp, n: int(n)}),
			},
		}

	case "math.MultipleOf":
		if len(args) != 2 {
			g.addError(v, fmt.Errorf("math.MultipleOf expects 1 argument, got %d", len(args)-1))
			return &itemFalse{}
		}
		n, err := args[1].Float64()
		if err != nil {
			g.addError(args[1], err)
			return &itemFalse{}
		}
		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"number"}}),
				g.unique.intern(&itemMultipleOf{n: n}),
			},
		}

	case "time.Format":
		if len(args) != 2 {
			g.addError(v, fmt.Errorf("time.Format expects 1 argument, got %d", len(args)-1))
			return &itemFalse{}
		}
		layout, err := args[1].String()
		if err != nil {
			// TODO should we just fall back to type=string if we
			// can't determine the concrete format?
			g.addError(args[1], err)
			return &itemFalse{}
		}
		// Convert CUE time layout to JSON Schema format
		var format string
		switch layout {
		case time.RFC3339, time.RFC3339Nano:
			format = "date-time"
		case time.DateOnly:
			format = "date"
		case time.TimeOnly:
			format = "time"
		default:
			// For other layouts, we can't express them in JSON Schema
			// but at least we know it's a string.
			return g.widened(&itemType{kinds: []string{"string"}})
		}
		return g.stringFormatItem(format)
	case "regexp.Valid", "regexp.Valid()":
		if len(args) != 1 {
			return nil // a call such as regexp.Valid(x) is a bool, not a validator
		}
		// Go and ECMA-262 syntax differ, but no dialect requires asserting formats.
		return g.stringFormatItem("regex")
	case "list.UniqueItems", "list.UniqueItems()":
		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"array"}}),
				g.unique.intern(&itemUniqueItems{}),
			},
		}
	case "list.MinItems", "list.MaxItems":
		if len(args) != 2 {
			g.addError(v, fmt.Errorf("%s expects 1 argument, got %d", funcName, len(args)-1))
			return &itemFalse{}
		}
		n, err := args[1].Int64()
		if err != nil {
			g.addError(args[1], err)
			return &itemFalse{}
		}
		var constraint cue.Op
		if funcName == "list.MinItems" {
			constraint = cue.GreaterThanEqualOp
		} else {
			constraint = cue.LessThanEqualOp
		}
		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"array"}}),
				g.unique.intern(&itemItemsBounds{constraint: constraint, n: int(n)}),
			},
		}

	case "struct.MinFields", "struct.MaxFields":
		if len(args) != 2 {
			g.addError(v, fmt.Errorf("%s expects 1 argument, got %d", funcName, len(args)-1))
			return &itemFalse{}
		}
		n, err := args[1].Int64()
		if err != nil {
			g.addError(args[1], err)
			return &itemFalse{}
		}
		var constraint cue.Op
		if funcName == "struct.MinFields" {
			constraint = cue.GreaterThanEqualOp
		} else {
			constraint = cue.LessThanEqualOp
		}
		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"object"}}),
				g.unique.intern(&itemPropertyBounds{constraint: constraint, n: int(n)}),
			},
		}

	case "list.MatchN":
		// list.MatchN is generated by Extract for the contains keyword.
		// - list.MatchN(>=N, schema) represents contains with minContains: N
		// - list.MatchN(>=N & <=M, schema) represents contains with minContains: N and maxContains: M
		if len(args) != 3 {
			// Unrecognized form, accept anything
			return &itemUnknown{}
		}

		// Parse the constraint from the first argument
		constraintVal := args[1]
		var minVal, maxVal *int64

		op, opArgs := constraintVal.Expr()
		switch op {
		case cue.NoOp:
			// It's a simple expression, could be a literal or something more complex
			// Try to parse as an int literal for the minimum
			n, err := constraintVal.Int64()
			if err == nil {
				minVal = new(n)
			} else {
				// Not a simple integer, accept anything
				return &itemUnknown{}
			}
		case cue.GreaterThanEqualOp:
			// >=N constraint for minimum
			if len(opArgs) != 1 {
				return &itemUnknown{}
			}
			n, err := opArgs[0].Int64()
			if err != nil {
				return &itemUnknown{}
			}
			minVal = new(n)
		case cue.AndOp:
			// Could be >=N & <=M
			if len(opArgs) != 2 {
				return &itemUnknown{}
			}
			// First operand should be >=N
			op1, op1Args := opArgs[0].Expr()
			if op1 != cue.GreaterThanEqualOp || len(op1Args) != 1 {
				return &itemUnknown{}
			}
			n, err := op1Args[0].Int64()
			if err != nil {
				return &itemUnknown{}
			}
			minVal = new(n)

			// Second operand should be <=M
			op2, op2Args := opArgs[1].Expr()
			if op2 != cue.LessThanEqualOp || len(op2Args) != 1 {
				return &itemUnknown{}
			}
			n, err = op2Args[0].Int64()
			if err != nil {
				return &itemUnknown{}
			}
			maxVal = new(n)
		default:
			// Unknown constraint pattern, accept anything
			return &itemUnknown{}
		}

		// Get the schema element from the second argument
		// Check if it's bottom first (which represents "contains: false")
		// to avoid adding errors to the generator.
		var elem internItem
		elemVal := args[2]
		if err := elemVal.Err(); err != nil {
			// Bottom value - represents "contains: false"
			elem = g.unique.intern(&itemFalse{})
		} else {
			elem = g.makeItem(elemVal, open)
		}

		return &itemAllOf{
			elems: []internItem{
				g.unique.intern(&itemType{kinds: []string{"array"}}),
				g.unique.intern(&itemContains{elem: elem, min: minVal, max: maxVal}),
			},
		}

	case "matchN":
		// matchN is generated by Extract for oneOf, anyOf, allOf, and not.
		// - matchN(1, [a, b, c, ...]) represents oneOf
		// - matchN(0, [x]) represents not
		// - matchN(>=1, [a, b, c, ...]) represents anyOf
		// - matchN(N, [a, b, c, ...]) where N == len(list) represents allOf
		if len(args) != 3 {
			// Unrecognized form, accept anything
			return &itemUnknown{}
		}

		constraintVal, listVal := args[1], args[2]

		var items []internItem
		for i := 0; ; i++ {
			// Unfortunately https://github.com/cue-lang/cue/issues/4132 means
			// that we cannot iterate over elements of the list with listVal.List
			// when there are error elements (which there could be, as [Extract]
			// can generate explicit errors), but we _can_ use [cue.Value.LookupPath]
			// to look up explicit indexes.
			v := listVal.LookupPath(cue.MakePath(cue.Index(i)))
			if !v.Exists() {
				break
			}
			items = append(items, g.makeItem(v, open))
		}
		// Extract the list of items from the second argument.

		// Determine which combinator to use based on the constraint
		// It can be a literal int (0, 1, N) or a unary expression (>=1).
		op, opArgs := constraintVal.Expr()
		switch op {
		case cue.NoOp:
			// It's a simple integer literal
			n, err := constraintVal.Int64()
			if err != nil {
				// Not an integer, accept anything
				return &itemUnknown{}
			}
			switch n {
			case 0:
				// matchN(0, [x]) represents not
				if len(items) != 1 {
					// Unexpected form, accept anything
					return &itemUnknown{}
				}
				return &itemNot{elem: items[0]}
			case 1:
				if len(items) == 0 {
					return &itemFalse{}
				}
				// matchN(1, [a, b, c, ...]) represents oneOf
				return &itemOneOf{elems: items}
			default:
				// matchN(N, [...]) where N == len(list) represents allOf
				if int(n) == len(items) {
					return &itemAllOf{elems: items}
				}
				// Unknown matchN pattern, accept anything
				return &itemUnknown{}
			}

		case cue.GreaterThanEqualOp:
			// matchN(>=1, [a, b, c, ...]) represents anyOf
			if len(opArgs) != 1 {
				return &itemUnknown{}
			}
			n, err := opArgs[0].Int64()
			if err != nil || n != 1 {
				// Unknown matchN pattern, accept anything
				return &itemUnknown{}
			}
			if len(items) == 0 {
				return &itemFalse{}
			}
			return &itemAnyOf{elems: items}

		default:
			// Unknown operator, accept anything
			return &itemUnknown{}
		}

	case "matchIf":
		// matchIf is generated by Extract for if/then/else constraints.
		// - matchIf(ifExpr, thenExpr, elseExpr)
		if len(args) != 4 {
			// Unrecognized form, accept anything
			return &itemUnknown{}
		}

		return &itemIfThenElse{
			ifElem:   g.makeItem(args[1], open),
			thenElem: g.makeItem(args[2], open),
			elseElem: g.makeItem(args[3], open),
		}

	default:
		return nil
	}
}

func (g *generator) makeStructItem(v cue.Value, mode closedMode) item {
	props := itemProperties{
		properties:        make(map[string]internItem),
		patternProperties: make(map[string]internItem),
	}
	required := make(map[string]bool)

	allOf := &itemAllOf{}
	addProperty := func(fieldName string, it internItem) {
		props.properties[fieldName] = join(props.properties[fieldName], it, g.unique)
	}
	addPatternProperty := func(pattern string, it internItem) {
		props.patternProperties[pattern] = join(props.patternProperties[pattern], it, g.unique)
	}
	hasUniversalConstraint := false
	recursive, widened := false, false
	for v := range valueConjuncts(v) {
		pkg, path := v.ReferencePath()
		// In a closed context, inline non-definition references so
		// their properties become local to additionalProperties.
		inline := pkg.Exists() && mode != open && !isDefinition(path) && v.Kind() == cue.StructKind
		var inlined refPath
		if inline {
			inlined = refPath{refRoot(pkg), path.String()}
			if g.describing[inlined] {
				// The field refers back to itself, so it cannot be
				// inlined in full: leave this level open.
				inline, recursive = false, true
			}
		}
		if inline {
			v = pkg.LookupPath(path)
		} else if pkg.Exists() || (v.Kind() != cue.StructKind && !isIncompleteStruct(v)) {
			// This conjunct is a reference or some other non-struct literal.
			// Let's keep it as such.
			allOf.elems = append(allOf.elems, g.makeItem(v, open))
			continue
		}
		iter, err := v.Fields(cue.Optional(true), cue.Patterns(true))
		if err != nil {
			g.addError(v, err)
			return &itemFalse{}
		}
		if inline {
			g.describing[inlined] = true
		}
		type pat struct {
			pattern     *regexp.Regexp
			constraints map[internItem]bool
		}
		// patternConstraints keeps track of the pattern constraints in this
		// particular conjunct so we can remove them from the individual fields.
		var patternConstraints []pat
	outer:
		for iter.Next() {
			sel := iter.Selector()
			switch sel.ConstraintType() {
			case cue.PatternConstraint:
				re, ecmaRe, ok := regexpForValue(sel.Pattern())
				if ok {
					if re.String() == "" && acceptsAllString(sel.Pattern()) {
						// Record the fact that we've seen a universal constraint
						// because then we know that LookupPath(AnyString)
						// will return it.
						hasUniversalConstraint = true
					}
					constraint := g.makeItem(iter.Value(), mode.descend())
					addPatternProperty(ecmaRe, constraint)
					p := pat{
						pattern:     re,
						constraints: make(map[internItem]bool),
					}
					for c := range itemConjuncts(constraint) {
						p.constraints[c] = true
					}
					patternConstraints = append(patternConstraints, p)
				} else {
					// We can't express the constraint in JSON Schema, and it
					// might cover any number of possible labels, so the
					// only thing we can do is treat the whole thing as explicitly
					// open.
					// TODO a conjunction of =~ and !~, which the decoder
					// produces for additionalProperties and leading lookaheads,
					// could become ECMA-262 lookaheads such as ^(?![\s\S]*?A).
					addPatternProperty("", g.unique.intern(&itemTrue{}))
					widened = true
				}
				continue outer
			case cue.OptionalConstraint:
			case cue.RequiredConstraint:
				required[sel.Unquoted()] = true
			default:
				// It's a regular field. If it's concrete, then we can
				// consider the field to be optional because it's OK
				// to omit it. Otherwise it'll be required.
				if err := iter.Value().Validate(cue.Concrete(true)); err != nil {
					required[sel.Unquoted()] = true
				}
			}
			propItem := g.makeItem(iter.Value(), mode.descend())
			fieldName := sel.Unquoted()
			if len(patternConstraints) == 0 {
				addProperty(fieldName, propItem)
				continue
			}
			// There are pattern constraints which will have been unified in with
			// the constraints of any matching field. They're redundant with
			// respect to patternProperties, so remove them.
			// This has the potential to remove explicit constraints on the fields
			// themselves, but this will not change behavior, just result in a slightly
			// smaller resulting schema.
			allof, ok := propItem.Value().(*itemAllOf)
			if !ok || len(allof.elems) <= 1 {
				// No possibility of removing any conjuncts.
				addProperty(fieldName, propItem)
				continue
			}
			var elems []internItem
			for _, c := range patternConstraints {
				if !c.pattern.MatchString(fieldName) {
					continue
				}
				if elems == nil {
					elems = slices.Collect(itemConjuncts(propItem))
				}
				// We've found a pattern constraint that unifies with the field name.
				// Its constraint will have been added to this property's constraints
				// but are redundant, so remove them.
				elems = slices.DeleteFunc(elems, func(it internItem) bool {
					return c.constraints[it]
				})
			}
			if len(elems) == 0 {
				propItem = g.unique.intern(&itemTrue{})
			} else {
				propItem = g.unique.intern(&itemAllOf{elems: elems})
			}
			addProperty(fieldName, propItem)
		}
		if inline {
			delete(g.describing, inlined)
		}
	}

	ellipsis := v.LookupPath(cue.MakePath(cue.AnyString))
	if ellipsis.Exists() && !hasUniversalConstraint {
		constraint := g.makeItem(ellipsis, mode.descend())
		if admitsAny(constraint) {
			// `... _` is indistinguishable from `[_]: _` so set it as a
			// pattern property so we can treat it uniformly.
			addPatternProperty("", constraint)
		} else {
			// Note: currently this will never happen as the CUE evaluator
			// does not support `... T` in structs.
			props.additionalProperties = constraint
		}
	}

	if constraint, ok := props.patternProperties[""]; (ok && admitsAny(constraint)) || len(props.properties) == 0 {
		// There's a universal pattern constraint and either no
		// properties or we accept anything. In both these cases it's
		// not possible to tell the difference between
		// `additionalProperties` (only applies to properties not
		// explicitly mentioned) and `patternProperties` (applies to all
		// properties regardless), so use `additionalProperties` in
		// preference as it's a little shorter and arguably more
		// obvious.
		props.additionalProperties = join(props.additionalProperties, constraint, g.unique)
		delete(props.patternProperties, "")
	}
	if mode != open && !recursive && !g.cfg.ExplicitOpen && props.additionalProperties.Value() == nil {
		// Note: additionalProperties is lexical (applies only to fields
		// it's directly adjacent to) so it only makes sense to apply it
		// when the struct is genuinely empty or there are properties locally.
		if len(props.properties) > 0 || len(allOf.elems) == 0 {
			props.additionalProperties = g.unique.intern(&itemFalse{})
		}
	}
	props.required = slices.Sorted(maps.Keys(required))
	hasObjectConstraints :=
		len(props.properties) > 0 ||
			len(props.required) > 0 ||
			len(props.patternProperties) > 0 ||
			props.additionalProperties.Value() != nil
	if recursive || widened {
		allOf.elems = append(allOf.elems, g.unique.intern(&itemUnknown{}))
	}
	if len(allOf.elems) > 0 {
		if !hasObjectConstraints {
			return allOf
		}
		allOf.elems = append(allOf.elems, g.unique.intern(&props))
		return allOf
	}
	if hasObjectConstraints {
		return &props
	}
	return &itemTrue{}
}

// makeListItem returns the item for the list v, given the validators next to
// it, which may bound its length.
func (g *generator) makeListItem(v cue.Value, mode closedMode, validators []internItem) item {
	// A list is closed only when its length is known exactly. Anything
	// else (an ellipsis, a list validator, or a value holding index
	// pattern constraints only) is treated as open: wrongly closing a
	// list would reject data that the CUE value accepts.
	closed := !v.LookupPath(cue.MakePath(cue.AnyIndex)).Exists()
	n, ok := listMinLen(v, !closed)
	if !ok {
		// We know that the type is a list but not how many elements it's
		// guaranteed to hold. We'll treat this as if it's [... _].
		n, closed = 0, false
	}
	// Positional schemas can also be expressed as index pattern
	// constraints, which (unlike list elements) hold vacuously when the
	// list is too short to reach the index. See [constraintPrefixItems].
	pos, bounds, widened, err := listIndexPatterns(v)
	if err != nil {
		g.addError(v, err)
		return &itemFalse{}
	}
	// Every element from prefixLen onwards is subject to exactly the
	// same constraints, so that's where the prefix can stop.
	prefixLen := n
	if !closed {
		for i := range pos {
			prefixLen = max(prefixLen, i+1)
		}
		for _, b := range bounds {
			prefixLen = max(prefixLen, b.index)
		}
	}
	prefix := make([]internItem, prefixLen)
	for i := range prefixLen {
		var elem cue.Value
		if i < n {
			elem = v.LookupPath(cue.MakePath(cue.Index(i)))
			if !elem.Exists() {
				g.addErrorf(v, "cannot get value at index %d in %v", i, v)
				return &itemFalse{}
			}
		} else {
			// The index is beyond the guaranteed length of the list, so
			// gather the constraints that apply to it from the patterns.
			elem = pos[i]
			for _, b := range bounds {
				if b.index <= i {
					elem = unifyOptional(elem, b.value)
				}
			}
			if !elem.Exists() {
				elem = value.Context(v).CompileString("_")
			}
		}
		prefix[i] = g.makeItem(elem, mode)
	}
	// Every bound starts at or before prefixLen, so all of them
	// constrain the elements beyond the prefix.
	var rest cue.Value
	for _, b := range bounds {
		rest = unifyOptional(rest, b.value)
	}
	a := &itemAllOf{
		elems: []internItem{g.unique.intern(&itemType{kinds: []string{"array"}})},
	}
	items := &itemItems{
		open: g.dialect.tuples == tupleWiden && !closed && !boundedTo(validators, prefixLen),
	}
	if n > 0 {
		a.elems = append(a.elems, g.unique.intern(&itemItemsBounds{
			constraint: cue.GreaterThanEqualOp,
			n:          int(n),
		}))
	}
	if len(prefix) > 0 {
		items.prefix = prefix
	}
	if closed {
		a.elems = append(a.elems, g.unique.intern(&itemItemsBounds{
			constraint: cue.LessThanEqualOp,
			n:          len(prefix),
		}))
	} else if rest.Exists() {
		if it := g.makeItem(rest, mode); !admitsAny(it) {
			items.rest = it
		} else if !isTrue(it) {
			// It needs no keyword, but the list is still an approximation.
			widened = true
		}
	}
	if items.rest.Value() != nil || len(items.prefix) > 0 {
		a.elems = append(a.elems, g.unique.intern(items))
	}
	if widened {
		return g.widened(a)
	}
	return a
}

// listValidators returns the items for the validators found among the
// arms of a list conjunction, given the arms as returned by
// [cue.Value.Expr]. It reports false if the conjunction holds anything
// other than list values and validators, such as a reference, in which
// case the arms are better processed individually.
func (g *generator) listValidators(args []cue.Value, mode closedMode) (validators []internItem, ok bool) {
	for _, v := range args {
		switch op, args := v.Expr(); op {
		case cue.AndOp:
			vs, ok := g.listValidators(args, mode)
			if !ok {
				return nil, false
			}
			validators = append(validators, vs...)
		case cue.CallOp:
			validators = append(validators, g.makeItem(v, mode))
		case cue.NoOp, cue.SelectorOp:
			if pkg, _ := v.ReferencePath(); !pkg.Exists() {
				// A list literal or a struct holding index patterns.
				continue
			}
			// A reference to a validator function used without
			// parentheses, such as list.UniqueItems, is a validator
			// too; any other reference needs a definition.
			it := g.makeCallItem(v, []cue.Value{v}, mode)
			if it == nil {
				return nil, false
			}
			validators = append(validators, g.unique.intern(it))
		default:
			return nil, false
		}
	}
	return validators, true
}

// boundedTo reports whether the validators allow at most n elements in a list.
func boundedTo(validators []internItem, n int64) bool {
	for _, it := range validators {
		for c := range itemConjuncts(it) {
			if b, ok := c.Value().(*itemItemsBounds); ok && b.constraint == cue.LessThanEqualOp && int64(b.n) <= n {
				return true
			}
		}
	}
	return false
}

// listMinLen returns the number of elements that the list v is
// guaranteed to hold. It reports false if that can't be determined.
func listMinLen(v cue.Value, open bool) (int64, bool) {
	lenv := v.Len()
	if !open {
		n, err := lenv.Int64()
		return n, err == nil
	}
	// It's an open list. The length will be in the form int&>=5
	op, args := lenv.Expr()
	if op != cue.AndOp || len(args) != 2 {
		return 0, false
	}
	op, args = args[1].Expr()
	if op != cue.GreaterThanEqualOp || len(args) != 1 {
		return 0, false
	}
	n, err := args[0].Int64()
	return n, err == nil
}

// maxPrefixIndex is the largest index for which a pattern is expressed, as
// the schema spells out every position up to it.
const maxPrefixIndex = 10_000

// indexBound holds the constraint imposed on all list indexes
// from index onwards.
type indexBound struct {
	index int64
	value cue.Value
}

// listIndexPatterns returns the pattern constraints on the list v.
// The pos map holds the constraints that apply to a single index only;
// bounds holds the constraints that apply to all indexes from some index
// onwards, which includes the element type of an open list.
//
// A pattern matching any other set of indexes, such as [<5], is dropped,
// as is one on an index past [maxPrefixIndex]:
// CUE is more expressive than JSON Schema here, and omitting a
// constraint we can't express only widens the generated schema, whereas
// approximating it with the nearest keyword would reject valid data.
// The widened result reports whether any pattern may be dropped.
func listIndexPatterns(v cue.Value) (pos map[int64]cue.Value, bounds []indexBound, widened bool, err error) {
	iter, err := v.Fields(cue.All(), cue.Patterns(true))
	if err != nil {
		return nil, nil, false, err
	}
	for iter.Next() {
		sel := iter.Selector()
		if sel.ConstraintType() != cue.PatternConstraint {
			continue
		}
		val := iter.Value()
		if val.IncompleteKind() == cue.TopKind && !evaluatesToTop(value.Vertex(val)) {
			widened = true // unifyOptional may skip it.
		}
		switch kind, i := classifyIndexPattern(sel.Pattern()); kind {
		case indexPatternExact:
			// A single index, as produced for a positional schema
			// that need not be present.
			if pos == nil {
				pos = make(map[int64]cue.Value)
			}
			pos[i] = unifyOptional(pos[i], val)
		case indexPatternFrom:
			bounds = append(bounds, indexBound{
				index: i,
				value: val,
			})
		default:
			widened = true
		}
	}
	return pos, bounds, widened, nil
}

// indexPatternKind describes the set of list indexes matched by an index
// pattern constraint.
type indexPatternKind int

const (
	// indexPatternUnknown indicates a pattern which is not expressed, as it
	// matches some other set of indexes or one past [maxPrefixIndex].
	indexPatternUnknown indexPatternKind = iota

	// indexPatternExact indicates a pattern matching one index only.
	indexPatternExact

	// indexPatternFrom indicates a pattern matching every index from
	// some index onwards.
	indexPatternFrom
)

// classifyIndexPattern classifies the index pattern p of a list pattern
// constraint. Unless the kind is [indexPatternUnknown], index holds the
// index matched by the pattern or the first index matched by it
// respectively.
//
// Note that although the two kinds overlap in principle (an exact index
// is not a suffix, but a suffix starting at the end of the list matches
// nothing), a list is unbounded, so they're always distinct here.
func classifyIndexPattern(p cue.Value) (kind indexPatternKind, index int64) {
	if p.Kind() == cue.IntKind {
		// It's a single concrete index.
		i, err := p.Int64()
		if err != nil || i < 0 || i > maxPrefixIndex {
			return indexPatternUnknown, 0
		}
		return indexPatternExact, i
	}
	if p.Subsume(value.Context(p).CompileString("int")) == nil {
		// It admits every integer, and hence every index; for example
		// the int type itself or the _ pattern of an open list.
		return indexPatternFrom, 0
	}
	op, args := p.Expr()
	switch op {
	case cue.GreaterThanEqualOp, cue.GreaterThanOp:
		if len(args) != 1 {
			return indexPatternUnknown, 0
		}
		// Note: a non-integer bound such as >=1.5 is rejected rather
		// than rounded; there's no reason for one to appear as a list
		// index and rounding it is easy to get subtly wrong.
		i, err := args[0].Int64()
		if err != nil || i > maxPrefixIndex {
			return indexPatternUnknown, 0
		}
		if op == cue.GreaterThanOp {
			i++
		}
		return indexPatternFrom, max(i, 0)
	case cue.AndOp:
		// For example int&>=2, or uint, which is int&>=0.
		index := int64(0)
		for _, a := range args {
			kind, i := classifyIndexPattern(a)
			if kind != indexPatternFrom {
				return indexPatternUnknown, 0
			}
			index = max(index, i)
		}
		return indexPatternFrom, index
	}
	return indexPatternUnknown, 0
}

// unifyOptional is like [cue.Value.Unify] except that it treats a
// zero value, and any value of every kind such as top, as the identity.
// Skipping top isn't only an optimization: the arms of the conjunction
// that Unify would produce no longer report their [cue.Value.ReferencePath],
// so a reference would be inlined instead of becoming a definition.
func unifyOptional(a, b cue.Value) cue.Value {
	if !a.Exists() || a.IncompleteKind() == cue.TopKind {
		return b
	}
	if b.IncompleteKind() == cue.TopKind {
		return a
	}
	return a.Unify(b)
}

// evaluatesToTop reports whether v evaluates to top, which a validator such
// as matchN does not, even though it too admits values of every kind.
func evaluatesToTop(v adt.Value) bool {
	switch x := adt.Unwrap(v).(type) {
	case *adt.Top:
		return true
	case *adt.BasicType:
		return x.K == adt.TopKind
	case *adt.Disjunction:
		// Such as `_ | string`, which admits anything through one arm.
		return slices.ContainsFunc(x.Values, evaluatesToTop)
	}
	return false
}

// newGenerateDialect returns the dialect used to generate the given version.
func newGenerateDialect(v Version) (generateDialect, error) {
	switch v {
	case VersionDraft2020_12:
		return generateDialect{
			version:                   v,
			emitSchemaKeyword:         true,
			refPrefix:                 []string{"$defs"},
			allowTypeArray:            true,
			nullViaNullable:           false,
			numericExclusive:          true,
			booleanSchemas:            true,
			supportsConst:             true,
			tuples:                    tuplePrefixItems,
			supportsContains:          true,
			supportsMinMaxContains:    true,
			supportsPatternProperties: true,
			supportsIfThenElse:        true,
			refComposesWithSiblings:   true,
			bytesViaContentEncoding:   true,
		}, nil
	case VersionDraft7:
		return generateDialect{
			version:                   v,
			emitSchemaKeyword:         true,
			refPrefix:                 []string{"definitions"},
			allowTypeArray:            true,
			nullViaNullable:           false,
			numericExclusive:          true,
			booleanSchemas:            true,
			supportsConst:             true,
			tuples:                    tupleItemsArray,
			supportsContains:          true,
			supportsMinMaxContains:    false,
			supportsPatternProperties: true,
			supportsIfThenElse:        true,
			refComposesWithSiblings:   false,
			bytesViaContentEncoding:   true,
		}, nil
	case VersionOpenAPI:
		return generateDialect{
			version:                   v,
			emitSchemaKeyword:         false,
			refPrefix:                 []string{"components", "schemas"},
			allowTypeArray:            false,
			nullViaNullable:           true,
			numericExclusive:          false,
			supportsConst:             false,
			tuples:                    tupleWiden,
			supportsContains:          false,
			supportsMinMaxContains:    false,
			supportsPatternProperties: false,
			supportsIfThenElse:        false,
			refComposesWithSiblings:   false,
			numericFormats:            true,
		}, nil
	}
	return generateDialect{}, fmt.Errorf("version %v is not supported for generating JSON Schema", v)
}

func join(it1, it2 internItem, u *uniqueItems) internItem {
	if it1 == it2 {
		// An allOf of the two would hide from [admitsAny] that they admit any.
		return it1
	}
	if it1.Value() == nil || isTrue(it1) {
		return it2
	}
	if it2.Value() == nil || isTrue(it2) {
		return it1
	}
	return u.intern(&itemAllOf{
		elems: []internItem{it1, it2},
	})
}

// isIncompleteStruct reports whether v is structurally a struct that carries
// an incomplete error and therefore reports a bottom kind. This happens, for
// example, when a struct contains a comprehension whose condition is not
// concrete (`if someBool { ... }`): the whole struct becomes incomplete even
// though its unconditional fields are known. Such values must still be treated
// as structs so that those fields are emitted rather than an empty schema.
//
// It is a heuristic: v is deemed to be such a struct if it holds an incomplete
// error and its field iterator yields at least one field. Requiring a field
// distinguishes an incomplete struct from other incomplete values that also
// report a bottom kind, such as an unresolved call (`strconv.Atoi(x)`) or a
// genuine conflict; for those, [cue.Value.Fields] either errors or is empty.
func isIncompleteStruct(v cue.Value) bool {
	if !cue.IsIncomplete(v.Err()) {
		return false
	}
	iter, err := v.Fields(cue.Optional(true))
	if err != nil {
		return false
	}
	return iter.Next()
}

// jsonSchemaTypeKinds maps each JSON Schema type to the CUE kind of the values
// it allows, the direction opposite to [cueKindToJSONSchemaTypes]. Note that
// number allows integers as well, so its kind subsumes that of integer.
var jsonSchemaTypeKinds = map[string]cue.Kind{
	"null":    cue.NullKind,
	"boolean": cue.BoolKind,
	"string":  cue.StringKind,
	"number":  cue.NumberKind,
	"integer": cue.IntKind,
	"object":  cue.StructKind,
	"array":   cue.ListKind,
}

func cueKindForJSONSchemaTypes(types []string) cue.Kind {
	var kind cue.Kind
	for _, t := range types {
		kind |= jsonSchemaTypeKinds[t]
	}
	return kind
}

// cueKindToJSONSchemaTypes converts a CUE kind to JSON Schema type strings
// as associated with the "type" keyword.
func cueKindToJSONSchemaTypes(kind cue.Kind) []string {
	types := make([]string, 0, kind.Count())
	if (kind & cue.FloatKind) != 0 {
		// JSON Schema doesn't distinguish between float and number,
		// so any float allows all numbers (CUE models "number" as float|int).
		kind &^= cue.NumberKind
		types = append(types, "number")
	}

	for k := range kind.Kinds() {
		var t string
		switch k {
		case cue.NullKind:
			t = "null"
		case cue.BoolKind:
			t = "boolean"
		case cue.StringKind:
			t = "string"
		case cue.IntKind:
			t = "integer"
		case cue.StructKind:
			t = "object"
		case cue.ListKind:
			t = "array"
		default:
			continue
		}
		types = append(types, t)
	}
	return types
}

// regexpForValue tries to interpret v as a regular expression constraint.
// It returns the regular expression, its translation by [ecmaRegexp],
// and reports whether it succeeded.
func regexpForValue(v cue.Value) (*regexp.Regexp, string, bool) {
	s, ok := regexpForValue1(v)
	if !ok {
		return nil, "", false
	}
	pat, err := regexp.Compile(s)
	if err != nil {
		return nil, "", false
	}
	ecmaRe, err := ecmaRegexp(s)
	if err != nil {
		return nil, "", false
	}
	return pat, ecmaRe, true
}

func regexpForValue1(v cue.Value) (string, bool) {
	op, args := v.Expr()
	if op == cue.RegexMatchOp {
		if len(args) != 1 {
			return "", false
		}
		s, err := args[0].String()
		if err != nil {
			return "", false
		}
		return s, true
	}
	s, err := v.String()
	if err == nil {
		// Exact match.
		return "^" + regexp.QuoteMeta(s) + "$", true
	}
	if acceptsAllString(v) {
		// It matches all possible string labels: return
		// a regular expression that matches all possible
		// labels too.
		return "", true
	}
	return "", false
}

func acceptsAllString(v cue.Value) bool {
	// TODO return v.AcceptsAll(cue.StringKind) if/when that
	// method is implemented.
	sv := value.Context(v).CompileString("string")
	return v.Unify(sv).Subsume(sv, cue.Final()) == nil
}

func isTrue(it internItem) bool {
	_, ok := it.Value().(*itemTrue)
	return ok
}

// admitsAny reports whether it is absent, or rendered as a schema which
// admits any value. Unlike with [isTrue], it may stand for a constraint
// which cannot be expressed, and so must not be discarded.
func admitsAny(it internItem) bool {
	switch it.Value().(type) {
	case nil, *itemTrue, *itemUnknown:
		return true
	}
	return false
}

// widened returns an item which is rendered like it, marked as admitting
// more than the value which it describes.
func (g *generator) widened(it item) item {
	return &itemAllOf{
		elems: []internItem{g.unique.intern(it), g.unique.intern(&itemUnknown{})},
	}
}

// isWidened reports whether the schema for root may admit more than the
// value it describes, in which case negating it would reject valid data.
// It can only be used once all the definitions are complete.
func (g *generator) isWidened(root internItem) bool {
	if w, ok := g.widenedItems[root]; ok {
		return w
	}
	found := false
	var walked []internItem
	g.walkItems(func(it internItem) bool {
		if found {
			return false
		}
		if w, ok := g.widenedItems[it]; ok {
			found = w
			return false
		}
		walked = append(walked, it)
		found = g.widens(it.Value())
		return !found
	}, root)
	if found {
		g.widenedItems[root] = true
		return true
	}
	// Nothing which any of the walked items needs is widened either.
	for _, it := range walked {
		g.widenedItems[it] = false
	}
	return false
}

// widens reports whether it is itself rendered as admitting more than it
// stands for, regardless of the items within it.
func (g *generator) widens(it item) bool {
	d := g.dialect
	switch x := it.(type) {
	case *itemUnknown:
		return true
	case *itemItems:
		return d.tuples == tupleWiden && len(x.prefix) > 0
	case *itemContains:
		return !d.supportsContains ||
			(!d.supportsMinMaxContains && (x.max != nil || (x.min != nil && *x.min != 1)))
	case *itemProperties:
		return !d.supportsPatternProperties && len(x.patternProperties) > 0
	case *itemIfThenElse:
		return !d.supportsIfThenElse
	}
	return false
}

// DefaultNameFunc is a [GenerateConfig.NameFunc] which generates
// a JSON Schema definition name from a reference path
// within the value inst, where inst is usually a CUE package value.
//
// Deprecated: use [DefaultNamesFunc] instead.
func DefaultNameFunc(inst cue.Value, ref cue.Path) string {
	var buf strings.Builder
	for i, sel := range ref.Selectors() {
		if i > 0 {
			buf.WriteByte('.')
		}
		buf.WriteString(sel.String())
	}
	return buf.String()
}

// DefaultNamesFunc holds the default function used by [Generate]
// to generate JSON Schema definition names from references.
// See [GenerateConfig.NamesFunc] for more information.
//
// It uses the shortest unique suffix of each reference path,
// stripping '#' from definition selectors where possible.
// When stripping '#' would cause a clash (e.g. both #Foo and Foo
// are referenced), the '#' is preserved for the definition.
func DefaultNamesFunc(refs []*CUERef) {
	states := make([]*nameState, len(refs))
	for i, ref := range refs {
		states[i] = &nameState{
			ref:   ref,
			sels:  ref.Path.Selectors(),
			depth: 1,
		}
		ref.Name = states[i].name()
	}
	// Group the references by name and escalate each group of references
	// that share a name (or whose name is empty, which happens when a
	// reference path ends in the anonymous # definition) until all names
	// are distinct and non-empty or no move can improve matters.
	for {
		groups := make(map[string][]*nameState)
		for _, s := range states {
			groups[s.ref.Name] = append(groups[s.ref.Name], s)
		}
		changed := false
		for name, group := range groups {
			if name != "" && len(group) <= 1 {
				continue
			}
			if escalate(group) {
				changed = true
			}
		}
		if !changed {
			break
		}
	}
}

// pkgLevel describes how much information about a reference's package is
// included in its name.
type pkgLevel int

const (
	pkgNone pkgLevel = iota // no package information
	pkgName                 // the package name, e.g. "def"
	pkgPath                 // the full package import path
)

// nameState holds the in-progress naming state for a single reference, as
// used by [DefaultNamesFunc]. The zero escalation state derives the name
// from the final selector of the reference's path alone; see [escalate]
// for the moves that alter the state to make colliding names distinct.
type nameState struct {
	ref *CUERef

	// sels holds the selectors of ref.Path.
	sels []cue.Selector

	// depth is the number of trailing selectors used for the name.
	depth int

	// raw causes the '#' prefix on definition selectors to be kept.
	raw bool

	// pkg is the amount of package information prefixed to the name.
	pkg pkgLevel
}

// name returns the name implied by the current state.
func (s *nameState) name() string {
	name := defName(s.sels, s.depth, s.raw)
	var prefix string
	switch s.pkg {
	case pkgName:
		prefix = pkgQualifier(s.ref.Inst)
	case pkgPath:
		prefix = pkgImportPath(s.ref.Inst)
	}
	switch {
	case prefix == "":
		return name
	case name == "":
		return prefix
	}
	return prefix + "." + name
}

// escalate tries to distinguish the names of a group of references that
// currently share the same name, applying the first applicable move of an
// escalating sequence:
//
//   - derive the name from more of the path's trailing selectors
//   - keep the '#' prefix that distinguishes a definition #Foo from a
//     regular field Foo
//   - prefix the package name, distinguishing definitions re-exported
//     from another package under the same name
//   - prefix the full package import path, in case the package names
//     coincide too
//
// All moves except the first are applied only when they improve the
// group's names (see [improves]), so, for example, the '#' prefix is not
// kept when every reference in the group is a definition. Deepening can
// help even when it does not immediately make any names distinct, because
// further deepening might, so it is applied unconditionally.
//
// escalate reports whether any name changed. Colliding names that no move
// can distinguish are left in place, to be diagnosed by the caller of the
// NamesFunc.
func escalate(group []*nameState) bool {
	deepened := false
	for _, s := range group {
		if s.depth < len(s.sels) {
			s.depth++
			s.ref.Name = s.name()
			deepened = true
		}
	}
	if deepened {
		return true
	}
	for _, move := range []func(s *nameState) bool{
		func(s *nameState) bool {
			if s.raw {
				return false
			}
			s.raw = true
			return true
		},
		func(s *nameState) bool {
			if s.pkg >= pkgName || pkgQualifier(s.ref.Inst) == "" {
				return false
			}
			s.pkg = pkgName
			return true
		},
		func(s *nameState) bool {
			if s.pkg >= pkgPath || pkgImportPath(s.ref.Inst) == "" {
				return false
			}
			s.pkg = pkgPath
			return true
		},
	} {
		if tryMove(group, move) {
			return true
		}
	}
	return false
}

// tryMove applies move to a trial copy of each reference's state and, if
// the resulting names are an improvement, commits the trial states and
// renames the references. It reports whether the move was committed.
func tryMove(group []*nameState, move func(*nameState) bool) bool {
	trial := make([]*nameState, len(group))
	applied := false
	for i, s := range group {
		s1 := *s
		trial[i] = &s1
		if move(&s1) {
			applied = true
		}
	}
	if !applied || !improves(group, trial) {
		return false
	}
	for i, s := range group {
		*s = *trial[i]
		s.ref.Name = s.name()
	}
	return true
}

// improves reports whether the names implied by the trial states improve
// on the current names of the given group: more distinct names, or as
// many distinct names with fewer empty ones.
func improves(group, trial []*nameState) bool {
	distinct0, empty0 := nameStats(group)
	distinct1, empty1 := nameStats(trial)
	return distinct1 > distinct0 || (distinct1 == distinct0 && empty1 < empty0)
}

// nameStats returns the number of distinct non-empty names and the number
// of empty names among the given states.
func nameStats(states []*nameState) (distinct, empty int) {
	seen := make(map[string]bool)
	for _, s := range states {
		if n := s.name(); n == "" {
			empty++
		} else {
			seen[n] = true
		}
	}
	return len(seen), empty
}

// pkgQualifier returns the package qualifier (the final path element) for
// the instance that a reference belongs to, or the empty string if the
// value is not a package, as is the case for the top-level document passed
// to [cuelang.org/go/encoding/openapi.GenerateV2].
func pkgQualifier(inst cue.Value) string {
	bi := inst.BuildInstance()
	if bi == nil {
		return ""
	}
	return ast.ParseImportPath(bi.ImportPath).Qualifier
}

// pkgImportPath returns the full import path of the package that a
// reference belongs to, sanitized for use in a schema name by replacing
// each character that is not alphanumeric or one of '.', '_', '-' (such
// as the '/' separators) with '.'. It returns the empty string if the
// value is not a package.
func pkgImportPath(inst cue.Value) string {
	bi := inst.BuildInstance()
	if bi == nil {
		return ""
	}
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '.', r == '_', r == '-':
			return r
		}
		return '.'
	}, bi.ImportPath)
}

// defName builds a definition name from the last depth selectors of sels.
// When raw is false, '#' is stripped from definition selectors; a selector that
// strips to nothing (the anonymous # definition) is skipped, so the result
// never contains an empty component. When every selector in the window strips
// away (a reference to the bare anonymous # definition), the result is empty and
// the caller deepens or falls back to raw.
func defName(sels []cue.Selector, depth int, raw bool) string {
	start := max(len(sels)-depth, 0)
	var b strings.Builder
	for _, sel := range sels[start:] {
		s := sel.String()
		if !raw && (sel.LabelType() == cue.DefinitionLabel || sel.LabelType() == cue.HiddenDefinitionLabel) {
			s = strings.TrimPrefix(s, "_")
			s = strings.TrimPrefix(s, "#")
		}
		if s == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(s)
	}
	return b.String()
}

// refPrefixFromRoot converts a shared-schema-root JSON Pointer such as
// "#/components/schemas" into the sequence of tokens used as the
// [generateDialect.refPrefix].
func refPrefixFromRoot(root string) ([]string, error) {
	s := strings.TrimPrefix(root, "#")
	if s != "" && !strings.HasPrefix(s, "/") {
		return nil, fmt.Errorf("invalid shared schema root %q: must be a JSON Pointer", root)
	}
	return slices.Collect(json.Pointer(s).Tokens()), nil
}

// DefaultDescription returns the value to use for a schema's
// description. It's used as the default value for [GenerateConfig.DescriptionFunc].
func DefaultDescription(v cue.Value) string {
	docs := v.Doc()
	switch len(docs) {
	case 0:
		return ""
	case 1:
		return strings.TrimSpace(docs[0].Text())
	default:
		var b strings.Builder
		for i, d := range docs {
			if i > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(strings.TrimSpace(d.Text()))
		}
		return b.String()
	}
}

// refPath identifies the value which a reference points to.
type refPath struct {
	inst *adt.Vertex // as returned by [refRoot]
	path string
}

// refRoot identifies a root which [cue.Value.ReferencePath] reports. An
// imported package may be reported as its root or as any instance of it.
func refRoot(inst cue.Value) *adt.Vertex {
	v := value.Vertex(inst)
	return cmp.Or(v.ImportTemplate(), v)
}

// cueRefHasher implements [anyunique.Hasher] for the [CUERef] type.
//
// The [CUERef.Name] field is not included in the hash or equality
// because it's set after the map is populated.
type cueRefHasher struct{}

func (cueRefHasher) Hash(h *maphash.Hash, r *CUERef) {
	maphash.WriteComparable(h, refRoot(r.Inst))
	// TODO consider adding a Hash method to cue.Path to avoid the
	// allocation from String.
	h.WriteString(r.Path.String())
}

func (cueRefHasher) Equal(x, y *CUERef) bool {
	return refRoot(x.Inst) == refRoot(y.Inst) && x.Path.Compare(y.Path) == 0
}

// mapSlice returns a slice of f(x) for each x in xs.
func mapSlice[T1, T2 any](xs []T1, f func(T1) T2) []T2 {
	xs1 := make([]T2, len(xs))
	for i, x := range xs {
		xs1[i] = f(x)
	}
	return xs1
}

func valueConjuncts(v cue.Value) iter.Seq[cue.Value] {
	return func(yield func(cue.Value) bool) {
		yieldValueConjuncts(v, yield)
	}
}

func yieldValueConjuncts(v cue.Value, yield func(cue.Value) bool) bool {
	op, args := v.Expr()
	if op != cue.AndOp {
		return yield(v)
	}
	for _, v := range args {
		if !yieldValueConjuncts(v, yield) {
			return false
		}
	}
	return true
}
