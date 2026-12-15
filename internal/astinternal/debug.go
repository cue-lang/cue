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

package astinternal

import (
	"fmt"
	gotoken "go/token"
	"reflect"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
)

// AppendDebug writes a multi-line Go-like representation of a syntax tree node,
// including node position information and any relevant Go types.
func AppendDebug(dst []byte, node ast.Node, config DebugConfig) []byte {
	if config.Filename == nil {
		config.Filename = func(name string) string { return name }
	}
	d := &debugPrinter{
		cfg: config,
		buf: dst,
	}
	if config.IncludeNodeRefs {
		d.nodeRefs = make(map[ast.Node]int)
		d.addNodeRefs(reflect.ValueOf(node))
	}
	if d.value(reflect.ValueOf(node), nil) {
		d.newline()
	}
	return d.buf
}

// DebugConfig configures the behavior of [AppendDebug].
type DebugConfig struct {
	// Filter is called before each value in a syntax tree.
	// Values for which the function returns false are omitted.
	Filter func(reflect.Value) bool

	// OmitEmpty causes empty strings, empty structs, empty lists,
	// nil pointers, invalid positions, and missing tokens to be omitted.
	OmitEmpty bool

	// IncludeNodeRefs causes a Node reference in an identifier
	// to indicate which (if any) ast.Node it refers to.
	IncludeNodeRefs bool

	// IncludePointers causes all nodes to be printed with their pointer
	// values; setting this also implies [DebugConfig.IncludeNodeRefs]
	// and references will be printed as pointers.
	IncludePointers bool

	// AllPositions causes all [ast.Node] implementations to emit their start
	// and end positions.
	AllPositions bool

	// Filename, if set, rewrites [ast.File.Filename]
	// and the filenames in positions before they are printed.
	Filename func(string) string
}

type debugPrinter struct {
	buf      []byte
	cfg      DebugConfig
	level    int
	nodeRefs map[ast.Node]int
	refID    int
}

// value produces the given value, omitting type information if
// its type is the same as implied type. It reports whether
// anything was produced.
func (d *debugPrinter) value(v reflect.Value, impliedType reflect.Type) bool {
	start := d.pos()
	d.value0(v, impliedType)
	return d.pos() > start
}

func (d *debugPrinter) value0(v reflect.Value, impliedType reflect.Type) {
	if d.cfg.Filter != nil && !d.cfg.Filter(v) {
		return
	}
	// Skip over interfaces and pointers, stopping early if nil.
	concreteType := v.Type()
	refName := ""
	var startPos, endPos token.Pos
	ptrVal := uintptr(0)
	for {
		k := v.Kind()
		if k != reflect.Interface && k != reflect.Pointer {
			break
		}
		if v.IsNil() {
			if !d.cfg.OmitEmpty {
				d.buf = append(d.buf, "nil"...)
			}
			return
		}
		if k == reflect.Pointer {
			if n, ok := reflect.TypeAssert[ast.Node](v); ok {
				ptrVal = v.Pointer()
				if id, ok := d.nodeRefs[n]; ok {
					refName = refIDToName(id)
				}
				startPos, endPos = n.Pos(), n.End()
			}
		}
		v = v.Elem()
		if k == reflect.Interface {
			// For example, *ast.Ident can be the concrete type behind an ast.Expr.
			concreteType = v.Type()
		}
	}

	if d.cfg.OmitEmpty && v.IsZero() {
		return
	}

	// The cases below append directly rather than use fmt,
	// and use TypeAssert to avoid the copies that Interface makes,
	// as this printer is used on large syntax trees.
	t := v.Type()
	// Simple types which can stringify themselves.
	if p, ok := reflect.TypeAssert[token.Pos](v); ok {
		d.buf = append(d.buf, t.String()...)
		d.buf = append(d.buf, '(')
		d.buf = strconv.AppendQuote(d.buf, d.position(p).String())
		// Show relative positions too, if there are any, as they affect formatting.
		if p.HasRelPos() {
			d.buf = append(d.buf, ", "...)
			d.buf = append(d.buf, p.RelPos().String()...)
		}
		d.buf = append(d.buf, ')')
		return
	}
	if tok, ok := reflect.TypeAssert[token.Token](v); ok {
		if d.cfg.OmitEmpty && tok == token.ILLEGAL {
			// ILLEGAL is the zero value, meaning "no token".
			return
		}
		d.buf = append(d.buf, t.String()...)
		d.buf = append(d.buf, '(')
		d.buf = strconv.AppendQuote(d.buf, tok.String())
		d.buf = append(d.buf, ')')
		return
	}

	switch t.Kind() {
	default:
		// We assume all other kinds are basic in practice, like string or bool.
		if t.PkgPath() != "" {
			// Mention defined and non-predeclared types, for clarity.
			d.buf = append(d.buf, t.String()...)
			d.buf = append(d.buf, '(')
			d.basicValue(v)
			d.buf = append(d.buf, ')')
		} else {
			d.basicValue(v)
		}

	case reflect.Slice, reflect.Struct:
		valueStart := d.pos()
		// We print the concrete type when it differs from an implied type.
		if concreteType != impliedType {
			d.buf = append(d.buf, concreteType.String()...)
		}
		if d.cfg.IncludePointers {
			if ptrVal != 0 {
				d.printf("@%#x", ptrVal)
			}
		} else if refName != "" {
			d.printf("@%s", refName)
		}
		if d.cfg.AllPositions && startPos.IsValid() {
			d.printf("[%v]", d.positionRange(startPos, endPos))
		}
		d.buf = append(d.buf, '{')
		d.level++
		var anyElems bool
		if t.Kind() == reflect.Slice {
			anyElems = d.sliceElems(v, t.Elem())
		} else {
			anyElems = d.structFields(v)
		}
		d.level--
		if !anyElems && d.cfg.OmitEmpty {
			d.truncate(valueStart)
		} else {
			if anyElems {
				d.newline()
			}
			d.buf = append(d.buf, '}')
		}
	}
}

func (d *debugPrinter) basicValue(v reflect.Value) {
	switch v.Kind() {
	case reflect.String:
		d.buf = strconv.AppendQuote(d.buf, v.String())
	case reflect.Bool:
		d.buf = strconv.AppendBool(d.buf, v.Bool())
	default:
		d.printf("%#v", v.Interface())
	}
}

// positionRange returns a string representing the range
// of positions between p0 and p1, as returned
// by [ast.Node.Pos] and [ast.Node.End] respectively.
func (d *debugPrinter) positionRange(p0, p1 token.Pos) string {
	if !p1.IsValid() {
		return d.position(p0).String()
	}
	pos0, pos1 := d.position(p0), d.position(p1)
	if pos1.Filename != pos0.Filename {
		return fmt.Sprintf("%v,%v", pos0, pos1)
	}
	var buf strings.Builder
	if len(pos0.Filename) != 0 {
		buf.WriteString(pos0.Filename)
		buf.WriteString(":")
	}
	fmt.Fprintf(&buf, "%d:%d,%d:%d", pos0.Line, pos0.Column, pos1.Line, pos1.Column)
	return buf.String()
}

func (d *debugPrinter) position(p token.Pos) token.Position {
	pos := p.Position()
	pos.Filename = d.cfg.Filename(pos.Filename)
	return pos
}

func (d *debugPrinter) sliceElems(v reflect.Value, elemType reflect.Type) (anyElems bool) {
	for i := 0; i < v.Len(); i++ {
		ev := v.Index(i)
		elemStart := d.pos()
		d.newline()
		// Note: a slice literal implies the type of its elements
		// so we can avoid mentioning the type
		// of each element if it matches.
		if d.value(ev, elemType) {
			anyElems = true
		} else {
			d.truncate(elemStart)
		}
	}
	return anyElems
}

func (d *debugPrinter) structFields(v reflect.Value) (anyElems bool) {
	for f, fv := range v.Fields() {
		if !gotoken.IsExported(f.Name) {
			continue
		}
		if f.Name == "Node" {
			nodeVal := fv
			if (!d.cfg.IncludeNodeRefs && !d.cfg.IncludePointers) || nodeVal.IsNil() {
				continue
			}
			d.newline()
			if d.cfg.IncludePointers {
				if nodeVal.Kind() == reflect.Interface {
					nodeVal = nodeVal.Elem()
				}
				d.printf("Node: @%#v (%v)", nodeVal.Pointer(), nodeVal.Elem().Type())
			} else {
				d.printf("Node: @%s (%v)", refIDToName(d.nodeRefs[nodeVal.Interface().(ast.Node)]), nodeVal.Elem().Type())
			}
			continue
		}
		switch f.Name {
		// These fields are cyclic, and they don't represent the syntax anyway.
		case "Scope", "Unresolved":
			continue
		}
		if f.Name == "Filename" && v.Type() == reflect.TypeFor[ast.File]() {
			fv = reflect.ValueOf(d.cfg.Filename(fv.String()))
		}
		elemStart := d.pos()
		d.newline()
		d.buf = append(d.buf, f.Name...)
		d.buf = append(d.buf, ": "...)
		if d.value(fv, nil) {
			anyElems = true
		} else {
			d.truncate(elemStart)
		}
	}
	if val, ok := reflect.TypeAssert[ast.Node](v.Addr()); ok {
		// Comments attached to a node aren't a regular field, but are still useful.
		// The majority of nodes won't have comments, so skip them when empty.
		if comments := ast.Comments(val); len(comments) > 0 {
			anyElems = true
			d.newline()
			d.printf("Comments: ")
			d.value(reflect.ValueOf(comments), nil)
		}
	}
	return anyElems
}

func (d *debugPrinter) printf(format string, args ...any) {
	d.buf = fmt.Appendf(d.buf, format, args...)
}

func (d *debugPrinter) newline() {
	d.buf = append(d.buf, '\n')
	for range d.level {
		d.buf = append(d.buf, '\t')
	}
}

func (d *debugPrinter) pos() int {
	return len(d.buf)
}

func (d *debugPrinter) truncate(pos int) {
	d.buf = d.buf[:pos]
}

// addNodeRefs does a first pass over the value looking for
// [ast.Ident] nodes that refer to other nodes.
// This means when we find such a node, we can include
// an anchor name for it
func (d *debugPrinter) addNodeRefs(v reflect.Value) {
	// Skip over interfaces and pointers, stopping early if nil.
	for ; v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer; v = v.Elem() {
		if v.IsNil() {
			return
		}
	}

	t := v.Type()
	switch v := v.Interface().(type) {
	case token.Pos, token.Token:
		// Simple types which can't contain an ast.Node.
		return
	case ast.Ident:
		if v.Node != nil {
			if _, ok := d.nodeRefs[v.Node]; !ok {
				d.refID++
				d.nodeRefs[v.Node] = d.refID
			}
		}
		return
	}

	switch t.Kind() {
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			d.addNodeRefs(v.Index(i))
		}
	case reflect.Struct:
		for f, fv := range v.Fields() {
			if !gotoken.IsExported(f.Name) {
				continue
			}
			switch f.Name {
			// These fields don't point to any nodes that Node can refer to.
			case "Scope", "Node", "Unresolved":
				continue
			}
			d.addNodeRefs(fv)
		}
	}
}

func refIDToName(id int) string {
	if id == 0 {
		return "unknown"
	}
	return fmt.Sprintf("ref%03d", id)
}

func DebugStr(x interface{}) (out string) {
	if n, ok := x.(ast.Node); ok {
		comments := ""
		for _, g := range ast.Comments(n) {
			comments += DebugStr(g)
		}
		if comments != "" {
			defer func() { out = "<" + comments + out + ">" }()
		}
	}
	switch v := x.(type) {
	case *ast.File:
		out := ""
		out += DebugStr(v.Decls)
		return out

	case *ast.Package:
		out := "package "
		out += DebugStr(v.Name)
		return out

	case *ast.LetClause:
		out := "let "
		out += DebugStr(v.Ident)
		out += "="
		out += DebugStr(v.Expr)
		return out

	case *ast.TryClause:
		out := "try"
		if v.Ident != nil {
			// Assignment form: try x = expr
			out += " " + DebugStr(v.Ident) + " = " + DebugStr(v.Expr)
		}
		// Struct form: body is in Comprehension.Value
		return out

	case *ast.Alias:
		out := DebugStr(v.Ident)
		out += "="
		out += DebugStr(v.Expr)
		return out

	case *ast.BottomLit:
		return "_|_"

	case *ast.BasicLit:
		return v.Value

	case *ast.Interpolation:
		for _, e := range v.Elts {
			out += DebugStr(e)
		}
		return out

	case *ast.EmbedDecl:
		out += DebugStr(v.Expr)
		return out

	case *ast.ImportDecl:
		out := "import "
		if v.Lparen.IsValid() {
			out += "( "
			out += DebugStr(v.Specs)
			out += " )"
		} else {
			out += DebugStr(v.Specs)
		}
		return out

	case *ast.Comprehension:
		out := DebugStr(v.Clauses)
		out += DebugStr(v.Value)
		if v.Fallback != nil {
			// Use "otherwise" for 'for' comprehensions, "else" for 'if'/'try'
			kw := "else"
			if len(v.Clauses) > 1 {
				kw = "otherwise"
			} else if _, ok := v.Clauses[0].(*ast.ForClause); ok {
				kw = "otherwise"
			}
			out += " " + kw + " " + DebugStr(v.Fallback.Body)
		}
		return out

	case *ast.StructLit:
		out := "{"
		if v.Hash.IsValid() {
			out = "#{"
		}
		out += DebugStr(v.Elts)
		out += "}"
		return out

	case *ast.ListLit:
		out := "["
		if v.Hash.IsValid() {
			out = "#["
		}
		out += DebugStr(v.Elts)
		out += "]"
		return out

	case *ast.Ellipsis:
		out := "..."
		if v.Type != nil {
			out += DebugStr(v.Type)
		}
		return out

	case *ast.ForClause:
		out := "for "
		if v.Key != nil {
			out += DebugStr(v.Key)
			out += ": "
		}
		out += DebugStr(v.Value)
		out += " in "
		out += DebugStr(v.Source)
		return out

	case *ast.IfClause:
		out := "if "
		out += DebugStr(v.Condition)
		return out

	case *ast.Field:
		var out strings.Builder
		out.WriteString(DebugStr(v.Label))
		if v.Alias != nil {
			out.WriteString("~")
			if v.Alias.Label != nil {
				// Dual form
				out.WriteString("(")
				out.WriteString(DebugStr(v.Alias.Label))
				out.WriteString(",")
				out.WriteString(DebugStr(v.Alias.Field))
				out.WriteString(")")
			} else {
				// Simple form
				out.WriteString(DebugStr(v.Alias.Field))
			}
		}
		if t := v.Constraint; t != token.ILLEGAL {
			out.WriteString(t.String())
		}
		if v.Value != nil {
			out.WriteString(": ")
			out.WriteString(DebugStr(v.Value))
			for _, a := range v.Attrs {
				out.WriteString(" ")
				out.WriteString(DebugStr(a))
			}
		}
		return out.String()

	case *ast.Attribute:
		return v.Text

	case *ast.Ident:
		return v.Name

	case *ast.SelectorExpr:
		return DebugStr(v.X) + "." + DebugStr(v.Sel)

	case *ast.CallExpr:
		out := DebugStr(v.Fun)
		out += "("
		for i, arg := range v.Args {
			if i > 0 {
				out += sep
			}
			if i < len(v.ArgLabels) && v.ArgLabels[i] != nil {
				out += DebugStr(v.ArgLabels[i])
				out += ": "
			}
			out += DebugStr(arg)
		}
		if v.Ellipsis != token.NoPos {
			if len(v.Args) > 0 {
				out += sep
			}
			out += "..."
		}
		out += ")"
		return out

	case *ast.ParenExpr:
		out := "("
		out += DebugStr(v.X)
		out += ")"
		return out

	case *ast.UnaryExpr:
		return v.Op.String() + DebugStr(v.X)

	case *ast.BinaryExpr:
		out := DebugStr(v.X)
		op := v.Op.String()
		if 'a' <= op[0] && op[0] <= 'z' {
			op = fmt.Sprintf(" %s ", op)
		}
		out += op
		out += DebugStr(v.Y)
		return out

	case *ast.PostfixExpr:
		return DebugStr(v.X) + v.Op.String()

	case []*ast.CommentGroup:
		var a []string
		for _, c := range v {
			a = append(a, DebugStr(c))
		}
		return strings.Join(a, "\n")

	case *ast.CommentGroup:
		str := "["
		if v.Doc {
			str += "d"
		}
		if v.Line {
			str += "l"
		}
		str += strconv.Itoa(int(v.Position))
		var a = []string{}
		for _, c := range v.List {
			a = append(a, c.Text)
		}
		return str + strings.Join(a, " ") + "] "

	case *ast.IndexExpr:
		out := DebugStr(v.X)
		out += "["
		out += DebugStr(v.Index)
		out += "]"
		return out

	case *ast.SliceExpr:
		out := DebugStr(v.X)
		out += "["
		out += DebugStr(v.Low)
		out += ":"
		out += DebugStr(v.High)
		out += "]"
		return out

	case *ast.ImportSpec:
		out := ""
		if v.Name != nil {
			out += DebugStr(v.Name)
			out += " "
		}
		out += DebugStr(v.Path)
		return out

	case *ast.Func:
		params := DebugStr(v.Parameters())
		if v.Ellipsis != token.NoPos {
			if params != "" {
				params += ", "
			}
			params += "..."
		}
		out := fmt.Sprintf("func(%v)", params)
		if v.Ret != nil {
			out += fmt.Sprintf(" -> %v", DebugStr(v.Ret))
		}
		if v.Body != nil {
			out += fmt.Sprintf(": %v", DebugStr(v.Body))
		}
		return out

	case *ast.FuncParam:
		var out string
		if v.Label != nil {
			out = DebugStr(v.Label)
			if v.Alias != nil {
				out += "~"
				if v.Alias.Label != nil {
					out += "("
					out += DebugStr(v.Alias.Label)
					out += ","
					out += DebugStr(v.Alias.Field)
					out += ")"
				} else {
					out += DebugStr(v.Alias.Field)
				}
			}
			if t := v.Constraint; t != token.ILLEGAL {
				out += t.String()
			}
			out += ": "
		}
		out += DebugStr(v.Value)
		if v.Default != nil {
			out += " = "
			out += DebugStr(v.Default)
		}
		for _, a := range v.Attrs {
			out += " "
			out += DebugStr(a)
		}
		return out

	case []*ast.FuncParam:
		if len(v) == 0 {
			return ""
		}
		out := ""
		for _, d := range v {
			out += DebugStr(d)
			out += sep
		}
		return out[:len(out)-len(sep)]

	case []ast.Decl:
		if len(v) == 0 {
			return ""
		}
		out := ""
		for _, d := range v {
			out += DebugStr(d)
			out += sep
		}
		return out[:len(out)-len(sep)]

	case []ast.Clause:
		if len(v) == 0 {
			return ""
		}
		var out strings.Builder
		for _, c := range v {
			out.WriteString(DebugStr(c))
			out.WriteString(" ")
		}
		return out.String()

	case []ast.Expr:
		if len(v) == 0 {
			return ""
		}
		out := ""
		for _, d := range v {
			out += DebugStr(d)
			out += sep
		}
		return out[:len(out)-len(sep)]

	case []*ast.ImportSpec:
		if len(v) == 0 {
			return ""
		}
		out := ""
		for _, d := range v {
			out += DebugStr(d)
			out += sep
		}
		return out[:len(out)-len(sep)]

	default:
		if v == nil {
			return ""
		}
		return fmt.Sprintf("<%T>", x)
	}
}

const sep = ", "
