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
	"math/bits"
	"slices"
	"sort"
	"unsafe"
)

// The CUE scheduler schedules tasks for evaluation.
//
// A task is a computation unit associated with a single node. Each task may
// depend on knowing certain properties of one or more fields, namely:
//
//  - whether the field exists
//  - the scalar value of a field, if any
//  - the set of all conjuncts
//  - the set of all sub fields
//  - the recursively evaluated value
//
// Each task, in turn, may mark itself as providing knowledge about one or more
// of these properties. If it is not known upfront whether a task may contribute
// to a certain property, it must mark itself as (potentially) contributing to
// this property.
//
//
// DEPENDENCY GRAPH
//
// A task may depend on zero or more fields, including the field for which it
// is defined. The graph of all dependencies is defined as follows:
//
// - Each task and each <field, property> pair is a node in the graph.
// - A task T for field F that (possibly) computes property P for F is
//   represented by an edge from <F, P> to T.
// - A task T for field F that depends on property P of field G is represented
//   by an edge from <G, P> to T.
//
// It is an evaluation cycle for a task T if there is a path from any task T to
// itself in the dependency graph. Processing will stop in the event of such a
// cycle. In such case, the scheduler will commence an unblocking mechanism.
//
// As a general rule, once a node is detected to be blocking, it may no longer
// become more specific. In other words, it is "frozen".
// The unblocking consists of two phases: the scheduler will first freeze and
// unblock all blocked nodes for the properties marked as autoUnblock-ing in
// taskContext. Subsequently all tasks that are unblocked by this will run.
// In the next phase all remaining tasks are unblocked.
// See taskContext.autoUnblock for more information.
//
// Note that some tasks, like references, may depend on other fields without
// requiring a certain property. These do not count as dependencies.

// A taskContext manages the task memory and task stack.
// It is typically associated with an OpContext.
type taskContext struct {
	// stack tracks the current execution of tasks. This is a stack as tasks
	// may trigger the evaluation of other tasks to complete.
	stack []*task

	// blocking lists all tasks that were blocked during a round of evaluation.
	// Evaluation finalizes one node at a time, which includes the evaluation
	// of all nodes necessary to evaluate that node. Any task that is blocked
	// during such a round of evaluation is recorded here. Any mutual cycles
	// will result in unresolved tasks. At the end of such a round, computation
	// can be frozen and the tasks unblocked. Each finalize detaches this
	// queue and owns that batch; see [scheduler.unblockTasks].
	blocking []taskBlock

	// blockID identifies each registration in blocking, including repeated waits
	// by the same task and waits by tasks recycled from taskPool.
	blockID uint64

	// taskPool is a pool of tasks that can be reused to avoid allocations.
	taskPool []*task

	// counterMask marks which conditions use counters. Other conditions are
	// handled by signals only.
	counterMask condition

	// autoUnblock marks the flags that get unblocked automatically when there
	// is a deadlock between nodes. These are properties that may become
	// meaningful once it is known that a value may not become more specific.
	// An example of this is the property "scalar". If something is not a scalar
	// yet, and it is known that the value may never become more specific, it is
	// known that this value will never become a scalar, thus effectively
	// making it known.
	autoUnblock condition

	// This is called upon completion of states, allowing other states to be
	// updated atomically.
	complete func(s *scheduler) condition
}

func (p *taskContext) current() *task {
	if len(p.stack) == 0 {
		return nil
	}
	return p.stack[len(p.stack)-1]
}

// rootedTaskNode returns the node of the innermost running task that is not
// internal, or that of the current task when every running task is. Nothing
// finalizes an internal node, so work deferred from its tasks is recorded on
// the rooted node whose evaluation reached it. The exception is a field of a
// let's copy, which runs with no rooted task when the referrer shares it: it
// records the work on itself, and the referrer finalizes it.
//
// Within a disjunct only the tasks it started count, which may be none: work
// recorded on the node being split would apply to every later disjunct.
func (c *OpContext) rootedTaskNode() *nodeContext {
	stack := c.stack
	if n := len(c.overlays); n > 0 {
		stack = stack[c.overlays[n-1].taskDepth:]
	}
	for _, t := range slices.Backward(stack) {
		if !t.node.node.Internal() {
			return t.node
		}
	}
	if len(stack) > 0 {
		return stack[len(stack)-1].node
	}
	return nil
}

// scheduleDeferred schedules a [handleDeferred] task for arc, unless n has
// one pending already: a comprehension may read the same node on each
// iteration.
func (n *nodeContext) scheduleDeferred(arc *Vertex) {
	if t := n.deferred[arc]; t != nil && t.state == taskREADY && !t.defunct {
		return
	}
	if n.deferred == nil {
		n.deferred = make(map[*Vertex]*task)
	}
	n.deferred[arc] = n.scheduleTask(handleDeferred, nil, arc, CloseInfo{})
}

func (p *taskContext) pushTask(t *task) {
	p.stack = append(p.stack, t)
}

func (p *taskContext) popTask() {
	p.stack = p.stack[:len(p.stack)-1]
}

// taskChunkSize is the number of tasks allocated at once when the pool is empty:
// as many as fit in 4KiB, which is a size class, so that no space is wasted.
const taskChunkSize = 4096 / int(unsafe.Sizeof(task{}))

func (p *taskContext) newTask() *task {
	if n := len(p.taskPool); n > 0 {
		t := p.taskPool[n-1]
		p.taskPool = p.taskPool[:n-1]
		// Clear task fields to avoid retaining references from previous use.
		// We clear here (not in freeTask) because tasks can be in multiple queues
		// simultaneously and may still be accessed after being "freed" from one queue.
		*t = task{}
		return t
	}
	// Allocate a chunk of tasks at once to reduce GC overhead
	// from many small heap allocations.
	chunk := make([]task, taskChunkSize)
	for i := 1; i < taskChunkSize; i++ {
		p.taskPool = append(p.taskPool, &chunk[i])
	}
	return &chunk[0]
}

func (p *taskContext) freeTask(t *task) {
	// Invalidate any entries still held by an enclosing finalize.
	t.blockID = 0
	// Add task to pool without clearing. Task will be cleared when reused.
	p.taskPool = append(p.taskPool, t)
}

type taskState uint8

// See the stringer directive in doc.go for the generated String method.

const (
	taskREADY taskState = iota // READY

	// processing conjunct(s)
	taskRUNNING // RUNNING
	// task is blocked on a property of an arc to hold
	taskWAITING   // WAITING
	taskSUCCESS   // SUCCESS
	taskFAILED    // FAILED
	taskCANCELLED // CANCELLED
)

// runMode indicates how to proceed after a condition could not be met.
type runMode uint8

// See the stringer directive in doc.go for the generated String method.

const (
	// ignore indicates that evaluation should not do any processing.
	ignore runMode = 1 + iota

	// attemptOnly indicates that execution should continue even if the
	// condition is not met.
	attemptOnly

	// yield means that execution should be yielded if the condition is not met.
	// That is, the task is marked as a dependency and control is returned to
	// the runloop. The task will resume once the dependency is met.
	yield

	// finalize means that uncompleted tasks should be turned into errors to
	// complete the evaluation of a Vertex.
	finalize
)

// condition is a bit mask of states that a task may depend on.
//
// There are generally two types of states: states that are met if all tasks
// that contribute to that state are completed (counter states), and states that
// are met if some global set of conditions are met.
type condition uint16

const (
	// allKnown indicates that all possible states are completed.
	allKnown condition = 0x7fff

	// neverKnown is a special condition that is never met. It can be used to
	// mark a task as impossible to complete.
	neverKnown condition = 0x8000
)

func (c condition) meets(x condition) bool {
	return c&x == x
}

const numCompletionStates = 10

// A scheduler represents the set of outstanding tasks for a node.
type scheduler struct {
	// ctx is the OpContext which created the nodeContext and never changes,
	// as each OpContext recycles its own. Comparing it tells apart a
	// nodeContext of another OpContext, such as a stale one.
	ctx  *OpContext
	node *nodeContext

	// running is set once process has started handling conjuncts.
	running bool

	// completed is bit set of completed states.
	completed condition

	// provided specifies all the states that are provided by tasks added
	// to this scheduler.
	provided condition // TODO: rename to "provides"?

	// frozen indicates all states that are frozen. These bits should be checked
	// before making a node more specific.
	// TODO: do we need a separate field for this, or can we use completed?
	frozen condition

	// startedPrefix counts the leading tasks known not to be READY.
	startedPrefix int32

	// frozenBy is the node that referenced this node's field set, freezing
	// it. It is used to point at the source of the freeze in errors about
	// fields added after the fact.
	frozenBy Node

	// counters keeps track of the number of uncompleted tasks that are
	// outstanding for each of the possible conditions. A state is
	// considered completed if the corresponding counter reaches zero.
	counters [numCompletionStates]int32

	// tasks lists all tasks that were scheduled for this scheduler.
	// The list only contains tasks that are associated with this node.
	// TODO: rename to queue and taskPos to nextQueueIndex.
	tasks []*task

	// deferred holds the latest [handleDeferred] task scheduled for each
	// node, sparing a scan of tasks; see [nodeContext.scheduleDeferred].
	deferred map[*Vertex]*task

	// parentTasks are tasks that originate on a parent node but contribute
	// fields to this node (e.g. a pushed-down comprehension on the parent
	// whose body materializes arcs here). They must complete before this
	// scheduler's own tasks can rely on the parent having finished adding
	// fields to this node.
	parentTasks []*task

	// blocking is a list of tasks that are blocked on the completion of
	// the indicated conditions. This can hold tasks from other nodes or tasks
	// originating from this node itself.
	//
	// Entries are never removed, so a task may have been unblocked since, or
	// freed and recycled for a wait on another scheduler. Readers must check
	// that a task is still blocked on this scheduler.
	blocking []*task
}

func (s *scheduler) clear() {
	// Any tasks blocked on this scheduler are unblocked once the scheduler is cleared.
	// Otherwise they might signal a cleared scheduler, which can panic.
	//
	// TODO(mvdan,mpvl): In principle, all blocks should have been removed when a scheduler
	// is cleared. Perhaps this can happen when the scheduler is stopped prematurely.
	// For now, this solution seems to work OK.
	for _, t := range s.blocking {
		if t.blockedOn != s {
			// The task already ran, or was freed and recycled for a wait
			// on another scheduler. Either way the wait is not ours.
			continue
		}
		t.blockedOn = nil
		t.blockCondition = neverKnown
	}

	// Free tasks back to the pool for reuse. Tasks are not cleared here because
	// they may still be referenced in other schedulers' blocking queues.
	// They will be cleared when obtained from the pool for reuse.
	for _, t := range s.tasks {
		s.ctx.freeTask(t)
	}

	*s = scheduler{
		ctx:         s.ctx,
		tasks:       s.tasks[:0],
		parentTasks: s.parentTasks[:0],
		blocking:    s.blocking[:0],
	}
}

// allTasksStarted reports whether all tasks have started processing.
func allTasksStarted(x *nodeContext) bool {
	for i := int(x.startedPrefix); i < len(x.tasks); i++ {
		if x.tasks[i].state == taskREADY {
			x.startedPrefix = int32(i)
			return false
		}
	}
	x.startedPrefix = int32(len(x.tasks))
	return true
}

// requeue makes t READY again; every started task of s that becomes READY
// must go through here, to keep startedPrefix valid.
func (s *scheduler) requeue(t *task) {
	t.state = taskREADY
	s.startedPrefix = 0
}

// allTasksFinished reports whether all tasks have completed processing.
func allTasksFinished(x *nodeContext) bool {
	for _, t := range x.tasks {
		if t.state < taskSUCCESS {
			return false
		}
	}
	return true
}

// allNonDeferredTasksFinished is like [allTasksFinished], but ignores
// [handleDeferred] tasks, which complete other nodes: one may add an error to
// this node, but never a conjunct. One recorded on a let's copy may never run,
// as ranging over the copy or taking its length asks only for its fields.
func allNonDeferredTasksFinished(x *nodeContext) bool {
	for _, t := range x.tasks {
		if t.state < taskSUCCESS && t.run != handleDeferred {
			return false
		}
	}
	return true
}

// incrementCounts adds the counters for each condition.
// See also decrementCounts.
func (s *scheduler) incrementCounts(x condition) {
	x &= s.ctx.counterMask

	for {
		n := bits.TrailingZeros16(uint16(x))
		if n == 16 {
			break
		}
		bit := condition(1 << n)
		x &^= bit

		s.counters[n]++
	}
}

// decrementCounts decrements the counters for each condition. If a counter for
// a condition reaches zero, it means that condition is met and all blocking
// tasks depending on that state can be run.
func (s *scheduler) decrementCounts(x condition) {
	x &= s.ctx.counterMask

	var completed condition
	for {
		n := bits.TrailingZeros16(uint16(x))
		if n == 16 {
			break
		}
		bit := condition(1 << n)
		x &^= bit

		s.counters[n]--
		if s.counters[n] == 0 {
			completed |= bit
		}
	}

	s.signal(completed)
}

// process advances a scheduler by executing tasks that are required.
// Depending on mode, if the scheduler is blocked on a condition, it will
// forcefully unblock the tasks.
func (s *scheduler) process(needs condition, mode runMode) bool {
	c := s.ctx

	// Update completions, if necessary.
	if f := c.taskContext.complete; f != nil {
		s.signal(f(s))
	}

	s.handleParents(needs, mode)

	if s.ctx.LogEval > 0 && len(s.tasks) > 0 {

		if v := s.tasks[0].node.node; v != nil {
			c.Logf(v, "PROCESS(%v)", mode)
		}
	}

	ranParent := s.runReadyParentTasks(mode)

	// If a parent task ran (e.g. a comprehension that pushes fields into
	// this node via its parent), re-process ancestors so the parent
	// scheduler picks up the newly queued conjuncts and propagates them
	// down to this node.
	if ranParent {
		s.handleParents(needs, mode)
	}

	if s.isPendingArc() && mode == finalize {
		s.tasks = s.tasks[:0]
		s.startedPrefix = 0
		s.deferred = nil
	}
	if ranParent || s.isPendingArc() {
		// The parent tasks above may have declared this field, or have been
		// the last that could, so let stateCompletions settle it now rather
		// than leaving its readers blocked until a finalize forces them.
		if f := c.taskContext.complete; f != nil {
			s.signal(f(s))
		}
	}

	// hasRunning := false
	s.running = true
	// Use variable instead of range, because s.tasks may grow during processes.

	// The loop below would skip the tasks before startedPrefix.
	taskPos := int(s.startedPrefix)

	// Waits this finalize leaves alone, see [scheduler.unblockTasks]. Declared
	// before the label so that a jump back does not reset it.
	var deferred []taskBlock

	selectTasks := needs
	if needs&concreteKnown != 0 {
		selectTasks |= valueKnown
	}
	if needs&fieldSetKnown != 0 {
		selectTasks |= fieldConjunctsKnown
	}

	// Check if any comprehension is currently running on this scheduler.
	// If so, skip other comprehensions to prevent ordering issues where a
	// later comprehension iterates over fields that an earlier (currently
	// running) comprehension has not yet populated.
	hasRunningComp := false
	// hasInsertingComp only considers comprehensions that are inserting
	// the conjuncts their clauses yielded.
	hasInsertingComp := false
	// Check if a disjunction is still pending (READY) on this scheduler.
	// If so, defer pushed-down comprehension tasks until disjunction
	// expansion has cloned the parent into disjuncts. Pushdown turns the
	// comp's body into pre-created arcs and counters on the parent;
	// running the comp before disjunction expansion would leave its
	// pending counters on every disjunct, blocking finalization. By
	// running disjunctions first, the comp is still taskREADY at clone
	// time, so each disjunct gets its own clone that runs in the
	// disjunct's context.
	hasPendingDisjunction := false
	// A running non-comprehension task (e.g. an embedded reference) may
	// still add fields to this node; see the processNextTask case below.
	hasRunningNonComp := false
	for _, t := range s.tasks {
		if t.state == taskRUNNING {
			if t.run == handleComprehension {
				hasRunningComp = true
				if t.inserting {
					hasInsertingComp = true
				}
			} else {
				hasRunningNonComp = true
			}
		}
		if t.state == taskREADY && t.run == handleDisjunctions {
			hasPendingDisjunction = true
		}
	}

processNextTask:
	for taskPos < len(s.tasks) {
		t := s.tasks[taskPos]
		taskPos++

		switch {
		case t.state == taskRUNNING:
			// TODO: we could store the current referring node that caused
			// the cycle and then proceed up the stack to mark all tasks
			// that are involved in the cycle as well. Further, we could
			// mark the cycle as a generation counter, instead of a boolean
			// value, so that it will be trivial to reconstruct a detailed cycle
			// report when generating an error message.
		case t.state != taskREADY:
			// TODO(perf): Figure out how it is possible to reach this and if we
			// should optimize.
			// panic("task not READY")
		case t.completes&selectTasks == 0:
			continue
		case hasRunningComp && t.run == handleComprehension:
			// Do not start a new comprehension while another is running
			// on the same node. The running comprehension may add fields
			// that this one depends on.
			continue
		case hasRunningNonComp && t.run == handleComprehension && mode == attemptOnly:
			// Do not start a comprehension while a non-comprehension task
			// on the same node is running: its result may still add fields
			// that the comprehension iterates over. Only skip in
			// attemptOnly mode (e.g. a lookup driving this node forward);
			// in finalize mode freezing is the deliberate cycle-breaker.
			continue
		case hasInsertingComp && t.run == handleResolver:
			// Do not start a resolver while a comprehension is inserting
			// results on the same node: the resolver (e.g. an embedding
			// like funcs["0"]) may depend on fields it has not yet added.
			// A comprehension still evaluating its clauses does not defer
			// resolvers: its guards may depend on the resolver's conjuncts.
			continue
		case hasPendingDisjunction && t.isPushedDownComp():
			// Defer pushed-down comprehensions until pending
			// disjunctions have expanded the parent into disjuncts:
			// such comps need to run inside each disjunct so the
			// pushed-down arcs see that disjunct's view. Comps with
			// broader completes (e.g. for-comps over a list) are not
			// delayed.
			continue
		default:
			runTask(t, mode)
		}
	}

	switch mode {
	default: // case attemptOnly:
		return s.meets(needs)

	case yield:
		if s.meets(needs) {
			return true
		}
		// This can happen in some cases. We "promote" to finalization if this
		// was not triggered by a task.
		if t := c.current(); t != nil {
			t.waitFor(s, needs)
			s.yield()
		}

	case finalize:
		// remainder of function
	}

	deferred = s.unblockTasks(deferred)

	// Unblocking may have added tasks to this scheduler.
	if taskPos < len(s.tasks) {
		goto processNextTask
	}

	s.releaseDeferred(deferred)

	return true
}

// taskBlock identifies a particular wait, rather than just a task address:
// running another task may unblock, reblock, or free and recycle this task.
// An older entry must not act on the new wait, even if it uses the same address.
type taskBlock struct {
	task *task
	id   uint64
}

// current reports whether the task is still on the wait this entry registered.
func (b taskBlock) current() bool { return b.task.blockID == b.id }

// pending reports whether that wait is still outstanding.
func (b taskBlock) pending() bool { return b.current() && b.task.blockedOn != nil }

// addBlocking registers t as blocked on s for the conditions in
// t.blockCondition, both on s itself and on the context-wide queue.
func (s *scheduler) addBlocking(t *task) {
	t.blockedOn = s
	s.blocking = append(s.blocking, t)

	c := s.ctx
	c.blockID++
	t.blockID = c.blockID
	c.blocking = append(c.blocking, taskBlock{t, c.blockID})
}

// unblockTasks takes ownership of each batch before running any tasks. Nested
// finalizers can only take newly queued waits, never mutate an enclosing batch.
// Each batch is settled first and then passes through all three unblocking
// stages. Waits deferred by this scheduler are appended to deferred, which
// [scheduler.releaseDeferred] returns to the context once this finalize is
// done running tasks.
func (s *scheduler) unblockTasks(deferred []taskBlock) []taskBlock {
	c := s.ctx
	if len(c.blocking) == 0 {
		return deferred
	}
	// This walks up the parent chain, so compute it once per finalize.
	inTryBody := s.inTryBody()
	canUnblock := func(b taskBlock) bool {
		return b.pending() && !s.mustDeferUnblock(b.task, inTryBody)
	}
	numTasks := len(s.tasks)
	// New waits, including those returned by nested finalizers, get their own
	// round. Deferred waits cannot cause a busy loop here.
	for len(c.blocking) > 0 {
		blocking := c.blocking
		c.blocking = nil

		// A node signals the conditions it has come to meet when it is next
		// processed, which may be after this point: the arcs of the node
		// being finalized, for one, are only processed once its own tasks
		// are done. A wait for such a condition is not part of a cycle, so
		// let these waits proceed before forcing any. Forcing them along
		// with the rest would also run the tasks that wait for their
		// results before those results exist.
		for _, b := range blocking {
			if canUnblock(b) {
				b.task.blockedOn.settle()
			}
		}

		// The types of the node can no longer be altered. Unblock tasks
		// waiting for types, such as lists, before freezing other conditions.
		for _, b := range blocking {
			if !canUnblock(b) {
				continue
			}
			// A parent task which has not run yet may still declare a
			// pending arc, so try it before forcing the arc's type. Like the
			// tasks run below, it waits rather than being forced.
			if n := b.task.blockedOn; n.isPendingArc() {
				n.runReadyParentTasks(attemptOnly)
			}
			// Running a parent task can itself resolve the wait.
			if canUnblock(b) {
				b.task.blockedOn.signal(c.autoUnblock)
			}
		}

		// The signals above may have run tasks that registered new waits.
		// Those belong to this batch too, so that they are frozen along with
		// it rather than a round later.
		blocking = append(blocking, c.blocking...)
		c.blocking = nil

		// Freeze all remaining conditions before running tasks, so errors
		// do not depend on the order in which tasks are unblocked.
		for _, b := range blocking {
			if canUnblock(b) {
				t := b.task
				t.blockedOn.freeze(t.blockCondition, t.x)
			}
		}

		for _, b := range blocking {
			if t := b.task; canUnblock(b) && !t.defunct {
				n, cond := t.blockedOn, t.blockCondition
				t.blockedOn, t.blockCondition = nil, neverKnown
				n.signal(cond)
				// signal can itself run tasks and invalidate this wait.
				if b.current() {
					runTask(t, attemptOnly)
				}
			}
		}

		for _, b := range blocking {
			if b.pending() && !b.task.defunct {
				deferred = append(deferred, b)
			}
		}
		// Give newly scheduled work a chance to satisfy waits before
		// forcefully unblocking another batch.
		if numTasks < len(s.tasks) {
			break
		}
	}
	return deferred
}

// settle signals the conditions which s meets by now without having signaled
// them, as [scheduler.process] does before it runs the tasks of s. Unlike
// process, it neither processes the ancestors of s nor runs or forces its
// tasks, other than those that wait for the conditions signaled.
func (s *scheduler) settle() {
	n := s.node
	if n == nil || n.node == nil || !n.node.isInitialized() || n.node.status == finalized {
		return
	}
	v := n.node
	// As in [nodeContext.processAncestors].
	if v.IsDynamic || v.Label.IsLet() || v.Parent.allChildConjunctsKnown(s.ctx) {
		s.signal(allAncestorsProcessed)
	}
	if f := s.ctx.taskContext.complete; f != nil {
		s.signal(f(s))
	}
}

// isPendingArc reports whether s evaluates an arc whose type is ArcPending.
func (s *scheduler) isPendingArc() bool {
	return s.node != nil && s.node.node != nil && s.node.node.ArcType == ArcPending
}

// runReadyParentTasks runs the parent tasks of s which have not run yet,
// including those registered while running them, and reports whether any ran.
func (s *scheduler) runReadyParentTasks(mode runMode) (ran bool) {
	for i := 0; i < len(s.parentTasks); i++ {
		if t := s.parentTasks[i]; t.state == taskREADY {
			runTask(t, mode)
			ran = true
		}
	}
	return ran
}

// releaseDeferred hands the waits held back by [scheduler.unblockTasks] to the
// context, for a later finalize to unblock.
func (s *scheduler) releaseDeferred(deferred []taskBlock) {
	if len(deferred) == 0 {
		return
	}
	// A later batch may have satisfied or invalidated an earlier deferred
	// wait. This slice is private to this invocation, so DeleteFunc clearing
	// the tail is safe.
	deferred = slices.DeleteFunc(deferred, func(b taskBlock) bool {
		return !b.pending() || b.task.defunct
	})
	s.ctx.blocking = append(deferred, s.ctx.blocking...)
}

// inTryBody reports whether this scheduler belongs to the inline vertex
// that pre-evaluates a try clause body (see [nodeContext.tryBody]) or to
// one of its descendants.
func (s *scheduler) inTryBody() bool {
	return s.node != nil && s.node.node.tryBodyRoot() != nil
}

// tryBodyRoot returns the inline vertex pre-evaluating the try clause body
// that v belongs to, or nil if there is none. Descendants of an inline vertex
// are non-rooted themselves, so the walk stops at the first rooted ancestor.
func (v *Vertex) tryBodyRoot() *Vertex {
	for ; v != nil && !v.Rooted(); v = v.Parent {
		if v.state != nil && v.state.tryBody != nil {
			return v
		}
	}
	return nil
}

// mustDeferUnblock reports whether finalizing this scheduler, for which
// inTryBody holds [scheduler.inTryBody], must leave blocked task t alone.
// Finalizing the inline vertex of a try clause body is an effect-free
// pre-evaluation: neither it nor its descendants may force or freeze tasks
// blocked on schedulers of rooted vertices, as those vertices may still
// receive fields once the body is evaluated for real, and freezing them
// commits an incomplete field set. Such tasks remain in the blocking queue
// and are handled by a subsequent regular finalize.
//
// Rooted vertices finalized while evaluating the body are finalized for
// good, so their unblocking phase runs as usual: deferring there would let
// them commit results that the deferred tasks later contradict.
//
// The tasks of the finalizing vertex itself, and of its descendants, are
// never deferred, whatever they are blocked on: they are what the
// pre-evaluation is about, and a ?-marked reference among them left
// blocked would hide the very failure the try clause looks for.
func (s *scheduler) mustDeferUnblock(t *task, inTryBody bool) bool {
	if !inTryBody || t.blockedOn.node == nil {
		return false
	}
	w := t.blockedOn.node.node
	if w == nil || !w.Rooted() {
		return false
	}
	for v := t.node.node; v != nil && !v.Rooted(); v = v.Parent {
		if v == s.node.node {
			return false
		}
	}
	return true
}

// yield causes the current task to be suspended until the given conditions
// are met.
func (s *scheduler) yield() {
	panic(s)
}

// meets reports whether all needed completion states in s are met.
func (s *scheduler) meets(needs condition) bool {
	s.node.assertInitialized()

	if s.running {
		// Automatically qualify for conditions that are not provided by this node.
		// NOTE: in the evaluator this is generally not the case, as tasks may still
		// be added during evaluation until all ancestor nodes are evaluated. This
		// can be encoded by the scheduler by adding a state "ancestorsCompleted".
		// which all other conditions depend on.
		needs &= s.provided
	}
	return s.completed&needs == needs
}

// blockOn marks a state as uncompleted.
func (s *scheduler) blockOn(cond condition) {
	// TODO:  should we allow this to be used for counters states?
	// if s.ctx.counterMask&cond != 0 {
	// 	panic("cannot block on counter states")
	// }
	s.provided |= cond
}

// signal causes tasks that are blocking on the given completion to be run
// for this scheduler. Tasks are only run if the completion state was not
// already reached before.
func (s *scheduler) signal(completed condition) {
	was := s.completed
	s.completed |= completed
	toFreeze := completed
	// Once the field set is frozen there is nothing left to defer, which
	// spares scanning the tasks on every signal.
	if s.frozen&fieldSetKnown == 0 {
		toFreeze = s.deferFieldSetKnown(completed)
	}
	if was == s.completed {
		s.frozen |= toFreeze
		return
	}

	s.completed |= s.ctx.complete(s)
	s.frozen |= toFreeze

	// TODO: this could benefit from a linked list where tasks are removed
	// from the list before being run.
	for _, t := range s.blocking {
		if t.blockedOn == s && t.blockCondition&s.completed == t.blockCondition {
			// Prevent task from running again.
			t.blockCondition = neverKnown
			t.blockedOn = nil
			runTask(t, attemptOnly) // TODO: does this ever need to be final?
			// TODO: should only be run once for each blocking queue.
		}
	}
}

// freeze indicates no more tasks satisfying the given condition may be added.
// It is also used to freeze certain elements of the task. by, if non-nil, is
// the node whose evaluation required the field set to be frozen, recorded for
// use in error messages.
func (s *scheduler) freeze(c condition, by Node) {
	toFreeze := c
	// As in signal.
	if s.frozen&fieldSetKnown == 0 {
		toFreeze = s.deferFieldSetKnown(c)
	}
	s.frozen |= toFreeze
	if c&fieldSetKnown != 0 && s.frozen&fieldSetKnown != 0 && s.frozenBy == nil && by != nil {
		s.frozenBy = by
	}
	s.completed |= c
	s.ctx.complete(s)
}

// deferFieldSetKnown filters fieldSetKnown out of c while a task other than
// the currently-running one may still add fields to this node:
//
//   - a parent task that has not completed (typically a pushed-down
//     comprehension still yielding); or
//   - one of this scheduler's own field-adding tasks (those that complete
//     fieldConjunctsKnown, e.g. a ListLit) that is taskREADY, or that is
//     taskRUNNING and is not a comprehension.
//
// Freezing in either case would lock in an incomplete field set and produce
// spurious "field set was already referenced" errors. Among this scheduler's
// own field-adding tasks, two states defer the freeze: a taskREADY task has not
// run yet, and a taskRUNNING non-comprehension task is an ancestor of the
// current task on the evaluation stack that will resume and add the rest of its
// bounded field set. A running comprehension does not defer: it derives fields
// by iterating other fields and is typically part of a dependency cycle, where
// freezing is the deliberate cycle-breaker. A waiting task does not defer
// either, regardless of kind.
//
// The current task is excluded from the parent-task check only: it may
// freeze fieldSetKnown for the very node it is the parent task of (e.g. a
// comprehension iterating over its own source node). A running resolver
// among this scheduler's own tasks still defers the freeze, as its result
// may yet add fields to this node.
func (s *scheduler) deferFieldSetKnown(c condition) condition {
	if c&fieldSetKnown == 0 {
		return c
	}
	cur := s.ctx.current()
	for _, pt := range s.parentTasks {
		switch pt.state {
		case taskSUCCESS, taskFAILED, taskCANCELLED:
			continue
		}
		if pt != cur {
			return c &^ fieldSetKnown
		}
	}
	for _, t := range s.tasks {
		if t.run.completes&fieldConjunctsKnown == 0 {
			continue
		}
		switch t.state {
		case taskREADY:
			// A field-adding task that has not yet run.
			return c &^ fieldSetKnown
		case taskRUNNING:
			// A still-running non-comprehension conjunct (e.g. close()) is an
			// ancestor on the stack that will resume and add the rest of its
			// bounded field set. A comprehension can grow the field set without
			// bound, so for it freezing remains the deliberate cycle-breaker.
			if t.run != handleComprehension {
				return c &^ fieldSetKnown
			}
		}
	}
	return c
}

// mayDeclareArcs reports whether an unfinished task of s may still declare
// an arc it has not created. A task completing only allTasksCompleted, such
// as a pushed-down comprehension (see [task.isPushedDownComp]) or a deferred
// completion, contributes only to the arcs created when it was scheduled.
func (s *scheduler) mayDeclareArcs() bool {
	for _, t := range s.tasks {
		if t.state < taskSUCCESS && t.completes != allTasksCompleted {
			return true
		}
	}
	return false
}

// noTaskMayDeclareArcs reports whether an arc missing from the node cannot
// exist: all conjuncts of s are scheduled, and neither a parent task nor an
// unfinished task of s may declare an arc it has not created.
func (s *scheduler) noTaskMayDeclareArcs() bool {
	return s.meets(allAncestorsProcessed) && !s.hasActiveParentTask() && !s.mayDeclareArcs()
}

// hasActiveParentTask reports whether a parent task, such as a pushed-down
// comprehension, has not yet completed and may still add to this node.
func (s *scheduler) hasActiveParentTask() bool {
	for _, pt := range s.parentTasks {
		if pt.state < taskSUCCESS {
			return true
		}
	}
	return false
}

// hasRunningTask reports whether a task of this node, or a parent task which
// may add fields to it, is running, the current task included.
func (s *scheduler) hasRunningTask() bool {
	for _, t := range s.tasks {
		if t.state == taskRUNNING {
			return true
		}
	}
	for _, t := range s.parentTasks {
		if t.state == taskRUNNING {
			return true
		}
	}
	return false
}

// hasRunningSiblingParentTask reports whether a parent task other than the
// currently running task is itself running. Such a task (e.g. a sibling
// comprehension whose guard is still being evaluated) may yet add fields to
// this node, so its field set must not be committed.
//
// Unlike the broader scans in [scheduler.hasActiveParentTask] and
// [scheduler.deferFieldSetKnown], only taskRUNNING matters here: a READY
// parent task is run by unify's own parent-task processing, and a WAITING
// one is resolved by the freeze cycle-breaker during finalize. A RUNNING
// task is the one state finalize cannot resolve, as it is re-entrant on
// the evaluation stack.
func (s *scheduler) hasRunningSiblingParentTask() bool {
	cur := s.ctx.current()
	for _, pt := range s.parentTasks {
		if pt != cur && pt.state == taskRUNNING {
			return true
		}
	}
	return false
}

// runner defines properties of a type of task, including a function to run it.
type runner struct {
	name string

	// The mode argument indicates whether the scheduler
	// of this field is finalizing. It is passed as a component of the required
	// state to various evaluation methods.
	//
	// f returns any error it did not record in ctx, which fails the task.
	f func(ctx *OpContext, t *task, mode runMode) *Bottom

	// completes indicates which states this task contributes to.
	completes condition

	// a lower priority indicates a preference to run a task before tasks
	// of a higher priority.
	priority int8
}

type task struct {
	// The fields up to and including blockCondition fit in one word;
	// mind their order when changing them.

	state taskState

	// defunct indicates that this task is no longer relevant. This is the case
	// when it has not yet been run before it is copied into a disjunction.
	defunct bool

	completes condition // cycles may alter the completion mask. TODO: is this still true?

	// inserting indicates that this comprehension task is inserting the
	// conjuncts its clauses yielded; see hasInsertingComp in process.
	inserting bool

	// retry requeues this task as READY instead of completing it.
	retry bool

	// The following fields indicate what this task is blocked on, including
	// the scheduler, which conditions it is blocking on, and the stack of
	// tasks executed leading to the block.

	blockCondition condition
	// blockedOn cannot be needed in a clone for a disjunct, because as long
	// as the disjunct is unresolved, its value cannot contribute to another
	// scheduler.
	blockedOn *scheduler
	// blockID identifies the wait the two fields above describe, see [taskBlock].
	blockID uint64
	// blockStack     []*task // TODO: use; for error reporting.

	// The node from which this conjunct originates.
	node *nodeContext

	run *runner // TODO: use struct to make debugging easier?

	// The Conjunct processed by this task.
	env *Environment
	id  CloseInfo
	x   Node // The conjunct Expression or Value.
}

func (s *scheduler) insertTask(t *task) {
	if t.run.completes == 0 {
		panic("task with no completes")
	}
	completes := t.run.completes
	if t.run == handleComprehension {
		completes = pushDownDeps(s.node, t, t.x)
	}

	s.provided |= completes

	t.completes = completes

	s.incrementCounts(completes)
	if s.tasks == nil {
		// Most nodes have a few tasks: skip growing from one.
		s.tasks = make([]*task, 0, 4)
	}
	s.tasks = append(s.tasks, t)

	// Keep the tasks sorted by priority, stable within each priority, as that
	// order decides which failing [handleDeferred] task reports its error.
	// A comprehension may schedule one of those per iteration, so there may be
	// many to move past.
	//
	// TODO(perf): the copy is still quadratic for many deferred tasks;
	// a queue of their own would avoid that.
	i := len(s.tasks) - 1
	p := t.run.priority
	if i > 0 && s.tasks[i-1].run.priority > p {
		j := sort.Search(i, func(k int) bool { return s.tasks[k].run.priority > p })
		copy(s.tasks[j+1:], s.tasks[j:i])
		s.tasks[j] = t
		s.startedPrefix = min(s.startedPrefix, int32(j))
	}
}

func runTask(t *task, mode runMode) {
	if t.defunct {
		t.state = taskCANCELLED
		return
	}
	// Evaluating a disjunction on an arc with an ancestor-cycle reference
	// (see [nodeContext.hasAncestorCycle]) would resolve the disjunct
	// through the back-edge into the same disjunction's evaluation; the
	// cross-disjunct cycle err1/err2 in
	// [cue/testdata/disjunctions/edge.txtar] documents that this must
	// surface as an unresolved-disjunction error per the spec. Only the
	// kinds of the disjuncts apply here. The early return leaves the
	// conditions of the task unmet on purpose: the value of the node is
	// only known once [assertStructuralCycle] has run, and a lookup
	// seeing the kinds alone would read them in place of the cycle error.
	//
	// All other task kinds must still fire: they contribute structure or
	// constraints that downstream lookups (e.g. `_self.foo`) need. Their
	// cyclic conjuncts are marked by [nodeContext.detectCycle] and the
	// structural cycle is reported by [assertStructuralCycle].
	if t.node.hasAncestorCycle && t.run == handleDisjunctions {
		t.node.applyDisjunctionKinds()
		t.state = taskSUCCESS
		return
	}
	ctx := t.node.ctx
	if ctx.LogEval > 0 {
		defer ctx.Un(ctx.Indentf(t.node.node, "RUNTASK(%v, %v)", t.run.name, t.x))
	}

	switch t.state {
	case taskSUCCESS, taskFAILED:
		return
	case taskRUNNING:
		// TODO: should we mark this as a cycle?
	}

	ctx.freeScope = append(ctx.freeScope, t.node)
	savedArc := ctx.PushArc(t.node.node)
	// TODO: merge these two mechanisms.
	ctx.pushTask(t)
	var savedState frame
	pushedState := t.env != nil
	if pushedState {
		id := t.id
		// This is done to avoid struct args from passing fields up.
		savedState = ctx.pushConjunct(MakeConjunct(t.env, t.x, id))
	}

	// One defer, so that it is open-coded.
	defer func() {
		if pushedState {
			ctx.PopState(savedState)
		}
		ctx.popTask()
		ctx.PopArc(savedArc)
		ctx.freeScope = ctx.freeScope[:len(ctx.freeScope)-1]

		// TODO(pushdown): try to remove once transitioned.
		//
		// Disabling this block causes three categories of regressions:
		//   1. Cycle detection: self-referential list indexing (e.g.
		//      x: [x[0]][0]) loses its cycle sentinel and returns the
		//      let-bound reference instead of _.
		//      Test: TestEvalV3/eval/disjunctions/indexElimination
		//   2. Unexpanded references: existence-check comprehensions
		//      (if Y.host != _|_) leave references like Y_2.host unresolved
		//      instead of substituting the concrete value "mod.test".
		//      Test: TestEvalV3/cycle/compbottomnofinal/large
		//   3. Disjunction default handling: nested definition chains that
		//      contain if-guarded disjunctions (e.g. imagePullPolicy) gain
		//      spurious defaults, and disjunction values that should remain
		//      as "a"|"b" collapse to a concrete value prematurely.
		//      Tests: TestEvalV3/comprehensions/issue3929/{reduced,full}
		//
		// Root cause: toComplete is set in scheduleVertexConjuncts when the
		// arc being scheduled is still in progress (getBareState != nil).
		// Without the post-task completeNodeTasks(attemptOnly) call, those
		// nodes never signal allAncestorsProcessed or process remaining
		// valueKnown|fieldConjunctsKnown tasks, leaving evaluation
		// half-finished.
		if n := t.node; n.toComplete {
			n.toComplete = false
			n.completeNodeTasks(attemptOnly)
		}

		switch r := recover().(type) {
		case nil:
		case *scheduler:
			// Task must be WAITING.
			if t.state == taskRUNNING {
				// TODO: something else? Do we know the dependency?
				// Either way, this code seems to never be reached.
				t.state = taskSUCCESS
			}
		default:
			panic(r)
		}
	}()

	t.state = taskRUNNING

	err := t.run.f(ctx, t, mode)

	// Take the context error now, so that a retry does not leave it behind.
	errs := ctx.Err()

	if t.retry {
		// The task ran without effect but may succeed later; requeue it
		// rather than completing it and dropping its conjuncts.
		// TODO: consider using the waitFor blocking machinery instead.
		t.retry = false
		t.node.requeue(t)
		return
	}

	if t.state != taskWAITING {
		t.blockedOn = nil
		t.blockCondition = neverKnown

		// TODO: always reporting errors in the current task would avoid us
		// having to collect and assign errors here.
		err = CombineErrors(nil, err, errs)
		if err == nil {
			t.state = taskSUCCESS
		} else {
			t.state = taskFAILED
		}
		// TODO: do not add both context and task errors. Do something more
		// principled.
		t.node.addBottom(err)
		t.node.decrementCounts(t.completes)
		t.completes = 0 // safety
	}
}

// waitFor blocks task t until the needs for scheduler s are met.
func (t *task) waitFor(s *scheduler, needs condition) {
	if s.meets(needs) {
		panic("waiting for condition that already completed")
	}
	t.state = taskWAITING
	t.blockCondition = needs
	s.addBlocking(t)
}
