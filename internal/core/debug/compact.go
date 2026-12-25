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

// Package debug prints a given ADT node.
//
// Note that the result is not valid CUE, but instead prints the internals
// of an ADT node in human-readable form. It uses a simple indentation algorithm
// for improved readability and diffing.
package debug

import (
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/compile"
)

// compactNode prints the nodes whose compact form differs from the one
// which [printer.fullNode] prints.
func (w *printer) compactNode(n adt.Node) {
	switch x := n.(type) {
	case *adt.Vertex:
		if x.BaseValue == nil || (w.cfg.Raw && !x.IsData()) {
			i := 0
			for c := range x.LeafConjuncts() {
				if i > 0 {
					w.string(" & ")
				}
				i++
				w.node(c.Elem())
			}
			return
		}

		switch v := x.BaseValue.(type) {
		case *adt.StructMarker:
			if !w.pushVertex(x) {
				return
			}
			defer w.popVertex()

			w.string("{")
			for i, a := range x.Arcs {
				if i > 0 {
					w.string(",")
				}
				if a.Label.IsLet() {
					w.string("let ")
					w.label(a.Label)
					if a.MultiLet {
						w.string("m")
					}
					w.string("=")
					if c := a.ConjunctAt(0); a.MultiLet {
						w.node(c.Expr())
						continue
					}
					w.node(a)
				} else {
					w.label(a.Label)
					w.string(a.ArcType.Suffix())
					w.string(":")
					w.node(a)
				}
			}
			w.string("}")

		case *adt.ListMarker:
			if !w.pushVertex(x) {
				return
			}
			defer w.popVertex()

			w.string("[")
			// Only the integer-labeled arcs are list elements; a list vertex
			// may also carry hidden fields and let bindings, which must not be
			// printed as elements. See [adt.Vertex.Elems].
			first := true
			for _, a := range x.Arcs {
				if !a.Label.IsInt() {
					continue
				}
				if !first {
					w.string(",")
				}
				first = false
				w.node(a)
			}
			w.string("]")

		case *adt.Vertex:
			// Disjunction, structure shared, etc.

			if v, ok := w.printShared(x); !ok {
				w.node(v)
			}

		case adt.Value:
			// An error's arguments may lead back to this vertex.
			// TODO: a struct holding a field's error prints as that error, or
			// as `_|_` if the error holds the struct in turn, as in `x: 1 & !=y`
			// with `y: {a: x}`; print its fields or conjuncts instead.
			if !w.pushVertex(x) {
				return
			}
			defer w.popVertex()
			w.node(v)
		}

	case *adt.StructLit:
		w.string("{")
		for i, d := range x.Decls {
			if i > 0 {
				w.string(",")
			}
			w.node(d)
		}
		w.string("}")

	case *adt.ListLit:
		w.string("[")
		for i, d := range x.Elems {
			if i > 0 {
				w.string(",")
			}
			w.node(d)
		}
		w.string("]")

	case *adt.Field:
		w.label(x.Label)
		w.string(x.ArcType.Suffix())
		w.string(":")
		w.node(x.Value)

	case *adt.LetField:
		w.string("let ")
		w.label(x.Label)
		if x.IsMulti {
			w.string("m")
		}
		w.string("=")
		w.node(x.Value)

	case *adt.BulkOptionalField:
		w.string("[")
		w.node(x.Filter)
		w.string("]:")
		w.node(x.Value)

	case *adt.DynamicField:
		w.node(x.Key)
		w.string(x.ArcType.Suffix())
		w.string(":")
		w.node(x.Value)

	case *adt.Bottom:
		w.string(`_|_`)
		if x.Err != nil {
			// An error whose message includes a value being printed, such as
			// an enclosing struct, would repeat itself; print it as bottom.
			start, saved := len(w.dst), w.cyclic
			w.cyclic = false
			w.string("(")
			w.shortError(x.Err, false)
			w.string(")")
			if w.cyclic {
				w.dst = w.dst[:start]
			}
			w.cyclic = saved
		}

	case *adt.FieldReference:
		w.label(x.Label)
		if x.Optional {
			w.string("?")
		}

	case *adt.ValueReference:
		w.label(x.Label)

	case *adt.LabelReference:
		if x.Src == nil {
			w.string("LABEL")
		} else {
			w.string(x.Src.Name)
		}

	case *adt.DynamicReference:
		w.node(x.Label)

	case *adt.ImportReference:
		w.label(x.ImportPath)

	case *adt.LetReference:
		w.ident(x.Label)

	case *adt.Conjunction:
		if w.compactBuiltins {
			if name := compile.MatchBuiltinRange(x); name != "" {
				w.string(name)
				break
			}
		}
		for i, c := range x.Values {
			if i > 0 {
				w.string(" & ")
			}
			w.node(c)
		}

	case *adt.ConjunctGroup:
		for i, c := range *x {
			if i > 0 {
				w.string(" & ")
			}
			w.node(c.Expr())
		}

	case *adt.Disjunction:
		for i, c := range x.Values {
			if i > 0 {
				w.string(" | ")
			}
			if i < x.NumDefaults {
				w.string("*")
			}
			w.node(c)
		}

	default:
		w.fullNode(n)
	}
}
