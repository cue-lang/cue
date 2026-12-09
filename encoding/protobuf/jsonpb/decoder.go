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

package jsonpb

import (
	"encoding/base64"
	"strings"

	"github.com/cockroachdb/apd/v3"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/encoding/protobuf/pbinternal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/value"
)

// Option is an option.
//
// There are currently no options.
type Option func()

// A Decoder interprets CUE expressions as JSON protobuf encodings
// based on an underlying schema.
//
// It bases the mapping on the underlying CUE type, without consulting Protobuf
// attributes.
//
// Mappings per CUE type:
//
//	for any CUE type:
//	           null is replaced by the default or zero value of the field
//	           if null is not specifically allowed, or omitted if the field
//	           is a member of a oneof.
//	bytes:     if the expression is a string, it is reinterpreted using a
//	           base64 encoding. Either standard or URL-safe base64 encoding
//	           with/without paddings are accepted.
//	int:       string values are interpreted as integers
//	float:     string values are interpreted as numbers, and the values "NaN",
//	           "Infinity", and "-Infinity" are allowed and converted
//	           to corresponding error values.
//	enums:     if a field is of type int and does not have a standard integer
//	           type for its @protobuf attribute, this is assumed to represent
//	           a protobuf enum value. Enum names are converted to integers
//	           by interpreting the definitions of the disjunction constants
//	           as the symbol names.
//	           If CUE uses the string representation for enums, then an
//	           #enumValue integer associated with the string value is used
//	           for the conversion.
//	{}:        JSON objects representing any values will be left as is.
//	           If the CUE type corresponding to the URL can be determined within
//	           the module context it will be unified.
//	time.Time / time.Duration:
//	           left as is
//	_:         left as is.
type Decoder struct {
	schema cue.Value
}

// NewDecoder creates a Decoder for the given schema.
func NewDecoder(schema cue.Value, options ...Option) *Decoder {
	return &Decoder{schema: schema}
}

// RewriteFile modifies file, interpreting it in terms of the given schema
// according to the protocol buffer to JSON mapping defined in the protocol
// buffer spec.
//
// RewriteFile is idempotent, calling it multiple times on an expression gives
// the same result.
//
// A field is omitted by replacing the list of declarations holding it,
// which the caller may share, rather than by modifying the list.
func (d *Decoder) RewriteFile(file *ast.File) error {
	var r rewriter
	file.Decls = r.rewriteDecls(d.schema, file.Decls)
	return r.errs
}

// RewriteExpr modifies expr, interpreting it in terms of the given schema
// according to the protocol buffer to JSON mapping defined in the
// protocol buffer spec.
//
// RewriteExpr is idempotent, calling it multiples times on an expression gives
// the same result.
func (d *Decoder) RewriteExpr(expr ast.Expr) (ast.Expr, error) {
	var r rewriter
	x := r.rewrite(d.schema, expr)
	return x, r.errs
}

type rewriter struct {
	errs errors.Error

	// msgs caches [rewriter.message] by the message a schema refers to,
	// so that each element of a list or level of a recursive message
	// shares one.
	msgs map[msgKey]*message

	// recent caches [rewriter.message] for the last few schemas which
	// are not references, such as the element type of a list.
	recent     [4]recentMsg
	nextRecent int
}

type recentMsg struct {
	key msgKey
	msg *message
}

// A msgKey is a message and whether it is closed where it is used, as
// a definition closes a struct it refers to.
type msgKey struct {
	msg    *adt.Vertex
	closed bool
}

// A message is the schema of a message with oneofs. As it is a disjunction,
// its fields are looked up in its parts; see [pbinternal.Parts].
type message struct {
	alternatives []cue.Value
	regular      cue.Value

	// open reports whether the schema allows any field, in which case
	// an alternative may allow a field it does not hold.
	open bool

	// regularOpen reports whether the regular fields allow any field,
	// and so each alternative does too.
	regularOpen bool

	// fields caches [message.lookup] by label.
	fields map[string]partField
}

type partField struct {
	schema cue.Value
	oneOf  bool
}

// message reports the parts of schema, or nil if it holds no disjunction.
func (r *rewriter) message(schema cue.Value) *message {
	v := value.Vertex(schema)
	if v == nil {
		return nil
	}
	closed := schema.IsClosed()
	// A reference usually shares the value of its message, which finds
	// the message without resolving the reference.
	if m, ok := r.msgs[msgKey{v.DerefValue(), closed}]; ok {
		return m
	}
	msg := cue.Dereference(schema)
	if msg == schema {
		// Any other schema may be a new value each time, such as for
		// each element of a map, so keep only a few of them.
		key := msgKey{v, closed}
		for _, x := range r.recent {
			if x.key == key {
				return x.msg
			}
		}
		m := newMessage(schema, schema)
		r.recent[r.nextRecent] = recentMsg{key, m}
		r.nextRecent = (r.nextRecent + 1) % len(r.recent)
		return m
	}
	key := msgKey{value.Vertex(msg).DerefValue(), closed}
	m, ok := r.msgs[key]
	if !ok {
		if r.msgs == nil {
			r.msgs = map[msgKey]*message{}
		}
		m = newMessage(msg, schema)
		r.msgs[key] = m
	}
	return m
}

// newMessage returns the parts of the message msg as used by schema,
// which may be a reference to it.
func newMessage(msg, schema cue.Value) *message {
	alternatives, regular := pbinternal.Parts(msg)
	if alternatives == nil {
		return nil
	}
	open := schema.Allows(cue.AnyString)
	return &message{
		alternatives: alternatives,
		regular:      regular,
		open:         open,
		regularOpen:  open && regular.Exists() && regular.Allows(cue.AnyString),
		fields:       map[string]partField{},
	}
}

// lookup looks up the schema of the field which sel selects,
// and reports whether it is a member of a oneof.
func (m *message) lookup(sel cue.Selector) (schema cue.Value, oneOf bool) {
	label := sel.Unquoted()
	if f, ok := m.fields[label]; ok {
		return f.schema, f.oneOf
	}
	p := cue.MakePath(sel.Optional())
	var f partField
	// An ellipsis gives any field as _, which says nothing about it.
	if v := m.regular.LookupPath(p); v.Exists() && v.IncompleteKind() != cue.TopKind {
		f.schema = v
	}
	var member cue.Value // the field in an alternative
	holders := 0         // the alternatives which hold or allow the field
	for _, alt := range m.alternatives {
		v := alt.LookupPath(p)
		switch {
		case v.Exists() && v.IncompleteKind() != cue.TopKind:
			member = v
			holders++
		case v.Exists(), m.regularOpen, m.open && alt.Allows(sel):
			holders++
		}
	}
	// The data chooses between the alternatives of a disjunction, so use
	// a field of an alternative only if no other alternative holds it
	// or allows it, as is the case for a member of a oneof.
	if member.Exists() && holders == 1 {
		// The regular fields may constrain the member.
		f = partField{schema: pbinternal.Unify(f.schema, member), oneOf: true}
	}
	m.fields[label] = f
	return f.schema, f.oneOf
}

func (r *rewriter) addErr(err errors.Error) {
	r.errs = errors.Append(r.errs, err)
}

func (r *rewriter) addErrf(p token.Pos, schema cue.Value, format string, args ...interface{}) {
	format = "%s: " + format
	args = append([]interface{}{schema.Path()}, args...)
	r.addErr(errors.Newf(p, format, args...))
}

// rewriteDecls rewrites the fields in decls according to schema, and
// returns decls without the fields to be omitted.
func (r *rewriter) rewriteDecls(schema cue.Value, decls []ast.Decl) []ast.Decl {
	l := fieldLookup{schema: schema}
	l.canLookup, l.hasFields = canLookup(schema)
	var kept []ast.Decl // non-nil once a field is omitted
	for i, d := range decls {
		omit := false
		field, _ := d.(*ast.Field)
		if sel := fieldSelector(field); sel.IsString() {
			var v cue.Value
			if l.canLookup {
				// An optional selector also finds regular fields and
				// pattern constraints.
				v = l.schema.LookupPath(cue.MakePath(sel.Optional()))
			}
			// A message with oneofs holds no fields, yet a pattern
			// constraint beside them may give any field as _, when its
			// parts say more.
			if v.Exists() && (l.hasFields || v.IncompleteKind() != cue.TopKind) {
				field.Value = r.rewrite(v, field.Value)
			} else {
				omit = r.rewriteMember(&l, sel, v, field)
			}
		}
		if omit {
			if kept == nil {
				// Copy the fields to keep, as the caller may share decls.
				kept = append(make([]ast.Decl, 0, len(decls)-1), decls[:i]...)
			}
		} else if kept != nil {
			kept = append(kept, d)
		}
	}
	if kept != nil {
		return kept
	}
	return decls
}

// canLookup reports whether looking up a field in schema can say anything
// about it, as schema holds fields or a pattern constraint, and whether it
// holds fields. A disjunction holds no fields, and a lookup which fails in
// one is costly, while an ellipsis gives any field as _.
func canLookup(schema cue.Value) (ok, hasFields bool) {
	v := value.Vertex(schema)
	if v == nil {
		return false, false
	}
	v = v.DerefValue()
	hasFields = len(v.Arcs) > 0
	return hasFields || v.PatternConstraints != nil, hasFields
}

// A fieldLookup looks up the fields of one message value in its schema.
type fieldLookup struct {
	schema cue.Value

	// canLookup and hasFields are [canLookup] for schema.
	canLookup, hasFields bool

	// msg is [rewriter.message] for schema, if hasMsg is set.
	msg    *message
	hasMsg bool
}

// fieldSelector returns the selector of the label of field, if any.
func fieldSelector(field *ast.Field) cue.Selector {
	if field == nil {
		return cue.Selector{}
	}
	return cue.Label(field.Label)
}

// rewriteMember rewrites the value of the field which sel selects
// according to the parts of its message, as a message with oneofs is
// a disjunction, or else to direct, its schema if a pattern constraint
// gives one. It reports whether field is to be omitted.
func (r *rewriter) rewriteMember(l *fieldLookup, sel cue.Selector, direct cue.Value, field *ast.Field) (omit bool) {
	if !l.hasMsg {
		l.msg, l.hasMsg = r.message(l.schema), true
	}
	v, oneOf := direct, false
	if l.msg != nil {
		if w, ok := l.msg.lookup(sel); w.Exists() {
			v, oneOf = w, ok
		}
	}
	if !v.Exists() {
		return false
	}
	// The protobuf JSON mapping treats null as unset. Omit a null
	// oneof member, as its zero value would set its oneof.
	if oneOf && isNull(field.Value) && v.IncompleteKind()&cue.NullKind == 0 {
		return true
	}
	field.Value = r.rewrite(v, field.Value)
	return false
}

func isNull(x ast.Expr) bool {
	lit, ok := x.(*ast.BasicLit)
	return ok && lit.Kind == token.NULL
}

var enumValuePath = cue.MakePath(cue.Def("#enumValue").Optional())

func (r *rewriter) rewrite(schema cue.Value, expr ast.Expr) (x ast.Expr) {
	// A field may refer back to its own message.
	schema = pbinternal.DerefCycle(schema)
	defer func() {
		if expr != x && x != nil {
			astutil.CopyMeta(x, expr)
		}
	}()

	switch x := expr.(type) {
	case *ast.BasicLit:
		if x.Kind != token.NULL {
			break
		}
		if schema.IncompleteKind()&cue.NullKind != 0 {
			break
		}
		switch v, _ := schema.Default(); {
		case v.IsConcrete():
			if x, _ := v.Syntax(cue.Final()).(ast.Expr); x != nil {
				return x
			}
		default: // default value for type
			if x := zeroValue(schema, x); x != nil {
				return x
			}
		}

	case *ast.StructLit:
		x.Elts = r.rewriteDecls(schema, x.Elts)
		return x

	case *ast.ListLit:
		elem := pbinternal.DerefCycle(schema.LookupPath(cue.MakePath(cue.AnyIndex)))
		iter, _ := schema.List()
		for i, e := range x.Elts {
			v := elem
			if iter.Next() {
				v = iter.Value()
			}
			if !v.Exists() {
				break
			}
			x.Elts[i] = r.rewrite(v, e)
		}

		return x
	}

	// TODO: a wrapper message such as google.protobuf.Int64Value is null
	// or a scalar, a kind which matches no case, so a 64-bit integer
	// or bytes in a string is left as that string.
	switch schema.IncompleteKind() {
	case cue.IntKind, cue.FloatKind, cue.NumberKind:
		x, q, str := stringValue(expr)
		if x == nil || !q.IsDouble() {
			break
		}

		var info literal.NumInfo
		if err := literal.ParseNum(str, &info); err == nil {
			x.Value = str
			x.Kind = token.FLOAT
			if info.IsInt() {
				x.Kind = token.INT
			}
			break
		}

		pbinternal.MatchBySymbol(schema, str, x)

	case cue.BytesKind:
		x, q, str := stringValue(expr)
		if x == nil {
			break
		}

		var b []byte
		var err error
		for _, enc := range base64Encodings {
			if b, err = enc.DecodeString(str); err == nil {
				break
			}
		}
		if err != nil {
			r.addErrf(expr.Pos(), schema, "failed to decode base64: %v", err)
			return expr
		}

		quoter := literal.Bytes
		if q.IsMulti() {
			ws := q.Whitespace()
			tabs := (strings.Count(ws, " ")+3)/4 + strings.Count(ws, "\t")
			quoter = quoter.WithTabIndent(tabs)
		}
		x.Value = quoter.Quote(string(b))
		return x

	case cue.StringKind:
		if s, ok := expr.(*ast.BasicLit); ok && s.Kind == token.INT {
			var info literal.NumInfo
			if err := literal.ParseNum(s.Value, &info); err != nil || !info.IsInt() {
				break
			}
			var d apd.Decimal
			if err := info.Decimal(&d); err != nil {
				break
			}
			enum, err := d.Int64()
			if err != nil {
				r.addErrf(expr.Pos(), schema, "invalid enum index: %v", err)
				return expr
			}
			op, values := schema.Expr()
			if op != cue.OrOp {
				values = []cue.Value{schema} // allow single values.
			}
			for _, v := range values {
				i, err := v.LookupPath(enumValuePath).Int64()
				if err == nil && i == enum {
					str, err := v.String()
					if err != nil {
						r.addErr(errors.Wrapf(err, v.Pos(), "invalid string enum"))
						return expr
					}
					s.Kind = token.STRING
					s.Value = literal.String.Quote(str)

					return s
				}
			}
			r.addErrf(expr.Pos(), schema,
				"could not locate integer enum value %d", enum)
		}

	case cue.StructKind, cue.TopKind:
		// TODO: Detect and mix in type.
	}
	return expr
}

func zeroValue(v cue.Value, x *ast.BasicLit) ast.Expr {
	switch v.IncompleteKind() {
	case cue.StringKind:
		x.Kind = token.STRING
		x.Value = `""`

	case cue.BytesKind:
		x.Kind = token.STRING
		x.Value = `''`

	case cue.BoolKind:
		x.Kind = token.FALSE
		x.Value = "false"

	case cue.NumberKind, cue.IntKind, cue.FloatKind:
		x.Kind = token.INT
		x.Value = "0"

	case cue.StructKind:
		return ast.NewStruct()

	case cue.ListKind:
		return &ast.ListLit{}

	default:
		return nil
	}
	return x
}

func stringValue(x ast.Expr) (b *ast.BasicLit, q literal.QuoteInfo, str string) {
	b, ok := x.(*ast.BasicLit)
	if !ok || b.Kind != token.STRING {
		return nil, q, ""
	}
	q, p, _, err := literal.ParseQuotes(b.Value, b.Value)
	if err != nil {
		return nil, q, ""
	}

	str, err = q.Unquote(b.Value[p:])
	if err != nil {
		return nil, q, ""
	}

	return b, q, str
}

// These are all the allowed base64 encodings.
var base64Encodings = []base64.Encoding{
	*base64.StdEncoding,
	*base64.URLEncoding,
	*base64.RawStdEncoding,
	*base64.RawURLEncoding,
}
