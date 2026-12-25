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
	"fmt"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/internal/core/adt"
)

const (
	openTuple  = "\u3008"
	closeTuple = "\u3009"
)

// Config configures how [AppendNode] and [NodeString] render an ADT node.
// A nil *Config is treated as a zero-value Config.
type Config struct {
	// Cwd is used to shorten file paths in rendered error messages,
	// so that paths are printed relative to Cwd.
	Cwd string

	// Compact selects single-line output without indentation or newlines.
	// Error arguments are always rendered compactly, regardless of this flag.
	Compact bool

	// CompactBuiltins, when set together with Compact, collapses conjunctions
	// that precisely represent a predeclared ranged numeric type back to that
	// name (e.g. {int, >=-128, <=127} renders as "int8"). It is always enabled
	// when rendering error arguments.
	CompactBuiltins bool

	// Raw, when set in combination with Compact, prints a Vertex as the
	// conjunction of its original conjuncts rather than its evaluated value,
	// unless the Vertex already holds concrete data.
	Raw bool

	// ExpandLetExpr causes the expression of a let reference to be printed
	// inline after the reference. Note that this may result in large outputs;
	// use with care. Only applies if Compact is false.
	ExpandLetExpr bool

	// ShowConjuncts causes conjuncts to be printed even when there is a
	// concrete BaseValue. This is useful for debugging wire format round-trips
	// where conjuncts should be preserved.
	ShowConjuncts bool
}

// AppendNode appends a string representation of the node to dst and returns
// the extended buffer.
func AppendNode(dst []byte, i adt.StringIndexer, n adt.Node, config *Config) []byte {
	if config == nil {
		config = &Config{}
	}
	p := printer{
		dst:             dst,
		index:           i,
		cfg:             config,
		compact:         config.Compact,
		compactBuiltins: config.CompactBuiltins,
	}
	p.node(n)
	return p.dst
}

// NodeString returns a string representation of the given node.
// The StringIndexer value i is used to translate elements of n to strings.
// Commonly available implementations of StringIndexer include *adt.OpContext
// and *runtime.Runtime.
func NodeString(i adt.StringIndexer, n adt.Node, config *Config) string {
	var buf [128]byte
	return string(AppendNode(buf[:0], i, n, config))
}

type printer struct {
	dst             []byte
	index           adt.StringIndexer
	indent          []byte
	cfg             *Config
	compact         bool // copied from config.Compact
	compactBuiltins bool // copied from config.CompactBuiltins

	// keep track of vertices to avoid cycles.
	stack []*adt.Vertex

	// cyclic is set when a vertex is not printed as it is already on stack.
	cyclic bool

	// modes:
	// - show vertex
	// - show original conjuncts
	// - show unevaluated
	// - auto
}

// ReplaceArg implements [errors.Config.Printer]. It wraps each node argument
// in a formatter holding w, passing down its stack of vertices for cycle
// detection, as any node may reach a vertex being printed.
func (w *printer) ReplaceArg(arg any) (replacement any, replaced bool) {
	var x adt.Node
	switch v := arg.(type) {
	case adt.Node:
		x = v
	case adt.Formatter:
		x = v.X
	case errors.Error:
		// Wrap errors to ensure they are formatted with our printer,
		// which enables cycle detection in nested error formatting.
		return errorFormatter{p: w, err: v}, true
	}

	if x == nil {
		return arg, false
	}
	return formatter{p: w, x: x}, true
}

type formatter struct {
	p *printer
	x adt.Node
}

func (f formatter) String() string {
	p := printer{
		dst:             make([]byte, 0, 128),
		index:           f.p.index,
		cfg:             f.p.cfg,
		compact:         true, // Always compact for error arguments.
		compactBuiltins: true,
		stack:           f.p.stack,
	}
	p.node(f.x)
	if p.cyclic {
		f.p.cyclic = true
	}
	return string(p.dst)
}

// errorFormatter wraps an error to ensure it is formatted with a printer
// that supports cycle detection.
type errorFormatter struct {
	p   *printer
	err errors.Error
}

func (f errorFormatter) String() string {
	cfg := &errors.Config{Printer: f.p}
	return errors.StringWithConfig(f.err, cfg)
}

func (w *printer) string(s string) {
	if !w.compact && len(w.indent) > 0 {
		// Indent each line after the first.
		for {
			i := strings.IndexByte(s, '\n')
			if i < 0 {
				break
			}
			w.dst = append(w.dst, s[:i+1]...)
			w.dst = append(w.dst, w.indent...)
			s = s[i+1:]
		}
	}
	w.dst = append(w.dst, s...)
}

func (w *printer) int(i int64) {
	w.dst = strconv.AppendInt(w.dst, i, 10)
}

func (w *printer) label(f adt.Feature) {
	switch {
	case f.IsHidden():
		ident := f.IdentString(w.index)
		if pkgName := f.PkgID(w.index); pkgName != "_" {
			ident = fmt.Sprintf("%s(%s)", ident, pkgName)
		}
		w.string(ident)

	case f.IsLet():
		// Omit the runtime identifier, which depends on process history,
		// so lets from different runtimes may print alike.
		name, id, _ := strings.Cut(f.RawString(w.index), "\x00")
		id, _, _ = strings.Cut(id, "\x00")
		w.string(name + "#" + id)

	default:
		w.string(f.SelectorString(w.index))
	}
}

func (w *printer) ident(f adt.Feature) {
	w.string(f.IdentString(w.index))
}

func (w *printer) path(v *adt.Vertex) {
	if p := v.Parent; p != nil && p.Label != 0 {
		w.path(v.Parent)
		w.string(".")
	}
	w.label(v.Label)
}

func (w *printer) shared(v *adt.Vertex) {
	w.string("~(")
	w.path(v)
	w.string(")")
}

// printShared prints a reference to a structure-shared node that is a value
// of v, if it is a shared node. It reports the dereferenced node and whether
// the node was printed.
func (w *printer) printShared(v0 *adt.Vertex) (x *adt.Vertex, ok bool) {
	// If a shared node was part of a disjunction, it will still be wrapped
	// in a disjunct Vertex.
	// Similarly, a shared node should never point to a disjunct directly,
	// but rather to the original arc that subsequently points to a
	// disjunct.
	v0 = v0.DerefDisjunct()
	_, ok = v0.BaseValue.(*adt.Vertex)
	v1 := v0.DerefValue()
	useReference := v0.IsShared && !v1.Internal()
	// NOTE(debug): use this line instead of the following to expand shared
	// cases where it is safe to do so.
	// if useReference && isCyclic && ok && len(v.Arcs) > 0 {
	if useReference && ok && len(v1.Arcs) > 0 {
		w.shared(v1)
		return v1, true
	}
	return v1, false
}

func (w *printer) pushVertex(v *adt.Vertex) bool {
	if slices.Contains(w.stack, v) {
		w.cyclic = true
		w.string("value at path '")
		w.path(v)
		w.string("'")
		return false
	}
	w.stack = append(w.stack, v)
	return true
}

func (w *printer) popVertex() {
	w.stack = w.stack[:len(w.stack)-1]
}

// TODO: always print path? We allow a choice for keeping the error diff at a
// minimum.
func (w *printer) shortError(errs errors.Error, omitPath bool) {
	w.string(errors.StringWithConfig(errs, &errors.Config{
		Cwd:      w.cfg.Cwd,
		ToSlash:  true,
		OmitPath: omitPath,
		Printer:  w.errPrinter(),
	}))
}

// errPrinter returns the printer whose stack an error message's arguments
// are printed with. A message in the non-compact tree gets its own stack,
// so that it prints the same anywhere in the tree.
func (w *printer) errPrinter() *printer {
	if w.compact {
		return w
	}
	return &printer{index: w.index, cfg: w.cfg}
}

func (w *printer) interpolation(x *adt.Interpolation) {
	quote := `"`
	if x.K == adt.BytesKind {
		quote = `'`
	}
	w.string(quote)
	for i := 0; i < len(x.Parts); i += 2 {
		switch x.K {
		case adt.StringKind:
			if s, ok := x.Parts[i].(*adt.String); ok {
				w.string(s.Str)
			} else {
				w.string("<bad string>")
			}
		case adt.BytesKind:
			if s, ok := x.Parts[i].(*adt.Bytes); ok {
				w.dst = append(w.dst, s.B...)
			} else {
				w.string("<bad bytes>")
			}
		}
		if i+1 < len(x.Parts) {
			w.string(`\(`)
			w.node(x.Parts[i+1])
			w.string(`)`)
		}
	}
	w.string(quote)
}

// fn prints a function literal: its signature and, for a function value,
// its body.
func (w *printer) fn(x *adt.Function) {
	if x == nil {
		w.string("func")
		return
	}
	w.string("func(")
	for i, p := range x.Params {
		if i > 0 {
			w.string(", ")
		}
		if p.Label != adt.InvalidLabel {
			w.label(p.Label)
			switch p.ArcType {
			case adt.ArcRequired:
				w.string("!")
			case adt.ArcOptional:
				w.string("?")
			}
			w.string(": ")
		}
		if p.Value != nil {
			w.node(p.Value)
		} else {
			w.string("_")
		}
		if p.Default != nil {
			w.string(" = ")
			w.node(p.Default)
		}
	}
	if x.Open {
		if len(x.Params) > 0 {
			w.string(", ")
		}
		w.string("...")
	}
	w.string(")")
	if x.Ret != nil {
		w.string(" -> ")
		w.node(x.Ret)
	}
	if x.Body != nil {
		// In compact mode — used, among others, for rendering error message
		// arguments — the body is elided: it can be arbitrarily large and
		// the signature identifies the function.
		if w.compact {
			w.string(": ...")
		} else {
			w.string(": ")
			w.node(x.Body)
		}
	}
}

// funcValue prints a function value or type together with the function
// types it was unified with, as a conjunction of all recorded signatures.
func (w *printer) funcValue(x *adt.FuncValue) {
	w.fn(x.Fn)
	for _, t := range x.Types {
		w.string(" & ")
		w.fn(t.Fn)
	}
}

func (w *printer) arg(n adt.Node) {
	if x, ok := n.(*adt.Vertex); ok {
		if x.Label != adt.InvalidLabel {
			w.path(x)
			return
		}
	}
	w.node(n)
}

func (w *printer) node(n adt.Node) {
	if w.compact {
		w.compactNode(n)
	} else {
		w.fullNode(n)
	}
}

// numString renders n the way its kind reads back: a float always carries a
// decimal point or an exponent, so that it is not mistaken for an integer.
// An integer's decimal never has a fractional part, so it needs no such care.
func numString(n *adt.Num) string {
	s := n.X.String()
	if n.K&adt.IntKind == 0 && !strings.ContainsAny(s, "eE.") {
		s += ".0"
	}
	return s
}

// fullNode prints a node over multiple lines where needed. It also prints
// those nodes whose form does not depend on whether the output is compact.
func (w *printer) fullNode(n adt.Node) {
	switch x := n.(type) {
	case *adt.Vertex:
		x, ok := w.printShared(x)
		if ok || !w.pushVertex(x) {
			return
		}
		defer w.popVertex()

		var kind adt.Kind
		if x.BaseValue != nil {
			kind = x.BaseValue.Kind()
		}

		w.dst = append(w.dst, '(')
		// TODO: replace with showing full closedness data.
		if x.IsClosedList() || x.IsClosedStruct() {
			if kind == adt.ListKind || kind == adt.StructKind {
				w.dst = append(w.dst, '#')
			}
		}
		w.dst = append(w.dst, kind.String()...)
		w.dst = append(w.dst, "){"...)

		saved := len(w.indent)
		w.indent = append(w.indent, "  "...)
		defer func() { w.indent = w.indent[:saved] }()

		switch v := x.BaseValue.(type) {
		case nil:
		case *adt.Bottom:
			// TODO: reuse bottom.
			saved := len(w.indent)
			w.indent = append(w.indent, "// "...)
			w.string("\n")
			w.dst = fmt.Appendf(w.dst, "[%v]", v.Code)
			if !v.ChildError || len(x.Arcs) == 0 {
				msg := errors.Details(v.Err, &errors.Config{
					Cwd:     w.cfg.Cwd,
					ToSlash: true,
					Printer: w.errPrinter(),
				})
				msg = strings.TrimSpace(msg)
				if msg != "" {
					w.string(" ")
					w.string(msg)
				}

				// TODO: we could consider removing CycleError here. It does
				// seem safer, however, as sometimes structural cycles are
				// detected as regular cycles.
				// Alternatively, we could consider to never report arcs if
				// there is any error.
				if v.Code == adt.CycleError || v.Code == adt.StructuralCycleError {
					goto endVertex
				}
			}
			w.indent = w.indent[:saved]

		case *adt.StructMarker, *adt.ListMarker:
			// if len(x.Arcs) == 0 {
			// 	// w.string("}")
			// 	// return
			// }

		case adt.Value:
			if len(x.Arcs) == 0 && !(w.cfg.ShowConjuncts && len(x.Conjuncts) > 0) {
				w.string(" ")
				w.node(v)
				w.string(" }")
				return
			}
			w.string("\n")
			w.node(v)
		}

		for _, a := range x.Arcs {
			if a.ArcType == adt.ArcNotPresent {
				continue
			}
			if a.Label.IsLet() {
				w.string("\n")
				w.string("let ")
				w.label(a.Label)
				if a.MultiLet {
					w.string("multi")
				}
				w.string(" = ")
				if c := a.ConjunctAt(0); a.MultiLet {
					w.node(c.Expr())
					continue
				}
				w.node(a)
			} else {
				w.string("\n")
				w.label(a.Label)
				w.string(a.ArcType.Suffix())
				w.string(": ")
				w.node(a)
			}
		}

		if x.BaseValue == nil || (w.cfg.ShowConjuncts && len(x.Conjuncts) > 0) {
			w.indent = append(w.indent, "// "...)
			w.string("// ")
			if x.BaseValue != nil {
				w.string("Conjuncts: ")
			}
			for i, c := range x.Conjuncts {
				if c.CloseInfo.FromDef || c.CloseInfo.FromEmbed {
					w.string("[")
					if c.CloseInfo.FromDef {
						w.string("d")
					}
					if c.CloseInfo.FromEmbed {
						w.string("e")
					}
					w.string("]")
				}
				if i > 0 {
					w.string(" & ")
				}
				w.node(c.Elem()) // TODO: also include env?
			}
		}

	endVertex:

		w.indent = w.indent[:saved]
		w.string("\n")
		w.string("}")

	case *adt.StructMarker:
		w.string("struct")

	case *adt.ListMarker:
		w.string("list")

	case *adt.StructLit:
		if len(x.Decls) == 0 {
			w.string("{}")
			break
		}
		w.string("{")
		w.indent = append(w.indent, "  "...)
		for _, d := range x.Decls {
			w.string("\n")
			w.node(d)
		}
		w.indent = w.indent[:len(w.indent)-2]
		w.string("\n}")

	case *adt.ListLit:
		if len(x.Elems) == 0 {
			w.string("[]")
			break
		}
		w.string("[")
		w.indent = append(w.indent, "  "...)
		for _, d := range x.Elems {
			w.string("\n")
			w.node(d)
			w.string(",")
		}
		w.indent = w.indent[:len(w.indent)-2]
		w.string("\n]")

	case *adt.Field:
		w.label(x.Label)
		w.string(x.ArcType.Suffix())
		w.string(":")
		w.string(" ")
		w.node(x.Value)

	case *adt.LetField:
		w.string("let ")
		w.label(x.Label)
		if x.IsMulti {
			w.string("multi")
		}
		w.string(" = ")
		w.node(x.Value)

	case *adt.BulkOptionalField:
		w.string("[")
		w.node(x.Filter)
		w.string("]: ")
		w.node(x.Value)

	case *adt.DynamicField:
		w.node(x.Key)
		w.string(x.ArcType.Suffix())
		w.string(": ")
		w.node(x.Value)

	case *adt.Ellipsis:
		w.string("...")
		if x.Value != nil {
			w.node(x.Value)
		}

	case *adt.Bottom:
		w.string(`_|_`)
		if x.Err != nil {
			w.string("(")
			w.shortError(x.Err, true)
			w.string(")")
		}

	case *adt.Null:
		w.string("null")

	case *adt.Bool:
		w.dst = strconv.AppendBool(w.dst, x.B)

	case *adt.Num:
		w.string(numString(x))

	case *adt.String:
		w.dst = literal.String.Append(w.dst, x.Str)

	case *adt.Bytes:
		w.dst = literal.Bytes.Append(w.dst, string(x.B))

	case *adt.Top:
		w.string("_")

	case *adt.BasicType:
		w.string(x.K.String())

	case *adt.BoundExpr:
		w.string(x.Op.String())
		w.node(x.Expr)

	case *adt.BoundValue:
		w.string(x.Op.String())
		w.node(x.Value)

	case *adt.NodeLink:
		w.string(openTuple)
		for i, f := range x.Node.Path() {
			if i > 0 {
				w.string(".")
			}
			w.label(f)
		}
		w.string(closeTuple)

	case *adt.FieldReference:
		w.string(openTuple)
		w.int(int64(x.UpCount))
		w.string(";")
		w.label(x.Label)
		w.string(closeTuple)
		if x.Optional {
			w.string("?")
		}

	case *adt.ValueReference:
		w.string(openTuple)
		w.int(int64(x.UpCount))
		w.string(closeTuple)

	case *adt.LabelReference:
		w.string(openTuple)
		w.int(int64(x.UpCount))
		w.string(";-")
		w.string(closeTuple)

	case *adt.DynamicReference:
		w.string(openTuple)
		w.int(int64(x.UpCount))
		w.string(";(")
		w.node(x.Label)
		w.string(")")
		w.string(closeTuple)

	case *adt.ImportReference:
		w.string(openTuple + "import;")
		w.label(x.ImportPath)
		w.string(closeTuple)

	case *adt.LetReference:
		w.string(openTuple)
		w.int(int64(x.UpCount))
		w.string(";let ")
		w.label(x.Label)
		w.string(closeTuple)
		if w.cfg.ExpandLetExpr {
			w.string("=>")
			w.node(x.X)
		}

	case *adt.SelectorExpr:
		w.node(x.X)
		w.string(".")
		w.label(x.Sel)
		if x.Optional {
			w.string("?")
		}

	case *adt.IndexExpr:
		w.node(x.X)
		w.string("[")
		w.node(x.Index)
		w.string("]")
		if x.Optional {
			w.string("?")
		}

	case *adt.SliceExpr:
		w.node(x.X)
		w.string("[")
		if x.Lo != nil {
			w.node(x.Lo)
		}
		w.string(":")
		if x.Hi != nil {
			w.node(x.Hi)
		}
		if x.Stride != nil {
			w.string(":")
			w.node(x.Stride)
		}
		w.string("]")

	case *adt.Interpolation:
		w.interpolation(x)

	case *adt.UnaryExpr:
		w.string(x.Op.String())
		w.node(x.X)

	case *adt.BinaryExpr:
		w.string("(")
		w.node(x.X)
		w.string(" ")
		w.string(x.Op.String())
		w.string(" ")
		w.node(x.Y)
		w.string(")")

	case *adt.OpenExpr:
		w.node(x.X)
		w.string("...")

	case *adt.Function:
		w.fn(x)

	case *adt.FuncValue:
		w.funcValue(x)

	case *adt.FuncCallRef:
		w.string("call")

	case *adt.CallExpr:
		w.node(x.Fun)
		w.string("(")
		for i, a := range x.Args {
			if i > 0 {
				w.string(", ")
			}
			if i < len(x.ArgLabels) && x.ArgLabels[i] != adt.InvalidLabel {
				w.string(x.ArgLabels[i].SelectorString(w.index))
				w.string(": ")
			}
			w.arg(a)
		}
		w.string(")")

	case *adt.Builtin:
		if x.Package != 0 {
			w.label(x.Package)
			w.string(".")
		}
		w.string(x.Name)

	case *adt.BuiltinValidator:
		if x.Builtin.ValidatorNoSelf && x.Src != nil {
			// The arguments are unevaluated expressions kept in the call.
			w.node(x.Src)
			break
		}
		w.node(x.Builtin)
		w.string("(")
		for i, a := range x.Args {
			if i > 0 {
				w.string(", ")
			}
			w.arg(a)
		}
		w.string(")")

	case *adt.DisjunctionExpr:
		w.string("(")
		for i, a := range x.Values {
			if i > 0 {
				w.string("|")
			}
			// Disjunct
			if a.Default {
				w.string("*")
			}
			w.node(a.Val)
		}
		w.string(")")

	case *adt.Conjunction:
		w.string("&(")
		for i, c := range x.Values {
			if i > 0 {
				w.string(", ")
			}
			w.node(c)
		}
		w.string(")")

	case *adt.ConjunctGroup:
		w.string("&[")
		for i, c := range *x {
			if i > 0 {
				w.string(", ")
			}
			w.node(c.Expr())
		}
		w.string("]")

	case *adt.Disjunction:
		w.string("|(")
		for i, c := range x.Values {
			if i > 0 {
				w.string(", ")
			}
			if i < x.NumDefaults {
				w.string("*")
			}
			w.node(c)
		}
		w.string(")")

	case *adt.Comprehension:
		for _, c := range x.Clauses {
			w.node(c)
		}
		w.node(adt.ToExpr(x.Value))
		if x.Fallback != nil {
			w.string(" else ")
			w.node(x.Fallback)
		}

	case *adt.ForClause:
		w.string("for ")
		w.ident(x.Key)
		w.string(", ")
		w.ident(x.Value)
		w.string(" in ")
		w.node(x.Src)
		w.string(" ")

	case *adt.IfClause:
		w.string("if ")
		w.node(x.Condition)
		w.string(" ")

	case *adt.LetClause:
		w.string("let ")
		w.ident(x.Label)
		w.string(" = ")
		w.node(x.Expr)
		w.string(" ")

	case *adt.TryClause:
		w.string("try ")
		if x.Label != adt.InvalidLabel {
			// Assignment form: try x = expr
			w.ident(x.Label)
			w.string(" = ")
			w.node(x.Expr)
			w.string(" ")
		}

	default:
		panic(fmt.Sprintf("unknown type %T", x))
	}
}
