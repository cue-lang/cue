// Copyright 2023 CUE Authors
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
	"slices"

	"cuelang.org/go/cue/token"
)

// TODO(mpvl): perhaps conjunctsProcessed is a better name for this.
func (v *Vertex) isInitialized() bool {
	return v.status == finalized || (v.state != nil && v.state.isInitialized)
}

func (n *nodeContext) assertInitialized() {
	if n != nil {
		if n.node == nil {
			// Can happen for unit tests.
			return
		}
		if v := n.node; !v.isInitialized() {
			panic(fmt.Sprintf("vertex %p not initialized", v))
		}
	}
}

// isInProgress reports whether v is in the midst of being evaluated. This means
// that conjuncts have been scheduled, but that it has not been finalized.
func (v *Vertex) isInProgress() bool {
	return v.status != finalized && v.state != nil && v.state.isInitialized
}

// IsDone reports whether v has nothing left to evaluate: it is finalized, or
// it has no state and shares a finalized vertex. A sharing vertex keeps the
// status its target had before it was unified, so its own may be stale.
// A done vertex may be shared between goroutines, so do not mutate it.
func (v *Vertex) IsDone() bool {
	return v.status == finalized || (v.state == nil && v.IsFinal())
}

func (v *Vertex) getBareState(c *OpContext) *nodeContext {
	if v.IsDone() { // TODO: use BaseValue != nil
		return nil
	}
	if v.state == nil {
		v.state = c.newNodeContext(v)
		v.state.initBare()
	}

	// TODO: see if we can get rid of ref counting: the recursive nature of
	// the evaluator should make this unnecessary.

	return v.state
}

func (v *Vertex) getState(c *OpContext) *nodeContext {
	s := v.getBareState(c)
	if s != nil && !s.isInitialized {
		s.scheduleConjuncts()
	}
	return s
}

// initNode initializes a nodeContext for the evaluation of the given Vertex.
func (n *nodeContext) initBare() {
	v := n.node
	if v.Parent != nil && v.Parent.state != nil {
		v.state.depth = v.Parent.state.depth + 1
		n.blockOn(allAncestorsProcessed)
	}

	n.blockOn(scalarKnown | arcTypeKnown)

	if v.Label.IsDef() {
		v.ClosedRecursive = true
	}

	if v.Parent != nil {
		if v.Parent.ClosedRecursive {
			v.ClosedRecursive = true
		}
	}
}

func (n *nodeContext) scheduleConjuncts() {
	n.isInitialized = true

	v := n.node
	ctx := n.ctx

	ctx.stats.Unifications++

	// Set the cache to a cycle error to ensure a cyclic reference will result
	// in an error if applicable. A cyclic error may be ignored for
	// non-expression references. The cycle error may also be removed as soon
	// as there is evidence what a correct value must be, but before all
	// validation has taken place.
	//
	// TODO(cycle): having a more recursive algorithm would make this
	// special cycle handling unnecessary.
	v.BaseValue = cycle

	defer ctx.PopArc(ctx.PushArc(v))

	for i, c := range v.Conjuncts {
		_ = i // for debugging purposes
		ci := c.CloseInfo
		// A conjunct evaluated anew in another OpContext, such as by a
		// builtin like list.Sort, carries IDs which mean nothing here.
		// Drop them so that its closedness is tracked afresh.
		if ci.opID != ctx.opID {
			ci = ci.clearCloseCheck()
		}
		ci = ctx.combineCycleInfo(ci)
		n.scheduleConjunct(c, ci)
	}
}

// TODO(evalv3): consider not returning a result at all.
//
//	func (v *Vertex) unify@(c *OpContext, needs condition, mode runMode) bool {
//		return v.unifyC(c, needs, mode, true)
//	}
func (v *Vertex) unify(c *OpContext, flags Flags) bool {
	needs := flags.condition
	mode := flags.mode
	// foreign is set if an OpContext other than the one that started
	// evaluating v is finalizing it.
	foreign := false

	if c.LogEval > 0 {
		defer c.Un(c.Indentf(v, "UNIFY(%x, %v)", needs, mode))
	}

	// TODO: investigate whether we still need this mechanism.
	//
	// This has been disabled to fix Issue #3709. This was added in lieu of a
	// proper depth detecting mechanism. This has been implemented now, but
	// we keep this around to investigate certain edge cases, such as
	// depth checking across inline vertices.
	//
	// if c.evalDepth == 0 {
	// 	defer func() {
	// 		// This loop processes nodes that need to be evaluated, but should be
	// 		// evaluated outside of the stack to avoid structural cycle detection.
	// 		// See comment at toFinalize.
	// 		a := c.toFinalize
	// 		c.toFinalize = c.toFinalize[:0]
	// 		for _, x := range a {
	// 			x.Finalize(c)
	// 		}
	// 	}()
	// }

	if mode == ignore {
		return false
	}
	if mode == attemptOnly && flags.condition&subFieldsProcessed != 0 && c.hasDepthCycle(v) {
		// v is being unified further up the stack. Attempting to complete
		// its arcs from below would recurse without bound.
		return false
	}

	if n := v.state; n != nil && n.ctx != c {
		// TODO: we could clear the closedness information.
		// v.state = nil
		// v.status = finalized
		// for _, c := range v.Conjuncts {
		// 	c.CloseInfo.defID = 0
		// 	c.CloseInfo.enclosingEmbed = 0
		// 	c.CloseInfo.outerID = 0
		// }
		// Count it for the context owning the node while that evaluates, as
		// when it calls a builtin: c is often dropped without reporting its
		// stats. Once the owner is done, goroutines may race to get here.
		if n.ctx.finalizeDepth > 0 {
			n.ctx.stats.GenerationMismatch++
		} else {
			c.stats.GenerationMismatch++
		}

		// A different OpContext is finalizing this vertex (e.g.
		// json.Marshal re-entering via [value.Make] mid-evaluation).
		// Arc conjunctInfo defIDs belong to the original context, so
		// the typo check would falsely reject sanctioned fields here.
		flags.checkTypos = false
		foreign = true
	}

	// Note that the state of a node can be removed before the node is.
	// This happens with the close builtin, for instance.
	// See TestFromAPI in pkg export.
	// TODO(evalv3): find something more principled.
	n := v.getState(c)
	if n == nil {
		return true // already completed
	}

	n.retainProcess()
	// f records what to restore, so that one open-coded defer does it all.
	var f unifyFrame
	defer func() {
		if f.pushedArc {
			c.PopArc(f.savedArc)
		}
		if f.markedDepth {
			n.unmarkDepth(f.savedDepth)
		}
		n.releaseProcess()
		if v.state != nil && v.status == finalized {
			n.ctx.reclaimTempBuffers(v)
		}
	}()
	return v.unifyState(c, n, flags, foreign, &f)
}

// unifyFrame records what [Vertex.unify] restores after [Vertex.unifyState].
type unifyFrame struct {
	savedArc    *Vertex
	savedDepth  int32
	markedDepth bool
	pushedArc   bool
}

// unifyState is the part of [Vertex.unify] that runs once n is retained.
func (v *Vertex) unifyState(c *OpContext, n *nodeContext, flags Flags, foreign bool, f *unifyFrame) bool {
	needs := flags.condition
	mode := flags.mode
	checkTypos := flags.checkTypos

	// TODO(perf): reintroduce freeing once we have the lifetime under control.
	// Right now this is not managed anyway, so we prevent bugs by disabling it.
	// defer n.free()

	// Typically a node processes all conjuncts before processing its fields.
	// So this condition is very likely to trigger. If for some reason the
	// parent has not been processed yet, we could attempt to process more
	// of its tasks to increase the chances of being able to find the
	// information we are looking for here. For now we just continue as is.
	//
	// For dynamic nodes, the parent only exists to provide a path context.
	//
	// Note that if mode is final, we will guarantee that the conditions for
	// this if clause are met down the line. So we assume this is already the
	// case and set the signal accordingly if so.
	if !v.Rooted() || v.Parent.allChildConjunctsKnown(c) || mode == finalize {
		n.signal(allAncestorsProcessed)
	}

	nodeOnlyNeeds := needs &^ (subFieldsProcessed)

	if v.BaseValue == nil {
		v.BaseValue = cycle
	}
	n.updateScalar()
	if nodeOnlyNeeds == (scalarKnown|arcTypeKnown) && n.meets(nodeOnlyNeeds) {
		// A node that shares a vertex holds no value of its own: a reader
		// sees that of the shared vertex. The node meets these conditions
		// once its reference is resolved. The shared vertex may then know
		// its scalar without having stored it: its BaseValue remains the
		// cycle placeholder until unify calls updateScalar for it, and a
		// reader such as evalStateRef takes that placeholder for a cycle.
		// So have the shared vertex meet the conditions too, as is done
		// below when v is processed in full. A vertex that is being unified
		// further up the stack is left as it is.
		if w, ok := v.BaseValue.(*Vertex); ok && n.isShared &&
			n.shareCycleType == NoCycle && !c.hasDepthCycle(w) {
			w.unify(c, Flags{condition: needs, mode: mode, checkTypos: checkTypos})
		}
		return true
	}

	// Detect a self-reference: if this node is under evaluation at the same
	// evaluation depth, this means that we have a self-reference, possibly
	// through an expression. As long as there is no request to process arcs or
	// finalize the value, we can and should stop processing here to avoid
	// spurious cycles.

	if v.status == evaluating && v.state.evalDepth == c.evalDepth {
		switch mode {
		case finalize:
			// We will force completion below.
		case yield:
			// TODO: perhaps add to queue in some condition.
		default:
			if needs&fieldSetKnown == 0 {
				return false
			}
		}
	}

	v.status = evaluating

	f.savedDepth, f.markedDepth = n.markDepth(), true

	n.process(nodeOnlyNeeds, mode)

	if n.node.ArcType != ArcPending &&
		n.meets(allAncestorsProcessed) &&
		allTasksFinished(n) {
		n.signal(arcTypeKnown)
	}

	f.savedArc, f.pushedArc = c.PushArc(v), true

	w := v.DerefDisjunct()
	if w != v {
		// Should resolve with dereference.
		v.ClosedRecursive = w.ClosedRecursive
		v.status = w.status
		v.ChildErrors = CombineErrors(nil, v.ChildErrors, w.ChildErrors)
		v.clearArcs(c)
		if w.status == finalized {
			return true
		}
		return w.state.meets(needs)
	}
	n.updateScalar()

	// First process all but the subfields.
	switch {
	case n.meets(nodeOnlyNeeds):
		// pass through next phase.
	case mode != finalize:
		// TODO: disjunctions may benefit from evaluation as much prematurely
		// as possible, as this increases the chances of premature failure.
		// We should consider doing a recursive "attemptOnly" evaluation here.
		return false
	}

	// No task completes arcTypeKnown, so a caller asking for nothing else, as
	// [nodeContext.evalArcTypes] does, has run none of the tasks of v, only
	// the parent tasks that may declare it. The value of v is not known yet,
	// so do not settle it below.
	if needs == arcTypeKnown {
		return n.meets(needs)
	}

	if n.isShared {
		if isCyclePlaceholder(n.origBaseValue) {
			n.origBaseValue = nil
		}
	} else if isCyclePlaceholder(n.node.BaseValue) {
		n.node.BaseValue = nil
	}
	if !n.isShared {
		// TODO(sharewithval): allow structure sharing if we only have validator
		// and references.
		n.validateValue()
	}

	if v, ok := n.node.BaseValue.(*Vertex); ok && n.shareCycleType == NoCycle {
		if n.ctx.hasDepthCycle(v) {
			n.reportCycleError()
			return true
		}
		// We unify here to proactively detect cycles. We do not need to,
		// nor should we, if have have already found one.
		v.unify(n.ctx, Flags{condition: needs, mode: mode, checkTypos: checkTypos})
	}

	// At this point, no more conjuncts will be added, so we could decrement
	// the notification counters.

	switch {
	case n.completed&subFieldsProcessed != 0:
		// done

	case needs&subFieldsProcessed != 0:
		switch {
		case assertStructuralCycle(n):

		case n.node.status == finalized:
			// There is no need to recursively process if the node is already
			// finalized. This can happen if there was an error, for instance.
			// This may drop a structural cycle error, but as long as the node
			// already is erroneous, that is fine. It is probably possible to
			// skip more processing if the node is already finalized.

		// TODO: consider bailing on error if n.errs != nil.
		// At the very least, no longer propagate typo errors if this node
		// is erroneous.
		case n.kind == BottomKind:
		case n.completeAllArcs(needs, mode, checkTypos):
		}

		if mode == finalize {
			n.signal(subFieldsProcessed)
		}

	// TODO(pushdown): remove
	case needs&fieldSetKnown != 0:
		n.evalArcTypes(mode)
	}

	// Decided before pending errors replace the value. The validators of a
	// disjunction run on its disjuncts.
	toValidate := false
	if len(n.checks) > 0 && len(n.disjuncts) == 0 && n.completed&subFieldsProcessed != 0 {
		v := n.node.Value()
		toValidate = v != nil && IsConcrete(v)
	}
	// TODO(cycle): validate on the final value with a structural cycle pending
	// too, once [ValidateAll] reports those on required fields.
	if toValidate && n.errs != nil && n.errs.Code == StructuralCycleError {
		n.runChecks(c)
	}
	n.commitErr()

	n.finalizeDisjunctions()

	if mode == attemptOnly {
		return n.meets(needs)
	}

	if mask := n.completed & needs; mask != 0 {
		// TODO: phase3: validation
		n.signal(mask)
	}

	w = v.DerefValue() // Dereference anything, including shared nodes.
	if w != v {
		// Clear value fields that are now referred to in the dereferenced
		// value (w).
		v.clearArcs(c)
		v.ChildErrors = nil

		if n.completed&(subFieldsProcessed) == 0 {
			// Ensure the shared node is processed to the requested level. This is
			// typically needed for scalar values.
			if w.status == unprocessed {
				w.unify(c, Flags{condition: needs, mode: mode, checkTypos: false})
			}

			return n.meets(needs)
		}

		// Set control fields that are referenced without dereferencing.
		if w.ClosedRecursive {
			v.ClosedRecursive = true
		}
		// NOTE: setting ClosedNonRecursive is not necessary, as it is
		// handled by scheduleValue.

		v.status = w.status

		n.finalizeSharing()

		// TODO: find a more principled way to catch this cycle and avoid this
		// check.
		if n.hasAncestor(w) {
			n.reportCycleError()
			return true
		}

		// Report the cycle on n (the sharing vertex, typically a
		// disjunct's view of w) so the failure is scoped to this
		// evaluation context rather than polluting w with a structural
		// cycle. See sharedTargetHasInProgressCycle for the trigger.
		if sharedTargetHasInProgressCycle(c, w) {
			n.reportCycleError()
			return true
		}

		// Ensure that shared nodes comply to the same requirements as we
		// need for the current node.
		w.unify(c, Flags{condition: needs, mode: mode, checkTypos: checkTypos})

		// Copy HasEllipsis once w had the chance to clear it.
		v.HasEllipsis = w.HasEllipsis

		return true
	}

	if n.completed&(subFieldsProcessed) == 0 {
		return n.meets(needs)
	}

	// TODO: adding this is wrong, but it should not cause the snippet below
	// to hang. Investigate.
	// v.Closed = v.cc.isClosed
	//
	// This hangs:
	// issue1940: {
	// 	#T: ["a", #T] | ["c", #T] | ["d", [...#T]]
	// 	#A: t: #T
	// 	#B: x: #A
	// 	#C: #B
	// 	#C: x: #A
	// }

	// validationCompleted
	// The next piece of code used to address the following case
	// (order matters)
	//
	// 		c1: c: [string]: f2
	// 		f2: c1
	// 		Also: cycle/issue990
	//
	// However, with recent changes, it no longer matters. Simultaneously,
	// this causes a hang in the following case:
	//
	// 		_self: x: [...and(x)]
	// 		_self
	// 		x: [1]
	//
	// For this reason we disable it now. It may be the case that we need
	// to enable it for computing disjunctions.
	//
	// TODO: find more strategic place to set ClosedRecursive and get rid
	// of helper fields.
	blockClose := n.hasTop
	if n.hasStruct {
		blockClose = false
	}
	if n.isDef && !blockClose {
		n.node.ClosedRecursive = true
	}

	// TODO(closedness): validators are given a value with its typos checked,
	// but completeAllArcs leaves them unchecked in the arcs of a node with a
	// disjunction; drop `toValidate && !foreign` once it checks them.
	n.settleClosedness(checkTypos || (toValidate && !foreign), foreign)

	// After this we no longer need the defIDs of the conjuncts. By clearing
	// them we ensure that we do not have rogue index values into the
	// [OpContext.containments].
	// for i := range n.node.Conjuncts {
	// 	// Consider if this is necessary now we have generations.
	// 	c := &n.node.Conjuncts[i]
	// 	c.CloseInfo.defID = 0
	// 	c.CloseInfo.enclosingEmbed = 0
	// 	c.CloseInfo.outerID = 0
	// }

	v.status = finalized
	v.finalizedBy = c.finalizeID
	if len(v.Arcs) >= arcIndexThreshold && n.node == v && !v.IsList() && !v.arcIndex.appliesTo(v.Arcs) {
		// Hand the index over; n rebuilds one if it adds arcs after all.
		// The index of n is of the arcs of n.node, which a copy of v
		// sharing n may not have.
		//
		// TODO(perf): index vertices finalized by other means, such as
		// Go values converted by internal/core/convert and copies made
		// by ToDataAll, and lists whose arcs are not all elements.
		v.arcIndex = &finalArcIndex{
			arcs:  &v.Arcs[0],
			first: v.Arcs[0],
			last:  v.Arcs[len(v.Arcs)-1],
			pos:   n.syncArcIndex(len(v.Arcs)),
		}
		n.arcIndex, n.arcIndexLast = nil, nil
	}

	// Validators see the final value, so none finalizes it and reports its
	// errors as a failure of its own.
	if toValidate {
		n.runChecks(c)
		n.commitErr()
	}

	return n.meets(needs)
}

// settleClosedness checks the typos of n and settles its openness, one level
// deeper than n. Validators run at the depth of n instead, where their
// references to n are not taken for structural cycles.
func (n *nodeContext) settleClosedness(checkTypos, foreign bool) {
	// Not again when unify resumes after a validator yielded.
	if n.yieldedAfterSettling {
		n.yieldedAfterSettling = false
		return
	}

	n.incDepth()
	defer n.decDepth()

	switch {
	case checkTypos:
		n.checkTypos()
		n.settleOpenness(false)
	case foreign:
		// The typo check does not run, but the vertex is final all the
		// same: whoever asks next gets no other answer.
		n.settleOpenness(true)
	}
}

// completeNodeTasks advances the scheduler for this node, processing any
// outstanding tasks up to the given mode. It is called after a task completes
// when toComplete was set, indicating the node had an in-progress scheduler
// that needs further processing. The isCompleting guard prevents re-entrant
// calls.
func (n *nodeContext) completeNodeTasks(mode runMode) {
	if n.ctx.LogEval > 0 {
		defer n.ctx.Un(n.ctx.Indentf(n.node, "(%v)", mode))
	}

	// TODO(pushdown): can be removed remove
	// In attemptOnly mode, don't assert initialization to allow processing
	// of partially initialized vertices
	if mode != attemptOnly {
		n.assertInitialized()
	} else if n.node != nil && !n.node.isInitialized() {
		// In attemptOnly mode, skip processing if vertex is not initialized
		return
	}

	// TODO(pushdown): okay to remove, but results in different default
	// behavior. Verify.
	if n.isCompleting > 0 {
		return
	}
	n.isCompleting++
	defer func() {
		n.isCompleting--
	}()

	// Needed to not have nil pointer exceptions in some builtin calls.
	v := n.node
	if v.IsDynamic || v.Label.IsLet() || v.Parent.allChildConjunctsKnown(n.ctx) {
		n.signal(allAncestorsProcessed)
	}

	if !allTasksStarted(n) {
		const needs = valueKnown | fieldConjunctsKnown

		n.process(needs, mode)
		n.updateScalar()
	}
}

func (n *nodeContext) updateScalar() {
	// Set BaseValue to scalar, but only if it was not set before. Most notably,
	// errors should not be discarded.
	if n.scalar != nil && (!n.node.IsErr() || isCyclePlaceholder(n.node.BaseValue)) {
		if v, ok := n.node.BaseValue.(*Vertex); !ok || !v.IsDisjunct {
			n.setBaseValue(n.scalar)
		}
		n.signal(scalarKnown)
		n.validateScalar()
	}
}

// validateScalar runs the collected validators of a scalar value as soon as
// all its conjuncts are in, rather than once its subfields are processed, as
// [Vertex.unify] does for any value. A scalar has no subfields to wait for, and
// a node that is only read through a reference, such as a field of an inline
// struct or let, may never be processed that far, so a referrer would see the
// value but never the validation error. A dynamic vertex, such as a
// comprehension's let clause, has no path of its own and is checked by
// whatever created it, where its value is used.
func (n *nodeContext) validateScalar() {
	if len(n.checks) > 0 && !n.node.IsDynamic && allTasksFinished(n) {
		// The value may be reached from a task of another node; the error
		// belongs to this one.
		c := n.ctx
		defer c.PopArc(c.PushArc(n.node))
		n.runChecks(c)
	}
}

// runChecks runs the collected validators against the node's value, once:
// they are not run again when the value is used in a validator. Their errors
// become errors of the node. c may be a context other than the node's own when
// that context finalizes the node, as a builtin marshaling its argument does.
//
// A validator may suspend the current task: existsN resolves its references
// cooperatively and yields while a referenced peer is still being computed.
// The yield unwinds through this loop when the node is finalized from a task
// of another node. The validator that yielded and those not yet run are then
// put back, so that they run when the node is processed again. The errors of
// those that did run are kept aside until then, so that the node does not
// hold them while the others run, as it does not without a yield.
func (n *nodeContext) runChecks(c *OpContext) {
	if len(n.checks) == 0 {
		return
	}
	checks := n.checks
	n.checks = nil
	errs := n.checkErrs
	n.checkErrs = nil
	// Validators do not run on an erroneous value, such as one with a typo.
	// Adding the error of a validator given one would replace a child error
	// with a copy that no longer leads to the other child errors. A node with
	// conflicting kinds is erroneous too, even if its error is only set as its
	// value later. An incomplete value may still fail them.
	if n.kind == BottomKind {
		return
	}
	if b := n.node.Bottom(); b != nil && !b.IsIncomplete() {
		return
	}
	i := 0
	defer func() {
		if i < len(checks) {
			// Unwound by a yield: restore the checks that did not complete.
			n.checks = append(checks[i:len(checks):len(checks)], n.checks...)
			n.checkErrs = errs
			// A finalized node is not processed again.
			if n.node.status == finalized {
				n.node.status = evaluating
				n.yieldedAfterSettling = true
			}
		} else if n.checks == nil {
			// Keep the emptied buffer, unless validators were added
			// while running these.
			n.checks = reuse(checks)
		}
	}()
	for ; i < len(checks); i++ {
		// TODO(errors): make Validate return bottom and generate
		// optimized conflict message. Also track and inject IDs
		// to determine origin location.s
		errs = CombineErrors(nil, errs, c.Validate(checks[i], n.node))
	}
	n.addBottom(errs)
}

// commitErr makes the pending errors of n part of its value.
func (n *nodeContext) commitErr() {
	if err := n.getErr(); err != nil {
		n.errs = nil
		if b := n.node.Bottom(); b != nil {
			err = CombineErrors(nil, b, err)
		}
		n.setBaseValue(err)
	}
}

// failsDisjunct reports whether arc a of n holds a permanent error, which
// eliminates the disjunct n is part of whatever its other arcs hold.
func (n *nodeContext) failsDisjunct(a *Vertex) bool {
	if !n.isDisjunct || !a.faultsParent() {
		return false
	}
	b := a.Bottom()
	return b != nil && !b.IsIncomplete()
}

func (n *nodeContext) completeAllArcs(needs condition, mode runMode, checkTypos bool) bool {
	// Ensure remaining tasks (e.g., comprehensions that add arcs) run before
	// visiting arcs. Without this, arcs from comprehensions may be missing
	// when completeAllArcs iterates over them.
	n.completeNodeTasks(finalize)

	n.incDepth()
	defer n.decDepth()

	// TODO: do something more principled here.s
	if n.hasDisjunction {
		checkTypos = false
	}

	// XXX(0.7): only set success if needs complete arcs.
	success := true
	// Visit arcs recursively to validate and compute error. Use index instead
	// of range in case the Arcs grows during processing.
	for arcPos := 0; arcPos < len(n.node.Arcs); arcPos++ {
		a := n.node.Arcs[arcPos]
		// TODO: Consider skipping lets.

		if !a.unify(n.ctx, Flags{condition: needs, mode: mode, checkTypos: checkTypos}) {
			success = false
		}

		// TODO: leave the skipped arcs out of the error message, which now
		// prints them as cycle errors.
		if n.failsDisjunct(a) {
			break
		}

		// At this point we need to ensure that all notification cycles
		// for Arc a have been processed.

		if a.ArcType == ArcPending {
			// TODO: cancel tasks?
			a.updateArcType(ArcNotPresent)
			continue
		}

		// TODO: harmonize this error with "cannot combine"
		switch {
		case a.ArcType > ArcRequired, !a.Label.IsString():
		case n.kind&StructKind == 0:
			if !n.node.IsErr() && !a.IsErr() {
				n.reportFieldMismatch(Pos(a.Value()), nil, a.Label, n.node.Value())
			}
			// case !wasVoid:
			// case n.kind == TopKind:
			// 	// Theoretically it may be possible that a "void" arc references
			// 	// this top value where it really should have been a struct. One
			// 	// way to solve this is to have two passes over the arcs, where
			// 	// the first pass additionally analyzes whether comprehensions
			// 	// will yield values and "un-voids" an arc ahead of the rest.
			// 	//
			// 	// At this moment, though, I fail to see a possibility to create
			// 	// faulty CUE using this mechanism, though. At most error
			// 	// messages are a bit unintuitive. This may change once we have
			// 	// functionality to reflect on types.
			// 	if _, ok := n.node.BaseValue.(*Bottom); !ok {
			// 		n.node.BaseValue = &StructMarker{}
			// 		n.kind = StructKind
			// 	}
		}
	}

	// Do not delete in place: a caller further up the stack may be ranging
	// over the arcs, such as a for clause whose guard finalizes this node.
	notPresent := func(a *Vertex) bool { return a.ArcType == ArcNotPresent }
	if slices.ContainsFunc(n.node.Arcs, notPresent) {
		// reclaimTempBuffers does not reach a dropped arc, so reclaim it here.
		for _, a := range n.node.Arcs {
			if notPresent(a) {
				n.ctx.reclaimRecursive(a)
			}
		}
		n.node.Arcs = slices.DeleteFunc(slices.Clone(n.node.Arcs), notPresent)
		// Both indexes hold positions which are now stale.
		n.arcIndex, n.arcIndexLast = nil, nil
		n.node.arcIndex = nil
	}

	failed := false
	for _, a := range n.node.Arcs {
		if a.faultsParent() {
			// The fields after the one which fails a disjunct were skipped
			// above, so an error one of them holds must not replace its
			// error. A custom error may, as all of those are reported.
			//
			// TODO: report the custom errors of the fields which were not
			// evaluated as well.
			if err := a.Bottom(); err != nil && (!failed || err.Code == UserError) {
				n.AddChildError(err)
			}
			success = true // other arcs are irrelevant
		}
		failed = failed || n.failsDisjunct(a)
	}

	// TODO: perhaps this code can go once we have builtins for comparing to
	// bottom.
	for _, c := range n.postChecks {
		ctx := n.ctx
		// Replay the check in the cycle context of the original evaluation;
		// without it a self-referential expression is no longer recognized
		// as cyclic and re-expands without bound.
		f := ctx.pushConjunct(MakeConjunct(c.env, c.expr, c.ci))

		ok := true
		if c.verify != nil {
			// A reflection builtin committed an answer for c.expr; re-derive
			// it against the finalized state and require that it still holds.
			ok = c.verify(ctx, c.env)
		} else {
			// Complete the operand as far as it can be. Read without running
			// its tasks, a field which does not exist yet is neither a value
			// nor an error, and one which a comprehension has since added
			// may still read as an error.
			v := ctx.evalState(c.expr, Flags{
				status:    finalized,
				condition: allKnown,
				mode:      attemptOnly,
			})
			v, _ = ctx.getDefault(v)
			v = Unwrap(v)

			_, isError := v.(*Bottom)
			ok = isError == c.expectError
		}
		if !ok {
			n.node.AddErr(&Bottom{
				Src:  c.expr.Source(),
				Code: CycleError,
				Node: n.node,
				Err: ctx.NewPosf(Pos(c.expr),
					"circular dependency in evaluation of conditionals: %v changed after evaluation",
					c.expr),
			})
		}

		ctx.popConjunct(f)
	}

	// The declared parameter defaults of function literals evaluated within
	// this node are checked now that its arcs have completed, so that
	// nothing a default refers to is still in flight; see
	// [Function.scheduleDefaultCheck]. An error is placed on the vertex that
	// holds the literal, making the function value itself the error, and
	// recorded on this node like any other child error. Evaluating a default
	// may append checks for other holders, so the length is read each time.
	for i := 0; i < len(n.funcDefaultChecks); i++ {
		chk := n.funcDefaultChecks[i]
		b := chk.fn.checkDefaults(n.ctx, chk.env)
		if b == nil {
			continue
		}
		if chk.holder != nil && chk.holder != n.node {
			chk.holder.AddErr(b)
		}
		n.AddChildError(b)
	}

	// This should be called after all arcs have been processed, because
	// whether sharing is possible or not may depend on how arcs with type
	// ArcPending will resolve.
	n.finalizeSharing()

	// TODO: This seems to be necessary, but enables structural cycles.
	// Evaluator whether we still need this.
	//
	// pc := n.node.PatternConstraints
	// if pc == nil {
	// 	return success
	// }
	// for _, c := range pc.Pairs {
	// 	c.Constraint.Finalize(n.ctx)
	// }

	return success
}

func (n *nodeContext) evalArcTypes(mode runMode) {
	for _, a := range n.node.Arcs {
		if a.ArcType != ArcPending {
			continue
		}
		a.unify(n.ctx, Flags{condition: arcTypeKnown, mode: mode, checkTypos: false})
		// Ensure the arc is processed up to the desired level
		if a.ArcType == ArcPending {
			// TODO: cancel tasks?
			a.updateArcType(ArcNotPresent)
		}
	}
}

func root(v *Vertex) *Vertex {
	for v.Parent != nil {
		v = v.Parent
	}
	return v
}

func (v *Vertex) lookup(c *OpContext, pos token.Pos, f Feature, flags Flags) *Vertex {
	needs := flags.condition
	runMode := flags.mode

	v = v.DerefValue()

	if c.LogEval > 0 {
		c.Logf(c.vertex, "LOOKUP %v", f)
	}

	state := v.getState(c)
	if state != nil {
		// If the scheduler associated with this vertex was already running,
		// it means we have encountered a cycle. In that case, we allow to
		// proceed with partial data, in which case a "pending" arc will be
		// created to be completed later.

		// Propagate error if the error is from a different package. This
		// compensates for the fact that we do not fully evaluate the package.
		if state.hasErr() {
			err := state.getErr()
			if err != nil && err.Node != nil && root(err.Node) != root(v) {
				c.AddBottom(err)
			}
		}

		// A lookup counts as new structure. See the commend in Section
		// "Lookups in inline cycles" in cycle.go.
		// TODO: this seems no longer necessary and setting this will cause some
		// hangs. Investigate.
		// state.hasNonCycle = true

		v := state.node
		if v.IsDynamic || v.Label.IsLet() || v.Parent.allChildConjunctsKnown(c) {
			state.signal(allAncestorsProcessed)
		}

		// Drive the lookup target forward when its scheduler has not yet
		// started everything; the !allTasksStarted guard keeps us out of
		// nodes that are already mid-execution. Tasks completing only
		// allTasksCompleted are not forced (see
		// [scheduler.noTaskMayDeclareArcs]): a pushed-down comprehension
		// contributes only to the arcs it pre-created, so running the
		// parent tasks registered on the requested arc, as processing it
		// would, is enough. Run them here, as the arc's counters do not
		// reflect its parent tasks, so the caller may read a scalar whose
		// value is already known without processing it. A missing arc
		// that no remaining task may declare is reported as such below.
		//
		// TODO(cycle): this removes one trigger of a deeper problem. When a
		// forced task resolves a disjunction, doDisjunct leaks finalize
		// mode into vertices outside its overlay, and the freeze
		// cycle-breaker then commits permanent incomplete errors for tasks
		// blocked on a vertex that is merely in-flight on the evaluation
		// stack, not semantically cyclic. A more principled fix would
		// distinguish stack re-entrancy from value cycles in the freeze
		// path, or keep finalize scoped to the disjunct overlay.
		if !allTasksStarted(state) {
			state.process(valueKnown|fieldConjunctsKnown, attemptOnly)
			if arc := v.lookupRaw(c, f); arc != nil && arc.state != nil {
				arc.state.runReadyParentTasks(attemptOnly)
			}
			state.updateScalar()
		}
	}

	// TODO: verify lookup types.

	// Re-deref v: state.process may have caused v to share with another
	// vertex (e.g. via scheduleVertexConjuncts in a resolver task), so
	// further lookup must follow the new BaseValue.
	if v2 := v.DerefValue(); v2 != v {
		v = v2
		// TODO: might result in better error message if not set.
		state = v.getState(c)
	}

	arc := v.lookupRaw(c, f)
	// We leave further dereferencing to the caller, but we do dereference for
	// the remainder of this function to be able to check the status.
	arcReturn := arc
	if arc != nil {
		arc = arc.DerefNonRooted()
		// TODO(perf): NonRooted is the minimum, but consider doing more.
		// arc = arc.DerefValue()
	}

	// TODO: clean up this logic:
	// - signal arcTypeKnown when ArcMember or ArcNotPresent is set,
	//   similarly to scalarKnown.
	// - make it clear we want to yield if it is now known if a field exists.

	var arcState *nodeContext
	switch {
	case arc != nil:
		if arc.ArcType == ArcMember {
			return arcReturn
		}
		arcState = arc.getState(c)

	case state == nil || state.noTaskMayDeclareArcs():
		// This arc cannot exist.
		v.reportFieldIndexError(c, pos, f)
		return nil

	default:
		// If the vertex is known to be closed and does not accept the field,
		// the field can never exist. Report a hard error immediately rather
		// than creating a phantom pending arc, which would only produce an
		// incomplete error later. This handles the case of a lookup in a
		// closed struct (e.g., via the close() builtin) where the struct is
		// already known to be closed but its ancestor evaluation is still
		// pending.
		if !v.IsOpenStruct() && !v.Accept(c, f) {
			v.reportFieldIndexError(c, pos, f)
			return nil
		}
		arc = &Vertex{Parent: state.node, Label: f, ArcType: ArcPending}
		if runMode != finalize && runMode != ignore {
			if state.node == v {
				state.appendArc(arc)
			} else {
				v.Arcs = append(v.Arcs, arc)
			}
		}
		arcState = arc.getState(c) // TODO: consider using getBareState.
	}

	if arcState != nil && (!arcState.meets(needTasksDone) || !arcState.meets(arcTypeKnown)) {
		needs |= arcTypeKnown

		switch runMode {
		case ignore, attemptOnly:
			// TODO(cycle): ideally, we should be able to require that the
			// arcType be known at this point, but that does not seem to work.
			// Revisit once we have the structural cycle detection in place.

			if arc.ArcType == ArcPending {
				// In ignore mode (used for comprehension clause evaluation),
				// return an existing pending arc optimistically to avoid
				// prematurely blocking comprehension expansion. An arc
				// created above comes back as nil, without an error, so
				// that the caller retries once more is known.
				if runMode == ignore {
					return arcReturn
				}

				// In attemptOnly mode, return an existing pending arc, or nil
				// for one created above, if the container vertex still has
				// work that may produce this field:
				//
				//   - it has an active parent task (e.g., a comprehension that
				//     may dynamically add this field), OR
				//   - it has an unfinished task that may declare arcs (e.g., a
				//     builtin function whose result may include this field).
				//
				// If neither condition holds, the field can never become a
				// member, so treat it as ArcNotPresent. This ensures lookups
				// of truly absent fields produce an incomplete error rather
				// than returning _.
				if state != nil {
					if state.hasActiveParentTask() {
						c.lookupPendingParent = true
						return arcReturn
					}
					if state.mayDeclareArcs() {
						return arcReturn
					}
				}
				// Check the arc's own parent tasks (e.g.,
				// comprehensions pushed down by pushDownDeps) — they
				// may still produce this field.
				if arcState.hasActiveParentTask() {
					c.lookupPendingParent = true
					return arcReturn
				}
				arc.ArcType = ArcNotPresent
			}

		case yield:
			// Nothing else unifies an arc which is not rooted, such as one of
			// an inline struct, so the lookup would yield forever. Ask for all
			// tasks, as a pushed-down comprehension does not otherwise run.
			if arc.Rooted() || !arc.unify(c, Flags{condition: needs | allTasksCompleted, mode: attemptOnly, checkTypos: false}) {
				arcState.process(needs, yield)
			}
			// continue processing, as successful processing may still result
			// in an invalid field.

		case finalize:
			// TODO: we should try to always use finalize? Using it results in
			// errors. For now we only use it for let values. Let values are
			// not normally finalized (they may be cached) and as such might
			// not trigger the usual unblocking. Force unblocking may cause
			// some values to be remain unevaluated.

			// If this arc is pending or optional and a parent task that may
			// create or upgrade it is active, check whether the current task
			// is that parent. If not (i.e. we are a different comprehension
			// depending on a field another comprehension may produce), yield
			// and wait for the arc type to be resolved. This avoids a
			// spurious CycleError: without this, the lookup would return an
			// IncompleteError for an optional arc, causing
			// verifyNonMonotonicResult to add a postCheck expecting the field
			// to remain absent. But the field becomes present once the parent
			// task finishes, triggering the postCheck as a false cycle.
			//
			// This applies to both ArcPending and ArcOptional because:
			// - ArcPending: a comprehension may yet create this arc as a
			//   member.
			// - ArcOptional: a comprehension (in parentTasks) may upgrade the
			//   optional arc to a member arc (e.g. `if raises == _|_ { ret:
			//   a: 1 }` upgrades `ret?: {}` to a regular member).
			if arc.ArcType == ArcPending || arc.ArcType == ArcOptional {
				if arcState.hasRunningSiblingParentTask() {
					// A parent task is actively running in the current call
					// chain (triggered via processAncestors), but is not our
					// own task. Yield and wait for the arc type to be
					// determined. This prevents a spurious CycleError that
					// would otherwise be stored when arc.unify below sets
					// arc.status = evaluating while the arc's type is unknown.
					arcState.process(arcTypeKnown, yield)
					break
				}
			}

			switch {
			case needs == arcTypeKnown|fieldSetKnown:
				arc.unify(c, Flags{condition: needs, mode: finalize, checkTypos: false})
			default:
				// Now we can't finalize, at least try to get as far as we
				// can and only yield if we really have to.
				needs := needs | arcTypeKnown
				if !arc.unify(c, Flags{condition: needs, mode: attemptOnly, checkTypos: false}) {
					arcState.process(needs, attemptOnly)
				}
			}
			if arc.ArcType == ArcPending {
				// Only mark arc as not present if no parent task is still
				// running. If a parent task (e.g. a comprehension) is still
				// in progress, it may yet add this arc.
				if !arcState.hasActiveParentTask() {
					// updateArcType is the normal path, but for an arc
					// currently at ArcPending it returns early without
					// assigning because ArcNotPresent is "more restrictive"
					// than ArcPending in the enum (see updateArcType). We
					// force the transition here because no parent task is
					// going to materialize this arc.
					arc.ArcType = ArcNotPresent
				}
			}
		}
	}

	switch arc.ArcType {
	case ArcRequired:
		b := c.newFieldError(IncompleteError, v, pos, "required field missing: %s", f, false, 0)
		// TODO: yield failure
		c.AddBottom(b) // TODO: unify error mechanism.
		return arcReturn
	case ArcMember:
		// The pending arc created above is the result once it is a member.
		if arcReturn == nil {
			arcReturn = arc
		}
		return arcReturn

	case ArcOptional:
		// Technically, this failure also applies to required fields. We assume
		// however, that if a reference field that is made regular will already
		// result in an error, so that piling up another error is not strictly
		// necessary. Note that the spec allows for eliding an error if it is
		// guaranteed another error is generated elsewhere. This does not
		// properly cover the case where a reference is made directly within the
		// definition, but this is fine for the purpose it serves.
		// TODO(refRequired): revisit whether referencing required fields should
		// fail.
		b := c.newFieldError(IncompleteError, v, pos, "cannot reference optional field: %s", f, false, 0)
		c.AddBottom(b)
		// TODO: yield failure
		return nil

	case ArcNotPresent:
		v.reportFieldIndexError(c, pos, f)
		return nil

	case ArcPending:
		// The arc is still pending after finalization. If a parent task
		// (comprehension) is still active (RUNNING, WAITING) or failed
		// (e.g. due to a cycle error in a mutual comprehension
		// dependency), report as CycleError so that bottom comparisons
		// propagate the cycle rather than treating the field as absent.
		//
		// arcState may be nil here: the if block above only ran when
		// arcState was non-nil, so a finalized arc whose ArcType remained
		// ArcPending (e.g. left over from a sibling traversal) reaches this
		// point without state. With no parent tasks to inspect, fall
		// through to the generic absent-field error.
		if arcState != nil {
			for _, pt := range arcState.parentTasks {
				if pt.state == taskRUNNING || pt.state == taskWAITING || pt.state == taskFAILED {
					c.AddBottom(c.newFieldError(CycleError, v, pos, "cyclic reference to field %s", f, false, 0))
					return nil
				}
			}
		}
		v.reportFieldIndexError(c, pos, f)
		return nil
	}

	v.reportFieldIndexError(c, pos, f)
	return nil
}

// accept reports whether the given feature is allowed by the pattern
// constraints.
func (v *Vertex) accept(ctx *OpContext, f Feature) bool {
	// TODO: this is already handled by callers at the moment, but it may be
	// better design to move this here.
	// if v.LookupRaw(f) != nil {
	// 	return true, true
	// }

	v = v.DerefValue()

	pc := v.PatternConstraints
	if pc == nil {
		return false
	}

	// TODO: parhaps use matchPattern again if we have an allowed.
	if matchPattern(ctx, pc.Allowed, f) {
		return true
	}

	// TODO: fall back for now to just matching any pattern.
	for i := range pc.Pairs {
		c := &pc.Pairs[i]
		if matchPattern(ctx, c.Pattern, f) {
			return true
		}
	}

	return false
}
