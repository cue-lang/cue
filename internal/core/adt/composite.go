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

package adt

import (
	"fmt"
	"iter"
	"slices"
	"sync/atomic"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/iterutil"
)

// TODO: unanswered questions about structural cycles:
//
// 1. When detecting a structural cycle, should we consider this as:
//    a) an unevaluated value,
//    b) an incomplete error (which does not affect parent validity), or
//    c) a special value.
//
// Making it an error is the simplest way to ensure reentrancy is disallowed:
// without an error it would require an additional mechanism to stop reentrancy
// from continuing to process. Even worse, in some cases it may only partially
// evaluate, resulting in unexpected results. For this reason, we are taking
// approach `b` for now.
//
// This has some consequences of how disjunctions are treated though. Consider
//
//     list: {
//        head: _
//        tail: list | null
//     }
//
// When making it an error, evaluating the above will result in
//
//     list: {
//        head: _
//        tail: null
//     }
//
// because list will result in a structural cycle, and thus an error, it will be
// stripped from the disjunction. This may or may not be a desirable property. A
// nice thing is that it is not required to write `list | *null`. A disadvantage
// is that this is perhaps somewhat inexplicit.
//
// When not making it an error (and simply cease evaluating child arcs upon
// cycle detection), the result would be:
//
//     list: {
//        head: _
//        tail: list | null
//     }
//
// In other words, an evaluation would result in a cycle and thus an error.
// Implementations can recognize such cases by having unevaluated arcs. An
// explicit structure cycle marker would probably be less error prone.
//
// Note that in both cases, a reference to list will still use the original
// conjuncts, so the result will be the same for either method in this case.
//
//
// 2. Structural cycle allowance.
//
// Structural cycle detection disallows reentrancy as well. This means one
// cannot use structs for recursive computation. This will probably preclude
// evaluation of some configuration. Given that there is no real alternative
// yet, we could allow structural cycle detection to be optionally disabled.

// An Environment links the parent scopes for identifier lookup to a composite
// node. Each conjunct that make up node in the tree can be associated with
// a different environment (although some conjuncts may share an Environment).
//
// An Environment must not be modified once in use, as it may be shared;
// make a copy instead.
type Environment struct {
	Up *Environment

	// Vertex should not be accessed directly in most cases.
	// Use DerefVertex(ctx) instead to handle overlay mappings correctly.
	//
	// TODO(mvdan): unexport this field, or give it a longer name
	// to clarify it should not be read directly in most cases?
	Vertex *Vertex

	// DynamicLabel is only set when instantiating a field from a pattern
	// constraint. It is used to resolve label references.
	DynamicLabel Feature

	// CompID identifies the comprehension firing whose body produced the
	// conjuncts scheduled under this Environment, or 0 for non-comprehension
	// envs. Toposort uses it to group sibling decls inserted per yield by the
	// same comprehension so their dynamic-field labels drain in iteration
	// order. Allocated from [OpContext.nextCompID]; placed next to
	// DynamicLabel so the two uint32 fields share an 8-byte slot.
	CompID uint32
}

// emptyEnv is the environment of all conjuncts created without one.
var emptyEnv = &Environment{}

// Equal reports whether e and f refer to the same node.
func (e *Environment) Equal(ctx *OpContext, f *Environment) bool {
	return e.key(ctx) == f.key(ctx)
}

// sameScope reports whether e and f are the same environment, or were made
// by scheduling the same conjuncts into the same nodes twice, so that an
// expression has the same value in both.
func (e *Environment) sameScope(f *Environment) bool {
	for e != f {
		if e == nil || f == nil ||
			e.Vertex != f.Vertex || e.DynamicLabel != f.DynamicLabel || e.CompID != f.CompID {
			return false
		}
		e, f = e.Up, f.Up
	}
	return true
}

// envKey is the identity of an environment as [Environment.Equal] compares
// it: its parent environment and the vertex it resolves to. Environment
// pointers are shared across disjunct branches (overlay cloning copies task
// environments), where they resolve to a different clone of their vertex in
// each, so the pointer alone does not identify an environment; see
// [Environment.DerefVertex].
type envKey struct {
	up     *Environment
	vertex *Vertex
}

func (e *Environment) key(ctx *OpContext) envKey {
	return envKey{up: e.Up, vertex: e.DerefVertex(ctx)}
}

// funcEnvKey identifies an environment for the caches of function calls. Its
// label tells apart the fields instantiated from a pattern, as in [SameFunc].
type funcEnvKey struct {
	envKey
	label Feature
}

func (e *Environment) funcKey(ctx *OpContext) funcEnvKey {
	return funcEnvKey{envKey: e.key(ctx), label: e.DynamicLabel}
}

type cacheKey struct {
	Expr Expr
	Arc  *Vertex
}

// letCacheEntry is a cached LetReference result. fromRecompute records that
// this computation replaced an earlier cached cycle placeholder; such an
// entry is not itself discarded again. See LetReference.resolve.
type letCacheEntry struct {
	v             *Vertex
	fromRecompute bool
}

// DerefVertex returns the dereferenced vertex for this environment.
// It must be used instead of directly accessing the Vertex field
// to handle overlay mappings correctly during disjunction evaluation.
func (e *Environment) DerefVertex(ctx *OpContext) *Vertex {
	if ctx == nil {
		return e.Vertex
	}
	return ctx.derefRoot(e.Vertex)
}

// Ancestor returns the environment count levels up from e,
// as counted by [FieldReference.UpCount].
func (e *Environment) Ancestor(count int32) *Environment {
	for range count {
		e = e.Up
	}
	return e
}

func (e *Environment) up(ctx *OpContext, count int32) *Environment {
	for range count {
		e = e.Up
		// An overlay never maps a vertex to nil,
		// so this needs no [Environment.DerefVertex].
		ctx.Assertf(ctx.Pos(), e.Vertex != nil, "Environment.up encountered a nil vertex")
	}
	return e
}

// A Vertex is a node in the value tree. It may be a leaf or internal node.
// It may have arcs to represent elements of a fully evaluated struct or list.
//
// For structs, it only contains definitions and concrete fields.
// optional fields are dropped.
//
// It maintains source information such as a list of conjuncts that contributed
// to the value.
type Vertex struct {
	// Parent links to a parent Vertex. This parent should only be used to
	// access the parent's Label field to find the relative location within a
	// tree.
	Parent *Vertex

	// State:
	//   eval: nil, BaseValue: nil -- unevaluated
	//   eval: *,   BaseValue: nil -- evaluating
	//   eval: *,   BaseValue: *   -- finalized
	//
	state *nodeContext

	// origin, for the root of an instance and its copies, records what the
	// root was made from; see [Vertex.ImportTemplate] and [Vertex.RootInfo].
	origin *rootOrigin

	// finalizedBy is the [OpContext.finalizeID] of the [Vertex.Finalize]
	// call whose evaluation finalized this vertex, cleared once
	// [OpContext.finalizeDeep] walks it. A vertex stamped by the running
	// call was made by it, and is not shared yet.
	finalizedBy uint64

	// Label is the feature leading to this vertex.
	Label Feature

	// TODO: move the following fields to nodeContext.

	// status indicates the evaluation progress of this vertex.
	status vertexStatus

	// isData indicates that this Vertex is to be interpreted as data: pattern
	// and additional constraints, as well as optional fields, should be
	// ignored.
	isData bool

	// ClosedRecursive indicates whether this Vertex is recursively closed.
	// This is the case, for instance, if it is a node in a definition or if one
	// of the conjuncts, or ancestor conjuncts, is a definition.
	ClosedRecursive bool

	// ClosedNonRecursive indicates that this Vertex has been closed for this
	// level only. This supports the close builtin.
	ClosedNonRecursive bool

	// OpenedShared is set when this Vertex structure shares a vertex through
	// a reference opened with the postfix ... operator, and overrides any of
	// the above booleans. It stays unset if any reference to the same vertex
	// does not open it. Use [Vertex.sharesOpened] to tell whether a
	// reference to this Vertex is opened.
	OpenedShared bool

	// Opened is set when this Vertex admits fields that none of its conjuncts
	// declare although it is marked as closed: it, or an ancestor, unifies
	// with a reference opened with the postfix ... operator. The mark keeps
	// what that reference brings in closed for nodes that are not opened. It
	// is set when the Vertex is finalized, and overrides ClosedRecursive and
	// ClosedNonRecursive for [Vertex.Accept]. A Vertex that shares an opened
	// vertex has OpenedShared set instead; [Vertex.IsOpened] reads both.
	Opened bool

	// ClosedShared is set when this Vertex structure shares a vertex through
	// a reference naming a definition, or shares a definition. It stops
	// [Vertex.sharedMark] here: the definition closes what is shared,
	// whatever the vertices beyond it record, such as [Vertex.Opened], and
	// a reference to this Vertex closes like one naming the definition.
	ClosedShared bool

	// HasEllipsis indicates that this Vertex is open by means of an ellipsis.
	// Until the Vertex is typo checked, it is set if any conjunct has an
	// ellipsis, even if another conjunct closes the Vertex regardless.
	HasEllipsis bool

	// MultiLet indicates whether multiple let fields were added from
	// different sources. If true, a LetReference is resolved per environment
	// via [OpContext.letCache].
	MultiLet bool

	// IsDynamic signifies whether this struct is computed as part of an
	// expression and not part of the static evaluation tree.
	// Used for cycle detection.
	IsDynamic bool

	// IsPatternConstraint indicates that this Vertex is an entry in
	// Vertex.PatternConstraints, or a copy of one made by
	// [Vertex.PatternConstraint].
	IsPatternConstraint bool

	// nonRooted indicates that this Vertex originates within the context of
	// a dynamic, or inlined, Vertex (e.g. `{out: ...}.out``). Note that,
	// through reappropriation, this Vertex may become rooted down the line.
	// Use the !IsDetached method to determine whether this Vertex became
	// rooted.
	nonRooted bool // indicates that there is no path from the root of the tree.

	// anonymous indicates that this Vertex is being computed without an
	// addressable context, or in other words, a context for which there is
	// np path from the root of the file. Typically, the only addressable
	// contexts are fields. Examples of fields that are not addressable are
	// the for source of comprehensions and let fields or let clauses.
	anonymous bool

	// escapes is set on an unfinished vertex, and on its unfinished
	// ancestors, if values which may outlive the node that allocated it can
	// refer to it, such as the values yielded by a for clause binding it.
	escapes bool

	// IsDisjunct indicates this Vertex is a disjunct resulting from a
	// disjunction evaluation.
	IsDisjunct bool

	// IsShared is true if BaseValue holds a Vertex of a node of another path.
	// If a node is shared, the user should be careful with traversal.
	// The debug printer, for instance, takes extra care not to print in a loop.
	IsShared bool

	// ArcType indicates the level of optionality of this arc.
	ArcType ArcType

	// BaseValue is the value associated with this vertex. For lists and structs
	// this is a sentinel value indicating its kind.
	BaseValue BaseValue

	// ChildErrors is the collection of all errors of children.
	ChildErrors *Bottom

	// The parent of nodes can be followed to determine the path within the
	// configuration of this node.
	// Value  Value
	Arcs []*Vertex // arcs are sorted in display order.

	// PatternConstraints are additional constraints that match more nodes.
	// Constraints that match existing Arcs already have their conjuncts
	// mixed in.
	// TODO: either put in StructMarker/ListMarker or integrate with Arcs
	// so that this pointer is unnecessary.
	PatternConstraints *Constraints

	// Conjuncts lists the structs that ultimately formed this Composite value.
	// This includes all selected disjuncts.
	//
	// This value may be nil, in which case the Arcs are considered to define
	// the final value of this Vertex.
	//
	// TODO: all access to Conjuncts should go through functions like
	// [Vertex.LeafConjuncts].
	// We should probably make this an unexported field.
	Conjuncts ConjunctGroup

	// Structs is a slice of struct literals that contributed to this value.
	// This information is used to compute the topological sort of arcs.
	Structs []StructInfo

	arcIndex *finalArcIndex
}

// finalArcIndex maps the labels of a finalized struct's arcs to their
// positions. It never changes, so concurrent readers may share it.
//
// A copy of the vertex has the same index and arcs, and may then be given
// other arcs, which the index does not describe. Nothing may change the
// indexed arcs in place.
type finalArcIndex struct {
	// arcs is the address of the first arc indexed. With the number of
	// arcs, len(pos), it tells whether a vertex still has the arcs indexed.
	arcs **Vertex

	// first and last are the first and last arcs indexed, to notice a bug
	// which changed the arcs in place, such as by filtering them or by
	// appending to fewer of them.
	first, last *Vertex

	pos map[Feature]int32
}

// appliesTo reports whether x indexes arcs, the arcs of a vertex with x as
// its index. It does not for a vertex with no index, nor for a copy of an
// indexed vertex which got other arcs since. It panics if arcs are the ones
// indexed, but were changed in place.
func (x *finalArcIndex) appliesTo(arcs []*Vertex) bool {
	if x == nil || len(arcs) == 0 || x.arcs != &arcs[0] || len(x.pos) != len(arcs) {
		return false
	}
	if arcs[0] != x.first || arcs[len(arcs)-1] != x.last {
		// A bug: the arcs changed in place without the index being
		// cleared, as a copy of the vertex which shares them could do.
		panic(staleArcIndex)
	}
	return true
}

// deref is like [Vertex.derefSharedDisjunct], but returns the original
// vertex that the result overlays while it is being evaluated, such as for
// a disjunct.
func deref(v *Vertex) *Vertex {
	v = v.derefSharedDisjunct()
	if n := v.state; n != nil {
		v = n.underlying
	}
	if v == nil {
		panic("unexpected nil underlying with non-nil state")
	}
	return v
}

func equalDeref(a, b *Vertex) bool {
	return deref(a) == deref(b)
}

// ImportTemplate returns the shared package root that v was instantiated from
// by [OpContext.ImportInstance], or nil if v is not a per-evaluation instance
// of an imported package. The runtime registers only the shared root, so use
// this to map an instance back to its [build.Instance].
func (v *Vertex) ImportTemplate() *Vertex {
	// A copy of a root is not the root of its package.
	if o := v.origin; o != nil && o.root == v {
		return o.template
	}
	return nil
}

// rootOrigin records what a root vertex was made from. Copies of the vertex
// share it.
type rootOrigin struct {
	// template is the shared package root that an instance created by
	// [OpContext.ImportInstance] was instantiated from.
	template *Vertex

	// root is the vertex which the origin was made for, so that its copies
	// are not mistaken for it.
	root *Vertex
	info any
}

// PackageTemplate is like [Vertex.ImportTemplate], but also reports the
// template for a copy of a package root, such as one of its disjuncts, which
// belongs to the package without being its root.
func (v *Vertex) PackageTemplate() *Vertex {
	if o := v.origin; o != nil {
		return o.template
	}
	return nil
}

// RootInfo returns what [Vertex.SetRootInfo] recorded for v, or nil if there
// is nothing, as for a copy of a root.
func (v *Vertex) RootInfo() any {
	if o := v.origin; o != nil && o.root == v {
		return o.info
	}
	return nil
}

// SetRootInfo records info for v, the root of an instance, for the runtime
// which built it, so that info lives exactly as long as v does. It must be
// called before v is shared.
func (v *Vertex) SetRootInfo(info any) {
	v.origin = &rootOrigin{root: v, info: info}
}

// newInlineVertex creates a Vertex that is needed for computation, but for
// which there is no CUE path defined from the root Vertex.
func (ctx *OpContext) newInlineVertex(parent *Vertex, v BaseValue, a ...Conjunct) *Vertex {
	// TODO: parent is an unused parameter here. Setting [Vertex.Parent] to it
	// improves paths in a bunch of errors, fixing regressions compared to evalv2.
	// However, it also breaks a few tests. Perhaps try with evalv4.
	return ctx.initInlineVertex(&Vertex{}, v, a)
}

// newInlineVertex1 is like [OpContext.newInlineVertex] with a single
// conjunct, which it allocates together with the vertex.
func (ctx *OpContext) newInlineVertex1(parent *Vertex, v BaseValue, c Conjunct) *Vertex {
	alloc := &struct {
		v Vertex
		c [1]Conjunct
	}{c: [1]Conjunct{c}}
	return ctx.initInlineVertex(&alloc.v, v, alloc.c[:])
}

func (ctx *OpContext) initInlineVertex(n *Vertex, v BaseValue, a []Conjunct) *Vertex {
	*n = Vertex{
		BaseValue: v,
		IsDynamic: true,
		ArcType:   ArcMember,
		Conjuncts: a,
	}
	if len(ctx.freeScope) > 0 {
		state := ctx.freeScope[len(ctx.freeScope)-1]
		state.toFree = append(state.toFree, n)
	}
	if ctx.inDetached > 0 {
		n.anonymous = true
	}
	return n

}

// updateArcType updates v.ArcType if t is more restrictive.
func (v *Vertex) updateArcType(t ArcType) {

	s := v.state
	if v.ArcType == ArcPending && s != nil {
		c := s.ctx
		if s.scheduler.frozen.meets(arcTypeKnown) {
			p := token.NoPos
			if src := c.Source(); src != nil {
				p = src.Pos()
			}
			parent := v.Parent
			parent.reportFieldCycleError(c, p, v.Label)
			return
		}
	}
	if t >= v.ArcType || v.ArcType == ArcNotPresent {
		return
	}
	if v.Parent != nil && v.Parent.ArcType == ArcPending && v.Parent.state != nil {
		// TODO: check that state is always non-nil.
		v.Parent.state.unshare()
	}
	v.ArcType = t
}

// isDefined indicates whether this arc is a "value" field, and not a constraint
// or void arc.
func (v *Vertex) isDefined() bool {
	return v.ArcType == ArcMember
}

// IsConstraint reports whether the Vertex is an optional or required field.
func (v *Vertex) IsConstraint() bool {
	return v.ArcType == ArcOptional || v.ArcType == ArcRequired
}

// faultsParent reports whether an error in v is an error of its parent, which
// holds for regular and required fields. Errors are allowed in let fields, and
// an optional, pending, or absent arc is not part of the parent's value.
func (v *Vertex) faultsParent() bool {
	return !v.Label.IsLet() && v.ArcType <= ArcRequired
}

// IsDefined indicates whether this arc is defined meaning it is not a
// required or optional constraint and not a "void" arc.
// It will evaluate the arc, and thus evaluate any comprehension, to make this
// determination.
func (v *Vertex) IsDefined(c *OpContext) bool {
	if v.isDefined() {
		return true
	}
	if v.Parent != nil && v.Parent.status == finalized {
		return false
	}
	v.Finalize(c)
	return v.isDefined()
}

// Rooted reports if it is known there is a path from the root of the tree to
// this Vertex. If this returns false, it may still be rooted if the node
// originated from an inline struct, but was later reappropriated.
func (v *Vertex) Rooted() bool {
	return !v.nonRooted && !v.Label.IsLet() && !v.IsDynamic
}

// Internal is like !Rooted, but also counts internal let nodes as internal.
func (v *Vertex) Internal() bool {
	return v.nonRooted || v.anonymous || v.IsDynamic
}

// IsDetached reports whether this Vertex does not have a path from the root.
func (v *Vertex) IsDetached() bool {
	// v might have resulted from an inline struct that was subsequently shared.
	// In this case, it is still rooted.
	for v != nil {
		if v.Rooted() {
			return false
		}
		// Already take into account the provisionally assigned parent.
		if v.state != nil && v.state.parent != nil {
			v = v.state.parent
		} else {
			v = v.Parent
		}
	}

	return true
}

// MayAttach reports whether this Vertex may attach to another arc.
// The behavior is undefined if IsDetached is true.
func (v *Vertex) MayAttach() bool {
	return !v.Label.IsLet() && !v.anonymous
}

// enclosingDef returns the innermost definition at or above v, or nil if v
// does not lie within one. A definition closes its value recursively, so a
// value at such a path is closed even though neither its label nor its own
// conjuncts say so.
func enclosingDef(v *Vertex) *Vertex {
	for ; v != nil; v = v.Parent {
		if v.Label.IsDef() {
			return v
		}
	}
	return nil
}

type ArcType uint8

// See the stringer directive in doc.go for the generated String method.

const (
	// ArcMember means that this arc is a normal non-optional field
	// (including regular, hidden, and definition fields).
	ArcMember ArcType = iota

	// ArcRequired is like optional, but requires that a field be specified.
	// Fields are of the form foo!.
	ArcRequired

	// ArcOptional represents fields of the form foo? and defines constraints
	// for foo in case it is defined.
	ArcOptional

	// ArcPending means that it is not known yet whether an arc exists and that
	// its conjuncts need to be processed to find out. This happens when an arc
	// is provisionally added as part of a comprehension, but when this
	// comprehension has not yet yielded any results.
	//
	// TODO: make this a separate state so that we can track which arcs still
	// have unresolved comprehensions.
	ArcPending

	// ArcNotPresent indicates that this arc is not present and, unlike
	// ArcPending, needs no further processing.
	ArcNotPresent

	// TODO: define a type for optional arcs. This will be needed for pulling
	// in optional fields into the Vertex, which, in turn, is needed for
	// structure sharing, among other things.
	// We could also define types for required fields and potentially lets.
)

// ConstraintFromToken converts a given AST constraint token to the
// corresponding ArcType.
func ConstraintFromToken(t token.Token) ArcType {
	switch t {
	case token.OPTION:
		return ArcOptional
	case token.NOT:
		return ArcRequired
	}
	return ArcMember
}

// Token reports the token corresponding to the constraint represented by a,
// or token.ILLEGAL otherwise.
func (a ArcType) Token() (t token.Token) {
	switch a {
	case ArcOptional:
		t = token.OPTION
	case ArcRequired:
		t = token.NOT
	}
	return t
}

// Suffix reports the field suffix for the given ArcType if it is a
// constraint or the empty string otherwise.
func (a ArcType) Suffix() string {
	switch a {
	case ArcOptional:
		return "?"
	case ArcRequired:
		return "!"

	// For debugging internal state. This is not CUE syntax.
	case ArcPending:
		return "*"
	case ArcNotPresent:
		return "-"
	}
	return ""
}

type StructInfo struct {
	*StructLit

	// Repeats tracks how many additional times this struct appeared via
	// [Vertex.AddStruct]. This is used by toposort to give proper weight to
	// repeated structs.
	Repeats uint32

	// CompID identifies the comprehension firing whose body produced this
	// struct, or 0 if the struct does not originate from a comprehension
	// body. Toposort groups sibling decls inserted per yield by the same
	// comprehension so their dynamic-field labels drain in iteration order.
	// Paired with Repeats so both uint32 fields share an 8-byte slot.
	CompID uint32

	// Embed indicates the struct in which this struct is embedded (originally),
	// or nil if this is a root structure.
	// Embed   *StructInfo
	// Context *RefInfo // the location from which this struct originates.

	// fromDef records whether the struct was only ever added from within
	// a definition, as tracked by [CloseInfo.FromDef].
	fromDef bool
}

// vertexStatus indicates the evaluation progress of a Vertex.
type vertexStatus int8

// See the stringer directive in doc.go for the generated String method.

const (
	// unprocessed indicates a Vertex has not been processed before.
	// Value must be nil.
	unprocessed vertexStatus = iota

	// evaluating means that the current Vertex is being evaluated. If this is
	// encountered it indicates a reference cycle. Value must be nil.
	evaluating

	// partial indicates that the result was only partially evaluated. It will
	// need to be fully evaluated to get a complete results.
	//
	// TODO: this currently requires a renewed computation. Cache the
	// nodeContext to allow reusing the computations done so far.
	partial

	// conjuncts is the state reached when all conjuncts have been evaluated,
	// but without recursively processing arcs.
	conjuncts

	// finalized means that this node is fully evaluated and that the results
	// are save to use without further consideration.
	finalized
)

// Wrap creates a Vertex that takes w as a shared value. This allows users
// to set different flags for a wrapped Vertex.
func (c *OpContext) Wrap(v *Vertex, id CloseInfo) *Vertex {
	w := c.newInlineVertex(nil, nil, v.Conjuncts...)
	n := w.getState(c)
	n.share(makeAnonymousConjunct(nil, v, nil), v, id)
	return w
}

// Status returns the status of the current node. When reading the status, one
// should always use this method over directly reading status field.
func (v *Vertex) Status() vertexStatus {
	v = v.DerefValue()
	return v.status
}

// ForceDone prevents v from being evaluated.
func (v *Vertex) ForceDone() {
	v.status = finalized
}

// IsUnprocessed reports whether v is unprocessed.
func (v *Vertex) IsUnprocessed() bool {
	return v.Status() == unprocessed
}

// LeafConjuncts iterates over all conjuncts that are leaves of the [ConjunctGroup] tree.
func (v *Vertex) LeafConjuncts() iter.Seq[Conjunct] {
	return func(yield func(Conjunct) bool) {
		_ = iterConjuncts(v.Conjuncts, yield)
	}
}

func iterConjuncts(a []Conjunct, yield func(Conjunct) bool) bool {
	for _, c := range a {
		switch x := c.x.(type) {
		case *ConjunctGroup:
			if !iterConjuncts(*x, yield) {
				return false
			}
		default:
			if !yield(c) {
				return false
			}
		}
	}
	return true
}

// ConjunctsSeq iterates over all conjuncts that are leafs in the list of trees given.
func ConjunctsSeq(a []Conjunct) iter.Seq[Conjunct] {
	return func(yield func(Conjunct) bool) {
		_ = iterConjuncts(a, yield)
	}
}

// HasConjuncts reports whether v has any conjuncts.
func (v *Vertex) HasConjuncts() bool {
	return len(v.Conjuncts) > 0
}

// SingleConjunct reports whether there is a single leaf conjunct and returns 1
// if so. It will return 0 if there are no conjuncts or 2 if there are more than
// 1.
//
// This is an often-used operation.
func (v *Vertex) SingleConjunct() (c Conjunct, count int) {
	if v == nil {
		return c, 0
	}
	for c = range v.LeafConjuncts() {
		if count++; count > 1 {
			break
		}
	}
	return c, count
}

// ConjunctAt assumes a Vertex represents a top-level Vertex, such as one
// representing a file or a let expressions, where all conjuncts appear at the
// top level. It may panic if this condition is not met.
func (v *Vertex) ConjunctAt(i int) Conjunct {
	return v.Conjuncts[i]
}

// Value returns the Value of v without definitions if it is a scalar
// or itself otherwise.
func (v *Vertex) Value() Value {
	switch x := v.BaseValue.(type) {
	case nil:
		return nil
	case *StructMarker, *ListMarker:
		return v
	case Value:
		// TODO: recursively descend into Vertex?
		return x
	default:
		panic(fmt.Sprintf("unexpected type %T", v.BaseValue))
	}
}

// isUndefined reports whether a vertex does not have a useable BaseValue yet.
func (v *Vertex) isUndefined() bool {
	if !v.isDefined() {
		return true
	}
	switch v.BaseValue {
	case nil, cycle:
		return true
	}
	return false
}

// IsFinal reports whether this node may no longer be modified.
func (v *Vertex) IsFinal() bool {
	// TODO(deref): the accounting of what is final should be recorded
	// in the original node. Remove this dereference once the old
	// evaluator has been removed.
	return v.Status() == finalized
}

func (x *Vertex) IsConcrete() bool {
	return x.Concreteness() <= Concrete
}

// IsData reports whether v should be interpreted in data mode. In other words,
// it tells whether optional field matching and non-regular fields, like
// definitions and hidden fields, should be ignored.
func (v *Vertex) IsData() bool {
	return v.isData || !v.HasConjuncts()
}

// ToDataSingle creates a new Vertex that represents just the regular fields
// of this vertex. Arcs are left untouched.
// It is used by cue.Eval to convert nodes to data on per-node basis.
func (v *Vertex) ToDataSingle() *Vertex {
	v = v.DerefValue()
	w := *v
	w.isData = true
	w.state = nil
	w.status = finalized
	return &w
}

// ToDataAll returns a new v where v and all its descendents contain only
// the regular fields.
func (v *Vertex) ToDataAll(ctx *OpContext) *Vertex {
	// Create a map to track processed vertices to avoid duplicate processing
	processed := make(map[*Vertex]*Vertex)

	return v.toDataAllRec(ctx, processed)
}

func (v *Vertex) toDataAllRec(ctx *OpContext, processed map[*Vertex]*Vertex) *Vertex {
	// Check if this vertex has already been processed
	if result, exists := processed[v]; exists {
		return result
	}

	// Vertices reached through conjuncts or BaseValue may not be finalized.
	v.Finalize(ctx)

	arcs := make([]*Vertex, 0, len(v.Arcs))
	for _, a := range v.Arcs {
		if !a.IsDefined(ctx) {
			continue
		}
		if a.Label.IsRegular() {
			arcs = append(arcs, a.toDataAllRec(ctx, processed))
		}
	}
	w := *v
	w.state = nil
	w.status = finalized

	w.BaseValue = toDataAllBaseValue(ctx, w.BaseValue, processed)
	w.Arcs = arcs
	w.arcIndex = nil
	w.isData = true

	// Converting to dat drops constraints and non-regular fields. This means
	// that the domain on which they are defined is reduced, which will change
	// closedness properties. We therefore remove closedness. Note that data,
	// in general and JSON specifically, is not closed.
	w.ClosedRecursive = false
	w.ClosedNonRecursive = false

	// The loop below modifies the conjuncts in place, so they must not share
	// v's backing array.
	w.Conjuncts = slices.Clone(v.Conjuncts)

	for i, c := range w.Conjuncts {
		if v, _ := c.x.(Value); v != nil {
			w.Conjuncts[i].x = toDataAllBaseValue(ctx, v, processed).(Value)
		}
		// Always reset all CloseInfo fields to zero. Normally only the top
		// conjuncts matter and get inserted and conjuncts of recursive arcs
		// never come in play. ToDataAll is an exception.
		w.Conjuncts[i].CloseInfo = w.Conjuncts[i].CloseInfo.clearCloseCheck()
	}

	// Store the processed vertex before returning
	processed[v] = &w
	return &w
}

func toDataAllBaseValue(ctx *OpContext, v BaseValue, processed map[*Vertex]*Vertex) BaseValue {
	switch x := v.(type) {
	default:
		return x

	case *Vertex:
		return x.toDataAllRec(ctx, processed)

	case *Disjunction:
		d := *x
		values := x.Values
		// Data mode involves taking default values and if there is an
		// unambiguous default value, we should convert that to data as well.
		switch x.NumDefaults {
		case 0:
		case 1:
			return toDataAllBaseValue(ctx, values[0], processed)
		default:
			values = values[:x.NumDefaults]
		}
		d.Values = make([]Value, len(values))
		for i, v := range values {
			switch x := v.(type) {
			case *Vertex:
				d.Values[i] = x.toDataAllRec(ctx, processed)
			default:
				d.Values[i] = x
			}
		}
		return &d

	case *Conjunction:
		c := *x
		c.Values = make([]Value, len(x.Values))
		for i, v := range x.Values {
			// This case is okay because the source is of type Value.
			c.Values[i] = toDataAllBaseValue(ctx, v, processed).(Value)
		}
		return &c
	}
}

// IsFinal reports whether value v can still become more specific, when only
// considering regular fields.
//
// TODO: move this functionality as a method on cue.Value.
func IsFinal(v Value) bool {
	return isFinal(v, false)
}

func isFinal(v Value, isClosed bool) bool {
	switch x := v.(type) {
	case *Vertex:
		closed := isClosed || x.ClosedNonRecursive || x.ClosedRecursive

		// This also dereferences the value.
		if v, ok := x.BaseValue.(Value); ok {
			return isFinal(v, closed)
		}

		// If it is not closed, it can still become more specific.
		if !closed {
			return false
		}

		for _, a := range x.Arcs {
			if !a.Label.IsRegular() {
				continue
			}
			if a.ArcType > ArcMember && !a.IsErr() {
				return false
			}
			if !isFinal(a, false) {
				return false
			}
		}
		return true

	case *Bottom:
		// Incomplete errors could be resolved by making a struct more specific.
		return x.Code <= StructuralCycleError

	default:
		return v.Concreteness() <= Concrete
	}
}

// func (v *Vertex) IsEvaluating() bool {
// 	return v.Value == cycle
// }

// IsErr is a convenience function to check whether a Vertex represents an
// error currently. It does not finalize the value, so it is possible that
// v may become erroneous after this call.
func (v *Vertex) IsErr() bool {
	// if v.Status() > Evaluating {
	return v.Bottom() != nil
}

// Err finalizes v, if it isn't yet, and returns an error if v evaluates to an
// error or nil otherwise.
func (v *Vertex) Err(c *OpContext) *Bottom {
	v.Finalize(c)
	return v.Bottom()
}

// Bottom reports whether v is currently erroneous It does not finalize the
// value, so it is possible that v may become erroneous after this call.
func (v *Vertex) Bottom() *Bottom {
	// TODO: should we consider errors recorded in the state?
	v = v.DerefValue()
	if b, ok := v.BaseValue.(*Bottom); ok {
		return b
	}
	return nil
}

// func (v *Vertex) Evaluate()

// Unify unifies the given values and returns the result. Unifying the
// values in a single call is more efficient than unifying them pairwise,
// as intermediate results do not need to be computed.
//
// TODO: introduce: Open() wrapper that indicates closedness should be ignored.
//
// Change Value to Node to allow any kind of type to be passed.
func Unify(c *OpContext, vals ...Value) *Vertex {
	v := &Vertex{}

	// We set the parent of the context to be able to detect structural cycles
	// early enough to error on schemas used for validation.
	if n := c.vertex; n != nil {
		v.Parent = n.Parent
		v.Label = n.Label
	}

	for _, x := range vals {
		addConjuncts(c, v, x)
	}

	s := v.getState(c)
	// As this is a new node, we should drop all the requirements from
	// parent nodes, as these will not be aligned with the reinsertion
	// of the conjuncts.
	s.dropParentRequirements = true
	if p := c.vertex; p != nil && p.state != nil && s != nil {
		s.hasNonCyclic = p.state.hasNonCyclic
	}

	v.Finalize(c)

	if c.vertex != nil {
		v.Label = c.vertex.Label
	}

	return v
}

func addConjuncts(ctx *OpContext, dst *Vertex, src Value) {
	closeInfo := ctx.CloseInfo()
	closeInfo.FromDef = false
	c := MakeConjunct(nil, src, closeInfo)

	if v, ok := src.(*Vertex); ok {
		// TODO(v1.0.0): we should determine whether to apply the new semantics
		// for closedness. However, this is not applicable for a Vertex.
		// Ultimately, this logic should be removed.

		// By default, all conjuncts in a node are considered to be not
		// mutually closed. This means that if one of the arguments to Unify
		// closes, but is acquired to embedding, the closeness information
		// is disregarded. For instance, for Unify(a, b) where a and b are
		//
		//		a:  {#D, #D: d: f: int}
		//		b:  {d: e: 1}
		//
		// we expect 'e' to be not allowed.
		//
		// In order to do so, we wrap the outer conjunct in a separate
		// scope that will be closed in the presence of closed embeddings
		// independently from the other conjuncts.
		n := dst.getBareState(ctx)
		c.CloseInfo = n.splitScope(nil, c.CloseInfo)

		// Even if a node is marked as ClosedRecursive, it may be that this
		// is the first node that references a definition.
		// We approximate this to see if the path leading up to this
		// value is a defintion. This is not fully accurate. We could
		// investigate the closedness information contained in the parent.
		if enclosingDef(v) != nil {
			c.CloseInfo.TopDef = true
		}
	}

	dst.AddConjunct(c)
}

// Finalize evaluates v completely. When it returns, it has restored the
// state of c which it changed, so that callers such as the cue package can
// use one context for several values in turn.
func (v *Vertex) Finalize(c *OpContext) {
	// Saving and restoring the error context prevents v from panicking in
	// case the caller did not handle existing errors in the context.
	err := c.errs
	c.errs = nil
	c.finalizeDepth++
	outermost := c.finalizeDepth == 1 && c.evalDepth == 0
	if outermost && v.status != finalized {
		c.finalizeID = finalizeGeneration.Add(1)
	}
	// Deferred, so that a panic unwinding through this call, such as a task
	// yielding, cannot leave a later call looking nested.
	defer func() {
		if outermost {
			c.finalizeID = 0
		}
		c.finalizeDepth--
	}()
	c.unify(v, Flags{
		status:     finalized,
		condition:  allKnown,
		mode:       finalize,
		checkTypos: true,
	})
	// Complete the fields once the evaluation is done, and no earlier:
	// the depth stays raised, as finishing a field may finalize others.
	if outermost && c.finalizeID != 0 {
		c.finalizeDeep(v)
	}
	c.errs = err
}

// finalizeDeep finalizes every field reachable from the finalized vertex v,
// including via the disjuncts of a disjunction, which the evaluation of v
// left unfinished: a field cut off by a structural cycle, a field whose own
// status is stale as it shares a finalized vertex, and the fields of a struct
// which evaluated to an error. It runs once an evaluation is complete, before
// its result can be shared between goroutines, so that no later reader needs
// to finalize a field it reaches.
//
// Only the vertices which this evaluation finalized are walked or written to.
// Any other vertex, such as one of a value this evaluation refers to or one
// built without being evaluated, may already be shared.
//
// The operands of a validator are not covered, as finalizing those in place
// changes how the validator is exported; see [Vertex.FinalizedCopy].
func (c *OpContext) finalizeDeep(v *Vertex) {
	v = v.DerefValue()
	if v.finalizedBy != c.finalizeID {
		return
	}
	v.finalizedBy = 0
	// Use an index, as finalizing an arc may add to the arcs.
	for i := 0; i < len(v.Arcs); i++ {
		a := v.Arcs[i]
		switch {
		case a.status == finalized:
		case a.state == nil && a.IsFinal():
			// a shares a finalized vertex, but its own status is stale.
			a.status = finalized
		default:
			a.Finalize(c)
		}
		c.finalizeDeep(a)
	}
	if d, ok := v.BaseValue.(*Disjunction); ok {
		for _, x := range d.Values {
			if a, ok := x.(*Vertex); ok {
				c.finalizeDeep(a)
			}
		}
	}
}

// finalizeGeneration hands out the values of [OpContext.finalizeID].
var finalizeGeneration atomic.Uint64

// FinalizedCopy returns v if it is finalized, and otherwise the result of
// evaluating a copy of it with a new context for r.
//
// The operand of a validator, such as the list given to matchN, is not
// finalized along with the value holding the validator, and
// [OpContext.finalizeDeep] leaves it alone, after which it may be shared
// between goroutines. Such a vertex is never mutated: a copy of it is
// evaluated on each call.
func (v *Vertex) FinalizedCopy(r Runtime) *Vertex {
	if v.IsFinal() {
		return v
	}
	return v.evaluatedCopy(NewContext(r, nil))
}

// evaluatedCopy evaluates a copy of the unfinished vertex v.
func (v *Vertex) evaluatedCopy(c *OpContext) *Vertex {
	parent := v.Parent
	if parent != nil && !parent.IsFinal() {
		// Evaluating v reaches into its unfinished parent, such as the inline
		// struct an argument is selected from, so use the arc of an evaluated
		// copy of the parent.
		parent = parent.evaluatedCopy(c)
		if w := parent.DerefValue().LookupRaw(v.Label); w != nil && w.IsFinal() {
			return w
		}
		// Not expected: the arc is missing from the copy or left unfinished.
		// Evaluate a copy of v below the parent's copy instead.
	}
	w := &Vertex{
		Parent:    parent,
		Label:     v.Label,
		ArcType:   v.ArcType,
		Conjuncts: slices.Clip(v.Conjuncts),

		// What kind of vertex v is does not follow from its conjuncts.
		isData:              v.isData,
		MultiLet:            v.MultiLet,
		IsDynamic:           v.IsDynamic,
		IsPatternConstraint: v.IsPatternConstraint,
		nonRooted:           v.nonRooted,
		anonymous:           v.anonymous,
	}
	w.Finalize(c)
	return w
}

// ScalarCopy returns a finalized copy of v if it holds a concrete scalar, and
// nil otherwise. It is meant for a v still being evaluated, which another
// context would have to finalize; a final v can be used as is.
//
// The copy keeps the path and conjuncts of v. Its fields are those of v, not
// copies, so v still reports their errors and any it turns into itself.
func (v *Vertex) ScalarCopy() *Vertex {
	d := v.DerefValue()
	if x, _ := d.BaseValue.(Value); !IsConcreteScalar(x) {
		return nil
	}
	w := *d
	w.state = nil
	w.status = finalized
	w.Arcs = slices.Clip(d.Arcs)

	// The same as those of d, unless v shares d.
	w.Parent = v.Parent
	w.Label = v.Label
	w.ArcType = v.ArcType
	w.Conjuncts = slices.Clip(v.Conjuncts)
	return &w
}

func (v *Vertex) Unify(c *OpContext, flags Flags) {
	// Saving and restoring the error context prevents v from panicking in
	// case the caller did not handle existing errors in the context.
	err := c.errs
	c.errs = nil
	// A [Vertex.Finalize] call made by this evaluation is not the outermost.
	c.finalizeDepth++
	defer func() { c.finalizeDepth-- }()
	c.unify(v, flags)
	c.errs = err
}

// CompleteArcsRecursive ensures the set of arcs of v has been computed and,
// unlike [Vertex.CompleteArcsShallow], recursively processes the subfields of
// each arc as well, including typo checking. It does everything [Vertex.Finalize]
// does short of marking v as finalized.
func (v *Vertex) CompleteArcsRecursive(c *OpContext) {
	c.finalizeDepth++
	defer func() { c.finalizeDepth-- }()
	c.unify(v, Flags{
		status:     conjuncts,
		condition:  allKnown,
		mode:       finalize,
		checkTypos: true,
	})
}

// CompleteArcsShallow ensures the set of arcs of v has been computed, without
// recursively processing the subfields of those arcs and without typo checking.
// Use it when only the direct arcs of v are needed; use
// [Vertex.CompleteArcsRecursive] when the subfields must be processed too.
//
// If v is itself still a pending arc, it reports an incomplete error.
func (v *Vertex) CompleteArcsShallow(c *OpContext) {
	c.finalizeDepth++
	defer func() { c.finalizeDepth-- }()
	c.unify(v, Flags{
		status:     conjuncts,
		condition:  allKnown &^ subFieldsProcessed,
		mode:       finalize,
		checkTypos: false,
	})
	if v.ArcType == ArcPending {
		c.undefinedFieldError(v, IncompleteError)
	}
}

func (v *Vertex) AddErr(b *Bottom) {
	v.SetValue(CombineErrors(nil, v.Value(), b))
}

// SetValue sets the value of a node and marks it as finalized.
func (v *Vertex) SetValue(value BaseValue) {
	v.BaseValue = value
	v.status = finalized
}

func (n *nodeContext) setBaseValue(value BaseValue) {
	n.node.BaseValue = value
}

// swapBaseValue swaps the BaseValue of a node with the given value and returns
// the previous value.
func (n *nodeContext) swapBaseValue(value BaseValue) (saved BaseValue) {
	saved = n.node.BaseValue
	n.setBaseValue(value)
	return saved
}

// ToVertex wraps v in a new Vertex, if necessary.
//
// The new Vertex is finalized and has no conjuncts, so it is data as per
// [Vertex.IsData]: unifying it or reading it back uses its value directly.
func ToVertex(v Value) *Vertex {
	switch x := v.(type) {
	case *Vertex:
		return x
	default:
		return &Vertex{
			status:    finalized,
			BaseValue: x,
		}
	}
}

// Unwrap returns the possibly non-concrete scalar value of v, v itself for
// lists and structs, or nil if v is an undefined type.
func Unwrap(v Value) Value {
	// Small enough to inline; most callers pass no vertex.
	if x, ok := v.(*Vertex); ok {
		return x.unwrap()
	}
	return v
}

func (x *Vertex) unwrap() Value {
	// TODO(deref): BaseValue is currently overloaded to track cycles as well
	// as the actual or dereferenced value. We should use the new cycle
	// tracking mechanism for cycle detection and keep BaseValue clean.
	x = x.DerefValue()
	if n := x.state; n != nil && isCyclePlaceholder(x.BaseValue) {
		if n.errs != nil && !n.errs.IsIncomplete() {
			return n.errs
		}
		if n.scalar != nil {
			return n.scalar
		}
	}
	return x.Value()
}

func (v *Vertex) Kind() Kind {
	// This is possible when evaluating comprehensions. It is potentially
	// not known at this time what the type is.
	switch {
	case v.state != nil && v.state.kind == BottomKind:
		return BottomKind
	case v.BaseValue != nil && !isCyclePlaceholder(v.BaseValue):
		return v.BaseValue.Kind()
	case v.state != nil:
		return v.state.kind
	default:
		return TopKind
	}
}

func (v *Vertex) accepts(ok, required bool) bool {
	return ok || (!required && !v.ClosedRecursive)
}

// IsOpenStruct reports whether any field that is not contained within v is allowed.
//
// TODO: merge this function with IsClosedStruct and possibly IsClosedList.
// right now this causes too many issues if we do so.
func (v *Vertex) IsOpenStruct() bool {
	// TODO: move this check to IsClosedStruct. Right now this causes too many
	// changes in the debug output, and it also appears to be not entirely
	// correct.
	if v.HasEllipsis {
		return true
	}
	if v.ClosedNonRecursive {
		return false
	}
	if v.IsClosedStruct() {
		return false
	}
	return true
}

func (v *Vertex) IsClosedStruct() bool {
	// TODO: add this check. Right now this causes issues. It will have
	// to be carefully introduced.
	// if v.HasEllipsis {
	// 	return false
	// }
	switch v.BaseValue.(type) {
	default:
		return false

	case *Vertex:
		// Structure sharing may make another vertex the base value of v.
		// The shared value is only a closed struct if it is a struct at all.
		return v.ClosedRecursive && !v.HasEllipsis && v.Kind() == StructKind

	case *StructMarker:

	case *Disjunction:
		// A disjunction is only a closed struct if all of its disjuncts are.
		if v.Kind() != StructKind {
			return false
		}
	}
	return isClosed(v)
}

// IsClosedList reports whether v is a list that admits no elements beyond
// those it has. Under the OpenLists experiment, a list without an ellipsis is
// closed like a struct: by a definition or by close.
func (v *Vertex) IsClosedList() bool {
	x, ok := v.BaseValue.(*ListMarker)
	if !ok {
		return false
	}
	if !x.IsOpen {
		return true
	}
	return x.NoEllipsis && (v.ClosedRecursive || v.ClosedNonRecursive)
}

// IsOpened reports whether the postfix ... operator opened v, so that v
// admits fields that none of its conjuncts declare although it is marked as
// closed. A vertex that shares another through an opened reference records
// that on itself, as [Vertex.OpenedShared], and one that the operator opened
// without sharing has [Vertex.Opened] set.
//
// A definition closes again what is opened within it for a reference from
// outside of it, which is the view taken here. So neither mark counts for a
// vertex within a definition, nor does the mark of a vertex that it shares.
// A vertex that shares another through a reference to a definition is
// closed by it, whatever the shared vertex records.
func (v *Vertex) IsOpened() bool {
	// Check the flags before walking up the parents, which is costlier.
	x := v.sharedMark()
	return !x.ClosedShared && (x.OpenedShared || x.Opened) && enclosingDef(v) == nil
}

// TODO: return error instead of boolean? (or at least have version that does.)
func (v *Vertex) Accept(ctx *OpContext, f Feature) bool {
	// TODO(#543): remove this check.
	if f.IsDef() {
		return true
	}

	if f.IsHidden() || f.IsLet() {
		return true
	}

	// TODO(deref): right now a dereferenced value holds all the necessary
	// closedness information. In the future we may want to allow sharing nodes
	// with different closedness information. In that case, we should reconsider
	// the use of this dereference. Consider, for instance:
	//
	//     #a: b     // this node is currently not shared, but could be.
	//     b: {c: 1}
	//
	// One exception: a close() result holds its non-recursive closedness on a
	// wrapper vertex (see closeBuiltin); capture it before dereferencing,
	// which would otherwise discard it.
	closed := v.ClosedNonRecursive
	// Likewise for a vertex that shares another through an opened reference.
	opened := v.IsOpened()
	v = v.DerefValue()
	// While v still has unexpanded disjunctions, its final field set is not
	// yet known: allow f if any pending disjunct may declare it, mirroring
	// the expanded case below.
	if s := v.state; s != nil {
		for i := range s.disjunctions {
			d := &s.disjunctions[i]
			for j := range d.numDisjuncts() {
				if mayDeclare(d.expr(j), f) {
					return true
				}
			}
		}
	}
	if x, ok := v.BaseValue.(*Disjunction); ok {
		for _, v := range x.Values {
			if x, ok := v.(*Vertex); ok && x.Accept(ctx, f) {
				return true
			}
		}
		return false
	}

	if f.IsInt() {
		switch v.BaseValue.(type) {
		case *ListMarker:
			// TODO(perf): use precomputed length.
			if f.Index() < iterutil.Count(v.Elems()) {
				return true
			}
			return !v.IsClosedList()

		default:
			return v.Kind()&ListKind != 0
		}
	}

	if k := v.Kind(); k&StructKind == 0 && f.IsString() {
		// If the value is bottom, we may not really know if this used to
		// be a struct.
		if k != BottomKind || len(v.Structs) == 0 {
			return false
		}
	}

	if opened || (!closed && v.IsOpenStruct()) || v.Lookup(f) != nil {
		return true
	}

	// TODO(perf): collect positions in error.
	defer ctx.releasePositions(ctx.markPositions())

	return v.accepts(Accept(ctx, v, f))
}

// MatchAndInsert finds the conjuncts for optional fields, pattern
// constraints, and additional constraints that match f and inserts them in
// arc. Use f is 0 to match all additional constraints only.
func (v *Vertex) MatchAndInsert(ctx *OpContext, arc *Vertex) {
	if !v.Accept(ctx, arc.Label) {
		return
	}

	// Go backwards to simulate old implementation.

	// This is the equivalent for the new implementation.
	if pcs := v.PatternConstraints; pcs != nil {
		for i := range pcs.Pairs {
			pc := &pcs.Pairs[i]
			if matchPattern(ctx, pc.Pattern, arc.Label) {
				for _, c := range pc.Constraint.Conjuncts {
					env := *(c.Env)
					if arc.Label.Index() < MaxIndex {
						env.DynamicLabel = arc.Label
					}
					c.Env = &env

					arc.insertConjunct(ctx, c, c.CloseInfo, ArcMember, true, false)
				}
			}
		}
	}

	if len(arc.Conjuncts) == 0 && v.HasEllipsis {
		// TODO: consider adding an Ellipsis fields to the Constraints struct
		// to record the original position of the elllipsis.
		c := MakeRootConjunct(nil, &Top{})
		arc.insertConjunct(ctx, c, c.CloseInfo, ArcOptional, false, false)
	}
}
func (v *Vertex) IsList() bool {
	_, ok := v.BaseValue.(*ListMarker)
	return ok
}

// Lookup returns the Arc with label f if it exists or nil otherwise.
func (v *Vertex) Lookup(f Feature) *Vertex {
	if a := v.LookupRaw(f); a != nil {
		// TODO(P1)/TODO(deref): this indirection should ultimately be
		// eliminated: the original node may have useful information (like
		// original conjuncts) that are eliminated after indirection. We
		// should leave it up to the user of Lookup at what point an
		// indirection is necessary.
		return a.DerefValue()
	}
	return nil
}

// LookupRaw returns the Arc with label f if it exists or nil otherwise.
// It only reads v, which may thus be shared between goroutines.
//
// TODO: with the introduction of structure sharing, it is not always correct
// to indirect the arc. At the very least, this discards potential useful
// information. We introduce LookupRaw to avoid having to delete the
// information. Ultimately, this should become Lookup, or better, we should
// have a higher-level API for accessing values.
func (v *Vertex) LookupRaw(f Feature) *Vertex {
	return v.lookupRaw(nil, f)
}

// lookupRaw is like [Vertex.LookupRaw], but also uses and updates the index
// which the state of v keeps, if c made that state.
func (v *Vertex) lookupRaw(c *OpContext, f Feature) *Vertex {
	arcs := v.Arcs
	if len(arcs) >= arcIndexThreshold {
		if f.IsInt() {
			// List elements are at the positions of their indices.
			if i := f.Index(); i < len(arcs) && arcs[i].Label == f {
				return arcs[i]
			}
		}
		var index map[Feature]int32
		if x := v.arcIndex; x.appliesTo(arcs) {
			index = x.pos
		} else if n := v.state; c != nil && v.status != finalized && n != nil && n.node == v && n.ctx == c {
			// Only the context which made the state uses its index, so that
			// a lookup by another, such as from another goroutine, writes
			// nothing; evaluating v writes to it either way. A copy of v may
			// share its state, but not its arcs.
			index = n.syncArcIndex(len(arcs))
		}
		if index != nil {
			if i, ok := index[f]; ok {
				return checkArc(arcs[i], f)
			}
			return nil
		}
	}
	for _, a := range arcs {
		if a.Label == f {
			return a
		}
	}
	return nil
}

// Elems returns the regular elements of a list.
func (v *Vertex) Elems() iter.Seq[*Vertex] {
	return func(yield func(*Vertex) bool) {
		// TODO: add bookkeeping for where list arcs start and end.
		for _, x := range v.Arcs {
			if x.Label.IsInt() {
				if !yield(x) {
					break
				}
			}
		}
	}
}

func (v *Vertex) Init(c *OpContext) {
	v.getState(c)
}

func (v *Vertex) Source() ast.Node {
	if v != nil {
		if b, ok := v.BaseValue.(Value); ok {
			return b.Source()
		}
	}
	return nil
}

// InsertConjunct is a low-level method to insert a conjunct into a Vertex.
// It should only be used by the compiler. It does not consider any logic
// that is necessary if a conjunct is added to a Vertex that is already being
// evaluated.
func (v *Vertex) InsertConjunct(c Conjunct) {
	v.Conjuncts = append(v.Conjuncts, c)
}

// AddConjunct adds the given Conjuncts to v if it doesn't already exist.
func (v *Vertex) AddConjunct(c Conjunct) *Bottom {
	if v.BaseValue != nil && !isCyclePlaceholder(v.BaseValue) {
		// TODO: investigate why this happens at all. Removing it seems to
		// change the order of fields in some cases.
		//
		// This is likely a bug in the evaluator and should not happen.
		return &Bottom{
			Err:  errors.Newf(token.NoPos, "cannot add conjunct"),
			Node: v,
		}
	}
	if !v.hasConjunct(c) {
		v.addConjunctUnchecked(c)
	}
	return nil
}

func (v *Vertex) hasConjunct(c Conjunct) (added bool) {
	switch f := c.x.(type) {
	case *BulkOptionalField, *Ellipsis:
	case *Field:
		v.updateArcType(f.ArcType)
	case *DynamicField:
		v.updateArcType(f.ArcType)
	default:
		v.ArcType = ArcMember
	}
	var ctx *OpContext
	if v.state != nil {
		ctx = v.state.ctx
	}
	p, _ := findConjunct(ctx, v.Conjuncts, c)
	return p >= 0
}

// findConjunct reports the position of c within cs or -1 if it is not found.
//
// NOTE: we are not comparing closeContexts. The intended use of this function
// is only to add to list of conjuncts within a closeContext.
func findConjunct(ctx *OpContext, cs []Conjunct, c Conjunct) (int, Conjunct) {
	for i, x := range cs {
		// TODO: disregard certain fields from comparison (e.g. Refs)?
		if x.x == c.x && x.Env.Equal(ctx, c.Env) {
			return i, x
		}
	}
	return -1, Conjunct{}
}

func (v *Vertex) addConjunctUnchecked(c Conjunct) {
	v.Conjuncts = append(v.Conjuncts, c)
}

func (v *Vertex) AddStruct(s *StructLit, compID uint32, fromDef bool) {
	for i, t := range v.Structs {
		if t.StructLit == s {
			v.Structs[i].Repeats++
			v.Structs[i].fromDef = t.fromDef && fromDef
			return
		}
	}
	info := StructInfo{
		StructLit: s,
		CompID:    compID,
		fromDef:   fromDef,
	}
	v.Structs = append(v.Structs, info)
}

// Path computes the sequence of Features leading from the root to of the
// instance to this Vertex.
//
// NOTE: this is for debugging purposes only.
func (v *Vertex) Path() []Feature {
	return appendPath(nil, v)
}

func appendPath(a []Feature, v *Vertex) []Feature {
	if v.Parent == nil {
		return a
	}
	a = appendPath(a, v.Parent)
	// Skip if the node is a structure-shared node that has been assingned to
	// the parent as it's new location: in this case the parent node will
	// have the desired label.
	if v.Label != 0 && v.Parent.BaseValue != v {
		// A Label may be 0 for programmatically inserted nodes.
		a = append(a, v.Label)
	}
	return a
}

// A Conjunct is an Environment-Expr pair. The Environment is the starting
// point for reference lookup for any reference contained in X.
type Conjunct struct {
	Env *Environment
	x   Node

	// CloseInfo is a unique number that tracks a group of conjuncts that need
	// belong to a single originating definition.
	CloseInfo CloseInfo
}

// MakeConjunct creates a conjunct from current Environment and CloseInfo of c.
func (c *OpContext) MakeConjunct(x Expr) Conjunct {
	return MakeConjunct(c.e, x, c.ci)
}

// TODO(perf): replace with composite literal if this helps performance.

// MakeRootConjunct creates a conjunct from the given environment and node.
// It panics if x cannot be used as an expression.
func MakeRootConjunct(env *Environment, x Node) Conjunct {
	return MakeConjunct(env, x, CloseInfo{})
}

// MakeConjunct creates a conjunct from the given environment, node, and
// closedness information. It panics if x cannot be used as an expression.
//
// A nil env gives an empty environment, which binds nothing: x must then
// resolve nothing in its environment, as holds for a finalized [Vertex] or
// a concrete value.
func MakeConjunct(env *Environment, x Node, id CloseInfo) Conjunct {
	if env == nil {
		env = emptyEnv
	}
	switch x.(type) {
	case Elem, interface{ expr() Expr }:
	default:
		panic(fmt.Sprintf("invalid Node type %T", x))
	}
	return Conjunct{env, x, id}
}

func (c *Conjunct) Source() ast.Node {
	return c.x.Source()
}

func (c *Conjunct) Field() Node {
	switch x := c.x.(type) {
	case *Comprehension:
		return x.Value
	default:
		return c.x
	}
}

// Elem retrieves the Elem form of the contained conjunct.
// If it is a Field, it will return the field value.
func (c Conjunct) Elem() Elem {
	switch x := c.x.(type) {
	case interface{ expr() Expr }:
		return x.expr()
	case Elem:
		return x
	default:
		panic("unreachable")
	}
}

// Expr retrieves the expression form of the contained conjunct. If it is a
// field or comprehension, it will return its associated value. This is only to
// be used for syntactic operations where evaluation of the expression is not
// required. To get an expression paired with the correct environment, use
// EnvExpr.
//
// TODO: rename to RawExpr.
func (c *Conjunct) Expr() Expr {
	return ToExpr(c.x)
}

// EnvExpr returns the expression form of the contained conjunct alongside an
// Environment in which this expression should be evaluated.
func (c Conjunct) EnvExpr() (*Environment, Expr) {
	return EnvExpr(c.Env, c.Elem())
}

// EnvExpr returns the expression represented by Elem alongside an Environment
// with the necessary adjustments in which the resulting expression can be
// evaluated.
func EnvExpr(env *Environment, elem Elem) (*Environment, Expr) {
	for {
		switch x := elem.(type) {
		case *ConjunctGroup:
			if len(*x) == 1 {
				c := (*x)[0]
				env = c.Env
				elem = c.Elem()
				continue
			}
		case *Comprehension:
			c := MakeConjunct(env, x.Value, CloseInfo{})
			elem = c.Elem()
			continue
		}
		break
	}
	return env, ToExpr(elem)
}

// ToExpr extracts the underlying expression for a Node. If something is already
// an Expr, it will return it as is, if it is a field, it will return its value,
// and for comprehensions it returns the yielded struct.
func ToExpr(n Node) Expr {
	for {
		switch x := n.(type) {
		case *ConjunctGroup:
			if len(*x) != 1 {
				return x
			}
			n = (*x)[0].x
		case Expr:
			return x
		case interface{ expr() Expr }:
			n = x.expr()
		case *Comprehension:
			n = x.Value
		default:
			panic("unreachable")
		}
	}
}

// mayDeclare reports whether evaluating the unexpanded disjunct x may allow
// field f. Only a struct literal made of plain fields that do not name f
// rules it out; anything else is conservatively allowed.
func mayDeclare(x Expr, f Feature) bool {
	s, ok := x.(*StructLit)
	if !ok {
		return true
	}
	for _, d := range s.Decls {
		if fd, ok := d.(*Field); !ok || fd.Label == f {
			return true
		}
	}
	return false
}
