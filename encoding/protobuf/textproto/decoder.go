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

package textproto

import (
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/encoding/protobuf/pbinternal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/value"

	pbast "github.com/protocolbuffers/txtpbfmt/ast"
	"github.com/protocolbuffers/txtpbfmt/parser"
	"github.com/protocolbuffers/txtpbfmt/unquote"
)

// Option defines options for the decoder.
// There are currently no options.
type Option func(*options)

type options struct {
}

// NewDecoder returns a new [Decoder].
func NewDecoder(option ...Option) *Decoder {
	return &Decoder{}
}

// A Decoder converts textproto to CUE.
type Decoder struct{}

type decoder struct {
	*Decoder

	// Reset on each call
	errs errors.Error
	file *token.File
	m    map[*adt.Vertex]*mapping
}

// Parse parses the given textproto bytes and converts them to a CUE expression,
// using schema as the guideline for conversion using the following rules:
//
//   - the @protobuf attribute is optional, but is necessary for:
//   - interpreting protobuf maps
//   - using a name different from the CUE name
//   - interpreting the well-known types which CUE represents by their
//     JSON mapping, such as a string for google.protobuf.Duration
//   - fields in the textproto that have no corresponding field in
//     schema are ignored, unless they are within such a well-known type
//
// NOTE: the filename is used for associating position information. However,
// currently no position information is associated with the text proto because
// the position information of github.com/protocolbuffers/txtpbfmt is too
// unreliable to be useful.
func (d *Decoder) Parse(schema cue.Value, filename string, b []byte) (ast.Expr, error) {
	dec := decoder{Decoder: d}

	// dec.errs = nil

	f := token.NewFile(filename, -1, len(b))
	f.SetLinesForContent(b)
	dec.file = f

	cfg := parser.Config{}
	nodes, err := parser.ParseWithConfig(b, cfg)
	if err != nil {
		return nil, errors.Newf(token.NoPos, "textproto: %v", err)
	}

	m := dec.parseSchema(schema)
	if dec.errs != nil {
		return nil, dec.errs
	}

	n := dec.decodeMsg(m, nodes)
	if dec.errs != nil {
		return nil, dec.errs
	}

	return n, nil
}

// Don't expose until the protobuf APIs settle down.
// func (d *decoder) Decode(schema cue.Value, textpbfmt) (cue.Value, error) {
// }

type mapping struct {
	children map[string]*fieldInfo

	// unlisted is why some fields of the schema are missing from children,
	// if any are, in which case a field not found there is not ignored.
	unlisted error
}

type fieldInfo struct {
	pbinternal.Info
	msg *mapping
	// keytype, for now

	// wellKnown is the well-known type of the field, if it has one.
	wellKnown string
}

// isMessage reports whether f holds a message or a well-known type,
// which is decoded like one.
func (f *fieldInfo) isMessage() bool {
	return f.wellKnown != "" || f.ValueType == pbinternal.Message
}

// message reports the mapping of the message in f.
// Parsing on first use bounds the parsing of a recursive message by the
// depth of the input.
func (d *decoder) message(f *fieldInfo) *mapping {
	if f.msg == nil {
		f.msg = d.parseSchema(f.Value)
	}
	return f.msg
}

func (d *decoder) addErr(err error) {
	d.errs = errors.Append(d.errs, errors.Promote(err, "textproto"))
}

func (d *decoder) addErrf(pos pbast.Position, format string, args ...interface{}) {
	err := errors.Newf(d.protoPos(pos), "textproto: "+format, args...)
	d.errs = errors.Append(d.errs, err)
}

func (d *decoder) protoPos(p pbast.Position) token.Pos {
	return d.file.Pos(int(p.Byte), token.NoRelPos)
}

// parseSchema reports the mapping used to decode a message with the given
// schema, or nil if its fields cannot be listed.
func (d *decoder) parseSchema(schema cue.Value) *mapping {
	// Key on the referenced message, so that each field referring to a
	// message by name shares its mapping.
	schema = cue.Dereference(schema)
	v := value.Vertex(schema)
	if v == nil {
		return nil
	}

	if d.m == nil {
		d.m = map[*adt.Vertex]*mapping{}
	} else if m, ok := d.m[v]; ok {
		return m
	}
	// A schema whose fields cannot be listed has no mapping.
	d.m[v] = nil

	m := &mapping{children: map[string]*fieldInfo{}}

	// A message with oneofs is a disjunction, whose fields are those of
	// all its parts. As a later field replaces an earlier one of the same
	// name, list the regular fields, then the alternatives of the oneofs,
	// and then the fields of the schema itself, which follow a default or
	// a disjunction resolved by unification.
	alternatives, regular := pbinternal.Parts(schema)
	listed := false
	for i, part := range append([]cue.Value{regular}, alternatives...) {
		if !part.Exists() {
			continue
		}
		// List the fields even if the part is an error, as it is with
		// a validator which only the data can satisfy.
		iter, err := part.Fields(cue.Optional(true))
		if err != nil {
			// A part which is not a struct has no fields.
			if part.IncompleteKind()&cue.StructKind != 0 {
				m.unlisted = err
			}
			continue
		}
		listed = true
		var merged cue.Value
		if i > 0 {
			// The regular fields may constrain those of the alternative.
			merged = pbinternal.Unify(regular, part)
		}
		d.parseFields(m, iter, merged, false)
	}
	// The fields of an unresolved disjunction cannot be listed, in which
	// case those of its parts must be.
	if i, err := schema.Fields(cue.Optional(true)); err == nil {
		d.parseFields(m, i, cue.Value{}, true)
	} else if !listed {
		d.addErr(err)
		return nil
	}

	d.m[v] = m
	return m
}

// parseFields adds the fields of i, which may be nil, to m. A field which
// merged holds as well takes its value from there. A field which cannot be
// decoded is an error if own is set, as for a field of the schema itself,
// and is otherwise left unlisted.
func (d *decoder) parseFields(m *mapping, i *cue.Iterator, merged cue.Value, own bool) {
	for i != nil && i.Next() {
		v := i.Value()
		// Fields which conflict are left to unifying with the schema.
		w := merged.LookupPath(cue.MakePath(i.Selector().Optional()))
		if w.Exists() && w.IncompleteKind() != cue.BottomKind {
			v = w
		}
		info, err := pbinternal.FromValue(i.Selector().Unquoted(), v)
		if err != nil {
			if own {
				d.addErr(err)
			} else {
				m.unlisted = err
			}
			continue
		}
		wellKnown := wellKnownField(&info, v)
		m.children[info.Name] = &fieldInfo{Info: info, wellKnown: wellKnown}
	}
}

func (d *decoder) decodeMsg(m *mapping, n []*pbast.Node) ast.Expr {
	st := &ast.StructLit{}

	var listMap map[string]*ast.ListLit

	// The struct of each map entry decoded so far, by field and key,
	// and those which a later entry with the same key replaced.
	entries := map[[2]string]ast.Expr{}
	replaced := map[ast.Expr]bool{}

	for _, x := range n {
		if x.IsCommentOnly() {
			if cg := addComments(x.PreComments...); cg != nil {
				ast.SetRelPos(cg, token.NewSection)
				st.Elts = append(st.Elts, cg)
				continue
			}
		}
		if m == nil {
			continue
		}
		f, ok := m.children[x.Name]
		if !ok {
			// Ignore unknown fields, unless the field may be one of
			// those which could not be listed.
			if m.unlisted != nil {
				d.addErr(errors.Wrapf(m.unlisted, d.protoPos(x.Start),
					"textproto: cannot decode field %q", x.Name))
			}
			continue
		}

		var value ast.Expr

		switch f.CompositeType {
		default:
			value = d.decodeValue(f, x)

		case pbinternal.List:
			if listMap == nil {
				listMap = make(map[string]*ast.ListLit)
			}

			list := listMap[f.CUEName]
			if list == nil {
				list = &ast.ListLit{}
				listMap[f.CUEName] = list
				value = list
			}

			if !x.ChildrenAsList && (len(x.Values) == 1 || (f.isMessage() && !x.ValuesAsList)) {
				// The only element, not the list holding it.
				y := *x
				y.ValuesAsList = false
				v := d.decodeValue(f, &y)
				if value == nil {
					if cg := addComments(x.PreComments...); cg != nil {
						cg.Doc = true
						ast.AddComment(v, cg)
					}
				}
				if cg := addComments(x.PostValuesComments...); cg != nil {
					cg.Position = 4
					ast.AddComment(v, cg)
				}
				list.Elts = append(list.Elts, v)
				break
			}

			var last ast.Expr
			if x.ChildrenAsList {
				// Handle [{a: 1}, <a: 2>]
				for _, c := range x.Children {
					if c.IsCommentOnly() {
						addListComment(list, last, c.PreComments...)
						continue
					}
					last = d.decodeValue(f, c)
					if cg := addComments(c.PreComments...); cg != nil {
						cg.Doc = true
						ast.AddComment(last, cg)
					}
					list.Elts = append(list.Elts, last)
				}
			} else {
				// Handle [1, 2, 3]
				for _, v := range x.Values {
					if v.Value == "" {
						addListComment(list, last, v.PreComments...)
						continue
					}
					y := pbast.Node{Name: x.Name, Start: x.Start, Values: []*pbast.Value{v}}
					last = d.decodeValue(f, &y)
					list.Elts = append(list.Elts, last)
				}
			}
			addListComment(list, last, x.PostValuesComments...)
			if cg := addComments(x.ClosingBraceComment); cg != nil {
				cg.Line = true
				cg.Position = 4
				ast.AddComment(list, cg)
			}

		case pbinternal.Map:
			// mapValue: {
			//     key: 123
			//     value: "string"
			// }
			if k := len(x.Values); k > 0 {
				d.addErrf(x.Start, "values not allowed for Message type; found %d", k)
			}
			// An empty list holds no entries.
			if (x.ValuesAsList || x.ChildrenAsList) &&
				!slices.ContainsFunc(x.Children, func(c *pbast.Node) bool { return !c.IsCommentOnly() }) {
				continue
			}

			var (
				key *ast.BasicLit
				val ast.Expr
			)

			for _, c := range x.Children {
				if c.IsCommentOnly() {
					continue
				}
				switch c.Name {
				case "key":
					if len(c.Values) != 1 {
						d.addErrf(x.Start, "expected 1 value, found %d", len(c.Values))
						continue
					}
					s := c.Values[0].Value
					// TODO: unquote a string key. Its escapes are not
					// all valid in CUE, such as the octal ones which
					// protoc writes for text which is not ASCII.
					if strings.HasPrefix(s, `"`) {
						key = &ast.BasicLit{Kind: token.STRING, Value: s}
					} else {
						key = ast.NewString(s)
					}

				case "value":
					val = d.decodeValue(f, c)

					if cg := addComments(x.ClosingBraceComment); cg != nil {
						cg.Line = true
						ast.AddComment(val, cg)
					}

				default:
					d.addErrf(c.Start, "unsupported key name %q in map", c.Name)
					continue
				}
			}

			// A key or value left out is the zero value of its type.
			if key == nil {
				switch f.KeyType {
				case pbinternal.String:
					key = ast.NewString("")
				case pbinternal.Bool:
					key = ast.NewString("false")
				default:
					key = ast.NewString("0")
				}
			}
			if val == nil {
				switch {
				case f.wellKnown == "NullValue":
					val = ast.NewNull()
				case f.isMessage():
					val = d.decodeValue(f, &pbast.Node{Start: x.Start})
				default:
					val = zeroValue(f.ValueType)
				}
			}
			value = ast.NewStruct(key, val)

			// Only the last entry with a key is kept.
			id := [2]string{f.CUEName, key.Value}
			if prev, ok := entries[id]; ok {
				replaced[prev] = true
			}
			entries[id] = value
		}

		if value != nil {
			// TODO: convert line number information. However, position
			// information in textpbfmt packages is too wonky to be useful
			f := &ast.Field{
				Label: ast.NewStringLabel(f.CUEName),
				Value: value,
				// Attrs: []*ast.Attribute{{Text: f.attr.}},
			}
			if cg := addComments(x.PreComments...); cg != nil {
				cg.Doc = true
				ast.AddComment(f, cg)
			}
			st.Elts = append(st.Elts, f)
		}
	}

	if len(replaced) > 0 {
		st.Elts = slices.DeleteFunc(st.Elts, func(e ast.Decl) bool {
			field, ok := e.(*ast.Field)
			return ok && replaced[field.Value]
		})
	}
	return st
}

// zeroValue returns the zero value of a scalar type.
func zeroValue(typ pbinternal.ValueType) ast.Expr {
	switch typ {
	case pbinternal.Float:
		return ast.NewLit(token.FLOAT, "0.0")
	case pbinternal.Bool:
		return ast.NewBool(false)
	case pbinternal.String:
		return ast.NewString("")
	case pbinternal.Bytes:
		return ast.NewLit(token.STRING, "''")
	}
	return ast.NewLit(token.INT, "0")
}

// listSyntax reports whether n uses the list syntax, which is an error for
// f, a field holding a single message.
func (d *decoder) listSyntax(f *fieldInfo, n *pbast.Node) bool {
	if !f.isMessage() || (!n.ValuesAsList && !n.ChildrenAsList) {
		return false
	}
	d.addErrf(n.Start, "list syntax for field %q, which is not repeated", n.Name)
	return true
}

// addListComment adds comments after the last element of a list,
// or inside the list if it has no elements yet.
func addListComment(list *ast.ListLit, last ast.Expr, lines ...string) {
	cg := addComments(lines...)
	if cg == nil {
		return
	}
	if last != nil {
		cg.Position = 4
		ast.AddComment(last, cg)
	} else {
		cg.Position = 1
		ast.AddComment(list, cg)
	}
}

func addComments(lines ...string) (cg *ast.CommentGroup) {
	var a []*ast.Comment
	for _, c := range lines {
		if !strings.HasPrefix(c, "#") {
			continue
		}
		a = append(a, &ast.Comment{Text: "//" + c[1:]})
	}
	if a != nil {
		cg = &ast.CommentGroup{List: a}
	}
	return cg
}

func (d *decoder) decodeValue(f *fieldInfo, n *pbast.Node) (x ast.Expr) {
	if d.listSyntax(f, n) {
		return &ast.BottomLit{}
	}
	if f.isMessage() {
		if f.wellKnown != "" {
			x = d.decodeWellKnown(f.wellKnown, n)
		} else {
			if k := len(n.Values); k > 0 {
				d.addErrf(n.Start, "values not allowed for Message type; found %d", k)
			}
			x = d.decodeMsg(d.message(f), n.Children)
		}
		if cg := addComments(n.ClosingBraceComment); cg != nil {
			cg.Line = true
			cg.Position = 4
			ast.AddComment(x, cg)
		}
		return x
	}

	// TODO: adjacent string literals are one string, not many values.
	if len(n.Values) != 1 {
		d.addErrf(n.Start, "expected 1 value, found %d", len(n.Values))
		return &ast.BottomLit{}
	}
	v := n.Values[0]

	defer func() { addValueComments(x, v) }()

	switch f.ValueType {
	case pbinternal.String, pbinternal.Bytes:
		s, _, err := unquote.Unquote(n)
		if err != nil {
			d.addErrf(n.Start, "invalid string or bytes: %v", err)
		}
		if f.ValueType == pbinternal.String {
			s = literal.String.Quote(s)
		} else {
			s = literal.Bytes.Quote(s)
		}
		return &ast.BasicLit{Kind: token.STRING, Value: s}

	case pbinternal.Bool:
		switch v.Value {
		case "true":
			return ast.NewBool(true)

		case "false":
		default:
			d.addErrf(n.Start, "invalid bool %s", v.Value)
		}
		return ast.NewBool(false)

	case pbinternal.Int, pbinternal.Float:
		s := v.Value
		switch s {
		case "inf", "nan":
			// TODO: include message.
			return &ast.BottomLit{}
		}

		var info literal.NumInfo
		if err := literal.ParseNum(s, &info); err != nil {
			var x ast.BasicLit
			if pbinternal.MatchBySymbol(f.Value, s, &x) {
				return &x
			}
			d.addErrf(n.Start, "invalid number %q", s)
			return &ast.BottomLit{}
		}
		if !info.IsInt() {
			return &ast.BasicLit{Kind: token.FLOAT, Value: s}
		}
		return &ast.BasicLit{Kind: token.INT, Value: info.String()}

	default:
		d.addErrf(n.Start, "unsupported type for field %s", f.Name)
		return &ast.BottomLit{}
	}
}

// addValueComments attaches the comments of the scalar v to x.
func addValueComments(x ast.Expr, v *pbast.Value) {
	if cg := addComments(v.PreComments...); cg != nil {
		cg.Doc = true
		ast.AddComment(x, cg)
	}
	if cg := addComments(v.InlineComment); cg != nil {
		cg.Line = true
		cg.Position = 2
		ast.AddComment(x, cg)
	}
}
