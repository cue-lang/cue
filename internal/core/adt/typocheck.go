// Copyright 2025 CUE Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     https://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package adt

// This file holds CUE's algorithm to detect misspelled field names.
//
// ## Outline
//
// Typo checking MAY be enabled whenever a node is unified with a definition or
// a struct returned from the close builtin. Each distinct unification of such a
// struct triggers a separate "typo check", which is associated with a unique
// identifier. This identifier is passed along all values that result from
// unification with this struct.
//
// Once the processing of a node is complete, it is checked that for all its
// fields there is supportive evidence that the field is allowed for all structs
// for which typo checking is enabled.
//
// ## Selecting which Structs to Typo Check
//
// The algorithm is quite general and allows many types of heuristics to be
// applied. The initial goal is to mimic V2 semantics as closely as possible to
// facilitate migration to V3.
//
// ### Embeddings
//
// Embeddings provide evidence allowing fields for their enclosing scopes. Even
// when an embedding references a definition, it will not start its own typo
// check.
//
// ### Definitions
//
// By default, all references to non-embedded definitions are typo checked. The
// following situations qualify.
//
//      #A: b: {a: int}
//      a: #A
//
//      // Trigger typo check
//      r1: #A
//      r2: a
//
//      // Do NOT trigger typo check
//      r3: a.b
//
// In the case of r3, no typo check is triggered as the inserted value does not
// reference a definition directly. This choice is somewhat arbitrary. The main
// reason to pick this semantics is to be compatible with V2.
//
// ### Inline structs
//
// Like in V2, inline structs are generally not typo checked. We can add this
// later if necessary.
//
// ## Tracking Evidence
//
// The basic principle of this algorithm is that each (dynamic) reference is
// associated with a unique identifier. When a node is unified with a definition
// all its descendant nodes are tagged with this number if any of the conjuncts
// of this definition end up being unified with such nodes. Once a node finished
// processing, it is checked, recursively, that all its fields adhere to this
// schema by checking that there is supportive evidence that this schema allows
// such fields.
//
// Consider, for instance, the following CUE. Here, the reference to #Schema
// will be assigned the unique identifier 7.
//
// 	foo: #Schema & {
// 		a: 1  // marked with 7 as #Schema has a field `a`.
// 		b: 1  // marked with 7 as the pattern of #Schema allows `b`.
// 		c: 1  // not marked with 7 as #Schema does not have a field `c`.
// 	}
//
// 	#Schema: {
// 		a?:      int
// 		[<="b"]: int
// 	}
//
// Details of this algorithm are included below.
//
// ### Evidence sets and multiple insertions
//
// The same struct may be referred to within a node multiple times. If it is not
// itself a typo-checked definition, it may provide evidence for multiple other
// typo-checked definitions. To avoid having to process the conjuncts of such
// structs multiple times, we will still assign a unique identifier to such
// structs, and will annotate each typo-checked definition to which this applies
// that it is satisfied by this struct.
//
// In other words, each typo-checked struct may be associated with multiple
// unique identifiers that provide evidence for an allowed field. See the
// section below for a more detailed example.
//
// ### Embeddings
//
// Embeddings are a special case of structs that are not typo checked, but may
// provide evidence for other typo-checked definitions. As a struct associated
// with an embedding may be referred to multiple times, we will also assign a
// unique identifier to embeddings. This identifier is then also added to the
// evidence set of the typo-checked definition.
//
// Note that if a definition is embedded within a struct, that struct is
// considered closed after unifying all embeddings. We need to track this
// separately. This is discussed in the code below where appropriate. Ideally,
// we would get rid of this behavior by only allowing "open" or "closed"
// unifications, without considering any of the other context.
//
// Consider the following example:
//
// 	a: #A & { #A, b: int, c: int }
//  #A: #B
//  #B: { b: int }
//
// In this case, for `a`, we need to find evidence that all fields of `#A` are
// allowed. If `a` were to be referenced by another field, we would also
// need to check that the struct with the embedded definition, which is
// closed after unification, is valid.
//
// So, for `a` we track two requirements, say `1`, which corresponds to the
// reference to `#A` and `2`, which corresponds to the literal struct.
// During evaluation, we additionally assign `3` to `#B`.
//
// The algorithm now proceeds as follows. We start with the requirement sets
// `{1}` and `{2}`. For the first, while evaluating definition `#A`, we find
// that this redirects to `#B`. In this case, as `#B` is at least as strict
// as `#A`, we can rewrite the set as `{3}`. This means we need to find
// evidence that each field of `a` is marked with a `3`.
// For the second case, `{2}`, we find that `#A` is embedded. As this is not
// a further restriction, we add the ID for `#A` to the set, resulting in
// `{2, 1}`. Subsequently, `#A` maps to `#B` again, but in this case, as `#A`
// is embedded, it is also additive, resulting in `{2, 1, 3}`, where each field
// in `a` needs to be marked with at least one of these values.
//
// After `a` is fully unified, field `b` will be marked with `3` and thus has
// evidence for both requirements. Field `c`, however, is marked with `2`, which
// only supports the second requirement, and thus will result in a typo
// error.
//
// NOTE 1: that the second set is strictly more permissive than the first
// requirement and could be elided.
// NOTE 2: a reference to the same node within one field is only assigned a
// single ID and only needs to be processed once per node.
//
// ### Pruning of sub nodes
//
// For definitions, typo checking proceeds recursively. However, typo checking
// is disabled for certain fields, even when a node still has subfields. Typo
// checking is disabled if a field has:
//
// - a "naked" top `_` (so not, for instance `{_}`), - an ellipsis `...`, or -
// it has a "non-concrete" validator, like matchN.
//
// In the latter case, the builtin takes over the responsibility of checking the
// type.
//
import (
	"iter"
	"slices"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
)

type defID uint32

type defIDType int8

// See the stringer directive in doc.go for the generated String method.

const (
	// defIDTypeUnknown indicates that the ID is not a definition.
	defIDTypeUnknown defIDType = iota // *

	defEmbedding // E
	defReference // D
	defStruct    // S
)

type containment struct {
	id       defID  // parent defID
	posIndex uint32 // index into [OpContext.positionTable]
}

func (c *OpContext) getNextDefID(n Node) defID {
	c.stats.NumCloseIDs++

	if len(c.containments) == 0 {
		// Our ID starts at 1. Create an extra element for the zero value.
		c.containments = make([]containment, 1, 16)
		// Position index 0 is reserved for [token.NoPos].
		c.positionTable = []token.Pos{token.NoPos}
		c.positionIndex = make(map[token.Pos]uint32)
		c.positionIndex[token.NoPos] = 0
	}

	posIdx := c.internPosition(Pos(n))
	c.containments = append(c.containments, containment{id: 0, posIndex: posIdx})

	return defID(len(c.containments) - 1)
}

// internPosition returns an index into [OpContext.positionTable],
// which deduplicates positions to save memory.
func (c *OpContext) internPosition(p token.Pos) uint32 {
	if idx, ok := c.positionIndex[p]; ok {
		return idx
	}
	idx := uint32(len(c.positionTable))
	if int(idx) != len(c.positionTable) {
		// If we manage to overflow, fall back to index zero for [token.NoPos].
		return 0
	}
	c.positionTable = append(c.positionTable, p)
	c.positionIndex[p] = idx
	return idx
}

type refInfo struct {
	v  *Vertex
	id defID

	// parent is used for enclosing structs and embedding relations.
	parent defID

	// embed defines the scope of the embedding in which id is defined.
	embed defID

	// ignore defines whether we should not do typo checking for this defID.
	ignore bool

	// kind explains the type of defID.
	kind defIDType

	// isRecursive indicates this is recursively closed.
	isRecursive bool

	// reclose indicates the struct literal of a __reclose call, which is
	// closed as the values it embeds through a spread are closed; see
	// [nodeContext.recloseEmbedded].
	reclose bool

	// conjunctOpened indicates this resolver is from an opened conjunction
	// operand ((A & B)...). It must not use the parent==0 shortcut in
	// hasEvidenceForOne, so that mutual constraints between conjunction
	// operands are enforced.
	conjunctOpened bool
}

type conjunctFlags uint8

const (
	cHasEllipsis conjunctFlags = 1 << iota
	cHasTop
	cHasStruct
	cHasOpenValidator
)

type conjunctInfo struct {
	id    defID
	embed defID
	kind  Kind
	flags conjunctFlags
}

func (c conjunctFlags) hasTop() bool {
	return c&(cHasTop) != 0
}

func (c conjunctFlags) hasStruct() bool {
	return c&(cHasStruct) != 0
}

func (c conjunctFlags) forceOpen() bool {
	return c&(cHasOpenValidator) != 0
}

func (c conjunctFlags) hasEllipsis() bool {
	return c&(cHasEllipsis) != 0
}

type replaceID struct {
	from defID
	to   defID
}

func (n *nodeContext) addReplacement(x replaceID) {
	if x.from == 0 || x.from == x.to {
		return
	}

	if x.from < x.to && n.ctx.containments[x.to].id == 0 {
		n.ctx.containments[x.to].id = x.from
		return
	}

	// TODO: we currently may compute n.reqSets too early in some rare
	// circumstances. We clear the set if it needs to be recomputed.
	n.invalidateReqSets()

	n.replaceIDs = append(n.replaceIDs, x)
}

// invalidateReqSets forces the next [getReqSets] to recompute
// the requirement sets.
func (n *nodeContext) invalidateReqSets() {
	n.computedCloseInfo = false
	n.reqSets = n.reqSets[:0]
}

// reqIndex returns the index in n.reqDefIDs of the requirement tracked for v,
// or -1 if there is none.
func (n *nodeContext) reqIndex(v *Vertex) int {
	return slices.IndexFunc(n.reqDefIDs, func(x refInfo) bool { return x.v == v })
}

// reqIndexByID returns the index in n.reqDefIDs of the requirement with the
// scope id p, or -1 if there is none.
func (n *nodeContext) reqIndexByID(p defID) int {
	return slices.IndexFunc(n.reqDefIDs, func(x refInfo) bool { return x.id == p })
}

// reunifiedArc returns the arc which a conjunct with info id belongs to, if n
// unified the conjuncts of that arc a second time, and nil otherwise; see
// [nodeContext.scheduleVertexConjuncts]. Each time, the conjuncts of an arc
// have the scope id which [nodeContext.addResolver] first gave the arc,
// however many embeddings or struct literals within the arc enclose them.
func (n *nodeContext) reunifiedArc(id CloseInfo) *Vertex {
	if id.opID != n.ctx.opID {
		return nil
	}
	for p := id.defID; p != 0; {
		i := n.reqIndexByID(p)
		if i < 0 {
			break
		}
		x := n.reqDefIDs[i]
		if x.kind != defReference {
			p = x.parent
			continue
		}
		if slices.ContainsFunc(n.arcMap, func(u unifiedArc) bool { return u.arc == x.v && u.reunified }) {
			return x.v
		}
		break
	}
	return nil
}

func (n *nodeContext) updateConjunctInfo(k Kind, id CloseInfo, flags conjunctFlags) {
	if n.ctx.OpenDef {
		return
	}
	if id.defID != 0 && id.opID != n.ctx.opID {
		n.ctx.stats.MisalignedConjunct++
		return
	}
	for i, c := range n.conjunctInfo {
		if c.id == id.defID {
			n.conjunctInfo[i].kind &= k
			n.conjunctInfo[i].flags |= flags
			return
		}
	}
	n.ctx.stats.ConjunctInfos++
	if cap(n.conjunctInfo) == 0 {
		// Most nodes collect one or two conjunct infos: start with room for
		// two rather than growing from one.
		n.conjunctInfo = make([]conjunctInfo, 0, 2)
	}
	n.conjunctInfo = append(n.conjunctInfo, conjunctInfo{
		id:    id.defID,
		embed: id.enclosingEmbed,
		kind:  k,
		flags: flags,
	})
	if len(n.conjunctInfo) > int(n.ctx.stats.MaxConjunctInfos) {
		n.ctx.stats.MaxConjunctInfos = int64(len(n.conjunctInfo))
	}
}

// addResolver adds a resolver to typo checking. Both definitions and
// non-definitions should typically be added: non-definitions may be added
// multiple times to a single node. As we only want to insert each conjunct
// once, we need to ensure that within all contexts a single ID assigned to such
// a resolver is tracked.
//
// closes tells how the resolved value closes the node: recursively for a
// reference to a definition, whatever else closes its vertex, as the value
// itself is closed for a closed value unified as is, and not at all for any
// other reference, which is only tracked for its ID.
func (n *nodeContext) addResolver(p Node, v *Vertex, id CloseInfo, closes Closing) CloseInfo {
	forceIgnore := closes == NoClosing
	if n.ctx.OpenDef {
		return id
	}

	if id.opID != 0 && id.opID != n.ctx.opID {
		return id
	}

	if id.Opened || id.ConjunctOpened {
		n.opened = true
		n.ctx.sawOpened = true
	}

	// This can only be true when not using the @experiment(explicitopen).
	closeOuter := id.FromDef && id.FromEmbed && !id.Opened && !id.ConjunctOpened

	if closeOuter && !forceIgnore {
		// Walk up the parent chain of the outer structs to "activate" them.
		outerID := id.outerID
		for i := len(n.reqDefIDs) - 1; i >= 0; i-- {
			x := n.reqDefIDs[i]
			if x.id == outerID && outerID != 0 {
				n.reqDefIDs[i].ignore = false
				if v.ClosedRecursive {
					n.reqDefIDs[i].isRecursive = true
				}
				outerID = x.parent
			}
		}
	}

	var ignore bool
	switch {
	case forceIgnore, id.Opened:
		// Special mode to always ignore the outer enclosing group.
		// This is the case, for instance, if a resolver resolves to a
		// non-definition.
		ignore = true
		// TODO: Consider resetting FromDef.
		// id.FromDef = false
	case id.enclosingEmbed != 0 || id.outerID == 0:
		// We have a reference within an inner embedding group. If this is
		// a definition, or otherwise typo checked struct, we need to track
		// the embedding for mutual compatibility.
		// is a definition:
		// 		a: {
		// 			// Even though #A and #B do not constrain `a` individually,
		// 			// they need to be checked for mutual consistency within
		// 			// the embedding.
		// 			#A & #B
		// 		}
		isClosed := id.FromDef || v.ClosedNonRecursive || v.ClosedRecursive
		ignore = !isClosed
	default:
		// In the default case we can disable typo checking this type if it is
		// an embedding.
		ignore = id.FromEmbed
	}

	dstID := defID(0)
	direct := false
	if i := n.reqIndex(v); i >= 0 {
		x := &n.reqDefIDs[i]
		dstID = x.id
		if closes == ClosesRecursively && !x.isRecursive {
			x.isRecursive = true
			n.invalidateReqSets()
		}
		if !ignore && (x.ignore || (x.conjunctOpened && !id.ConjunctOpened)) {
			// A reference that does not open the vertex overrides the
			// settings of an entry added by #A... or by an operand of
			// (#A & #B)..., closing it again.
			x.ignore = false
			x.parent = id.outerID
			x.embed = id.enclosingEmbed
			x.conjunctOpened = id.ConjunctOpened
		}
		// An entry added within an embedding is satisfied by any field
		// declared outside of it, unlike a later reference which closes the
		// node directly and so needs an entry of its own.
		direct = !ignore && x.embed != 0 && id.enclosingEmbed == 0
	}

	if dstID == 0 || id.enclosingEmbed != 0 || direct {
		next := n.ctx.getNextDefID(p)
		if dstID != 0 {
			// If we need to activate an enclosing embed group, and the resolver
			// was already added, we need to allocate a new ID and add the
			// original ID to the set of the new one.
			n.addReplacement(replaceID{from: next, to: dstID})
		}
		dstID = next

		if cap(n.reqDefIDs) == 0 {
			// Most nodes require one or two defIDs: start with room for two
			// rather than growing from one.
			n.reqDefIDs = make([]refInfo, 0, 2)
		}
		n.reqDefIDs = append(n.reqDefIDs, refInfo{
			v:              v,
			id:             dstID,
			parent:         id.outerID,
			ignore:         ignore,
			kind:           defReference,
			embed:          id.enclosingEmbed,
			isRecursive:    closes == ClosesRecursively,
			conjunctOpened: id.ConjunctOpened,
		})
	}
	srcID := id.defID
	id.opID = n.ctx.opID
	id.defID = dstID

	n.addReplacement(replaceID{from: srcID, to: dstID})

	return id
}

// linkCyclicResolver records the closedness relation of a resolver whose
// conjuncts are not scheduled because v is the node itself or the reference
// was dropped as a cycle. The value is already present in the node, but the
// requirement introduced by the reference still needs the evidence which
// [nodeContext.addResolver] would otherwise have recorded.
//
// A struct which embeds the node admits everything the node admits, so a
// reference back to the node makes the requirements along the containment
// chain of id vacuous. Any other requirement is linked to the one already
// tracked for v.
func (n *nodeContext) linkCyclicResolver(v *Vertex, id CloseInfo) {
	c := n.ctx
	if c.OpenDef || id.defID == 0 || id.opID != c.opID {
		return
	}
	if deref(n.node) != deref(v) {
		if i := n.reqIndex(v); i >= 0 {
			n.addReplacement(replaceID{from: id.defID, to: n.reqDefIDs[i].id})
		}
		return
	}
	// Walk the raw chain rather than using containsDefID, which memoizes
	// flatReplaceIDs while replacements may still be added. Parents are
	// always smaller than their child, so the walk terminates.
	changed := false
	for p := id.defID; p != 0; p = c.containments[p].id {
		i := n.reqIndexByID(p)
		if i >= 0 && !n.reqDefIDs[i].ignore {
			n.reqDefIDs[i].ignore = true
			changed = true
		}
	}
	if changed {
		n.invalidateReqSets()
	}
}

// subField updates a CloseInfo for subfields of a struct.
func (c *OpContext) subField(ci CloseInfo) CloseInfo {
	// TODO: we mostly signal here that we need a new scope if a subfield has
	// another embedding. IOW, we are overloading this field. We may want to
	// consider having a separate field for this.
	ci.FromEmbed = false

	// The priority should be cleared for sub fields: we take default struct
	// in its entirety, but not piecemeal.
	ci.Priority = 0
	return ci
}

// clearCloseCheck clears the CloseInfo for a node, so that it is not
// considered for typo checking.
func (id CloseInfo) clearCloseCheck() CloseInfo {
	id.opID = 0
	id.defID = 0
	id.enclosingEmbed = 0
	id.outerID = 0
	return id
}

func (n *nodeContext) newReq(p Node, id CloseInfo, kind defIDType) CloseInfo {
	if id.defID != 0 && id.opID != n.ctx.opID {
		return id.clearCloseCheck()
	}

	dstID := n.ctx.getNextDefID(p)
	n.addReplacement(replaceID{from: id.defID, to: dstID})

	parent := id.defID
	id.opID = n.ctx.opID
	id.defID = dstID

	switch kind {
	case defEmbedding:
		id.enclosingEmbed = dstID

	case defStruct:
		id.outerID = dstID

	default:
		panic("unknown kind")
	}

	// TODO: consider only adding when record || OpenGraph
	if cap(n.reqDefIDs) == 0 {
		// Most nodes require one or two defIDs: start with room for two
		// rather than growing from one.
		n.reqDefIDs = make([]refInfo, 0, 2)
	}
	n.reqDefIDs = append(n.reqDefIDs, refInfo{
		v:           emptyNode,
		id:          dstID,
		parent:      parent,
		embed:       id.enclosingEmbed,
		ignore:      true,
		kind:        kind,
		isRecursive: id.FromDef,
	})

	return id
}

// AddOpenConjunct adds w as a conjunct of v as if it were opened with the
// postfix ... operator: the closedness rules which w implies are
// disregarded, recursively, even if it is a definition.
// This is called from UnifyAccept only.
func (v *Vertex) AddOpenConjunct(w *Vertex) {
	// Add the conjuncts of a vertex which only unifies opened vertices in
	// its place, so that a chain of such vertices does not nest as deep as
	// it is long. Not those of a vertex which is an error, as exporting a
	// vertex conjunct shows its error rather than its conjuncts.
	if w.unifiesOpenConjuncts() && w.Bottom() == nil {
		for _, c := range w.Conjuncts {
			v.AddOpenConjunct(c.x.(*Vertex))
		}
		return
	}
	v.AddConjunct(MakeConjunct(nil, w, CloseInfo{Opened: true}))
}

// unifiesOpenConjuncts reports whether v only unifies opened vertices, such
// as those added with [Vertex.AddOpenConjunct], so that opening v is the
// same as opening each of them. A copy of such a vertex as data does not
// count, as it no longer has the value of its conjuncts.
func (v *Vertex) unifiesOpenConjuncts() bool {
	if len(v.Conjuncts) == 0 || v.isData {
		return false
	}
	for _, c := range v.Conjuncts {
		if _, ok := c.x.(*Vertex); !ok || !c.CloseInfo.Opened {
			return false
		}
	}
	return true
}

// injectEmbedNode is used to track typo checking within an embedding.
// Consider, for instance:
//
//	#A: {a: int}
//	#B: {b: int}
//	#C: {
//		#A & #B // fails
//		c: int
//	}
//
// In this case, even though #A and #B are both embedded, they are intended
// to be mutually exclusive. We track this by introducing a separate defID
// for the embedding. Suppose that the embedding #A&#B is assigned defID 2,
// where its parent is defID 1. Then #A is assigned 3 and #B is assigned 4.
//
// We can then say that requirement 3 (node A) holds if all fields contain
// either label 3, or any field within 1 that is not 2.
func (n *nodeContext) injectEmbedNode(x Decl, id CloseInfo) CloseInfo {
	if Pos(x).Experiment().ExplicitOpen {
		return id
	}

	id.FromEmbed = true

	// Filter cases where we do not need to track the definition.
	switch x := x.(type) {
	case *BinaryExpr:
		if x.Op != AndOp {
			return id
		}
	}

	return n.newReq(x, id, defEmbedding)
}

// splitStruct is used to mark the outer struct of a field in which embeddings
// occur. The significance is that a reference to this node expects a node
// to be closed, even if it only has embeddings. Consider for instance:
//
//	// A is closed  and allows the fields of #B plus c.
//	A: { { #B }, c: int }
//
// TODO(flatclose): this is a temporary solution to handle the case where a
// definition is embedded within a struct. It can be removed once all supported
// language versions have the #A vs #A... semantics of explicitopen.
func (n *nodeContext) splitStruct(s *StructLit, id CloseInfo) CloseInfo {
	if s.IsFile() || !n.closesLiteral(s) {
		// Files are scheduled one by one at the root of the evaluation,
		// which stays open to fields added by other files or through
		// the API. See splitPackage for a package reached through a
		// reference.
		return id
	}
	return n.splitLiteral(s, id)
}

// splitPackage marks a package reached through a reference, such as an
// imported package used as the value of a field, as the boundary at which
// closedness applies, as splitStruct does for a struct literal. The boundary
// is established once for all files of the package, so that its own fields
// are allowed alongside a definition embedded in any of them.
func (n *nodeContext) splitPackage(v *Vertex, id CloseInfo) CloseInfo {
	// Only the root of an instance holds files, so the conjuncts of any
	// other vertex need not be inspected. A package opened with the
	// explicitopen ... operator is not a boundary either.
	if v.Parent != nil || id.Opened {
		return id
	}
	for _, c := range v.Conjuncts {
		// The files of a package may differ in their experiments.
		if s, ok := c.x.(*StructLit); ok && s.IsFile() && s.hasEmbed() && n.closesLiteral(s) {
			return n.splitLiteral(s, id)
		}
	}
	return id
}

// closesLiteral reports whether closedness applies at the struct literal s,
// which it does not under the explicitopen experiment or OpenDef.
func (n *nodeContext) closesLiteral(s *StructLit) bool {
	return !Pos(s).Experiment().ExplicitOpen && !n.ctx.OpenDef
}

// splitLiteral marks the struct s as the boundary at which closedness
// applies, unless it shares the scope of an enclosing struct.
func (n *nodeContext) splitLiteral(s *StructLit, id CloseInfo) CloseInfo {
	if id.outerID != 0 {
		// A literal nested within a struct scope shares that scope:
		// hasEvidenceForOne looks for evidence one scope up only, so
		// a field declared beside the nested literal in the enclosing
		// one must count for it.
		return id
	}
	if id.FromEmbed {
		// If we already had a struct within this field we can simply use it.
		return id
	}
	return n.splitScope(s, id)
}

// isClosedLiteral reports whether s is written as a closed struct literal,
// #{...}.
func isClosedLiteral(s *StructLit) bool {
	src, ok := s.Src.(*ast.StructLit)
	return ok && src.Hash.IsValid()
}

// closeLiteral closes the node at one level for a closed struct literal,
// #{...}, as close does: each field of the node must be declared in the
// literal.
//
// The group of the literal applies at that one level within a definition as
// well. The levels below are closed by the requirement of the reference to
// the definition, which id carries on to the fields of the literal, and
// which a field declared anywhere in the definition satisfies. A group of
// the literal that applied below its own level would reject a field which
// the definition declares there beside the literal.
func (n *nodeContext) closeLiteral(s *StructLit, id CloseInfo) CloseInfo {
	return n.closedScope(s, id, ClosesOnce, false)
}

// closedScope adds the requirement group of the struct literal s, which is
// closed where it is written: as #{...} or by a builtin marked
// [Builtin.Closes]. Each field of the node must be declared in s, or in
// every struct within it when closes is recursive. A spread of s opens it
// again. A __reclose literal, for which reclose is set, is closed only once
// a value it embeds is, beyond any closing of a close call it wraps; see
// [nodeContext.recloseEmbedded].
//
// The struct enclosing s stays the outer struct of the fields of s, as it
// is for a reference to a closed struct, so that a field the enclosing
// struct declares beside s counts as declared within that outer struct.
func (n *nodeContext) closedScope(s *StructLit, id CloseInfo, closes Closing, reclose bool) CloseInfo {
	if n.ctx.OpenDef {
		return id
	}
	outer := id.outerID
	k := len(n.reqDefIDs)
	id = n.newReq(s, id, defStruct)
	if len(n.reqDefIDs) > k {
		r := &n.reqDefIDs[k]
		r.ignore = id.Opened || closes == NoClosing
		// Unlike the FromDef default of newReq, a close call inside a
		// definition closes its literal at one level only: the reference
		// to the definition closes the levels below.
		r.isRecursive = closes == ClosesRecursively
		r.parent = outer
		r.conjunctOpened = id.ConjunctOpened
		r.reclose = reclose && !id.Opened && !id.ConjunctOpened
	}
	id.outerID = outer
	return id
}

func (n *nodeContext) splitScope(p Node, id CloseInfo) CloseInfo {
	return n.newReq(p, id, defStruct)
}

func (n *nodeContext) checkTypos() {
	ctx := n.ctx
	if ctx.OpenDef {
		return
	}
	noDeref := n.node // noDeref retained for debugging purposes.
	v := noDeref.DerefValue()

	// Stop early, avoiding the work in appendRequired below, if we have no arcs to check.
	if len(v.Arcs) == 0 {
		return
	}

	// Avoid unnecessary errors if the struct itself is in error. Errors in
	// its fields, recorded with ChildError, should not hide its typos.
	if b, ok := v.BaseValue.(*Bottom); ok && !b.CloseCheck && !b.ChildError {
		return
	}

	required := getReqSets(n)
	if len(required) == 0 {
		return
	}

	// The arcs after one which fails the disjunct were not evaluated: they
	// lack evidence of being allowed, and their errors would replace its own.
	arcs := v.Arcs
	if i := slices.IndexFunc(arcs, n.failsDisjunct); i >= 0 {
		arcs = arcs[:i+1]
	}

	// This does not depend on the arc.
	n.removeEllipsisSets(required)

	var err *Bottom
	for _, a := range arcs {
		f := a.Label

		// TODO(mem): child states of uncompleted nodes must have a state.
		a = a.DerefDisjunct()
		na := a.state
		// TODO(refcount): remove: cache in Vertex?
		if na == nil {
			// A node may be evaluated twice, for instance when processing
			// validators. In this case, the closedness will already have been
			// checked and the nodeContext may already be nil.
			continue
		}

		// TODO(perf): somehow prevent error generation of recursive structures,
		// or at least make it cheap. Right now if this field is a typo, likely
		// all descendents will be regarded as typos.
		if b, ok := a.BaseValue.(*Bottom); ok {
			if !b.CloseCheck {
				continue
			}
		}

		if allowedInClosed(f) {
			continue
		}

		if na.hasEvidenceForAll(required, na.conjunctInfo, n.scopeDepth) {
			continue
		}

		// TODO: do not descend on optional?

		if OpenGraphs {
			openDebugGraph(ctx, a, "NOT ALLOWED")
		}

		if b := ctx.notAllowedError(a); b != nil && a.ArcType <= ArcRequired {
			err = CombineErrors(nil, err, b)
		}
	}

	if err != nil {
		n.AddChildError(err) // TODO: should not be necessary.
	}
}

// hasEvidenceForAll reports whether there is evidence in a set of
// conjuncts for each of the typo-checked structs represented by
// the reqSets.
func (n *nodeContext) hasEvidenceForAll(a reqSets, conjuncts []conjunctInfo, ownDepth int32) bool {
	for i, rs := range a {
		if rs.ignored {
			continue
		}
		if rs.removed {
			continue
		}

		if !n.hasEvidenceForOne(a, uint32(i), conjuncts, ownDepth) {
			if n.ctx.LogEval > 0 {
				n.Logf("DENIED BY %d", a[i].id)
			}
			return false
		}
	}
	return true
}

// hasEvidenceForOne reports whether a single typo-checked set has evidence for
// any of its defIDs.
func (n *nodeContext) hasEvidenceForOne(all reqSets, i uint32, conjuncts []conjunctInfo, ownDepth int32) bool {
	a := all[i]
	for _, x := range conjuncts {
		if n.containsDefID(a.id, x.id) {
			return true
		}
	}

	embedScope, ok := all.lookupSet(a.embed)
	if !ok {
		return false
	}

	// For conjunctOpened resolvers with no parent: determine if the
	// field has any conjuncts from within the conjunction's embedding
	// scope. If not, the field is external to the conjunction and
	// should be allowed (the ... opened it). If yes, the field is
	// "known" to the conjunction, and the first check above already
	// determined there's no direct evidence, so reject it.
	if a.conjunctOpened && a.parent == 0 {
		for _, c := range conjuncts {
			if n.containsDefID(embedScope.id, c.embed) {
				return false
			}
		}
		return true
	}

	outerScope, ok := all.lookupSet(a.parent)
	// Whether the outer struct is opened by an ellipsis of the node whose
	// arcs are checked, and not just within the embedding.
	outerOpen := ok && outerScope.removed && outerScope.removedAt == ownDepth &&
		(outerScope.removedEmbed == 0 ||
			!n.containsDefID(embedScope.id, outerScope.removedEmbed))

outer:
	for _, c := range conjuncts {
		if n.containsDefID(embedScope.id, c.embed) {
			// Within the scope of the embedding.
			continue outer
		}

		if !ok {
			return true
		}
		if outerOpen {
			return true
		}

		// If this conjunct is within the outer struct, but outside the
		// embedding scope, this means it was "added" and we do not have
		// to verify it within the embedding scope.
		if n.containsDefID(outerScope.id, c.id) {
			return true
		}
	}
	return false
}

func (n *nodeContext) containsDefID(node, child defID) bool {
	c := n.ctx

	// Build flatReplaceIDs once per nodeContext by traversing the parent chain.
	if !n.computedFlatReplaceIDs {
		for p := n; p != nil; p = p.node.Parent.state {
			if p.ctx != c {
				break
			}
			n.flatReplaceIDs = append(n.flatReplaceIDs, p.replaceIDs...)
			if p.node.Parent == nil {
				break
			}
		}
		slices.SortFunc(n.flatReplaceIDs, func(a, b replaceID) int {
			return int(b.to) - int(a.to)
		})
		n.computedFlatReplaceIDs = true
		n.containsDefIDCache = nil

		if int64(len(n.flatReplaceIDs)) > c.stats.MaxRedirect {
			c.stats.MaxRedirect = int64(len(n.flatReplaceIDs))
		}
	}

	// Parents have smaller defIDs, see [nodeContext.addReplacement], so a
	// walk below both node and the smallest replaced ID cannot reach node.
	if len(n.flatReplaceIDs) == 0 {
		// The walk of [nodeContext.containsDefIDRec], without replacements.
		p := child
		for p > node {
			p = c.containments[p].id
		}
		return p == node && (node != 0 || child == 0)
	}
	stop := min(node, n.minFlatReplaceIDTo())
	if child < stop {
		return false
	}

	// Caching in [nodeContext.containsDefIDCache] adds overhead;
	// only do it if we estimate that [nodeContext.containsDefIDRec]
	// will do significant work by looking at the number of replaceIDs.
	caching := len(n.flatReplaceIDs) > 15

	// Pack node and child into a single uint64 key for faster map lookups.
	key := uint64(node)<<32 | uint64(child)
	// Note that even a map lookup has some overhead, which adds up.
	if caching {
		if n.containsDefIDCache == nil {
			n.containsDefIDCache = n.ancestorDefIDCache()
		}
		if result, ok := n.containsDefIDCache[key]; ok {
			return result
		}
	}

	// Seed the visited set with child, as containsDefIDRec explores it now.
	c.containsDefIDVisited = append(c.containsDefIDVisited[:0], child)
	result := n.containsDefIDRec(node, child, child, stop)

	if caching {
		n.containsDefIDCache[key] = result
	}

	return result
}

// ancestorDefIDCache returns a new cache of [nodeContext.containsDefID]
// results, or that of an ancestor with the same flatReplaceIDs, which the
// results also depend on. Only nodes adding no replaceIDs can separate the two.
func (n *nodeContext) ancestorDefIDCache() map[uint64]bool {
	for p := n; len(p.replaceIDs) == 0; {
		parent := p.node.Parent
		if parent == nil || parent.state == nil || parent.state.ctx != n.ctx {
			break
		}
		p = parent.state
		if p.containsDefIDCache != nil && slices.Equal(p.flatReplaceIDs, n.flatReplaceIDs) {
			return p.containsDefIDCache
		}
	}
	return make(map[uint64]bool)
}

// minFlatReplaceIDTo returns the minimum 'to' value in
// [nodeContext.flatReplaceIDs], or 0 if it is empty. As they are sorted by 'to'
// in descending order, it is the last one.
func (n *nodeContext) minFlatReplaceIDTo() defID {
	if len(n.flatReplaceIDs) == 0 {
		return 0
	}
	return n.flatReplaceIDs[len(n.flatReplaceIDs)-1].to
}

// containsDefIDRec reports whether node contains child, giving up below stop.
func (n *nodeContext) containsDefIDRec(node, child, start, stop defID) bool {
	c := n.ctx

	// Walk up the containment hierarchy.
	// Since p only decreases and flatReplaceIDs is sorted by 'to' (descending),
	// we maintain a cursor and scan linearly forwards through matches.
	// This is O(H + R) total, where R is the number of redirects.
	cursor := 0
	minTo := n.minFlatReplaceIDTo()
	for p := child; p != 0; {
		if p == node {
			return true
		}
		if p < stop {
			return false
		}

		// Early bailout: if p < minTo, no replaceID entries
		// can match p, so we can skip replacement scanning entirely.
		if p >= minTo {
			// Skip entries where 'to' > p.
			for cursor < len(n.flatReplaceIDs) && n.flatReplaceIDs[cursor].to > p {
				cursor++
			}

			// Process all entries with 'to' == p.
			for cursor < len(n.flatReplaceIDs) && n.flatReplaceIDs[cursor].to == p {
				from := n.flatReplaceIDs[cursor].from
				// Replacements may form cycles, for instance between mutually
				// embedded definitions under the explicitopen experiment.
				// Exploring a source we already explored within this
				// top-level call cannot yield a new match, and following a
				// cycle would recurse forever, so explore each one once.
				if !slices.Contains(c.containsDefIDVisited, from) {
					c.containsDefIDVisited = append(c.containsDefIDVisited, from)
					if n.containsDefIDRec(node, from, start, stop) {
						return true
					}
				}
				cursor++
			}
			// cursor now points to the first entry with 'to' < p (or past the end)
			// which is perfect for the next iteration with an even smaller p.
		}

		p = c.containments[p].id
		if p == start {
			// We won't match node we haven't already after one cycle.
			return false
		}
	}

	return child == node
}

// reqSets defines a set of sets of defIDs that can each satisfy a required id.
//
// A reqSet holds a sequence of a defID "representative", or "head" for a
// requirement, followed by all defIDs that satisfy this requirement. For head
// elements, size indicates the number of entries in the set, including the
// head. For non-head elements, size is 0.
type reqSets []reqSet

// A single reqID might be satisfied by multiple defIDs, if the definition
// associated with the reqID embeds other definitions, for instance. In this
// case we keep a list of defIDs that may also be satisfied.
type reqSet struct {
	id     defID
	parent defID
	embed  defID // TODO(flatclose): can be removed later.
	kind   defIDType

	// once indicates that a reqSet closes only one level, i.e. closedness
	// is the result of a close()
	once bool
	// ignored indicates whether this reqSet should not be used to check
	// closedness.
	// A group can be ignored while still needed to determine the scope of
	// an outer struct or embedding group.
	// The value of ignored may flip from true to false (e.g. with an embedded
	// definition) or false to true (e.g. getting out of scope of a close()
	// builtin).
	ignored bool
	// removed is like ignored, but is permanent. Once removed, a reqSet cannot
	// be "unremoved". In many cases we cannot actually remove a reqSet as
	// we still need to track the group memberships for embeddings or enclosing
	// structs.
	removed bool
	// removedEmbed is the embedding scope of the ellipsis which removed this
	// reqSet, or zero if it is outside of any embedding. It is only used when
	// checking fields added outside of an embedding against its closedness,
	// which an ellipsis within the embedding does not open.
	removedEmbed defID

	// removedAt is the [nodeContext.scopeDepth] of the node whose conjunct
	// holds the ellipsis which removed this reqSet. An ellipsis opens the
	// fields of its own node only, not those they declare in turn, so it
	// is evidence just when checking the arcs of that node; see
	// [nodeContext.hasEvidenceForOne]. The depth names a single node only
	// because reqSets are inherited down the [Vertex.Parent] chain alone,
	// which scopeDepth counts as well; inheriting them along another path,
	// such as from a shared or copied Vertex, would break this.
	removedAt int32

	// conjunctOpened indicates this requirement is from an opened conjunction
	// operand. See [refInfo.conjunctOpened].
	conjunctOpened bool
}

// mergeCloseInfo merges the conjunctInfo of nw that is missing from nv into nv.
//
// This is used to merge conjunctions from a disjunct to the Vertex that
// originated the disjunct.
// TODO: consider whether we can do without. We usually aim to not check
// such nodes, but sometimes we do.
func mergeCloseInfo(nv, nw *nodeContext) {
	v := nv.node
	w := nw.node
	if w == nil {
		return
	}
	// Merge missing conjunct infos
outer:
	for _, wci := range nw.conjunctInfo {
		for _, vci := range nv.conjunctInfo {
			if wci.id == vci.id {
				continue outer
			}
		}
		nv.conjunctInfo = append(nv.conjunctInfo, wci)
		if nw.ctx != nil {
			nw.ctx.stats.ConjunctInfos++
			if len(nv.conjunctInfo) > int(nw.ctx.stats.MaxConjunctInfos) {
				nw.ctx.stats.MaxConjunctInfos = int64(len(nv.conjunctInfo))
			}
		}
	}

outer2:
	for _, d := range nw.replaceIDs {
		for _, vd := range nv.replaceIDs {
			if d == vd {
				continue outer2
			}
		}
		nv.replaceIDs = append(nv.replaceIDs, d)
	}

	for _, wa := range w.Arcs {
		if va := v.lookupRaw(nv.ctx, wa.Label); va != nil {
			mergeCloseInfo(va.state, wa.state)
		}
	}
}

// getReqSets initializes, if necessary, and returns the reqSets for n.
func getReqSets(n *nodeContext) reqSets {
	if n.computedCloseInfo {
		return n.reqSets
	}

	a := n.reqSets[:0]
	v := n.node

	var parentReqs reqSets
	var parentConjuncts []conjunctInfo
	// Only use the parent's close info from the same OpContext to avoid stale defIDs.
	if p := v.Parent; p != nil && p.state != nil && p.state.ctx == n.ctx {
		if !n.dropParentRequirements {
			parentReqs = getReqSets(p.state)
		}
		parentConjuncts = p.state.conjunctInfo
	}

	// Grow the capacity of the slice ahead of time to avoid incremental growth below.
	a = slices.Grow(a, len(parentReqs)+len(n.reqDefIDs))
	a = append(a, parentReqs...)
	markIgnored(a)
	// Walk the ancestors only when the parent's depth is not available.
	if p := v.Parent; p != nil && p.state != nil && p.state.computedCloseInfo {
		n.scopeDepth = p.state.scopeDepth + 1
	} else {
		n.scopeDepth = 0
		for p := v.Parent; p != nil; p = p.Parent {
			n.scopeDepth++
		}
	}

	last := len(a) - 1

outer:
	for _, y := range n.reqDefIDs {
		// A defReference is never "reactivated" once it is ignored.
		// Embeddings we need to keep around to compute the embedding scope,
		// even when the embedding itself is ignored.
		if y.ignore && y.kind == defReference {
			continue
		}

		for _, x := range a {
			if x.id == y.id {
				continue outer
			}
		}
		a = append(a, reqSet{
			id:             y.id,
			parent:         y.parent,
			once:           y.kind != defEmbedding && !y.ignore && !y.isRecursive,
			ignored:        y.ignore,
			embed:          y.embed,
			kind:           y.kind,
			conjunctOpened: y.conjunctOpened,
		})

		if y.parent != 0 && !y.ignore {
			// Enable outer structs for checking.
			outerID := y.parent
			for i := last; i >= 0 && outerID != 0; i-- {
				x := a[i]
				if x.id == outerID {
					if a[i].ignored {
						a[i].once = !y.isRecursive
					} else {
						a[i].once = a[i].once && !y.isRecursive
					}
					a[i].ignored = false
					outerID = x.parent
				}
			}
		}
	}

	// If 'v' is a hidden field, then all reqSets in 'a' for which there is no
	// corresponding entry in conjunctInfo should be removed from 'a'.
	if allowedInClosed(v.Label) {
		a = filterSets(a, func(a *reqSet) bool {
			for _, c := range n.conjunctInfo {
				if n.containsDefID(a.id, c.id) {
					return true // keep the set
				}
			}
			return false // discard the set
		})
	}

	a = n.filterTop(a, parentConjuncts)

	n.computedCloseInfo = true
	if int64(len(a)) > n.ctx.stats.MaxReqSets {
		n.ctx.stats.MaxReqSets = int64(len(a))
	}
	n.reqSets = a
	return a
}

// If there is a top or ellipsis for all supported conjuncts, we have
// evidence that this node can be dropped.
func (n *nodeContext) filterTop(a reqSets, parentConjuncts []conjunctInfo) reqSets {
	parentDepth := n.scopeDepth - 1
	// outside holds the scopes opened by an ellipsis of the parent in which
	// this node has no conjuncts: it is a field the ellipsis added.
	var outside []defID
	// The ellipses of the parent, found only once a set needs them.
	var parentEllipses []conjunctInfo
	foundEllipses := false
	a = filterSets(a, func(a *reqSet) bool {
		var f conjunctFlags
		hasAny := false

		for _, c := range n.conjunctInfo {
			if n.containsDefID(a.id, c.id) {
				hasAny = true
				flags := c.flags
				if c.id < a.id {
					flags &^= cHasStruct
				}
				f |= flags
			}
		}
		if (f.hasTop() && !f.hasStruct()) || f.forceOpen() {
			return false
		}

		if hasAny && a.kind != defStruct {
			// fast path.
			return true
		}

		if !foundEllipses {
			parentEllipses = ellipsisConjuncts(parentConjuncts)
			foundEllipses = true
		}
		switch id, embed := hasParentEllipsis(n, a, parentEllipses); {
		case id == 0:
		case !hasAny:
			n.removeSet(a, embed, parentDepth)
			outside = append(outside, a.id)
		case a.kind != defStruct:
			// The following logic should only apply to non-structs.
		default:
			hasAny = false
			for _, c := range n.conjunctInfo {
				if n.containsDefID(id, c.id) {
					hasAny = true
					break
				}
			}
			if !hasAny {
				n.removeSet(a, embed, parentDepth)
			}
		}

		return true
	})
	if len(outside) == 0 {
		return a
	}
	// A requirement within such a scope does not apply to the added field
	// either, unless the field has conjuncts of its own within it, as the
	// ellipsis does not reach into those.
outer:
	for x := range a.elemPtrs() {
		if x.removed {
			continue
		}
		for _, c := range n.conjunctInfo {
			if n.containsDefID(x.id, c.id) {
				continue outer
			}
		}
		for p := x.parent; p != 0; {
			ps, ok := a.lookupSet(p)
			if !ok {
				break
			}
			if slices.Contains(outside, p) {
				n.removeSet(x, ps.removedEmbed, ps.removedAt)
				break
			}
			p = ps.parent
		}
	}
	return a
}

// openByEllipsis reports whether n admits fields which none of its conjuncts
// declare. An ellipsis only opens the struct or definition it is part of, so
// this requires each typo-checked struct of n to be opened by one.
func (n *nodeContext) openByEllipsis() bool {
	// A vertex which is not closed admits any field without an ellipsis.
	if v := n.node; n.ctx.OpenDef || !(v.ClosedRecursive || v.ClosedNonRecursive) {
		return true
	}
	return n.ellipsisOpensAll()
}

// ellipsisOpensAll reports whether an ellipsis opens each typo-checked
// struct of n. It is [nodeContext.openByEllipsis] for a node that is closed.
func (n *nodeContext) ellipsisOpensAll() bool {
	required := getReqSets(n)
	if !slices.ContainsFunc(required, func(a reqSet) bool {
		return !a.ignored && !a.removed
	}) {
		return true
	}
	// Mark a small copy on the stack, not the sets shared with the arcs.
	var buf [32]reqSet
	required = append(buf[:0], required...)
	n.removeEllipsisSets(required)
	// The zero conjunctInfo stands for a field added from outside of any
	// definition or embedding.
	return n.hasEvidenceForAll(required, []conjunctInfo{{}}, n.scopeDepth)
}

// settleOpenness records on the vertex of n, which is being finalized, whether
// it admits fields that none of its conjuncts declare, where the marks set
// so far say otherwise. [Vertex.Accept] relies on it.
//
// An ellipsis only opens the struct it is part of: HasEllipsis is cleared
// for a vertex that something else closes regardless. The postfix ...
// operator, in turn, opens a vertex that is marked as closed: that mark
// keeps what the opened reference brings in closed. Opened is set for it.
//
// peek is set if the typo check did not run because another OpContext
// finalizes the vertex, as when a builtin implemented in Go inspects an
// argument before the evaluation that owns it gets to it. The ancestors may
// then still be in progress, so that the question is asked without leaving
// a trace; see [nodeContext.peekOpenByEllipsis]. Without this, the answer
// would depend on who finalizes the vertex first.
func (n *nodeContext) settleOpenness(peek bool) {
	v := n.node
	closed := v.ClosedRecursive || v.ClosedNonRecursive
	if !closed || (!v.HasEllipsis && (v.holdsNoMembers() || !n.underOpened())) {
		return
	}
	var open bool
	if peek {
		open = n.peekOpenByEllipsis()
	} else {
		open = n.openByEllipsis()
	}
	switch {
	case v.HasEllipsis:
		v.HasEllipsis = open
	case open:
		v.Opened = true
	}
}

// holdsNoMembers reports whether v is a scalar or an error without any arcs,
// and which no struct was unified into. [Vertex.Accept] admits no regular
// field or element for it, and subsumption does not take it for a closed
// struct, whatever [Vertex.Opened] says.
func (v *Vertex) holdsNoMembers() bool {
	return len(v.Arcs) == 0 && len(v.Structs) == 0 && v.Kind()&CompositeKind == 0
}

// underOpened reports whether a reference opened with the postfix ...
// operator was added to n or to one of its ancestors, outside of any
// definition. Such a node can admit fields that none of its conjuncts
// declare although it is marked as closed: the mark keeps what the reference
// brings in closed, while the typo check ignores the requirement that the
// opened reference would otherwise add.
//
// A definition closes its value recursively, and so closes again what an
// opened reference within it opened. That is not for the node within the
// definition to tell: a reference to the definition, or into it, adds the
// requirement to the node that refers to it.
func (n *nodeContext) underOpened() bool {
	if !n.ctx.sawOpened {
		return false
	}
	opened := false
	for v := n.node; v != nil; v = v.Parent {
		if v.Label.IsDef() {
			return false
		}
		if s := v.state; s != nil && s.ctx == n.ctx && s.opened {
			opened = true
		}
	}
	return opened
}

// peekOpenByEllipsis reports what [nodeContext.openByEllipsis] will report
// for n once n is finalized. It is for a node that is still in progress, but
// whose conjuncts, and those that its ancestors add to it, are all known,
// and which the caller knows will be closed: a node in progress is not
// marked as closed yet.
//
// The typo check memoizes three things: the requirement sets and the
// replacement lists of the nodes it visits, and the results of
// [nodeContext.containsDefID]. Here they are computed from a state that may
// still change, as replacements may still be added. So the first two are
// discarded again, and the caches are set aside for the duration: the peek
// leaves no trace for the typo check proper to trip over.
func (n *nodeContext) peekOpenByEllipsis() bool {
	c := n.ctx
	if c.OpenDef {
		return true
	}
	type saved struct {
		n          *nodeContext
		closeInfo  bool
		flat       bool
		scopeDepth int32
		cache      map[uint64]bool
	}
	var states []saved
	for p := n; p.ctx == c; {
		states = append(states, saved{p, p.computedCloseInfo, p.computedFlatReplaceIDs, p.scopeDepth, p.containsDefIDCache})
		p.containsDefIDCache = nil
		parent := p.node.Parent
		if parent == nil || parent.state == nil {
			break
		}
		p = parent.state
	}
	defer func() {
		for _, s := range states {
			s.n.containsDefIDCache = s.cache
			if !s.closeInfo {
				s.n.invalidateReqSets()
				s.n.scopeDepth = s.scopeDepth
			}
			if !s.flat {
				s.n.computedFlatReplaceIDs = false
				s.n.flatReplaceIDs = s.n.flatReplaceIDs[:0]
			}
		}
	}()
	return n.ellipsisOpensAll()
}

// ellipsisConjuncts returns those of conjuncts which have an ellipsis, the
// only ones [hasParentEllipsis] looks at. Most nodes have none or few.
func ellipsisConjuncts(conjuncts []conjunctInfo) []conjunctInfo {
	var ellipses []conjunctInfo
	for _, c := range conjuncts {
		if c.flags.hasEllipsis() {
			ellipses = append(ellipses, c)
		}
	}
	return ellipses
}

// hasParentEllipsis reports if any of conjuncts, which all have an ellipsis
// (see [ellipsisConjuncts]), matches any of the ids in a. It returns the id of
// the first such conjunct, and the outermost embedding scope of all of them;
// see [nodeContext.outerEmbed].
//
// TODO(perf): filterTop collects the ellipses of the parent once per child,
// and scans them all for each set, so a struct with an ellipsis in each of
// many embedded structs still costs cubic time. Record once per node which
// scopes enclose an ellipsis, and the outermost embedding scope of each.
func hasParentEllipsis(n *nodeContext, a *reqSet, conjuncts []conjunctInfo) (id, embed defID) {
	for _, c := range conjuncts {
		if !n.containsDefID(a.id, c.id) {
			continue
		}
		if id == 0 {
			id, embed = c.id, c.embed
		} else {
			embed = n.outerEmbed(embed, c.embed)
		}
		if embed == 0 {
			// Already outside of any embedding; no scope can widen that.
			break
		}
	}
	return id, embed
}

// removeEllipsisSets marks the sets in a opened by an ellipsis of n.
// It avoids elemPtrs, which would move a stack copy of a to the heap.
func (n *nodeContext) removeEllipsisSets(a reqSets) {
	ellipses := ellipsisConjuncts(n.conjunctInfo)
	if len(ellipses) == 0 {
		return
	}
	for i := range a {
		if id, embed := hasParentEllipsis(n, &a[i], ellipses); id != 0 {
			n.removeSet(&a[i], embed, n.scopeDepth)
		}
	}
}

// removeSet marks a as removed by an ellipsis from the embedding scope embed,
// held by a conjunct of the node at the given depth.
func (n *nodeContext) removeSet(a *reqSet, embed defID, depth int32) {
	if a.removed {
		embed = n.outerEmbed(a.removedEmbed, embed)
	}
	a.removed = true
	a.removedEmbed = embed
	a.removedAt = depth
}

// outerEmbed returns the innermost scope which contains both of the embedding
// scopes x and y, or zero, meaning outside of any embedding, if none does.
func (n *nodeContext) outerEmbed(x, y defID) defID {
	if x == 0 || y == 0 {
		return 0
	}
	if n.containsDefID(y, x) {
		return y
	}
	for p := x; p != 0; p = n.ctx.containments[p].id {
		if n.containsDefID(p, y) {
			return p
		}
	}
	return 0
}

func markIgnored(a reqSets) {
	for e := range a.elemPtrs() {
		if e.once { //  || e.id == 0
			e.ignored = true
		}
	}
}

// filterSets keeps all reqSets e in a for which f(e) and removes the rest.
func filterSets(a reqSets, f func(e *reqSet) bool) reqSets {
	temp := a[:0]
	for i := range a {
		set := &a[i]
		if f(set) {
			temp = append(temp, *set)
		}
	}
	return temp
}

func (a reqSets) elemPtrs() iter.Seq[*reqSet] {
	return func(yield func(e *reqSet) bool) {
		for i := range a {
			if !yield(&a[i]) {
				return
			}
		}
	}
}

// lookupSet returns the set in a with the given id, and reports whether there
// is such a set.
func (a reqSets) lookupSet(id defID) (reqSet, bool) {
	if id != 0 {
		for i := range a {
			if a[i].id == id {
				return a[i], true
			}
		}
	}
	return reqSet{}, false
}
