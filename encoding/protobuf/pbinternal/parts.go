// Copyright 2026 CUE Authors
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

package pbinternal

import (
	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/value"
)

// Parts reports the parts of a message schema v holding oneofs, which
// cue import proto represents as embedded disjunctions of structs, such as
//
//	#M: {
//		id?: string
//		{} | {a: int} | {b: string}
//	}
//
// A field of such a schema cannot be looked up, nor can its fields be
// listed, while v is an unresolved disjunction. The parts of #M are each
// alternative of its oneofs, {}, {a: int}, and {b: string}, and its regular
// fields, {id?: string}, which hold whichever alternatives are chosen,
// so that every field of #M is in one of its parts. The regular fields
// may not exist. Parts returns no alternatives if the expression of v holds
// no disjunction.
//
// The parts are taken from the expression of v rather than its evaluated
// disjuncts, as evaluation drops an alternative such as {neg: #M}, which
// refers back to its own message.
func Parts(v cue.Value) (alternatives []cue.Value, regular cue.Value) {
	p := partsFinder{expanded: map[*adt.Vertex]bool{value.Vertex(v): true}}
	a, ok := p.parts(v)
	if !ok {
		return nil, cue.Value{}
	}
	// Expanding an alternative may add further ones.
	for i := 0; i < len(p.alternatives); i++ {
		x := p.alternatives[i]
		if b, ok := p.parts(x); ok {
			x = unifyAll(b)
		}
		if x.Exists() {
			alternatives = append(alternatives, x)
		}
	}
	if alternatives == nil {
		return nil, cue.Value{}
	}
	return alternatives, unifyAll(a)
}

// Unify unifies two parts of a message schema, either of which may not
// exist. Each part may be closed and so reject the fields of the other,
// so any field is allowed, as only the types of the fields matter.
func Unify(a, b cue.Value) cue.Value {
	if !a.Exists() {
		return b
	}
	if !b.Exists() {
		return a
	}
	return a.UnifyAccept(b, value.Context(a).Encode(&adt.Top{}))
}

func unifyAll(a []cue.Value) (v cue.Value) {
	for _, x := range a {
		v = Unify(v, x)
	}
	return v
}

type partsFinder struct {
	// expanded holds whether each message expanded so far holds a
	// disjunction, which is assumed of a message still being expanded.
	// It stops at a message which embeds itself, such as #A: {a?: int, #A},
	// and expands a message reached more than once, such as via two
	// embeddings, only once.
	expanded map[*adt.Vertex]bool

	// alternatives holds the alternatives of the disjunctions found so far.
	// They are expanded after the regular fields, so that a message reached
	// both within and outside of an alternative is among the latter.
	alternatives []cue.Value
}

// parts reports the parts of v other than the alternatives of its
// disjunctions, and whether v holds a disjunction.
func (p *partsFinder) parts(v cue.Value) ([]cue.Value, bool) {
	op, args := v.Expr()
	switch op {
	case cue.OrOp:
		p.alternatives = append(p.alternatives, args...)
		return nil, true
	case cue.SpreadOp:
		// An embedding which leaves its struct open, such as #M...
		a, ok := p.parts(args[0])
		if ok {
			open := &ast.StructLit{Elts: []ast.Decl{&ast.Ellipsis{}}}
			a = append(a, value.Context(v).BuildExpr(open))
		}
		return a, ok
	case cue.AndOp:
		var a []cue.Value
		isDisjunction := false
		for _, x := range args {
			if b, ok := p.parts(x); ok {
				a = append(a, b...)
				isDisjunction = true
			} else {
				a = append(a, x)
			}
		}
		return a, isDisjunction
	}
	w := deref(v, op, args)
	if w == v {
		return nil, false
	}
	msg := value.Vertex(w)
	if ok, seen := p.expanded[msg]; seen {
		// The message refers back to itself or is already expanded,
		// either of which adds no fields.
		return nil, ok
	}
	p.expanded[msg] = true
	a, ok := p.parts(w)
	p.expanded[msg] = ok
	return a, ok
}

// deref resolves v if it is a reference, including a struct or file containing
// a single embedded reference (such as {#M} or a file embedding model.#M),
// which [cue.Dereference] does not unwrap.
func deref(v cue.Value, op cue.Op, args []cue.Value) cue.Value {
	if w := cue.Dereference(v); w != v {
		return w
	}
	if op != cue.SelectorOp {
		return v
	}
	if sel, err := args[1].String(); err == nil {
		if path := cue.ParsePath(sel); path.Err() == nil {
			if w := cue.Dereference(args[0]).LookupPath(path); w.Exists() {
				return w
			}
		}
	}
	return v
}
