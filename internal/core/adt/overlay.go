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
	"iter"
	"maps"
	"slices"
)

// This file implements a Vertex overlay. This is used by the disjunction
// algorithm to fork an existing Vertex value without modifying the original.
//
// At the moment, the forked value is a complete copy of the original.
// The copy points to the original to keep track of pointer equivalence.
// Conversely, while a copy is evaluated, the value of which it is a copy
// references the copy. Dereferencing will then take care that the copy is used
// during evaluation.
//
//   nodeContext (main)  <-
//   - deref               \
//     |                    \
//     |  nodeContext (d1)  | <-
//     \  - overlays -------/   \
//      \                        \
//       ->   nodeContext (d2)    |
//            - overlays --------/
//
// TODO: implement dereferencing
// TODO(perf): implement copy on write: instead of copying the entire tree, we
// could get by with only copying arcs to that are modified in the copy.

func newOverlayContext(ctx *OpContext) *overlayContext {
	// [overlayContext.cloneRoot] creates the vertexMap.
	return &overlayContext{ctx: ctx}
}

// An overlayContext keeps track of copied vertices, closeContexts, and tasks.
// This allows different passes to know which of each were created, without
// having to walk the entire tree.
type overlayContext struct {
	ctx *OpContext

	// root is the root of the disjunct.
	root *Vertex

	// TODO(mvdan): investigate if we can avoid vertexMap by using a field on [nodeContext].
	// Note that this is likely not trivial, as we might need a stacking behavior
	// similar to [OpContext.overlays].

	// vertexMap maps original Vertex values to their cloned counterparts.
	// This is used to update the Vertex values in Environment values.
	// The overlay for a vertex v can be obtained by looking up v.overlay.
	vertexMap vertexMap
}

// A vertexMap maps original Vertex values to their clones. Nearly all
// disjuncts clone a single vertex, possibly of a disjunct which inherited
// one entry itself: on a large project, over 90% of vertex maps were
// measured to hold two entries or fewer. So it holds its first two entries
// without allocating a map.
type vertexMap struct {
	inline [2]struct{ orig, clone *Vertex } // filled in order; unused if orig is nil
	more   map[*Vertex]*Vertex
}

func (m *vertexMap) set(orig, clone *Vertex) {
	for i := range m.inline {
		if e := &m.inline[i]; e.orig == nil || e.orig == orig {
			e.orig, e.clone = orig, clone
			return
		}
	}
	if m.more == nil {
		m.more = make(map[*Vertex]*Vertex)
	}
	m.more[orig] = clone
}

// get returns the clone of v, or nil if m has none.
func (m *vertexMap) get(v *Vertex) *Vertex {
	if v == nil {
		return nil
	}
	for i := range m.inline {
		if e := &m.inline[i]; e.orig == v {
			return e.clone
		}
	}
	if m.more == nil {
		return nil
	}
	return m.more[v]
}

// origs returns the original vertices in m.
func (m *vertexMap) origs() iter.Seq[*Vertex] {
	return func(yield func(*Vertex) bool) {
		for i := range m.inline {
			orig := m.inline[i].orig
			if orig == nil || !yield(orig) {
				return
			}
		}
		if m.more == nil {
			return
		}
		for orig := range m.more {
			if !yield(orig) {
				return
			}
		}
	}
}

// overlayFrom is used to store overlay information in the OpContext. This
// is used for dynamic resolution of vertices, which prevents data structures
// from having to be copied in the overlay.
//
// TODO(perf): right now this is only used for resolving vertices in
// comprehensions. We could also use this for resolving environments, though.
//
// NOTE: using a stack globally in OpContext is not very principled, as we
// may be evaluating nested evaluations of different disjunctions. However,
// in practice this just results in more work: as the vertices should not
// overlap, there will be no cycles.
type overlayFrame struct {
	vertexMap vertexMap
	root      *Vertex
	// taskDepth is the length of the task stack when the frame was pushed;
	// see [OpContext.rootedTaskNode].
	taskDepth int
}

func (c *OpContext) pushOverlay(v *Vertex, m vertexMap) {
	c.overlays = append(c.overlays, overlayFrame{m, v, len(c.stack)})
}

func (c *OpContext) popOverlay() {
	i := len(c.overlays) - 1
	// The map may still be referenced as the vertexMap of the cloned
	// nodeContext, so it must not be cleared or reused; only drop the
	// stack's own reference.
	c.overlays[i] = overlayFrame{}
	c.overlays = c.overlays[:i]
}

// derefRoot returns the most recent overlay clone of v, including the root
// vertex of each overlay frame. This is needed for environment vertex
// resolution, where the root vertex must be mapped to its clone during
// disjunction evaluation.
func (c *OpContext) derefRoot(v *Vertex) *Vertex {
	for i := len(c.overlays) - 1; i >= 0; i-- {
		f := &c.overlays[i]
		// Dereference transitively: when disjuncts are chained across
		// multiple disjunctions, the map contains a chain from each
		// intermediate cross product to the most recent clone, and only
		// the most recent clone is being evaluated.
		if x := f.vertexMap.get(v); x != nil {
			return f.vertexMap.deref(x)
		}
	}
	return v
}

// deref reports a replacement of v or v itself if such a replacement does not
// exists. It computes the transitive closure of the replacement graph.
// TODO(perf): it is probably sufficient to only replace one level. But we need
// to prove this to be sure. Until then, we keep the code as is.
//
// This function does a simple cycle check. As every overlayContext adds only
// new Vertex nodes and only entries from old to new nodes are created, this
// should never happen. But just in case we will panic instead of hang in such
// situations.
func (m *vertexMap) deref(v *Vertex) *Vertex {
	for i := 0; ; i++ {
		x := m.get(v)
		if x == nil {
			break
		}
		v = x

		if i > len(m.more)+len(m.inline) {
			panic("cycle detected in vertexMap")
		}
	}
	return v
}

// cloneRoot clones the Vertex in which disjunctions are defined to allow
// inserting selected disjuncts into a new Vertex.
func (ctx *overlayContext) cloneRoot(root *nodeContext) *nodeContext {
	// The map must be new to each overlayContext, as it is stored on the
	// clone below, where it seeds the vertexMap of any later disjunct that
	// uses the clone as its basis. Cloning is much cheaper than inserting
	// each entry into a new map.
	ctx.vertexMap = root.vertexMap
	ctx.vertexMap.more = maps.Clone(ctx.vertexMap.more)

	// Clone all vertices that need to be cloned to support the overlay.
	v := ctx.cloneVertex(root.node)
	v.IsDisjunct = true
	v.state.vertexMap = ctx.vertexMap
	ctx.root = v

	for v := range ctx.vertexMap.origs() {
		v = v.overlay
		if v == nil {
			// Skip vertices copied from root.vertexMap that weren't cloned.
			continue
		}

		n := v.state
		if n == nil {
			continue
		}

		for _, t := range n.tasks {
			t.node = ctx.vertexMap.deref(t.node.node).state

			if t.blockedOn != nil {
				before := t.blockedOn.node.node
				after := ctx.vertexMap.deref(before)
				// Tasks that are blocked on nodes outside the current scope
				// of the disjunction should should be added to blocking queues.
				if before == after {
					continue
				}
				after.state.scheduler.addBlocking(t)
			}
		}
	}

	return v.state
}

// unlinkOverlay unlinks helper pointers. This should be done after the
// evaluation of a disjunct is complete. Keeping the linked pointers around
// will allow for dereferencing a vertex to its overlay, which, in turn,
// allows a disjunct to refer to parents vertices of the disjunct that
// recurse into the disjunct.
//
// TODO(perf): consider using generation counters.
func (ctx *overlayContext) unlinkOverlay() {
	for orig := range ctx.vertexMap.origs() {
		if orig.overlay != nil {
			orig.overlay = nil
		}
	}
}

// cloneVertex copies the contents of x into a new Vertex.
//
// It copies all Arcs, Conjuncts, and Structs, recursively.
//
// TODO(perf): it would probably be faster to copy vertices on demand. But this
// is more complicated and it would be worth measuring how much of a performance
// benefit this gives. More importantly, we should first implement the filter
// to eliminate disjunctions pre-copy based on discriminator fields and what
// have you. This is not unlikely to eliminate
func (ctx *overlayContext) cloneVertex(x *Vertex) *Vertex {
	if x.overlay != nil {
		return x.overlay
	}

	// TODO(mem-mgmt): use free list for Vertex allocation.
	v := &Vertex{}
	*v = *x
	ctx.vertexMap.set(x, v)
	x.overlay = v

	v.Conjuncts = slices.Clip(v.Conjuncts)
	v.arcIndex = nil // v gets its own arcs below

	// A list marker is updated in place as conjuncts are added; see
	// [nodeContext.updateListType]. A clone needs its own, or a disjunct
	// that closes the list closes it for the other disjuncts as well.
	if m, ok := v.BaseValue.(*ListMarker); ok {
		c := *m
		v.BaseValue = &c
	}

	if a := x.Arcs; len(a) > 0 {
		// TODO(perf): reuse buffer.
		v.Arcs = make([]*Vertex, len(a))
		for i, arc := range a {
			// TODO(perf): reuse when finalized.
			arc := ctx.cloneVertex(arc)
			v.Arcs[i] = arc
			arc.Parent = v
		}
	} else if cap(x.Arcs) > 0 {
		// If the original slice has any capacity, don't share it.
		v.Arcs = nil
	}

	v.Structs = slices.Clone(v.Structs)

	if pc := v.PatternConstraints; pc != nil {
		npc := &Constraints{Allowed: pc.Allowed}
		v.PatternConstraints = npc

		npc.Pairs = make([]PatternConstraint, len(pc.Pairs))
		for i := range pc.Pairs {
			p := &pc.Pairs[i]
			npc.Pairs[i] = PatternConstraint{
				Pattern:    p.Pattern,
				Constraint: ctx.cloneVertex(p.Constraint),
			}
		}
	}

	if v.state != nil {
		v.state = ctx.cloneNodeContext(x.state)
		v.state.node = v

		ctx.cloneScheduler(v.state, x.state)
	}

	return v
}

func (ctx *overlayContext) cloneNodeContext(n *nodeContext) *nodeContext {
	n.node.getState(ctx.ctx) // ensure state is initialized.

	d := n.ctx.newNodeContext(n.node)
	d.underlying = n.underlying
	d.isDisjunct = true

	if n.underlying == nil {
		panic("unexpected nil underlying")
	}

	d.ctx = n.ctx
	d.node = n.node

	// The clone copies the BaseValue pointing to n.disjunct, and either node
	// may outlive the other, so neither may reclaim that disjunct.
	n.disjunct = nil

	// This includes yieldedAfterSettling and checkErrs: the clone also gets
	// the settled arcs and the validators left to run, which go with them.
	d.nodeContextState = n.nodeContextState

	d.arcMap = append(d.arcMap, n.arcMap...)
	d.checks = append(d.checks, n.checks...)
	d.shared = append(d.shared, n.shared...)

	d.reqDefIDs = append(d.reqDefIDs, n.reqDefIDs...)
	d.replaceIDs = append(d.replaceIDs, n.replaceIDs...)
	d.flatReplaceIDs = append(d.flatReplaceIDs, n.flatReplaceIDs...)
	d.minFlatReplaceIDTo = n.minFlatReplaceIDTo
	d.containsDefIDCache = n.containsDefIDCache
	d.conjunctInfo = append(d.conjunctInfo, n.conjunctInfo...)

	// TODO: do we need to add cyclicConjuncts? Typically, cyclicConjuncts
	// gets cleared at the end of a unify call. There are cases, however, where
	// this is possible. We should decide whether cyclicConjuncts should be
	// forced to be processed in the parent node, or that we allow it to be
	// copied to the disjunction. By taking no action here, we assume it is
	// processed in the parent node. Investigate whether this always will lead
	// to correct results.
	// d.cyclicConjuncts = append(d.cyclicConjuncts, n.cyclicConjuncts...)

	// Do not clone cc in disjunctions, as it is identified by underlying.
	// We only need to clone the cc in disjunctCCs.
	d.disjunctions = append(d.disjunctions, n.disjunctions...)

	return d
}

func (ctx *overlayContext) cloneScheduler(dst, src *nodeContext) {
	ss := &src.scheduler
	ds := &dst.scheduler

	ds.running = ss.running
	ds.completed = ss.completed
	ds.needs = ss.needs
	ds.provided = ss.provided
	ds.counters = ss.counters
	// deferred is not carried over: a disjunct scheduling one more
	// [handleDeferred] task for a node costs less than copying the map.

	ss.blocking = ss.blocking[:0]

	for _, t := range ss.tasks {
		switch t.state {
		case taskWAITING:
			t.defunct = true
			t := ctx.cloneTask(t, ds, ss)
			ds.tasks = append(ds.tasks, t)
			// We add this task to ds.blocking and ctx.ctx.blocking in
			// cloneRoot, after its node references have been rewritten.

		case taskREADY:
			t.defunct = true
			t := ctx.cloneTask(t, ds, ss)
			ds.tasks = append(ds.tasks, t)

		case taskRUNNING:
			if t.run == handleDisjunctions {
				continue
			}

			t.defunct = true
			t := ctx.cloneTask(t, ds, ss)
			ds.requeue(t)
			ds.tasks = append(ds.tasks, t)
		}
	}
}

func (ctx *overlayContext) cloneTask(t *task, dst, src *scheduler) *task {
	if t.node != src.node {
		panic("misaligned node")
	}

	id := t.id

	d := ctx.ctx.newTask()
	d.run = t.run
	d.state = t.state
	d.completes = t.completes
	d.blockCondition = t.blockCondition
	d.blockedOn = t.blockedOn // will be rewritten later
	d.env = t.env
	d.x = t.x
	d.id = id
	d.node = dst.node

	return d
}
