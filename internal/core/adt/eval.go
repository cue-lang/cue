// Copyright 2021 CUE Authors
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

// TODO:
//   - result should be nodeContext: this allows optionals info to be extracted
//     and computed.
//

import (
	"slices"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/stats"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/core/layer"
)

// TODO TODO TODO TODO TODO TODO  TODO TODO TODO  TODO TODO TODO  TODO TODO TODO
//
// - Reuse work from previous cycles. For instance, if we can guarantee that a
//   value is always correct for partial results, we can just process the arcs
//   going from Partial to Finalized, without having to reevaluate the value.
//
// - Test closedness far more thoroughly.
//

func (c *OpContext) Stats() *stats.Counts {
	return &c.stats
}

// evaluate returns the evaluated value associated with v. It may return a
// partial result. That is, if v was not yet unified, it may return a
// concrete value that must be the result assuming the configuration has no
// errors.
//
// This semantics allows CUE to break reference cycles in a straightforward
// manner.
//
// Vertex v must still be evaluated at some point to catch the underlying
// error.
//
// TODO: return *Vertex
func (c *OpContext) evaluate(v *Vertex, r Resolver, state Flags) Value {
	if v.isUndefined() {
		// Use node itself to allow for cycle detection.
		c.unify(v, state)

		if v.ArcType == ArcPending {
			if v.status == evaluating {
				for ; v.Parent != nil && v.ArcType == ArcPending; v = v.Parent {
				}
				err := c.Newf("cycle with field %v", r)
				b := &Bottom{
					Code: CycleError,
					Err:  err,
					Node: v,
				}
				v.BaseValue = b
				return b
				// TODO: use this instead, as is usual for incomplete errors,
				// and also move this block one scope up to also apply to
				// defined arcs. In both cases, though, doing so results in
				// some errors to be misclassified as evaluation error.
				// c.AddBottom(b)
				// return nil
			}
			c.undefinedFieldError(v, IncompleteError)
			return nil
		}
	}

	if n := v.state; n != nil {
		n.assertInitialized()

		if n.errs != nil && !n.errs.IsIncomplete() {
			return n.errs
		}
		if n.scalar != nil && isCyclePlaceholder(v.BaseValue) {
			return n.scalar
		}
	}

	switch x := v.BaseValue.(type) {
	case *Bottom:
		if x.IsIncomplete() {
			if state.keepIncomplete {
				return v
			}
			c.AddBottom(x)
			return nil
		}
		return x

	case nil:
		if v.state != nil {
			switch x := v.state.getValidators().(type) {
			case Value:
				return x
			default:
				w := *v
				w.BaseValue = x
				return &w
			}
		}
		// This may happen if the evaluator is invoked outside of regular
		// evaluation, such as in dependency analysis.
		return nil
	}

	return v
}

// unify unifies values of a Vertex to and stores the result in the Vertex. If
// unify was called on v before it returns the cached results.
// flags indicates to which extent processing should continue.
func (c *OpContext) unify(v *Vertex, flags Flags) {
	v.unify(c, flags)
}

// validateValue checks collected bound validators and checks them against
// the current value. If there is no value, it sets the current value
// to these validators itself.
//
// Before it does this, it also checks whether n is of another incompatible
// type, like struct. This prevents validators from being inadvertently set.
func (n *nodeContext) validateValue() {
	ctx := n.ctx

	// Either set to Conjunction or error.
	// TODO: verify and simplify the below code to determine whether
	// something is a struct.
	markStruct := false
	if n.aStruct {
		markStruct = true
	} else if len(n.node.Structs) > 0 {
		// TODO: do something more principled here.
		// Here we collect evidence that a value is a struct. If a struct has
		// an embedding, it may evaluate to an embedded scalar value, in which
		// case it is not a struct. Right now this is tracked at the node level,
		// but it really should be at the struct level. For instance:
		//
		// 		A: matchN(1, [>10])
		// 		A: {
		// 			if true {c: 1}
		// 		}
		//
		// Here A is marked as Top by matchN. The other struct also has an
		// embedding (the comprehension), and thus does not force it either.
		// So the resulting kind is top, not struct.
		// As an approximation, we at least mark the node as a struct if it has
		// any regular fields, and not before its embeddings have completed:
		// marking it early lets a reference cycle through an embedding, as in
		// `a: {div(a, 2)}`, resolve to an empty struct.
		markStruct = n.kind&StructKind != 0 && !n.hasTop && allNonDeferredTasksFinished(n)
		for _, a := range n.node.Arcs {
			// TODO(spec): we generally allow optional fields alongside embedded
			// scalars. We probably should not. Either way this is not entirely
			// accurate, as a Pending arc may still be optional. We should
			// collect the arcType noted in adt.Comprehension in a nodeContext
			// as well so that we know what the potential arc of this node may
			// be.
			//
			// TODO(evalv3): even better would be to ensure that all
			// comprehensions are done before calling this.
			if a.Label.IsRegular() && a.ArcType != ArcOptional {
				markStruct = true
				break
			}
		}
	}
	v := n.node.DerefValue().Value()
	if n.node.BaseValue == nil && markStruct {
		n.node.BaseValue = &StructMarker{}
		v = n.node
	}
	if v != nil && IsConcrete(v) {
		// Also check when we already have errors as we may find more
		// serious errors and would like to know about all errors anyway.
		for _, bound := range []*BoundValue{n.lowerBound, n.upperBound} {
			if bound == nil {
				continue
			}
			if v == n.node {
				// The node is a struct or list, which no bound admits.
				// Validating the node against one would also finalize it
				// while it is still being evaluated.
				if n.kind != BottomKind {
					n.reportConflict(v, bound, v.Kind(), bound.Kind())
					n.kind = BottomKind
				}
				break
			}
			c := MakeRootConjunct(nil, bound)
			if b := ctx.Validate(c, v); b != nil {
				// TODO(errors): make Validate return boolean and generate
				// optimized conflict message. Also track and inject IDs
				// to determine origin location.s
				if e, _ := b.Err.(*ValueError); e != nil {
					e.AddPosition(bound)
					e.AddPosition(v)
				}
				n.addBottom(b)
			}
		}

	} else {
		n.node.BaseValue = n.getValidators()
	}
}

// TODO: this is now a sentinel. Use a user-facing error that traces where
// the cycle originates.
var cycle = &Bottom{
	Err:  errors.Newf(token.NoPos, "cycle error"),
	Code: CycleError,
}

func isCyclePlaceholder(v BaseValue) bool {
	// TODO: do not mark cycle in BaseValue.
	if a, _ := v.(*Vertex); a != nil {
		v = a.DerefValue().BaseValue
	}
	return v == cycle
}

// unifiedArc records an arc whose conjuncts a node unified; see
// [nodeContext.scheduleVertexConjuncts].
type unifiedArc struct {
	arc *Vertex

	// open is set while the node only unified the arc where it does not
	// close the node.
	open bool

	// reunified is set once the node unified the conjuncts of the arc a
	// second time.
	reunified bool
}

// A nodeContext is used to collate all conjuncts of a value to facilitate
// unification. Conceptually order of unification does not matter. However,
// order has relevance when performing checks of non-monotic properties. Such
// checks should only be performed once the full value is known.
type nodeContext struct {
	nodeTransient
	nodeBuffers
}

// nodeTransient holds the fields of a [nodeContext] which a recycled one
// starts over with at zero.
type nodeTransient struct {
	nextFree *nodeContext

	// refCount keeps track of the number points in the code where this
	// nodeContext is used for processing. A nodeContext that is being
	// processed may not be freed yet.
	refCount int

	// Keep node out of the nodeContextState to make them more accessible
	// for source-level debuggers.
	node *Vertex

	// parent keeps track of the parent Vertex in which a Vertex is being
	// evaluated. This is to keep track of the full path in error messages.
	parent *Vertex

	// underlying is the original Vertex that this node overlays. It should be
	// set for all Vertex values that were cloned.
	underlying *Vertex

	// disjunct is the disjunct [nodeContext.processDisjunctions] resolved
	// node to, kept while no other node's BaseValue points to it, so that
	// reclaiming node may reclaim it too.
	//
	// TODO(mem): share one ownership scheme with [Disjunction.owner], which
	// lets the original node keep reclaiming after it is cloned.
	disjunct *Vertex

	nodeContextState

	// arcIndex indexes node.Arcs by label, mapping a label to its position.
	// It is a cache, maintained only for nodes with enough arcs for the
	// linear scan in [nodeContext.lookupArc] to matter, and is rebuilt
	// whenever it differs in length from node.Arcs. Code which removes,
	// reorders or replaces arcs must set it to nil.
	//
	// It is not copied for cloning: a disjunct builds its own. Once the node
	// is finalized, [Vertex.arcIndex] takes it over.
	arcIndex map[Feature]int32

	// arcIndexLast is the last arc indexed by [nodeContext.arcIndex]. An
	// index as long as node.Arcs is stale if their last arcs differ, as when
	// arcs were removed and as many appended without extending it.
	arcIndexLast *Vertex

	// vertexMap is used to map vertices in disjunctions.
	vertexMap vertexMap

	// See [nodeContext.ancestorDefIDCache].
	containsDefIDCache map[uint64]bool

	// hasDisjunction marks wither any disjunct was added. It is listed here
	// instead of in nodeContextState as it should be cleared when a disjunction
	// is split off. TODO: find something more principled.
	hasDisjunction bool

	// computedCloseInfo reports whether reqSets was computed. Neither is part
	// of nodeContextState, as a cloned disjunct computes its own sets.
	computedCloseInfo bool

	// isDisjunct indicates whether this nodeContext is used in a disjunction.
	// Disjunction cross products may call mergeCloseInfo, which assumes all
	// closedness information, which is stored in the nodeContext, is still
	// valid. This means that we need to follow a different approach for freeing
	// disjunctions.
	isDisjunct bool

	// minFlatReplaceIDTo is the minimum 'to' value in flatReplaceIDs, 0 if empty.
	// It is listed here to pack with the fields above.
	minFlatReplaceIDTo defID
}

// nodeBuffers holds what a recycled [nodeContext] keeps: the scheduler and
// buffers, which [nodeBuffers.reuse] must clear.
type nodeBuffers struct {
	scheduler

	// toFree keeps track of inlined vertices that potentially need to be freed
	// after processing the node. This is used to avoid memory leaks when an
	// inlined node is only partially processed to obtain a result.
	toFree []*Vertex

	// Below are slices that need to be managed when cloning and reclaiming
	// nodeContexts for reuse. We want to ensure that, instead of setting
	// slices to nil, we truncate the existing buffers so that they do not
	// need to be reallocated upon reuse of the nodeContext.

	arcMap []unifiedArc // not copied for cloning

	// notify is used to communicate errors in cyclic dependencies.
	// TODO: also use this to communicate increasingly more concrete values.
	notify []receiver

	// shared holds the conjuncts a shared node did not schedule. There can be
	// more than one if the same Vertex is shared multiple times. It is
	// important to keep track of each instance as we need to insert each of
	// them separately in case a Vertex is "unshared" to ensure that
	// closedness information is correctly computed in such cases.
	shared []sharedConjunct

	cyclicConjuncts []cyclicConjunct

	// These fields are used to track type checking.
	reqDefIDs      []refInfo
	replaceIDs     []replaceID
	flatReplaceIDs []replaceID // including all parents, and sorted by 'to' in descending order
	conjunctInfo   []conjunctInfo
	reqSets        reqSets

	// Checks is a list of conjuncts, as we need to preserve the context in
	// which it was evaluated. The conjunct is always a validator (and thus
	// a Value). We need to keep track of the CloseInfo, however, to be able
	// to catch cycles when evaluating BuiltinValidators.
	// TODO: introduce ValueConjunct to get better compile time type checking.
	checks []Conjunct

	postChecks []envCheck // Check non-monotonic constraints, among other things.

	// funcDefaultChecks holds the function literals evaluated within this
	// node whose declared parameter defaults are checked against their
	// constraints once the node's arcs have completed; see
	// [Function.scheduleDefaultCheck].
	funcDefaultChecks []funcDefaultCheck

	// Disjunction handling
	disjunctions []envDisjunct

	// disjuncts holds disjuncts that evaluated to a non-bottom value.
	// TODO: come up with a better name.
	disjuncts    []*nodeContext
	disjunctErrs []*Bottom
	userErrs     []*Bottom
}

type nodeContextState struct {
	// tryBody, when non-nil, marks this node as a try clause body currently
	// being finalized, which [scheduler.inTryBody] also relies on.
	// See [TryClause.yield].
	tryBody *tryBody

	// isCompleting > 0 indicates whether a call to completeNodeTasks is in
	// progress.
	isCompleting int32

	// evalDept is a number that is assigned when evaluating arcs and is set to
	// detect structural cycles. This value may be temporarily altered when a
	// node descends into evaluating a value that may be an error (pattern
	// constraints, optional fields, etc.). A non-zero value always indicates
	// that there are cyclic references, though.
	evalDepth int32

	// isInitialized indicates whether conjuncts have been inserted in the node.
	// Use node.isInitialized() to more generally check whether conjuncts have
	// been processed.
	isInitialized bool

	// toComplete marks whether completeNodeTasks needs to be called on this
	// node after a corresponding task has been completed.
	toComplete bool

	// embedClosedness is the strongest closing among the values embedded
	// through a spread operator, which __reclose applies to its result.
	// Use embedClosed to update it.
	embedClosedness Closing

	// runMode keeps track of what runMode a disjunct should run as. This is
	// relevant for nested disjunctions, like the 2|3 in (1 | (2|3)) & (1 | 2),
	// where the nested disjunction should _not_ be considered as final, as
	// there is still a disjunction at a higher level to be processed.
	runMode runMode

	// State info

	hasTop               bool
	hasAnyCyclicConjunct bool // has conjunct with structural cycle
	hasAncestorCycle     bool // has conjunct with structural cycle to an ancestor
	hasNonCycle          bool // has material conjuncts without structural cycle
	hasNonCyclic         bool // has non-cyclic conjuncts at start of field processing

	// These simulate the old closeContext logic. TODO: perhaps remove.
	hasStruct bool // this node has a struct conjunct
	isDef     bool // this node is a definition

	// opened is set if a reference opened with the postfix ... operator
	// was added to this node; see [nodeContext.underOpened].
	opened bool

	dropParentRequirements bool // used for typo checking
	computedFlatReplaceIDs bool // whether [nodeContext.flatReplaceIDs] has been computed
	yieldedAfterSettling   bool // a validator yielded after closedness was settled

	isShared         bool       // set if we are currently structure sharing
	noSharing        bool       // set if structure sharing is not allowed
	shareCycleType   CyclicType // keeps track of the cycle type of shared nodes
	shareDecremented bool       // the counters of n.shared have been decremented

	// hasFieldValue records that the node has a value of its own: a scalar,
	// list, type, bound, or a struct literal that makes it a struct. A
	// reference to the node from within its own conjuncts is a reference
	// cycle until it has one; see [OpContext.evalStateCI].
	hasFieldValue bool

	depth int32
	// scopeDepth is the number of ancestors of the node, set by getReqSets;
	// see [reqSet.removedAt]. It differs from depth, which starts over at a
	// parent whose state is gone when the node is initialized.
	scopeDepth int32
	// maxListLen belongs with the list fields below. List indices are bounded
	// by [MaxIndex], so it fits in an int32.
	maxListLen int32

	defaultMode     defaultMode    // cumulative default mode
	origDefaultMode defaultMode    // default mode of the original disjunct
	priority        layer.Priority // Priority corresponding to defaultMode
	origPriority    layer.Priority // Priority of the original disjunct

	// The small fields of the value and list info below, kept with the ones
	// above to avoid padding.
	kind         Kind
	aStruct      bool // TODO: eventually replace with kind & StructKind
	listIsClosed bool

	origBaseValue BaseValue // the BaseValue that structure sharing replaces

	// defaultAttemptInCycle indicates that a value relies on the default value
	// and that it will be an error to remove the default value from the
	// disjunction. It is set to the referring Vertex. Consider for instance:
	//
	//      a: 1 - b
	//      b: 1 - a
	//      a: *0 | 1
	//      b: *0 | 1
	//
	// versus
	//
	//      a: 1 - b
	//      b: 1 - a
	//      a: *1 | 0
	//      b: *0 | 1
	//
	// In both cases there are multiple solutions to the configuration. In the
	// first case there is an ambiguity: if we start with evaluating 'a' and
	// pick the default for 'b', we end up with a value of '1' for 'a'. If,
	// conversely, we start evaluating 'b' and pick the default for 'a', we end
	// up with {a: 0, b: 0}. In the seconds case, however, we do _will_ get the
	// same answer regardless of order.
	//
	// In general, we will allow expressions on cyclic paths to be resolved if
	// in all cases the default value is taken. In order to do that, we do not
	// allow a default value to be removed from a disjunction if such value is
	// depended on.
	//
	// For completeness, note that CUE will NOT solve a solution, even if there
	// is only one solution. Consider for instance:
	//
	//      a: 0 | 1
	//      a: b + 1
	//      b: c - 1
	//      c: a - 1
	//      c: 1 | 2
	//
	// There the only consistent solution is {a: 1, b: 0, c: 1}. CUE, however,
	// will not attempt this solve this as, in general, such solving would be NP
	// complete.
	//
	// NOTE(evalv4): note that this would be easier if we got rid of default
	// values and had pre-selected overridable values instead.
	defaultAttemptInCycle *Vertex

	// Value info

	kindExpr Expr    // expr that adjust last value (for error reporting)
	kindID   posInfo // for error tracing

	// Current value (may be under construction)
	scalar   Value // TODO: use Value in node.
	scalarID posInfo

	// List fields
	maxNode Expr

	lowerBound *BoundValue // > or >=
	upperBound *BoundValue // < or <=
	errs       *Bottom

	// checkErrs holds the errors of the validators run before one yielded,
	// until [nodeContext.runChecks] runs the rest.
	checkErrs *Bottom
}

// A receiver receives notifications.
type receiver struct {
	v *Vertex
	c CloseInfo
}

// Logf substitutes args in format. Arguments of type Feature, Value, and Expr
// are printed in human-friendly formats. The printed string is prefixed and
// indented with the path associated with the current nodeContext.
func (n *nodeContext) Logf(format string, args ...interface{}) {
	n.ctx.Logf(n.node, format, args...)
}

func (c *OpContext) newNodeContext(node *Vertex) *nodeContext {
	var n *nodeContext
	if n = c.freeListNode; n != nil {
		c.stats.Reused++
		c.freeListNode = n.nextFree

		n.nodeBuffers.reuse()
		n.nodeTransient = nodeTransient{}
	} else {
		c.stats.Allocs++
		n = new(nodeContext)
	}

	n.scheduler.ctx = c
	n.scheduler.node = n
	n.node = node
	n.kind = TopKind
	n.underlying = node
	if p := node.Parent; p != nil && p.state != nil {
		n.isDisjunct = p.state.isDisjunct
	}
	return n
}

// reuse clears the scheduler and truncates every buffer.
func (b *nodeBuffers) reuse() {
	b.scheduler.clear()
	b.toFree = reuse(b.toFree)
	b.arcMap = reuse(b.arcMap)
	b.cyclicConjuncts = reuse(b.cyclicConjuncts)
	b.notify = reuse(b.notify)
	b.shared = reuse(b.shared)
	b.checks = reuse(b.checks)
	b.postChecks = reuse(b.postChecks)
	b.funcDefaultChecks = reuse(b.funcDefaultChecks)
	b.reqDefIDs = reuse(b.reqDefIDs)
	b.replaceIDs = reuse(b.replaceIDs)
	b.flatReplaceIDs = reuse(b.flatReplaceIDs)
	b.conjunctInfo = reuse(b.conjunctInfo)
	b.reqSets = reuse(b.reqSets)
	b.disjunctions = reuse(b.disjunctions)
	b.disjunctErrs = reuse(b.disjunctErrs)
	b.userErrs = reuse(b.userErrs)
	b.disjuncts = reuse(b.disjuncts)
}

// reuse clears the whole backing array of s and returns it empty, so that a
// recycled [nodeContext] does not keep the previous evaluation reachable.
func reuse[S ~[]E, E any](s S) S {
	clear(s[:cap(s)])
	return s[:0]
}

//lint:ignore U1000 kept for when freeing is reintroduced; see Vertex.unify
func (n *nodeContext) free() {
	if n.refCount--; n.refCount == 0 {
		n.ctx.freeNodeContext(n)
	}
}

// freeNodeContext unconditionally adds a nodeContext to the free pool. The
// status should only be called for nodes with status finalized. Non-rooted
// vertex values, however, the status may be different. But also unprocessed
// nodes may have an uninitialized nodeContext. TODO(mem): this latter should be
// fixed.
//
// We leave it up to the caller to ensure it is safe to free the nodeContext for
// a given status.
func (c *OpContext) freeNodeContext(n *nodeContext) {
	// TODO(mem): until it is reused, n still refers to the evaluation it
	// served, such as through underlying and its errors, which keeps that
	// evaluation reachable from a long-lived OpContext.
	n.node.state = nil
	c.stats.Freed++
	n.nextFree = c.freeListNode
	c.freeListNode = n
	n.node = nil
	n.refCount = 0
	n.containsDefIDCache = nil
	n.arcIndex = nil
	n.arcIndexLast = nil
	n.disjunct = nil
	n.scheduler.clear()
}

func (n *nodeContext) reportConflict(v1, v2 Node, k1, k2 Kind, ids ...posInfo) {
	ctx := n.ctx

	// Create a ConflictError that defers formatting until needed.
	err := &ConflictError{
		baseError: baseError{
			r:       ctx.Runtime,
			v:       ctx.errNode(),
			pos:     token.NoPos,
			altPath: ctx.makeAltPath(),
		},
	}
	err.auxpos = err.auxposBootstrap[:0]

	// Collect all positions from the nodes, including their leaf conjuncts.
	err.auxpos = appendNodePositions(err.auxpos, v1)
	err.auxpos = appendNodePositions(err.auxpos, v2)

	// Make shallow copies of Vertex nodes to avoid endless recursion when
	// the error is set as the BaseValue. This matches the behavior in [OpContext.NewPosf].
	if v, ok := v1.(*Vertex); ok {
		vcopy := *v
		vcopy.state = nil
		v1 = &vcopy
	}
	if v, ok := v2.(*Vertex); ok {
		vcopy := *v
		vcopy.state = nil
		v2 = &vcopy
	}
	err.v1 = v1
	err.v2 = v2
	err.k1 = k1
	err.k2 = k2

	for _, id := range ids {
		err.AddClosedPositions(ctx, id)
	}

	n.addErr(err)
}

// reportFieldMismatch reports the mixture of regular fields with non-struct
// values. Either s or f needs to be given.
func (n *nodeContext) reportFieldMismatch(p token.Pos, s *StructLit, f Feature, scalar Expr) {
	ctx := n.ctx

	if f == InvalidLabel {
		for _, a := range s.Decls {
			if x, ok := a.(*Field); ok && x.Label.IsRegular() {
				f = x.Label
				p = Pos(x)
				break
			}
		}
		if f == InvalidLabel {
			n.reportConflict(scalar, s, n.kind, StructKind)
			return
		}
	}

	err := ctx.NewPosf(p, "cannot combine regular field %q with %v", f.SelectorString(ctx), scalar)

	if s != nil { // important to avoid a typed nil
		err.AddPosition(s)
	}

	n.addErr(err)
}

func (n *nodeContext) updateNodeType(k Kind, v Expr, id CloseInfo) bool {
	n.updateConjunctInfo(k, id, 0)

	ctx := n.ctx
	kind := n.kind & k

	switch {
	case n.kind == BottomKind,
		k == BottomKind:
		return false

	case kind != BottomKind:

	// TODO: we could consider changing the reporting for structs, but this
	// makes only sense in case they are for embeddings. Otherwise the type
	// of a struct is more relevant for the failure.
	// case k == StructKind:
	// 	s, _ := v.(*StructLit)
	// 	n.reportFieldMismatch(token.NoPos, s, 0, n.kindExpr, id, n.kindID)

	case n.kindExpr != nil:
		n.reportConflict(n.kindExpr, v, n.kind, k, n.kindID, id.posInfo)

	default:
		n.addErr(ctx.Newf(
			"conflicting value %s (mismatched types %s and %s)",
			v, n.kind, k))
	}

	if n.kind != kind || n.kindExpr == nil {
		n.kindExpr = v
	}
	n.kind = kind
	n.kindID = id.posInfo
	return kind != BottomKind
}

// hasErr is used to determine if an evaluation path, for instance a single
// path after expanding all disjunctions, has an error.
func (n *nodeContext) hasErr() bool {
	n.assertInitialized()

	if n.node.ChildErrors != nil {
		return true
	}
	if n.node.Status() > evaluating && n.node.IsErr() {
		return true
	}
	return n.ctx.HasErr() || n.errs != nil
}

func (n *nodeContext) getErr() *Bottom {
	n.assertInitialized()

	n.errs = CombineErrors(nil, n.errs, n.ctx.Err())
	return n.errs
}

// getValidators returns the validators collected for the vertex, to be used
// as its value in case there was no concrete value.
func (n *nodeContext) getValidators() BaseValue {
	n.assertInitialized()

	ctx := n.ctx

	// Preallocate some space in the stack.
	a := make([]Value, 0, 4)
	// if n.node.Value != nil {
	// 	a = append(a, n.node.Value)
	// }
	kind := TopKind
	if n.lowerBound != nil {
		a = append(a, n.lowerBound)
		kind &= n.lowerBound.Kind()
	}
	if n.upperBound != nil {
		a = append(a, n.upperBound)
		kind &= n.upperBound.Kind()
	}
	for _, c := range n.checks {
		// Drop !=x if x is out of bounds with another bound.
		if b, _ := c.x.(*BoundValue); b != nil && b.Op == NotEqualOp {
			if n.upperBound != nil &&
				SimplifyBounds(ctx, n.kind, n.upperBound, b) != nil {
				continue
			}
			if n.lowerBound != nil &&
				SimplifyBounds(ctx, n.kind, n.lowerBound, b) != nil {
				continue
			}
		}
		v := c.x.(Value)
		a = append(a, v)
		kind &= v.Kind()
	}

	if kind&^n.kind != 0 {
		a = append(a, &BasicType{
			Src: n.kindExpr.Source(), // TODO:Is this always a BasicType?
			K:   n.kind,
		})
	}

	switch len(a) {
	case 0:
		// Src is the combined input.
		return &BasicType{K: n.kind}

	case 1:
		return a[0]

	default:
		// With multiple elements, the slice escapes so it must allocate.
		// Make a copy here, so that the len(a)==1 case stays in the stack.
		return &Conjunction{Values: slices.Clone(a)}
	}
}

type envCheck struct {
	env         *Environment
	ci          CloseInfo
	expr        Expr
	expectError bool

	// verify, if set, replaces the expectError bottom-ness comparison: it is
	// run when the node finalizes and must report whether the answer a
	// reflection builtin committed for expr is still supported. Reporting
	// false adds a cycle error: the result changed after evaluation.
	verify func(c *OpContext, env *Environment) bool
}

func (n *nodeContext) addBottom(b *Bottom) {
	n.assertInitialized()

	n.errs = CombineErrors(nil, n.errs, b)
	// TODO(errors): consider doing this
	// n.kindExpr = n.errs
	// n.kind = 0
}

func (n *nodeContext) addErr(err errors.Error) {
	n.assertInitialized()

	if err != nil {
		n.addBottom(&Bottom{
			Err:  err,
			Node: n.node,
		})
	}
}

func (n *nodeContext) invalidListLength(na, nb int, a, b Expr) {
	n.addErr(n.ctx.Newf("incompatible list lengths (%d and %d)", na, nb))
}
