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

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
)

var (
	handleExpr              *runner
	handleResolver          *runner
	handleDynamic           *runner
	handlePatternConstraint *runner
	handleComprehension     *runner
	handleListLit           *runner
	handleListVertex        *runner
	handleDisjunctions      *runner
	handleDeferred          *runner
)

// Use init to avoid a (spurious?) cyclic dependency in Go.
func init() {
	handleExpr = &runner{
		name:      "Expr",
		f:         processExpr,
		completes: genericConjunct,
	}
	handleResolver = &runner{
		name:      "Resolver",
		f:         processResolver,
		completes: genericConjunct,
	}
	handleDynamic = &runner{
		name:      "Dynamic",
		f:         processDynamic,
		completes: fieldConjunct,
	}
	handlePatternConstraint = &runner{
		name:      "PatternConstraint",
		f:         processPatternConstraint,
		completes: fieldConjunct,
	}
	handleComprehension = &runner{
		name:      "Comprehension",
		f:         processComprehension,
		completes: fieldConjunct,
	}
	handleListLit = &runner{
		name:      "ListLit",
		f:         processListLit,
		completes: fieldConjunct,
	}
	handleListVertex = &runner{
		name:      "ListVertex",
		f:         processListVertex,
		completes: fieldConjunct,
	}
	handleDisjunctions = &runner{
		name:      "Disjunctions",
		f:         processDisjunctions,
		completes: genericDisjunction,
		priority:  1,
	}
	// handleDeferred completes an internal node whose value a task of this
	// node read before all of its conjuncts were processed, see
	// [OpContext.evalStateCI]. It runs after the other tasks, once this
	// node's own value is known.
	handleDeferred = &runner{
		name:      "Deferred",
		f:         processDeferred,
		completes: allTasksCompleted,
		priority:  2,
	}
}

// This file contains task runners; see [runner] for their signature.

func processExpr(ctx *OpContext, t *task, mode runMode) *Bottom {
	x := t.x.(Expr)

	state := Flags{
		condition: concreteKnown,
		mode:      mode,
	}
	v, ci := ctx.evalStateCI(x, state)
	if ci.CycleType == IsCyclic && t.node.node.IsPatternConstraint {
		// This is an optional cycle that we will ignore.
		return nil
	}
	ci = t.updateCI(ci)
	t.node.insertValueConjunct(t.env, v, ci)
	return nil
}

func processResolver(ctx *OpContext, t *task, mode runMode) *Bottom {
	r := t.x.(Resolver)

	// TODO(perf): if we are resolving a value where we know a scalar value can
	// be conclusive, we could avoid triggering evaluating disjunctions. This
	// would be a pretty significant rework, though.

	// Resolving may recursively run tasks on other nodes, including nested
	// processResolver calls; save and restore the flag so that they do not
	// clobber ours.
	savedPendingParent := ctx.lookupPendingParent
	ctx.lookupPendingParent = false
	arc := r.resolve(ctx, Flags{
		condition: fieldSetKnown,
		mode:      mode,
	})
	pendingParent := ctx.lookupPendingParent
	ctx.lookupPendingParent = savedPendingParent
	// TODO: ensure that resolve always returns one of these two.
	if arc == nil || arc == emptyNode {
		// TODO: yield instead?
		if arc == nil && mode == attemptOnly && !ctx.HasErr() &&
			pendingParent {
			// A parent task, such as a comprehension this task ran ahead
			// of, may still produce the field. Retry later rather than
			// silently dropping this conjunct.
			t.retry = true
		}
		return nil
	}
	ci := ctx.ci
	// A reference naming a definition, or resolving to one, closes the node,
	// even when the definition, or a field inside it, shares a vertex through
	// an opened reference. So does a reference reaching such a field from
	// outside the definition, as d.s for #D: s: #B... and d: #D: the
	// definition re-closes the field it opened, as in scheduleVertexConjuncts.
	// arc is checked before following its own sharing, as a regular field
	// sharing an opened definition stays open.
	x := t.x.(Expr)
	opened := t.id.Opened ||
		(!arc.Label.IsDef() && !namesDefinition(x, t.id) && arc.sharesOpened() &&
			!crossesDefinition(ctx, t.env, x, arc))
	if opened {
		ci.Opened = true
	} else if arc.sharesClosed() {
		// Sharing resolves arc past a vertex which shares it through a
		// reference to a definition, which must still close the node, as
		// it does without sharing.
		ci.TopDef = true
	}
	if t.id.ConjunctOpened {
		ci.ConjunctOpened = true
	}

	arc = arc.DerefNonDisjunct()

	if ctx.LogEval > 0 {
		ctx.Logf(t.node.node, "RESOLVED %v to %v %v", r, arc.Label, fmt.Sprintf("%p", arc))
	}

	// A reference that points to itself indicates equality. In that case
	// we are done computing and we can return the arc as is.
	ci, skip := t.node.detectCycle(arc, t.env, r, ci)
	if skip {
		// Key by arc, the vertex addResolver stores for scheduled references.
		t.node.linkCyclicResolver(arc, ci)
		// Either we have a structure cycle or we are unifying with another
		// conjunct. In either case, we are no longer structure sharing here.
		t.node.unshare()
		return nil
	}

	if t.defunct {
		return nil
	}

	// TODO: consider moving this to within if arc.nonRooted below.
	if b, ok := arc.DerefDisjunct().BaseValue.(*Bottom); ok && b.Code == StructuralCycleError {
		// TODO: ensure better positioning information.
		ctx.AddBottom(b)
		return nil
	}

	c := MakeConjunct(t.env, t.x, ci)
	t.node.scheduleVertexConjuncts(c, arc, ci)
	return nil
}

func processDynamic(ctx *OpContext, t *task, mode runMode) *Bottom {
	n := t.node

	field := t.x.(*DynamicField)

	v := ctx.value(field.Key, Flags{
		condition: scalarValue,
		mode:      mode,
	})
	if v == nil {
		return nil
	}

	// A key that resolves to a vertex that is still being evaluated has no
	// settled value yet: an embedded scalar may still change its kind.
	// Report an incomplete error rather than failing on the partial value.
	//
	// This check does not hold for ctx.value callers in general: most
	// tolerate a partial value or report their own incomplete errors, and
	// only this caller makes a permanent decision based on the value's kind.
	if vx, ok := v.(*Vertex); ok && vx.Status() == evaluating {
		n.addBottom(&Bottom{
			Code: IncompleteError,
			Node: n.node,
			Err: ctx.NewPosf(Pos(field.Key),
				"key value of dynamic field not yet known"),
		})
		return nil
	}

	// Like Interpolation.evaluate, report a key which failed to evaluate as a
	// single error at the key's position, rather than wrapped below.
	if b, ok := v.(*Bottom); ok {
		if b != ctx.errs {
			ctx.AddBottom(b)
		}
		err := ctx.Err()
		n.addBottom(&Bottom{
			Code: err.Code,
			Node: n.node,
			Err:  errors.Wrapf(err.Err, Pos(field.Key), "invalid dynamic field key"),
		})
		return nil
	}

	if v.Concreteness() != Concrete {
		n.addBottom(&Bottom{
			Code: IncompleteError,
			Node: n.node,
			Err: ctx.NewPosf(Pos(field.Key),
				"key value of dynamic field must be concrete, found %v", v),
		})
		return nil
	}

	f := ctx.Label(field.Key, v)
	if f == InvalidLabel {
		// ctx.Label has reported an error; do not insert an arc for it.
		return nil
	}
	// TODO: remove this restriction.
	if f.IsInt() {
		n.addErr(ctx.NewPosf(Pos(field.Key), "integer fields not supported"))
		return nil
	}

	// Do not update the CloseInfo, as we are passing the field value
	// unevaluated.
	ci := t.id

	// TODO: consider using a different mechanism where we do not have to
	// copy the environment every time. If we do not have an alternative,
	// we could use the same technique in pattern constraints to at least
	// not have to copy it in most cases.
	env := t.env
	if x := field.Src; x != nil && x.Alias != nil && x.Alias.Label != nil {
		e := *(t.env)
		if f.Index() < MaxIndex {
			e.DynamicLabel = f
		}
		env = &e
	}

	c := MakeConjunct(env, field, ci)
	n.insertArc(f, field.ArcType, c, ci, true)
	return nil
}

func processPatternConstraint(ctx *OpContext, t *task, mode runMode) *Bottom {
	n := t.node

	field := t.x.(*BulkOptionalField)

	// Note that the result may be a disjunction. Be sure to not take the
	// default value as we want to retain the options of the disjunction.
	v := ctx.evalState(field.Filter, Flags{
		condition: scalarValue,
		mode:      yield,
	})
	if v == nil {
		return nil
	}
	// evalState leaves the error of a unification such as s.foo & =~"a" in
	// the vertex it returns. Report it at this struct and use it as the pattern.
	var err *Bottom
	if x, ok := v.(*Vertex); ok {
		if b := x.Bottom(); b != nil {
			err = &Bottom{
				Code: b.Code,
				Node: n.node,
				Err:  errors.Wrap(ctx.NewPosf(Pos(field.Filter), "invalid pattern label"), b.Err),
			}
			v = err
		}
	}

	// Do not update the CloseInfo, as we are passing the constraint value
	// unevaluated.
	ci := t.id

	n.insertPattern(v, MakeConjunct(t.env, t.x, ci))
	return err
}

func processComprehension(ctx *OpContext, t *task, mode runMode) *Bottom {
	n := t.node

	c := t.x.(*Comprehension)

	return n.processComprehension(c, t.env, t.id)
}

func processDisjunctions(c *OpContext, t *task, mode runMode) *Bottom {
	n := t.node
	return n.processDisjunctions()
}

func processListLit(c *OpContext, t *task, mode runMode) *Bottom {
	n := t.node

	l := t.x.(*ListLit)

	n.updateCyclicStatus(t.id)

	var ellipsis Node
	closedByBottom := false

	id := c.subField(t.id)

	index := int64(0)
	hasComprehension := false

	// List literals with static elements are common;
	// grow the capacity ahead of time to make space for their arcs.
	// Further list literals mostly repeat indices that already have arcs,
	// so leave growing for those to append.
	if len(n.node.Arcs) == 0 {
		n.node.Arcs = slices.Grow(n.node.Arcs, len(l.Elems))
	}

	for j, elem := range l.Elems {
		// TODO: Terminate early in case of runaway comprehension.

		switch x := elem.(type) {
		case *Comprehension:
			// The closure captures its own copy of index, which escapes,
			// so that lists without comprehensions do not allocate one.
			//
			// TODO(perf): looping over the environments which yield returns
			// for a nil callback would need no closure at all, but would
			// insert the elements once the comprehension is done, and its
			// later iterations may refer to the elements of earlier ones.
			next := index
			_, err := c.yield(nil, t.env, x, Flags{status: partial, mode: mode}, func(e *Environment) {
				label, err := MakeLabel(x.Source(), next, IntLabel)
				n.addErr(err)
				next++
				// id.setOptional(t.node)
				c := MakeConjunct(e, x.Value, id)
				n.insertArc(label, ArcMember, c, id, true)
			})
			hasComprehension = true
			if err != nil {
				n.addBottom(err)
				return nil
			}
			// If comprehension yielded zero values and has an else clause,
			// insert the else clause's struct contents as list elements.
			if next == index && x.Fallback != nil {
				label, err := MakeLabel(x.Source(), next, IntLabel)
				n.addErr(err)
				next++
				conj := MakeConjunct(t.env, x.Fallback, id)
				n.insertArc(label, ArcMember, conj, id, true)
			}
			index = next

		case *Ellipsis:
			// TODO(openlist): this will work once we have the same closedness
			// semantics for lists as for structs.
			// t.id.cc.isTotal = true
			if j != len(l.Elems)-1 {
				n.addErr(c.Newf("ellipsis must be last element in list"))
				return nil
			}

			// A trailing ..._|_ closes the literal: it limits the length of
			// the list, as a list literal without an ellipsis does, rather
			// than adding a pattern that further elements fail.
			if _, ok := x.Value.(*Bottom); ok {
				closedByBottom = true
				continue
			}

			elem := x.Value
			if elem == nil {
				elem = &Top{}
			}

			id := id
			id.setOptional(t.node)

			c := MakeConjunct(t.env, elem, id)
			pat := &BoundValue{
				Op:    GreaterEqualOp,
				Value: n.ctx.NewInt64(index, x),
			}
			n.insertPattern(pat, c)
			ellipsis = x

		default:
			label, err := MakeLabel(x.Source(), index, IntLabel)
			n.addErr(err)
			index++
			c := MakeConjunct(t.env, x, id)
			n.insertArc(label, ArcMember, c, id, true)
		}
	}

	// Under the OpenLists experiment, a list literal limits the length of the
	// list only if it ends in ..._|_: a list in a definition, or one closed by
	// close, is closed by the same check that closes structs, applied to its
	// integer labels.
	isClosed := closedByBottom || (l.Src != nil && l.Src.Hash.IsValid()) ||
		(ellipsis == nil && !n.openListsEnabled(l))

	switch max := int(n.maxListLen); {
	case int(index) < max:
		if isClosed {
			n.invalidListLength(int(index), max, l, n.maxNode)
			return nil
		}

	case int(index) > max:
		// This list is longer than an earlier one. If that earlier list
		// was closed, the lengths are incompatible. Note that index
		// reflects the fully expanded length, including any comprehensions,
		// so the reported lengths are accurate.
		if n.listIsClosed {
			n.invalidListLength(max, int(index), n.maxNode, l)
			return nil
		}
		n.maxListLen = int32(index)
		n.maxNode = l
		n.listIsClosed = isClosed

	case isClosed && !n.listIsClosed,
		(isClosed == n.listIsClosed) && !hasComprehension:
		n.maxListLen = int32(index)
		n.maxNode = l
		n.listIsClosed = isClosed
	}

	n.updateListType(l, id, isClosed, ellipsis)
	return nil
}

func processListVertex(c *OpContext, t *task, mode runMode) *Bottom {
	n := t.node

	l := t.x.(*Vertex)

	elems := slices.Collect(l.Elems())
	// A list value carries the openness of the expression that created it
	// (see [ListMarkerAt]). Only a list created closed, outside the OpenLists
	// experiment, limits the length here; other closing, as by close, is
	// checked like that of a struct.
	m, _ := l.BaseValue.(*ListMarker)
	isClosed := m != nil && !m.IsOpen

	// TODO: Share with code above.
	switch max := int(n.maxListLen); {
	case len(elems) < max:
		if isClosed {
			n.invalidListLength(len(elems), max, l, n.maxNode)
			return nil
		}

	case len(elems) > max:
		if n.listIsClosed {
			n.invalidListLength(max, len(elems), n.maxNode, l)
			return nil
		}
		n.listIsClosed = isClosed
		n.maxListLen = int32(len(elems))
		n.maxNode = l

	case isClosed:
		n.listIsClosed = true
		n.maxNode = l
	}

	for _, a := range elems {
		if a.Conjuncts == nil {
			c := MakeRootConjunct(nil, a)
			n.insertArc(a.Label, ArcMember, c, CloseInfo{}, true)
			continue
		}
		for _, c := range a.Conjuncts {
			n.insertArc(a.Label, ArcMember, c, t.id, true)
		}
	}

	n.updateListType(l, t.id, isClosed, nil)

	if lm, ok := l.BaseValue.(*ListMarker); ok && lm.IsOpen && !lm.NoEllipsis {
		if m, ok := n.node.BaseValue.(*ListMarker); ok {
			m.NoEllipsis = false
		}
	}
	return nil
}

// openListsEnabled reports whether the OpenLists experiment applies to the
// list literal l: according to the file that contains it or, for a literal
// without a source, the file of the expression that created it.
func (n *nodeContext) openListsEnabled(l *ListLit) bool {
	return l.OpenData || Pos(l).Experiment().OpenLists
}

func (n *nodeContext) updateListType(list Expr, id CloseInfo, isClosed bool, ellipsis Node) {
	if n.kind == 0 {
		return
	}
	m, ok := n.node.BaseValue.(*ListMarker)
	if !ok {
		// A node that shares another vertex cannot also hold a list of its
		// own, as it does for close applied to a list. Stop sharing first.
		if n.isShared {
			n.unshare()
		}
		m = &ListMarker{
			IsOpen:     true,
			NoEllipsis: true,
		}
		n.setBaseValue(m)
	}
	m.IsOpen = m.IsOpen && !isClosed

	if ellipsis != nil {
		m.NoEllipsis = false
		if src, _ := ellipsis.Source().(ast.Expr); src != nil {
			if m.Src == nil {
				m.Src = src
			} else {
				m.Src = ast.NewBinExpr(token.AND, m.Src, src)
			}
		}
	}

	if n.kind != ListKind {
		n.updateNodeType(ListKind, list, id)
	}
}

// processDeferred completes the internal node a task of this node read, see
// [handleDeferred], and takes over its error.
func processDeferred(ctx *OpContext, t *task, mode runMode) *Bottom {
	n := t.node
	// An erroneous node, such as a disjunct whose own value conflicts, gains
	// nothing from the error. The deferred node is not cloned per disjunct
	// as the referrer's arcs are, so a validator in it that refers to this
	// node would fail against the conflicting value and stick to the other
	// disjuncts too. The cycle placeholder set while this node evaluates is
	// not an error.
	if n.errs != nil || n.node.IsErr() && !isCyclePlaceholder(n.node.BaseValue) {
		return nil
	}
	v := t.x.(*Vertex)
	// A vertex whose state was dropped before it was finalized, as by the
	// close builtin, must not get a new one: that would schedule its
	// conjuncts again.
	if v.state != nil {
		v.CompleteArcsShallow(ctx)
	}
	if b := v.Bottom(); b != nil {
		ctx.AddBottom(b)
	}
	return nil
}
