// Copyright 2024 CUE Authors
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

package toposort

// Ultimately we need to build a graph of field names. Those field
// names can come from different constructions, such as:
//
// 1. Within a struct
//
//	x: {z: _, y: _}
//
// When considering x, there should be an edge from z to y (written
// from now on as (z -> y)).
//
// 2. Explicit unification
//
//	x: {z: _, y: _} & {x: _, w: _}
//
// When considering x, we want no edges between the arguments of the
// explicit unification operator '&'.  There should only be edges (z
// -> y) and (x -> w). Through explicit unifications, cycles of field
// names can be introduced, e.g.:
//
//	x: {z: _, y: _} & {y: _, w: _, z: _}
//
// 3. Embeddings
//
//	b: {x: _, w: _}
//	a: {z: _, y: _}
//	c: { a, b }
//
// Here, a and b are embedded within c, and the order is important, so
// at a minimum we want edges (z -> y), (x -> w), and (y -> x). Other
// edges which don't introduce cycles are also acceptable (e.g. (z ->
// x), (y -> w) etc).
//
// 4. Implicit unification
//
//	c: {z: _, y: _}
//	c: {x: _, w: _}
//
// Here, like with embeddings, we choose that the source order is
// important, and so we must have a minimum of (z -> y), (x -> w) and
// (y -> x).
//
// Currently, the evaluator does not always provide enough information
// for us to be able to reliably identify all implicit unifications,
// especially where the ordering is enforced via some intermediate
// node. For example:
//
//	a: {
//		d: z: _
//		d: t: _
//		e: {x: _, w: _}
//	}
//	c: a.d & a.e
//
// Here, the information we get when sorting the fields of c (post
// evaluation), is insufficient to be able to establish the edge (z ->
// t), but it is sufficient to establish (x -> w). So in this case, we
// end up only with the edge (x -> w), and so the other field names
// fall back to lexicographical sorting.
//
// 5. Duplicates
//
//	a: {z: _, y: _, z: int}
//
//	b: c: _
//	b: d: _
//	b: c: int
//
// For a, we want to try to avoid adding an edge (y -> z), and for b
// we want to try to avoid adding an edge (d -> c). So within a
// regular struct, we do not add any additional edges when revisiting
// a declaration previously visited within the same struct. Similarly,
// for implicit unifications within the same file, we do not add any
// additional edges when revisiting a declaration.
//
// In order to get as close as possible to the desired ordering, we
// range over the Vertex's StructInfos, maintaining a list of Features
// which must come before any new Features, i.e. a frontier. For this
// to work, we need to sort the Vertex's StructInfos. Two approaches
// are used:
//
// 1. A topological sorting of a Vertex's StructInfos. This is
// effective for embeddings, and the relationship between embeddings
// and regular fields. For example:
//
//	a: {y: _, x: _}
//	b: {z: _, a}
//
// For b, a topological analysis will find that we can't enter the
// StructInfo containing y and x, until after we've processed the
// declaration of z.
//
// 2. However, even after a topological analysis, we'll often have
// many root StructInfos. We order these by source position (not the
// source position of the StructInfo's StructLit itself, but of the
// references (if any) that resolved to the StructInfo's StructLit),
// then group them. If several StructInfos share the same position,
// then they are batched together and considered to be explicitly
// unified. Then, consecutive batches of explicitly unified
// StructInfos are grouped together.
//
// The result is that explicit unification is correctly
// identified. E.g.:
//
//	a: {x: _}
//	b: {z: int}
//	c: {y: >10}
//	o: a & b & c
//
// for o, the StructInfos corresponding to a, b and c will all be
// grouped together in a single batch and considered to be explicitly
// unified. Also, structInfos that correspond to the same position
// (including no position) will be treated as explicitly unified.
// Those with dynamic fields follow such a batch, ordered by the
// further references which led to them and then by declaration, not
// by their position within the Vertex's slice of StructInfos.
//
// TODO: Switch if possible to finding if a struct has been unified
// with a definition and as much as possible taking order from the
// definition. In other words, if a cycle is only created by edges
// that come from non-definitions, then we ignore those edges, and
// thus don't end up dealing with a cycle.

import (
	"cmp"
	"slices"

	"cuelang.org/go/cue/stats"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/walk"
)

type structMeta struct {
	structInfo adt.StructInfo
	pos        token.Pos

	// declPos is pos before following any reference, and refs holds the
	// references followed, last one first, as kept for cycle detection.
	declPos token.Pos
	refs    *adt.RefNode

	// Should this struct be considered to be part of an explicit
	// unification (e.g. x & y)?
	isExplicit bool
}

func (sm *structMeta) hasDynamic(dynFieldsMap map[*adt.DynamicField][]adt.Feature) bool {
	if len(dynFieldsMap) == 0 {
		return false // sorting calls this per comparison
	}
	for _, decl := range sm.structInfo.Decls {
		if dynField, ok := decl.(*adt.DynamicField); ok {
			if _, found := dynFieldsMap[dynField]; found {
				return true
			}
		}
	}
	return false
}

// hasFields reports whether sm's struct declares any field, including a
// dynamic field which evaluated to one.
func (sm *structMeta) hasFields(dynFieldsMap map[*adt.DynamicField][]adt.Feature) bool {
	for _, decl := range sm.structInfo.Decls {
		if _, ok := decl.(*adt.Field); ok {
			return true
		}
	}
	return sm.hasDynamic(dynFieldsMap)
}

// structMetaSet is a set of structMetas, which only allocates a map
// once it holds more than one, as most nodes belong to a single struct.
type structMetaSet struct {
	first *structMeta
	rest  map[*structMeta]bool // never holds first
}

// all iterates over the set; use it as a range-over-func iterator.
func (set structMetaSet) all(yield func(*structMeta) bool) {
	if set.first == nil || !yield(set.first) {
		return
	}
	for sMeta := range set.rest {
		if !yield(sMeta) {
			return
		}
	}
}

type structMetaSets map[adt.Node]structMetaSet

func (sets structMetaSets) add(node adt.Node, sMeta *structMeta) {
	set := sets[node]
	switch {
	case set.first == nil:
		set.first = sMeta
	case set.first == sMeta:
		return
	default:
		if set.rest == nil {
			set.rest = make(map[*structMeta]bool)
		}
		set.rest[sMeta] = true
	}
	sets[node] = set
}

// We need to order a Vertex's StructInfos. To do that, we want a
// filename+position for every StructInfo.
//
// We build a map from every StructInfo's StructLit and all its decls
// to a *structMeta, using the structLit's position.
//
// The StructLit in a StructInfo may directly appear in the parent's
// arc conjuncts. In this case, the StructLit's position is the
// correct position to use. But the StructLit may have been reached
// via a FieldReference, or SelectorExpr or something else. We want
// the position of the reference, and not the StructLit itself. E.g.
//
//	a: {x: 5}
//	b: {y: 7}
//	c: b
//	c: a
//
// If we're ordering the fields of c, we want the position of b and a
// on lines 3 and 4, not the StructLits which declare a and b on lines
// 1 and 2. To do this, we walk through the Vertex's Arc's
// conjuncts. If a conjunct's Field has been reached via some
// resolver, then the conjunct's Refs will record that, and will allow
// us to update the Field's position (and hence the StructLit's
// position) to that of the reference.
//
// Additionally, we need to discover whether each StructLit is
// included as a result of explicit unification (c: a & b), implicit
// unification:
//
//	c: b
//	c: a
//
// or embedding:
//
//	c: {
//	    b
//	    a
//	}
//
// Explicit unification needs treating specially so to avoid incorrect
// edges between the fields of the lhs and rhs of the &. To do this,
// we look at the vertex's conjuncts. If a conjunct is a binary
// expression &, then we look up the structMeta for the arguments to
// the binary expression, and mark them as explicit unification.
func analyseStructs(v *adt.Vertex, builder *GraphBuilder, dynFieldsMap map[*adt.DynamicField][]adt.Feature) []structMeta {
	structInfos := v.Structs
	// Note that it's important that nodeToStructMetas avoids duplicate entries,
	// which cause significant slowness for some large configs.
	nodeToStructMetas := make(structMetaSets)

	structMetas := make([]structMeta, len(structInfos))

	// Create all the structMetas and map to them from a StructInfo's
	// StructLit, and all its internal Decls. Initial attempt at
	// recording a position, which will be correct only for direct use
	// of literal structs in the calculation of vertex v.
	metaIdx := 0
	for _, s := range structInfos {
		sl := s.StructLit
		sMeta := &structMetas[metaIdx]
		metaIdx++
		sMeta.structInfo = s
		sMeta.pos = adt.Pos(sl)
		sMeta.declPos = sMeta.pos

		nodeToStructMetas.add(sl, sMeta)
		for _, decl := range sl.Decls {
			nodeToStructMetas.add(decl, sMeta)
		}
	}

	// If an arc's conjunct's Field is a node we care about, and it has
	// been reached via resolution, then unwind those resolutions to
	// uncover the position of the earliest reference.
	for _, arc := range v.Arcs {
		builder.EnsureNode(arc.Label).arc = arc
		for c := range arc.LeafConjuncts() {
			field := c.Field()
			sMetas, found := nodeToStructMetas[field]
			if !found {
				continue
			}
			refs := c.CloseInfo.Refs
			for sMeta := range sMetas.all {
				sMeta.refs = refs
			}
			if src := field.Source(); src != nil {
				pos := src.Pos()
				for sMeta := range sMetas.all {
					sMeta.pos = pos
					sMeta.declPos = pos
				}
			}
			if refs == nil {
				continue
			}
			for refs.Next != nil {
				refs = refs.Next
			}
			for sMeta := range sMetas.all {
				nodeToStructMetas.add(refs.Ref, sMeta)
			}
			if pos := refs.Ref.Source().Pos(); pos.IsValid() {
				for sMeta := range nodeToStructMetas[refs.Ref].all {
					sMeta.pos = pos
				}
			}
		}
	}

	// Explore our own conjuncts, and the decls from our StructLit, to
	// find explicit unifications, and mark structMetas accordingly.
	// Only & expressions are of interest, so the worklist holds nothing else.
	var worklist []*adt.BinaryExpr
	for c := range v.LeafConjuncts() {
		worklist = appendAndExpr(worklist, c.Expr())
	}
	for _, si := range structInfos {
		for _, decl := range si.StructLit.Decls {
			if expr, ok := decl.(adt.Expr); ok {
				worklist = appendAndExpr(worklist, expr)
			}
		}
	}

	for len(worklist) != 0 {
		binExpr := worklist[0]
		worklist = worklist[1:]

		for _, expr := range []adt.Expr{binExpr.X, binExpr.Y} {
			for sMeta := range nodeToStructMetas[expr].all {
				sMeta.isExplicit = true
			}
			markEmbedded(expr, nodeToStructMetas, dynFieldsMap)
		}
		worklist = appendAndExpr(worklist, binExpr.X)
		worklist = appendAndExpr(worklist, binExpr.Y)
	}

	return structMetas
}

// appendAndExpr appends expr to list if it is an & expression.
func appendAndExpr(list []*adt.BinaryExpr, expr adt.Expr) []*adt.BinaryExpr {
	if binExpr, ok := expr.(*adt.BinaryExpr); ok && binExpr.Op == adt.AndOp {
		list = append(list, binExpr)
	}
	return list
}

// markEmbedded marks as explicit the struct literals without fields which
// expr, an operand of &, embeds, so that they stay. It skips the values of
// fields, which belong to other vertices, and nested operands of &.
func markEmbedded(expr adt.Expr, metas structMetaSets, dynFieldsMap map[*adt.DynamicField][]adt.Feature) {
	v := walk.Visitor{Before: func(n adt.Node) bool {
		switch x := n.(type) {
		case *adt.StructLit:
			for sMeta := range metas[x].all {
				// The set also holds the struct which x is a declaration of.
				if sMeta.structInfo.StructLit == x && !sMeta.hasFields(dynFieldsMap) {
					sMeta.isExplicit = true
				}
			}
		case *adt.Field, *adt.LetField, *adt.BulkOptionalField, *adt.DynamicField:
			return false
		case *adt.BinaryExpr:
			return x.Op != adt.AndOp
		}
		return true
	}}
	v.Elem(expr)
}

// Find all fields which have been created as a result of successful
// evaluation of a dynamic field name.
func dynamicFieldsFeatures(v *adt.Vertex) map[*adt.DynamicField][]adt.Feature {
	var m map[*adt.DynamicField][]adt.Feature
	for _, arc := range v.Arcs {
		for c := range arc.LeafConjuncts() {
			if dynField, ok := c.Field().(*adt.DynamicField); ok {
				if m == nil {
					m = make(map[*adt.DynamicField][]adt.Feature)
				}
				m[dynField] = append(m[dynField], arc.Label)
			}
		}
	}
	return m
}

type structMetaBatch []*structMeta

func (batch structMetaBatch) isExplicit() bool {
	return len(batch) > 1 || (len(batch) == 1 && batch[0].isExplicit)
}

type structMetaBatches []structMetaBatch

func (batchesPtr *structMetaBatches) appendBatch(batch structMetaBatch) {
	if len(batch) == 0 {
		return
	}
	batches := *batchesPtr
	if l := len(batches); l == 0 {
		*batchesPtr = append(batches, batch)
	} else if prevBatch := batches[l-1]; batch.isExplicit() &&
		prevBatch.isExplicit() &&
		batch[0].pos.Filename() == prevBatch[0].pos.Filename() {
		batches[l-1] = append(batches[l-1], batch...)
	} else {
		*batchesPtr = append(batches, batch)
	}
}

type vertexFeatures struct {
	builder      *GraphBuilder
	dynFieldsMap map[*adt.DynamicField][]adt.Feature
	stats        *stats.Counts // nil if not counting
}

func (vf *vertexFeatures) compareStructMeta(a, b structMeta) int {
	if c := a.pos.Compare(b.pos); c != 0 {
		return c
	}
	aHasDyn := a.hasDynamic(vf.dynFieldsMap)
	bHasDyn := b.hasDynamic(vf.dynFieldsMap)
	switch {
	case aHasDyn == bHasDyn:
		return compareRefs(a, b)
	case aHasDyn:
		return 1 // gather dynamic fields at the end
	default:
		return -1
	}
}

// compareRefs compares the positions of the references followed to reach
// a and b, first to last, and then those of their declarations, as
// [slices.Compare] would. The roots share the first position.
func compareRefs(a, b structMeta) int {
	aRefs, bRefs := a.refs, b.refs
	var aLen, bLen int32
	if aRefs != nil {
		aLen = aRefs.Len
	}
	if bRefs != nil {
		bLen = bRefs.Len
	}
	// Chains are linked last reference first, so align them, keeping the
	// position which follows the shorter chain's length in each.
	aPos, bPos := a.declPos, b.declPos
	for range aLen - bLen {
		aPos, aRefs = adt.Pos(aRefs.Ref), aRefs.Next
	}
	for range bLen - aLen {
		bPos, bRefs = adt.Pos(bRefs.Ref), bRefs.Next
	}
	// Each earlier difference overrides the later ones.
	c := aPos.Compare(bPos)
	for ; aRefs != bRefs; aRefs, bRefs = aRefs.Next, bRefs.Next {
		if c1 := adt.Pos(aRefs.Ref).Compare(adt.Pos(bRefs.Ref)); c1 != 0 {
			c = c1
		}
	}
	return cmp.Or(c, cmp.Compare(aLen, bLen))
}

// VertexArcs returns the arcs of v in the order in which to show them.
// The fields of v's structs which have no arc, such as those of a value
// converted to data, are left out.
//
// Fields are sorted by name if sortFields is set, as
// [cuelang.org/go/internal/cuedebug.Config.SortFields] asks.
// The edges requested between fields are counted in s, unless it is nil.
func VertexArcs(index adt.StringIndexer, sortFields bool, s *stats.Counts, v *adt.Vertex) []*adt.Vertex {
	if !sortFields && inDeclOrder(v) {
		if s != nil && len(v.Arcs) > 0 {
			s.OrderEdges += int64(len(v.Arcs) - 1) // as addEdges would
		}
		return slices.Clone(v.Arcs)
	}
	builder := NewGraphBuilder(!sortFields)
	dynFieldsMap := dynamicFieldsFeatures(v)
	roots := analyseStructs(v, builder, dynFieldsMap)
	// A struct without fields adds no edges, and its position need not
	// match its siblings', so it must not split runs or the frontier, nor
	// join a batch. An operand of & stays, to keep its batch explicit.
	roots = slices.DeleteFunc(roots, func(sm structMeta) bool {
		return !sm.isExplicit && !sm.hasFields(dynFieldsMap)
	})

	vf := &vertexFeatures{
		builder:      builder,
		dynFieldsMap: dynFieldsMap,
		stats:        s,
	}

	// Ties left are roots no position tells apart, such as values compiled
	// separately and unified through the API; keep them in conjunct order.
	slices.SortStableFunc(roots, vf.compareStructMeta)

	var batches structMetaBatches
	var batch structMetaBatch
	addRoot := func(root *structMeta) {
		if len(batch) == 0 ||
			(batch[0].pos == root.pos && !root.hasDynamic(dynFieldsMap)) {
			batch = append(batch, root)
		} else {
			batches.appendBatch(batch)
			batch = structMetaBatch{root}
		}
	}

	// Consecutive roots produced by the same comprehension firing are peer
	// decls inserted per yield. Emit them round-major so the dynamic-field
	// label queue drains in natural iteration order; e.g.
	// `for x in ["A","B"] { (x)1, (x)2 }` produces [A1, A2, B1, B2] rather
	// than the label-queue-draining order [A1, B1, A2, B2].
	// A root joins as many rounds as it appeared, starting with the first;
	// a struct nested in a conditional appears fewer times than its peers.
	for i := 0; i < len(roots); {
		runEnd := i + 1
		rounds := roots[i].structInfo.Repeats
		if compID := roots[i].structInfo.CompID; compID != 0 {
			for runEnd < len(roots) &&
				roots[runEnd].structInfo.CompID == compID {
				rounds = max(rounds, roots[runEnd].structInfo.Repeats)
				runEnd++
			}
		}
		for round := range 1 + rounds {
			for j := i; j < runEnd; j++ {
				if round <= roots[j].structInfo.Repeats {
					addRoot(&roots[j])
				}
			}
		}
		i = runEnd
	}
	batches.appendBatch(batch)

	// The frontier is the set of features which must precede whichever
	// feature is added next. Its order does not reach the result, as
	// the sort below orders its candidates by name, so it is kept
	// sorted to drop duplicates.
	var previous, next []adt.Feature
	var previousBatch structMetaBatch
	for _, batch := range batches {
		explicit := batch.isExplicit()
		if len(previousBatch) != 0 &&
			previousBatch[0].pos.Filename() != batch[0].pos.Filename() {
			previous = previous[:0]
		}
		for _, root := range batch {
			root.isExplicit = explicit
			if last := vf.addEdges(previous, root); last != adt.InvalidLabel {
				next = append(next, last)
			} else {
				// A struct adding no fields leaves previous in place.
				next = append(next, previous...)
			}
		}
		slices.Sort(next)
		next = slices.Compact(next)
		previous, next = next, previous[:0]
		previousBatch = batch
	}

	nodes := builder.Build().Sort(index)
	arcs := make([]*adt.Vertex, 0, len(v.Arcs))
	for _, node := range nodes {
		if node.arc != nil {
			arcs = append(arcs, node.arc)
		}
	}
	return arcs
}

// inDeclOrder reports whether v comes from a single struct which declares each
// of v's arcs once, in the same order, so that there is nothing to sort.
// This is the case for most plain data.
func inDeclOrder(v *adt.Vertex) bool {
	if len(v.Structs) != 1 || len(v.Structs[0].Decls) != len(v.Arcs) {
		return false
	}
	for i, decl := range v.Structs[0].Decls {
		if f, ok := decl.(*adt.Field); !ok || f.Label != v.Arcs[i].Label {
			return false
		}
	}
	return true
}

// addEdges adds an edge from every member of previous to the first
// field of sMeta's struct, and from each field to the one after it.
// It returns the last field, or [adt.InvalidLabel] when the struct
// contributes no fields and previous stays in place.
func (vf *vertexFeatures) addEdges(previous []adt.Feature, sMeta *structMeta) adt.Feature {
	last := adt.InvalidLabel

	filename := sMeta.pos.Filename()

	for _, decl := range sMeta.structInfo.Decls {
		currentLabel := adt.InvalidLabel
		switch decl := decl.(type) {
		case *adt.Field:
			currentLabel = decl.Label
		case *adt.DynamicField:
			// This struct contains a dynamic field. If that dynamic
			// field was successfully evaluated into a field, then insert
			// that field into this chain.
			if labels := vf.dynFieldsMap[decl]; len(labels) > 0 {
				currentLabel = labels[0]
				vf.dynFieldsMap[decl] = labels[1:]
			}
		}
		if currentLabel != adt.InvalidLabel {
			node, exists := vf.builder.nodesByFeature[currentLabel]
			if exists && node.structMeta == sMeta {
				// same field within the same structLit
			} else if exists && !sMeta.isExplicit && sMeta.pos.IsValid() &&
				node.structMeta != nil &&
				node.structMeta.pos.Filename() == filename {
				// same field within the same file during implicit unification
			} else {
				node = vf.builder.EnsureNode(currentLabel)
				node.structMeta = sMeta
				from := previous
				if last != adt.InvalidLabel {
					from = []adt.Feature{last}
				}
				if vf.stats != nil {
					vf.stats.OrderEdges += int64(len(from))
				}
				for _, prevLabel := range from {
					vf.builder.AddEdge(prevLabel, currentLabel)
				}
				last = currentLabel
			}
		}
	}

	return last
}
