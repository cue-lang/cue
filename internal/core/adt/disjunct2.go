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

package adt

import (
	"math"

	"cuelang.org/go/internal/core/layer"
)

// # Overview
//
// This files contains the disjunction algorithm of the CUE evaluator. It works
// in unison with the code in overlay.go.
//
// In principle, evaluating disjunctions is a matter of unifying each disjunct
// with the non-disjunct values, eliminate those that fail and see what is left.
// In case of multiple disjunctions it is a simple cross product of disjuncts.
// The key is how to do this efficiently.
//
// # Classification of disjunction performance
//
// The key to an efficient disjunction algorithm is to minimize the impact of
// taking cross product of disjunctions. This is especially pertinent if
// disjunction expressions can be unified with themselves, as can be the case in
// recursive definitions, as this can lead to exponential time complexity.
//
// We identify the following categories of importance for performance
// optimization:
//
//  - Eliminate duplicates
//      - For completed disjunctions
//      - For partially computed disjuncts
//  - Fail early / minimize work before failure
//      - Filter disjuncts before unification (TODO)
//          - Based on discriminator field
//          - Based on a non-destructive unification of the disjunct and
//            the current value computed so far
//      - During the regular destructive unification
//          - Traverse arcs where failure may occur
//          - Copy on write (TODO)
//
// We discuss these aspects in more detail below.
//
// # Eliminating completed duplicates
//
// Eliminating completed duplicates can be achieved by comparing them for
// equality. A disjunct can only be considered completed if all disjuncts have
// been selected and evaluated, or at any time if processing fails.
//
// The following values should be recursively considered for equality:
//
//  - the value of the node,
//  - the value of its arcs,
//  - the key and value of the pattern constraints, and
//  - the expression of the allowed fields.
//
// In some of these cases it may not be possible to detect if two nodes are
// equal. For instance, two pattern constraints with two different regular
// expressions as patterns, but that define an identical language, should be
// considered equal. In practice, however, this is hard to distinguish.
//
// In the end this is mostly a matter of performance. As we noted, the biggest
// concern is to avoid a combinatorial explosion when disjunctions are unified
// with itself. The hope is that we can at least catch these cases, either
// because they will evaluate to the same values, or because we can identify
// that the underlying expressions are the same, or both.
//
// # Eliminating partially-computed duplicates
//
// We start with some observations and issues regarding partially evaluated
// nodes.
//
// ## Issue: Closedness
//
// Two identical CUE values with identical field, values, and pattern
// constraints, may still need to be consider as different, as they may exhibit
// different closedness behavior. Consider, for instance, this example:
//
//  #def: {
//      {} | {c: string} // D1
//      {} | {a: string} // D2
//  }
//  x: #def
//  x: c: "foo"
//
// Now, consider the case of the cross product that unifies the two empty
// structs for `x`. Note that `x` already has a field `c`. After unifying the
// first disjunction with `x`, both intermediate disjuncts will have the value
// `{c: "foo"}`:
//
//         {c: "foo"} & ({} | {c: string})
//       =>
//         {c: "foo"} | {c: "foo"}
//
// One would think that one of these disjuncts can be eliminated. Nonetheless,
// there is a difference. The second disjunct, which resulted from unifying
//  `{c: "foo"}` with `{c: string}`, will remain valid. The first disjunct,
// however, will fail after it is unified and completed with the `{}` of the
// second disjunctions (D2): only at this point is it known that x was unified
// with an empty closed struct, and that field `c` needs to be rejected.
//
// One possible solution would be to fully compute the cross product of `#def`
// and use this expanded disjunction for unification, as this would mean that
// full knowledge of closedness information is available.
//
// Although this is possible in some cases and can be a useful performance
// optimization, it is not always possible to use the fully evaluated disjuncts
// in such a precomputed cross product. For instance, if a disjunction relies on
// a comprehension or a default value, it is not possible to fully evaluate the
// disjunction, as merging it with another value may change the inputs for such
// expressions later on. This means that we can only rely on partial evaluation
// in some cases.
//
// ## Issue: Outstanding tasks in partial results
//
// Some tasks may not be completed until all conjuncts are known. For cross
// products of disjunctions this may mean that such tasks cannot be completed
// until all cross products are done. For instance, it is typically not possible
// to evaluate a tasks that relies on taking a default value that may change as
// more disjuncts are added. A similar argument holds for comprehensions on
// values that may still be changed as more disjunctions come in.
//
// ## Evaluating equality of partially evaluated nodes
//
// Because unevaluated expressions may depend on results that have yet to be
// computed, we cannot reliably compare the results of a Vertex to determine
// equality. We need a different strategy.
//
// The strategy we take is based on the observation that at the start of a cross
// product, the base conjunct is the same for all disjuncts. We can factor these
// inputs out and focus on the differences between the disjuncts. In other
// words, we can focus solely on the differences that manifest at the insertion
// points (or "disjunction holes") of the disjuncts.
//
// In short, two disjuncts are equal if:
//
//  1. the disjunction holes that were already processed are equal, and
//  2. they have either no outstanding tasks, or the outstanding tasks are equal
//
// Coincidentally, analyzing the differences as discussed in this section is
// very similar in nature to precomputing a disjunct and using that. The main
// difference is that we potentially have more information to prematurely
// evaluate expressions and thus to prematurely filter values. For instance, the
// mixed in value may have fixed a value that previously was not fixed. This
// means that any expression referencing this value may be evaluated early and
// can cause a disjunct to fail and be eliminated earlier.
//
// A disadvantage of this approach, however, is that it is not fully precise: it
// may not filter some disjuncts that are logically identical. There are
// strategies to further optimize this. For instance, if all remaining holes do
// not contribute to closedness, which can be determined by walking up the
// closedness parent chain, we may be able to safely filter disjuncts with equal
// results.
//
// # Invariants
//
// We use the following assumptions in the below implementation:
//
//  - No more conjuncts are added to a disjunct after its processing begins.
//    If a disjunction results in a value that causes more fields to be added
//    later, this may not influence the result of the disjunction, i.e., those
//    changes must be idempotent.
//  - TODO: consider if any other assumptions are made.
//
// # Algorithm
//
// The evaluator accumulates all disjuncts of a Vertex in the nodeContext along
// with the closeContext at which each was defined. A single task is scheduled
// to process them all at once upon the first encounter of a disjunction.
//
// The algorithm is as follows:
//  - Initialize the current Vertex n with the result evaluated so far as a
//    list of "previous disjuncts".
//  - Iterate over each disjunction
//    - For each previous disjunct x
//      - For each disjunct y in the current disjunctions
//        - Unify
//        - Discard if error, store in the list of current disjunctions if
//          it differs from all other disjunctions in this list.
//  - Set n to the result of the disjunction.
//
// This algorithm is recursive: if a disjunction is encountered in a disjunct,
// it is processed as part of the evaluation of that disjunct.
//

// scheduleDisjunction schedules the disjunction src, a *DisjunctionExpr or
// *Disjunction, to be processed for n.
func (n *nodeContext) scheduleDisjunction(env *Environment, src Node, id CloseInfo) {
	n.ctx.holeID++
	d := envDisjunct{
		env:     env,
		cloneID: id,
		holeID:  n.ctx.holeID,
		src:     src,
	}

	// A node unifies the conjuncts of an arc a second time when the arc
	// occurs directly after an open occurrence; see
	// [nodeContext.scheduleVertexConjuncts]. Unification is idempotent, so
	// rather than cross a disjunction among them with itself, keep it once,
	// as the direct occurrence unifies it, which closes the node at least as
	// much. The direct occurrence comes last, which also decides between two
	// occurrences which an embedding within the arc makes open.
	//
	// TODO(perf): a disjunction which a comprehension yields is still
	// crossed with itself, as each run of the comprehension has an
	// environment of its own.
	for i := range n.disjunctions {
		e := &n.disjunctions[i]
		if e.src != d.src || !e.env.sameScope(d.env) {
			continue
		}
		if arc := n.reunifiedArc(d.cloneID); arc == nil || arc != n.reunifiedArc(e.cloneID) {
			continue
		}
		if !d.cloneID.isOpen() || e.cloneID.isOpen() {
			e.cloneID = d.cloneID
		}
		return
	}

	if len(n.disjunctions) == 0 {
		// This processes all disjunctions in a single pass.
		n.scheduleTask(handleDisjunctions, nil, nil, CloseInfo{})

		if c := n.ctx; cap(n.disjunctions) == 0 && len(c.freeDisjunctions) > 0 {
			last := len(c.freeDisjunctions) - 1
			n.disjunctions = c.freeDisjunctions[last]
			c.freeDisjunctions[last] = nil
			c.freeDisjunctions = c.freeDisjunctions[:last]
		}
	}

	n.disjunctions = append(n.disjunctions, d)
	n.hasDisjunction = true
}

// applyDisjunctionKinds constrains the kind of n to the kinds which the
// disjuncts of each of its disjunctions can have, as far as those are known
// without evaluating them.
func (n *nodeContext) applyDisjunctionKinds() {
	for i := range n.disjunctions {
		d := &n.disjunctions[i]
		num := d.numDisjuncts()
		if num == 0 {
			continue
		}
		k := BottomKind
		for j := range num {
			k |= unevaluatedKind(d.expr(j))
		}
		if k != TopKind {
			n.updateNodeType(k, d.expr(0), d.cloneID)
		}
	}
}

// unevaluatedKind reports the kind which x is known to have without
// evaluating it, or [TopKind] if it is not known.
func unevaluatedKind(x Expr) Kind {
	switch x := x.(type) {
	case *StructLit:
		// An embedding may make the struct literal a scalar.
		if x.hasEmbed() {
			return TopKind
		}
		return StructKind
	case *ListLit:
		return ListKind
	case *Builtin:
		// A builtin may act as a validator, whose kind is not that of
		// the function itself.
	case Value:
		return x.Kind()
	}
	return TopKind
}

func initArcs(ctx *OpContext, v *Vertex) bool {
	for _, a := range v.Arcs {
		s := a.getState(ctx)
		if s != nil && s.errs != nil {
			if a.ArcType == ArcMember {
				return false
			}
		} else if !initArcs(ctx, a) {
			return false
		}
	}
	return true
}

// hasDeferredCompAncestor reports whether v has a disjunct ancestor whose
// scheduler holds a still-pending pushed-down comprehension task. Such a
// comp task was deferred (see process()'s hasPendingDisjunction path) so
// that disjunction expansion clones it into each disjunct; once the
// disjunct is being unified, the cloned comp depends on sibling fields
// resolving via their own disjunctions even when the outer cross-product
// iteration is in attemptOnly.
func hasDeferredCompAncestor(v *Vertex) bool {
	for p := v; p != nil; p = p.Parent {
		if !p.IsDisjunct {
			continue
		}
		if p.state == nil {
			return false
		}
		for _, t := range p.state.tasks {
			if t.isPushedDownComp() {
				return true
			}
		}
		return false
	}
	return false
}

func (n *nodeContext) processDisjunctions() *Bottom {
	ID := n.pushDisjunctionTask()
	defer ID.pop()

	// TODO(perf): check scalar errors so far to avoid unnecessary work.

	// TODO: during processing disjunctions, new disjunctions may be added.
	// Take the slice rather than truncate it, so that those are appended to a
	// new slice instead of overwriting the ones processed here.
	// TODO(perf): use a persisting position so that disjunctions can be
	// processed incrementally.
	a := n.disjunctions
	n.disjunctions = nil
	defer func() {
		// Nothing refers to a once these disjunctions are processed, so hand
		// it to any node which schedules disjunctions next.
		if cap(a) > 0 {
			n.ctx.freeDisjunctions = append(n.ctx.freeDisjunctions, reuse(a))
		}
	}()

	if !initArcs(n.ctx, n.node) {
		return n.getError()
	}

	// If the disjunct of an enclosing disjunction operation has an attemptOnly
	// runMode, this disjunct should have this also and may not finalize.
	// Finalization may cause incoming dependencies to be broken. If an outer
	// disjunction still has open holes, this means that more conjuncts may be
	// incoming and that finalization would prematurely prevent those from being
	// added. In practice, this may result in the infamous "already closed"
	// panic.
	var outerRunMode runMode
	for p := n.node; p != nil; p = p.Parent {
		if p.IsDisjunct {
			if p.state == nil {
				outerRunMode = finalize
			} else {
				outerRunMode = p.state.runMode
			}
			break
		}
	}

	// TODO(perf): single pass for quick filter on all disjunctions.
	// n.node.unify(n.ctx, allKnown, attemptOnly)

	// Initially we compute the cross product of a disjunction with the
	// nodeContext as it is processed so far.
	//
	// Nearly all cross products have at most a few results, so start cross
	// and results off in buffers on the stack. Neither slice is retained, as
	// the final result is copied to n.disjuncts.
	var bufs [2][crossProductBufSize]*nodeContext
	cross := append(bufs[0][:0], n)
	results := bufs[1][:0]

	// errs holds the error of each disjunct of the disjunction being
	// processed which was eliminated.
	var errBuf [crossProductBufSize]*Bottom
	errs := errBuf[:0]

	code := EvalError // see collectErrors

	// userErrs holds the user errors of all eliminated disjuncts.
	var userErrs []*Bottom

	// Slow path for processing all disjunctions. Do not use `range` in case
	// evaluation adds more disjunctions.
	for i := range a {
		d := &a[i]
		n.nextDisjunction(i, len(a), d.holeID)

		// We need to only finalize the last series of disjunctions. However,
		// disjunctions can be nested.
		mode := attemptOnly
		switch {
		case outerRunMode != 0:
			mode = outerRunMode
			if i < len(a)-1 {
				mode = attemptOnly
			} else if outerRunMode == attemptOnly && hasDeferredCompAncestor(n.node) {
				// Force-finalize when a disjunct ancestor has a
				// pushed-down comprehension awaiting cloning, so the
				// clone's sibling lookup sees the disjunct's view.
				mode = finalize
			}
		case i == len(a)-1:
			mode = finalize
		}

		errs = append(errs[:0], make([]*Bottom, d.numDisjuncts())...)

		// Mark no final in nodeContext and observe later.
		var c ErrorCode
		results, c = n.crossProduct(results, cross, d, errs, &userErrs, mode)
		code = max(code, c)

		// The disjuncts inherited any sharing of n and each kept or ended
		// it for itself; n now only holds their result.
		n.dropSharing()

		// TODO: do we unwind only at the end or also intermittently?
		switch len(results) {
		case 0:
			// TODO: now we have disjunct counters, do we plug holes at all?

			// Empty intermediate result. Further processing will not result in
			// any new result, so we can terminate here.
			// TODO(errors): investigate remaining disjunctions for errors.
			return n.collectErrors(errs, userErrs, code)

		case 1:
			// TODO: consider injecting the disjuncts into the main nodeContext
			// here. This would allow other values that this disjunctions
			// depends on to be evaluated. However, we should investigate
			// whether this might lead to a situation where the order of
			// evaluating disjunctions matters. So to be safe, we do not allow
			// this for now.
		}

		if i > 0 {
			for _, n := range cross {
				n.freeDisjunct()
			}
		}

		// switch up buffers.
		cross, results = results, cross[:0]
	}

	switch len(cross) {
	case 0:
		panic("unreachable: empty disjunction already handled above")

	case 1:
		d := cross[0].node
		// A disjunct which n already resolves to predates this call, so
		// other nodes may point to it, such as the one n is a clone of.
		if n.node.DerefDisjunct() != d {
			n.disjunct = d
		}
		// TODO: keep sharing the vertex the disjunct still shares, so that a
		// field reading n does not evaluate the disjunction again; blocked on
		// checking that sharing does not change results, see TestEvalV3.
		n.setBaseValue(d)
		// For a nested n, doDisjunct replaces this with the left-hand mode
		// once evaluated, so crossProduct reads a collapsed mode from cross[0].
		if n.defaultMode == maybeDefault {
			n.defaultMode = cross[0].defaultMode
		}
		if n.defaultAttemptInCycle != nil && n.defaultMode != isDefault {
			c := n.ctx
			path := c.PathToString(n.defaultAttemptInCycle.Path())

			index := c.markPositions()
			c.AddPosition(n.defaultAttemptInCycle)
			err := c.Newf("ambiguous default elimination by referencing %v", path)
			c.releasePositions(index)

			b := &Bottom{Code: CycleError, Err: err}
			n.setBaseValue(b)
			return b
		}

	default:
		// append, rather than assign, to allow reusing the memory of
		// a pre-existing slice.
		n.disjuncts = append(n.disjuncts, cross...)
	}

	var completed condition
	numDefaults := 0
	if len(n.disjuncts) == 1 {
		completed = n.disjuncts[0].completed
	}
	for _, d := range n.disjuncts {
		if d.defaultMode == isDefault {
			numDefaults++
			completed = d.completed
		}
	}
	if numDefaults == 1 || len(n.disjuncts) == 1 {
		n.signal(completed)
	}

	return nil
}

// crossProductBufSize is the number of disjuncts which the slices used to
// compute a cross product can hold before they allocate. Fewer than 2% of the
// cross products in cue/testdata collect more disjuncts than this.
const crossProductBufSize = 4

// crossProduct computes the cross product of the disjuncts of a disjunction
// with an existing set of results, and the highest code of the disjuncts it
// eliminates.
//
// errs has one element per disjunct of dn; it sets errs[j] to the error of the
// j'th disjunct if it eliminates it, and appends each user error to userErrs.
func (n *nodeContext) crossProduct(dst, cross []*nodeContext, dn *envDisjunct, errs []*Bottom, userErrs *[]*Bottom, mode runMode) (_ []*nodeContext, code ErrorCode) {
	// TODO: do we still need this? removing it does not break any tests.
	defer n.unmarkDepth(n.markDepth())

	// tmp is not retained, so start it off in a buffer on the stack,
	// unless cross already holds more disjuncts than fit in one.
	var buf [crossProductBufSize]*nodeContext
	tmp := buf[:0]
	if len(cross) > len(buf) {
		tmp = make([]*nodeContext, 0, len(cross))
	}

	leftDropsDefault := true
	rightDropsDefault := true
	priority, _ := Pos(dn.src).Priority()

	for i, p := range cross {
		ID := n.nextCrossProduct(i, len(cross), p)

		// TODO: use a partial unify instead
		// p.completeNodeConjuncts()
		initArcs(n.ctx, p.node)

		for j := range errs {
			expr, defMode := dn.expr(j), dn.mode(j)
			ID.node.nextDisjunct(j, len(errs), expr)

			c := MakeConjunct(dn.env, expr, dn.cloneID)
			r, err := p.doDisjunct(c, defMode, mode, n.node)

			if err != nil {
				if err.Code == UserError {
					*userErrs = append(*userErrs, err)
				} else {
					code = max(code, err.Code)
				}
				// TODO: store more error context
				errs[j] = err
				continue
			}

			// Promote the priority of defaults.
			r.origPriority = priority
			r.priority = p.origPriority
			if p.defaultMode == isDefault && p.origPriority > priority {
				r.origPriority = priority
			}

			tmp = append(tmp, r)
			if p.defaultMode == isDefault || p.origDefaultMode == isDefault {
				leftDropsDefault = false
			}
			if defMode == isDefault {
				rightDropsDefault = false
			}
		}
	}

	hasNonMaybe := false
	for _, r := range tmp {
		// Unroll nested disjunctions. One which collapsed to a single
		// disjunct x keeps its default like any other.
		disjuncts := r.disjuncts
		if x := r.node.DerefDisjunct().state; x != r {
			// r is dropped in favor of x, which now belongs to the node
			// the result ends up in.
			r.disjunct = nil
			disjuncts = []*nodeContext{x}
		}
		switch len(disjuncts) {
		case 0:
			// If a default is not dropped in a higher priority, allow still to
			// become a default, even if other other side has dropped defaults.
			if !rightDropsDefault && r.origDefaultMode == notDefault &&
				priority < r.priority {
				r.origDefaultMode = maybeDefault
			}
			if !leftDropsDefault && r.defaultMode == notDefault &&
				priority > r.priority {
				r.defaultMode = maybeDefault
			}

			r.defaultMode = combineDefault2(r.defaultMode, r.origDefaultMode, leftDropsDefault, rightDropsDefault)
			// r did not have a nested disjunction.
			dst = appendDisjunct(n.ctx, dst, r)

		default:
			for _, x := range disjuncts {
				m := combineDefault(r.origDefaultMode, x.defaultMode)

				// TODO(defaults): using rightHasDefault instead of false here
				// is not according to the spec, but may result in better user
				// ergononmics. See Issue #1304.
				x.defaultMode = combineDefault2(r.defaultMode, m, leftDropsDefault, false)
				if x.defaultMode != maybeDefault {
					hasNonMaybe = true
				}
				dst = appendDisjunct(n.ctx, dst, x)
			}
		}
	}

	if hasNonMaybe {
		for _, r := range dst {
			if r.defaultMode == maybeDefault {
				r.defaultMode = notDefault
			}
		}
	}

	return dst, code
}

func combineDefault2(a, b defaultMode, dropsDefaultA, dropsDefaultB bool) defaultMode {
	if dropsDefaultA {
		a = maybeDefault
	}
	if dropsDefaultB {
		b = maybeDefault
	}
	return combineDefault(a, b)
}

// collectErrors returns the error of n once a disjunction left no disjuncts,
// given the errors of its disjuncts and the user errors of all disjuncts
// eliminated so far. code is the highest of any disjunct eliminated so far, so
// that an incomplete one keeps n incomplete.
//
// TODO(errors): the message lists only the errors from the last operand of
// the disjunction.
func (n *nodeContext) collectErrors(errs, userErrs []*Bottom, code ErrorCode) *Bottom {
	var disjunctErrs []*Bottom
	for _, b := range errs {
		if b != nil && b.Code != UserError {
			disjunctErrs = append(disjunctErrs, b)
		}
	}

	b := &Bottom{
		Code: code,
		Err:  n.disjunctError(disjunctErrs, userErrs),
		Node: n.node,
	}
	return b
}

// doDisjunct computes a single disjunct. n is the current disjunct that is
// augmented, whereas orig is the original node where disjunction processing
// started. orig is used to clean up Environments.
func (n *nodeContext) doDisjunct(c Conjunct, m defaultMode, mode runMode, orig *Vertex) (*nodeContext, *Bottom) {
	ID := n.logDoDisjunct()
	_ = ID // Do not remove, used for debugging.

	oc := newOverlayContext(n.ctx)

	// TODO: we may need to process incoming notifications for all arcs in
	// the copied disjunct, but only those notifications not coming from
	// within the arc itself.

	n.scheduler.blocking = n.scheduler.blocking[:0]

	// TODO(perf): do not set to nil, but rather maintain an index to unwind
	// to avoid allocting new arrays.
	// TODO: ideally, we move unresolved tasks to the original vertex for
	// disambiguated disjuncts.
	saved := n.ctx.blocking
	n.ctx.blocking = nil
	defer func() { n.ctx.blocking = saved }()

	// We forward the original base value to the disjunct. This allows for
	// lookups with the disjunct to the original value.
	var savedBase BaseValue
	if !orig.IsDisjunct {
		savedBase = orig.BaseValue
		defer func() { orig.BaseValue = savedBase }()
	}

	d := oc.cloneRoot(n)

	// This mechanism only works if the original is not a disjunct.
	if !orig.IsDisjunct {
		orig.BaseValue = d.node
	}

	n.ctx.pushOverlay(n.node, oc.vertexMap)
	defer n.ctx.popOverlay()

	d.runMode = mode

	v := d.node

	defer n.setBaseValue(n.swapBaseValue(v))

	// Clear relevant scheduler states.
	// TODO: do something more principled: just ensure that a node that has
	// not all holes filled out yet is not finalized. This may require
	// a special mode, or evaluating more aggressively if finalize is not given.
	v.status = unprocessed

	if m == isDefault {
		c.CloseInfo.Priority, _ = Pos(c.x).Priority()
	}
	d.scheduleConjunct(c, c.CloseInfo)

	// Disjunctions nested in d must not inherit the default mode of n, which
	// crossProduct combines with theirs once d is evaluated.
	d.defaultMode = maybeDefault
	d.origDefaultMode = m

	v.unify(n.ctx, Flags{condition: allKnown, mode: mode, checkTypos: true})

	if err := d.getErrorAll(); err != nil && !isCyclePlaceholder(err) {
		d.freeDisjunct()
		return nil, err
	}

	d.defaultMode = n.defaultMode

	return d, nil
}

func (n *nodeContext) finalizeDisjunctions() {
	if len(n.disjuncts) == 0 {
		return
	}

	// TODO: we clear the Conjuncts, which is especially relevant for the
	// API. Ideally, though, we should update Conjuncts to reflect the actual
	// conjunct that went into the disjuncts. Until then, insertValueConjunct
	// inserts a disjunct used as a value from its arcs, declarations
	// included. Note that restoring the conjuncts would make close over a
	// disjunction close the re-evaluated expression rather than the
	// evaluated value; see embeddedDisjunction in
	// cue/testdata/builtins/closed.txtar.
	for _, x := range n.disjuncts {
		x.node.Conjuncts = nil
	}

	// Determine highest priority and if the default exists.
	hasDefaults := false
	defaultPriority := layer.Priority(math.MinInt8)
	for _, x := range n.disjuncts {
		if x.defaultMode == isDefault {
			hasDefaults = true
			if x.origPriority > defaultPriority {
				defaultPriority = x.origPriority
			}
		}
	}

	a := make([]Value, len(n.disjuncts))
	p := 0
	for i, x := range n.disjuncts {
		if x.origPriority < defaultPriority && x.defaultMode != isDefault {
			x.defaultMode = notDefault
		}

		switch x.defaultMode {
		case isDefault:
			if x.origPriority == defaultPriority {
				a[i] = a[p]
				a[p] = x.node
				p++
			}
		case notDefault:
			hasDefaults = true
			fallthrough
		case maybeDefault:
			a[i] = x.node
		}
	}

	d := &Disjunction{
		Values:      a,
		NumDefaults: p,
		HasDefaults: hasDefaults,
		owner:       n.node,
	}

	v := n.node

	if n.defaultAttemptInCycle == nil || d.NumDefaults == 1 {
		n.setBaseValue(d)
	} else {
		c := n.ctx
		path := c.PathToString(n.defaultAttemptInCycle.Path())

		index := c.markPositions()
		c.AddPosition(n.defaultAttemptInCycle)
		err := c.Newf("cycle across unresolved disjunction referenced by %v", path)
		c.releasePositions(index)

		b := &Bottom{Code: CycleError, Err: err}
		n.setBaseValue(b)
	}

	// The conjuncts will have too much information. Better have no
	// information than incorrect information.
	v.clearArcs(n.ctx)
	v.ChildErrors = nil
}

func (n *nodeContext) getErrorAll() *Bottom {
	err := n.getError()
	if err != nil {
		return err
	}
	for _, a := range n.node.Arcs {
		if !a.faultsParent() {
			return nil
		}
		n := a.getState(n.ctx)
		if n != nil {
			if err := n.getErrorAll(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (n *nodeContext) getError() *Bottom {
	if b := n.node.Bottom(); b != nil && !isCyclePlaceholder(b) {
		return b
	}
	if n.node.ChildErrors != nil {
		return n.node.ChildErrors
	}
	if errs := n.errs; errs != nil {
		return errs
	}
	if n.ctx.errs != nil {
		return n.ctx.errs
	}
	return nil
}

// appendDisjunct appends a disjunct x to a, if it is not a duplicate.
func appendDisjunct(ctx *OpContext, a []*nodeContext, x *nodeContext) []*nodeContext {
	if x == nil {
		return a
	}

	nv := x.node.DerefValue()

	// check uniqueness
	// TODO: if a node is not finalized, we could check that the parent
	// (overlayed) closeContexts are identical.
	for i, xn := range a {
		// TODO: for some reason, r may already have been added to dst in some
		// cases, so we need to check for this.
		if xn == x {
			return a
		}
		xv := xn.node.DerefValue()
		if xv.status != finalized || nv.status != finalized {
			// Partial node

			if !equalPartialNode(xn.ctx, x.node, xn.node) {
				continue
			}
		} else {
			// Complete nodes. Disjuncts that are equal apart from their
			// closedness, or from constraints that nothing can satisfy,
			// are duplicates too.
			if !Equal(ctx, xv, nv, CheckStructural|IgnoreClosedness|IgnoreVacuous) {
				continue
			}
			if isClosed(xv) && !isClosed(nv) {
				// The disjunction allows what either disjunct allows, so
				// of two disjuncts differing in closedness, the open one
				// is kept.
				if xn.defaultMode == isDefault {
					x.defaultMode = isDefault
				}
				mergeCloseInfo(x, xn)
				xn.freeDisjunct()
				a[i] = x
				return a
			}
		}

		// free vertex
		if x.defaultMode == isDefault {
			xn.defaultMode = isDefault
		}
		mergeCloseInfo(xn, x)
		x.freeDisjunct()
		return a
	}

	return append(a, x)
}

// equalTasks reports whether the unfinished tasks in x and y are equal based on
// their expression value. Clearly, this is O(n^2). In our testing repo the
// maximum number of tasks is 101, although usually the number is much smaller.
// If this becomes a bottleneck, could make the task list stack based and keep
// separate queues ready and processed tasks. An unequal number of ready tasks
// would automatically mean inequality, and by sorting the lists we could
// achieve O(n log n) complexity.
func equalTasks(x, y *nodeContext) bool {
inner1:
	for _, t := range x.tasks {
		if t.state != taskREADY {
			continue
		}
		for _, tt := range y.tasks {
			if t.x == tt.x {
				continue inner1
			}
		}
		return false
	}

inner2:
	for _, t := range y.tasks {
		if t.state != taskREADY {
			continue
		}
		for _, tt := range x.tasks {
			if t.x == tt.x {
				continue inner2
			}
		}
		return false
	}

	return true
}

func equalPartialNode(ctx *OpContext, x, y *Vertex) bool {
	nx := x.state
	ny := y.state

	if nx == nil && ny == nil {
		// Both nodes were finalized. We can compare them directly.
		return Equal(ctx, x, y, CheckStructural)
	}

	// TODO: process the nodes with allKnown, attemptOnly.

	if nx == nil || ny == nil {
		return false
	}

	if !isEqualNodeValue(nx, ny) {
		return false
	}

	if len(x.Arcs) != len(y.Arcs) {
		return false
	}

	if !equalPatterns(ctx, x, y, CheckStructural) {
		return false
	}

	// TODO(perf): use merge sort
	for _, a := range x.Arcs {
		b := y.lookupRaw(ctx, a.Label)
		if b == nil || !equalPartialNode(ctx, a, b) {
			return false
		}
	}
	return true
}

// isEqualNodeValue reports whether the two nodes are of the same type and have
// the same value.
//
// TODO: this could be done much more cleanly if we are more deligent in early
// evaluation.
func isEqualNodeValue(x, y *nodeContext) bool {
	if x.kind != y.kind {
		return false
	}
	if x.hasTop != y.hasTop {
		return false
	}
	if !isEqualValue(x.ctx, x.scalar, y.scalar) {
		return false
	}

	// Do some quick checks first.
	if len(x.checks) != len(y.checks) {
		return false
	}

	if !equalTasks(x, y) {
		return false
	}

	if !isEqualValue(x.ctx, x.lowerBound, y.lowerBound) {
		return false
	}
	if !isEqualValue(x.ctx, x.upperBound, y.upperBound) {
		return false
	}

	// Assume that checks are added in the same order.
	for i, c := range x.checks {
		d := y.checks[i]
		if !Equal(x.ctx, c.x.(Value), d.x.(Value), CheckStructural) {
			return false
		}
	}

	return true
}

type ComparableValue interface {
	comparable
	Value
}

func isEqualValue[P ComparableValue](ctx *OpContext, x, y P) bool {
	var zero P

	if x == y {
		return true
	}
	if x == zero || y == zero {
		return false
	}

	return Equal(ctx, x, y, CheckStructural)
}
