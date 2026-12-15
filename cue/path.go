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

package cue

import (
	"cmp"
	"fmt"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/runtime"
	"github.com/cockroachdb/apd/v3"
)

// SelectorType represents the kind of a selector. It indicates both the label
// type as well as whether it is a constraint or an actual value.
type SelectorType uint16

const (
	// StringLabel represents a regular non-definition field.
	StringLabel SelectorType = 1 << iota
	// IndexLabel represents a numeric index into an array.
	IndexLabel
	// DefinitionLabel represents a definition.
	DefinitionLabel
	// HiddenLabel represents a hidden non-definition field.
	HiddenLabel
	// HiddenDefinitionLabel represents a hidden definition.
	HiddenDefinitionLabel

	// OptionalConstraint represents an optional constraint (?).
	OptionalConstraint
	// RequiredConstraint represents a required constraint (!).
	RequiredConstraint
	// PatternConstraint represents a selector of fields in a struct
	// or array that match a constraint.
	PatternConstraint

	InvalidSelectorType SelectorType = 0
)

// fromArcType reports the constraint type for t.
func fromArcType(t adt.ArcType) SelectorType {
	switch t {
	case adt.ArcMember:
		return 0
	case adt.ArcOptional:
		return OptionalConstraint
	case adt.ArcRequired:
		return RequiredConstraint
	case adt.ArcPending, adt.ArcNotPresent:
		// Neither corresponds to a user-visible constraint kind:
		// ArcPending is a placeholder for a field that a
		// still-running comprehension may yet add; ArcNotPresent is
		// its resolved-absent counterpart. Return SelectorType(0) so
		// Path-level walks see a neutral type rather than panicking
		// when they encounter an arc whose final type is undecided
		// or has been resolved as absent.
		//
		// TODO: change code so that this doesn't happen.
		return 0
	default:
		panic("arc type not supported")
	}
}

// LabelType reports the label type of t.
func (t SelectorType) LabelType() SelectorType {
	return t & 0b0001_1111
}

// ConstraintType reports the constraint type of t.
func (t SelectorType) ConstraintType() SelectorType {
	return t & 0b1110_0000
}

var selectorTypeStrings = [...]string{
	"InvalidSelectorType",
	"StringLabel",
	"IndexLabel",
	"DefinitionLabel",
	"HiddenLabel",
	"HiddenDefinitionLabel",
	"OptionalConstraint",
	"RequiredConstraint",
	"PatternConstraint",
}

func (t SelectorType) String() string {
	if t.LabelType() == 0 && t.ConstraintType() == 0 {
		return "NoLabels"
	}
	single := bits.OnesCount16(uint16(t)) == 1
	var buf strings.Builder
	for i := range selectorTypeStrings[:len(selectorTypeStrings)-1] {
		if t&(SelectorType(1)<<i) == 0 {
			continue
		}
		if single {
			return selectorTypeStrings[i+1]
		}
		if buf.Len() > 0 {
			buf.WriteByte('|')
		}
		buf.WriteString(selectorTypeStrings[i+1])
	}
	return buf.String()
}

// IsHidden reports whether t describes a hidden field, regardless of
// whether or not this is a constraint.
func (t SelectorType) IsHidden() bool {
	t = t.LabelType()
	return t == HiddenLabel || t == HiddenDefinitionLabel
}

// IsDefinition reports whether t describes a definition, regardless of
// whether or not this is a constraint.
func (t SelectorType) IsDefinition() bool {
	t = t.LabelType()
	return t == HiddenDefinitionLabel || t == DefinitionLabel
}

// A Selector is a component of a path.
type Selector struct {
	// TODO: the zero Selector is undefined and most methods panic on it,
	// much like the zero [Value].
	sel selector
}

// String reports the CUE representation of a selector.
func (sel Selector) String() string {
	return sel.sel.String()
}

// ErrNotAPattern is a sentinel error value indicating that a value is not a
// pattern, which may be returned by [Selector.Pattern].
var ErrNotAPattern = newErrValue(
	Value{idx: runtime.New()},
	&adt.Bottom{
		Err:  errors.Newf(token.NoPos, "selector is not a pattern"),
		Code: adt.EvalError,
	},
)

// Pattern returns the label pattern for a pattern constraint selector
// returned by an iterator with the [Patterns] option enabled.
//
// For other selectors, it returns [ErrNotAPattern].
func (sel Selector) Pattern() Value {
	switch sel := sel.sel.(type) {
	case patternSelector:
		return sel.pattern
	}
	return ErrNotAPattern
}

// Unquoted returns the unquoted value of a string label.
// It panics unless [Selector.LabelType] is [StringLabel] and has a concrete name.
func (sel Selector) Unquoted() string {
	if sel.LabelType() != StringLabel ||
		sel.ConstraintType() >= PatternConstraint {
		panic("Selector.Unquoted invoked on non-string label")
	}
	switch s := sel.sel.(type) {
	case stringSelector:
		return string(s)
	case constraintSelector:
		return string(s.selector.(stringSelector))
	}
	panic(fmt.Sprintf("unreachable %T", sel.sel))
}

// IsConstraint reports whether sel is an optional, required, or pattern
// constraint. Fields that are constraints are considered non-existing and their
// values may be erroneous for a configuration to be valid.
func (sel Selector) IsConstraint() bool {
	return sel.Type().ConstraintType() != 0
}

// IsString reports whether sel represents an optional, required, or regular
// member field.
func (sel Selector) IsString() bool {
	// TODO: consider deprecating this method. It is a bit wonky now.
	t := sel.Type()
	t &^= OptionalConstraint | RequiredConstraint
	return t == StringLabel
}

// IsDefinition reports whether sel is a definition, hidden or not, regardless
// of whether it is a constraint.
func (sel Selector) IsDefinition() bool {
	return sel.Type().IsDefinition()
}

// Type returns the type of the selector.
func (sel Selector) Type() SelectorType {
	return sel.sel.labelType() | sel.sel.constraintType()
}

// LabelType returns the type of the label part of a selector.
func (sel Selector) LabelType() SelectorType {
	return sel.sel.labelType()
}

// ConstraintType returns the type of the constraint part of a selector.
func (sel Selector) ConstraintType() SelectorType {
	return sel.sel.constraintType()
}

// Compare reports the relative ordering of two selectors.
// It returns -1 if sel sorts before other, 0 if they are equal,
// and +1 if sel sorts after other.
//
// Selectors are ordered first by kind: regular fields, definitions,
// hidden fields and hidden definitions, indices, [AnyString] and [AnyIndex],
// and pattern constraints. Selectors of the same kind are then ordered
// by their [SelectorType.ConstraintType], then by value.
func (sel Selector) Compare(other Selector) int {
	return compareSel(sel.sel, other.sel)
}

// PkgPath reports the package scope associated with a hidden label, in the form
// described by [Hid], or "" if this is not a hidden label.
func (sel Selector) PkgPath() string {
	s := sel.sel
	if c, ok := s.(constraintSelector); ok {
		s = c.selector
	}
	h, _ := s.(scopedSelector)
	return h.pkg
}

// Index returns the index of the selector.
// It panics unless [Selector.Type] is [IndexLabel].
func (sel Selector) Index() int {
	// Note that lists will eventually have constraint types too,
	// and in that case sel.sel would be of type constraintSelector,
	// causing the type assertion below to fail.
	s, ok := sel.sel.(indexSelector)
	if !ok {
		panic("Index called on non-index selector")
	}
	return adt.Feature(s).Index()
}

var (
	// AnyIndex is a [Selector] which can be used to ask for any index.
	//
	// In paths it is used to select constraints that apply to all elements.
	AnyIndex = anyIndex
	anyIndex = Selector{sel: anySelector(adt.AnyIndex)}

	// AnyString is a [Selector] which can be used to ask for any regular string field.
	//
	// In paths it is used to select constraints that apply to all elements.
	AnyString = anyString
	anyString = Selector{sel: anySelector(adt.AnyString)}
)

// Optional converts sel into an optional constraint equivalent.
// It's a no-op if the selector is already optional.
//
//	foo  -> foo?
//	foo! -> foo?
func (sel Selector) Optional() Selector {
	return wrapConstraint(sel, OptionalConstraint)
}

// Required converts sel into a required constraint equivalent.
// It's a no-op if the selector is already a required constraint.
//
//	foo  -> foo!
//	foo? -> foo!
func (sel Selector) Required() Selector {
	return wrapConstraint(sel, RequiredConstraint)
}

type selector interface {
	String() string

	feature(ctx adt.Runtime) adt.Feature
	labelType() SelectorType
	constraintType() SelectorType
	isConstraint() bool
}

// A Path is a series of selectors to query a CUE value.
// The zero value corresponds to an empty path.
type Path struct {
	path []Selector
}

// MakePath creates a Path from a sequence of selectors.
// The path retains the selectors slice without copying it,
// so the caller must not modify the slice afterwards.
func MakePath(selectors ...Selector) Path {
	return Path{path: selectors}
}

// pathToStrings is a utility function for creating debugging info.
//
// TODO: share this with the copies in encoding/jsonschema, encoding/openapi
// and tools/flow, for example as an exported method or an internal helper.
func pathToStrings(p Path) (a []string) {
	for _, sel := range p.Selectors() {
		a = append(a, sel.String())
	}
	return a
}

// Compare reports the relative ordering of two paths using
// lexicographic comparison of their selectors.
// It returns -1 if p sorts before other, 0 if they are equal,
// and +1 if p sorts after other.
func (p Path) Compare(other Path) int {
	for i := range min(len(p.path), len(other.path)) {
		if c := p.path[i].Compare(other.path[i]); c != 0 {
			return c
		}
	}
	return cmp.Compare(len(p.path), len(other.path))
}

// Append returns a path made of the selectors of p followed by sel.
// Unlike the builtin append, it does not modify p, and the result does not
// share storage with p, so the same path can be appended to any number of times.
// Each call copies the selectors, so to build a long path one selector at a time,
// collect the selectors in a slice and use [MakePath] instead.
func (p Path) Append(sel ...Selector) Path {
	return Path{path: slices.Concat(p.path, sel)}
}

// ParsePath parses a CUE expression into a Path. Any error resulting from
// this conversion can be obtained by calling Err on the result.
//
// Unlike with normal CUE expressions, the first element of the path may be
// a string literal.
//
// A path may not contain hidden fields. To create a path with hidden fields,
// use [MakePath] and [Hid].
func ParsePath(s string) Path {
	if s == "" {
		return Path{}
	}
	expr, err := parser.ParseExpr("", s)
	if err != nil {
		return MakePath(Selector{pathError{errors.Promote(err, "invalid path")}})
	}

	p := Path{path: toSelectors(expr)}
	for _, sel := range p.path {
		if sel.Type().IsHidden() {
			return MakePath(Selector{pathError{errors.Newf(token.NoPos,
				"invalid path: hidden fields not allowed in path %s; use MakePath and Hid to construct a path with hidden fields", s)}})
		}
	}
	return p
}

// Selectors reports the individual selectors of a path.
// The result shares storage with p and must not be modified;
// appending to it is safe, as it does not write into p.
func (p Path) Selectors() []Selector {
	return slices.Clip(p.path)
}

// String reports the CUE representation of p.
func (p Path) String() string {
	if err := p.Err(); err != nil {
		return "_|_"
	}

	if len(p.path) == 1 && p.path[0].Type() != IndexLabel {
		return p.path[0].sel.String()
	}
	var buf [64]byte
	b := buf[:0]
	for i, sel := range p.path {
		switch {
		case sel.Type() == IndexLabel:
			// TODO: use '.' in all cases, once supported.
			b = append(b, '[')
			b = append(b, sel.sel.String()...)
			b = append(b, ']')
			continue
		case i > 0:
			b = append(b, '.')
		}

		b = append(b, sel.sel.String()...)
	}
	return string(b)
}

// Optional returns the optional form of a Path. For instance,
//
//	foo.bar  --> foo?.bar?
func (p Path) Optional() Path {
	q := make([]Selector, 0, len(p.path))
	for _, s := range p.path {
		q = appendSelector(q, wrapConstraint(s, OptionalConstraint))
	}
	return Path{path: q}
}

func toSelectors(expr ast.Expr) []Selector {
	switch x := expr.(type) {
	case *ast.Ident:
		return []Selector{Label(x)}

	case *ast.BasicLit:
		return []Selector{basicLitSelector(x)}

	case *ast.IndexExpr:
		a := toSelectors(x.X)
		var sel Selector
		if b, ok := x.Index.(*ast.BasicLit); !ok {
			sel = Selector{pathError{
				errors.Newf(token.NoPos, "non-constant expression %s",
					astinternal.DebugStr(x.Index))}}
		} else {
			sel = basicLitSelector(b)
		}
		return appendSelector(a, sel)

	case *ast.SelectorExpr:
		a := toSelectors(x.X)
		return appendSelector(a, Label(x.Sel))

	case *ast.ListLit:
		// A list literal can only appear as the first element of a path,
		// where it represents an index, e.g. "[2]" or "[2].foo". This is
		// the inverse of how Path.String formats a leading index selector.
		if len(x.Elts) == 1 {
			if b, ok := x.Elts[0].(*ast.BasicLit); ok {
				return []Selector{basicLitSelector(b)}
			}
		}
	}

	return []Selector{{pathError{
		errors.Newf(token.NoPos, "invalid label %s ", astinternal.DebugStr(expr)),
	}}}
}

// appendSelector is like append(a, sel), except that it collects errors
// in a one-element slice.
func appendSelector(a []Selector, sel Selector) []Selector {
	err, isErr := sel.sel.(pathError)
	if len(a) == 1 {
		if p, ok := a[0].sel.(pathError); ok {
			if isErr {
				a[0] = Selector{pathError{errors.Append(p.Error, err.Error)}}
			}
			return a
		}
	}
	if isErr {
		return []Selector{sel}
	}
	return append(a, sel)
}

func basicLitSelector(b *ast.BasicLit) Selector {
	switch b.Kind {
	case token.INT:
		var n literal.NumInfo
		if err := literal.ParseNum(b.Value, &n); err != nil {
			return Selector{pathError{
				errors.Newf(token.NoPos, "invalid string index %s", b.Value),
			}}
		}
		var d apd.Decimal
		_ = n.Decimal(&d)
		i, err := d.Int64()
		if err != nil {
			return Selector{pathError{
				errors.Newf(token.NoPos, "integer %s out of range", b.Value),
			}}
		}
		return Index(i)

	case token.STRING:
		info, _, _, _ := literal.ParseQuotes(b.Value, b.Value)
		if !info.IsDouble() {
			return Selector{pathError{
				errors.Newf(token.NoPos, "invalid string index %s", b.Value)}}
		}
		s, _ := literal.Unquote(b.Value)
		return Selector{stringSelector(s)}

	default:
		return Selector{pathError{
			errors.Newf(token.NoPos, "invalid literal %s", b.Value),
		}}
	}
}

// Label converts an AST label to a Selector.
func Label(label ast.Label) Selector {
	switch x := label.(type) {
	case *ast.Ident:
		switch s := x.Name; {
		case strings.HasPrefix(s, "_"):
			// TODO: extract package from a bound identifier.
			return Selector{pathError{errors.Newf(token.NoPos,
				"invalid path: hidden label %s not allowed; use Hid to construct a selector for hidden fields", s),
			}}
		case strings.HasPrefix(s, "#"):
			return Selector{definitionSelector(x.Name)}
		default:
			return Selector{stringSelector(x.Name)}
		}

	case *ast.BasicLit:
		return basicLitSelector(x)

	default:
		return Selector{pathError{
			errors.Newf(token.NoPos, "invalid label %s ", astinternal.DebugStr(x)),
		}}
	}
}

// Err reports errors that occurred when generating the path.
func (p Path) Err() error {
	var errs errors.Error
	for _, x := range p.path {
		if err, ok := x.sel.(pathError); ok {
			errs = errors.Append(errs, err.Error)
		}
	}
	return errs
}

// Hid returns a selector for a hidden field. It panics if pkg is empty.
//
// Hidden fields are scoped by package, and pkg indicates for which package the
// hidden field must apply. It must be the identifier of that package as
// reported by [cuelang.org/go/cue/build.Instance.ID], which documents the forms
// it takes. Note that it is not in general an import path; for source compiled
// outside of any module declaring "package b" it is ":b".
//
// For a value which represents a package, the identifier is available via
// [Value.BuildInstance], and it also scopes the hidden fields nested within
// that value:
//
//	v.LookupPath(MakePath(Hid("_a", v.BuildInstance().ID())))
//
// The [ImportPath] build option sets the identifier directly.
func Hid(name, pkg string) Selector {
	if !ast.IsValidIdent(name) {
		panic(fmt.Sprintf("invalid identifier %s", name))
	}
	if !strings.HasPrefix(name, "_") {
		panic(fmt.Sprintf("%s is not a hidden field identifier", name))
	}
	if pkg == "" {
		panic(fmt.Sprintf("missing package for hidden identifier %s", name))
	}
	return Selector{scopedSelector{name, pkg}}
}

type scopedSelector struct {
	name, pkg string
}

// String returns the CUE representation of the hidden label.
func (s scopedSelector) String() string {
	return s.name
}
func (scopedSelector) isConstraint() bool { return false }

func (s scopedSelector) labelType() SelectorType {
	if strings.HasPrefix(s.name, "_#") {
		return HiddenDefinitionLabel
	}
	return HiddenLabel
}
func (s scopedSelector) constraintType() SelectorType { return 0 }

func (s scopedSelector) feature(r adt.Runtime) adt.Feature {
	return adt.MakeIdentLabel(r, s.name, s.pkg)
}

// Def marks a string as a definition label. An # will be added if a string is
// not prefixed with a #. It will panic if s cannot be written as a valid
// identifier.
func Def(s string) Selector {
	if !internal.IsDef(s) {
		s = "#" + s
	}
	if !ast.IsValidIdent(s) {
		panic(fmt.Sprintf("invalid definition %s", s))
	}
	return Selector{definitionSelector(s)}
}

type definitionSelector string

// String returns the CUE representation of the definition.
func (d definitionSelector) String() string {
	return string(d)
}

func (d definitionSelector) isConstraint() bool { return false }

func (d definitionSelector) labelType() SelectorType {
	return DefinitionLabel
}

func (d definitionSelector) constraintType() SelectorType { return 0 }

func (d definitionSelector) feature(r adt.Runtime) adt.Feature {
	return adt.MakeIdentLabel(r, string(d), "")
}

// Str creates a CUE string label. Definition selectors are defined with [Def].
func Str(s string) Selector {
	return Selector{stringSelector(s)}
}

type stringSelector string

func (s stringSelector) String() string {
	str := string(s)
	if ast.StringLabelNeedsQuoting(str) {
		return literal.Label.Quote(str)
	}
	return str
}

func (s stringSelector) isConstraint() bool           { return false }
func (s stringSelector) labelType() SelectorType      { return StringLabel }
func (s stringSelector) constraintType() SelectorType { return 0 }

func (s stringSelector) feature(r adt.Runtime) adt.Feature {
	return adt.MakeStringLabel(r, string(s))
}

// Index selects a list element by index.
// It returns an invalid selector if the index is out of range.
func Index[T interface{ int | int64 }](x T) Selector {
	f, err := adt.MakeLabel(nil, int64(x), adt.IntLabel)
	if err != nil {
		return Selector{pathError{err}}
	}
	return Selector{indexSelector(f)}
}

type indexSelector adt.Feature

func (s indexSelector) String() string {
	return strconv.Itoa(adt.Feature(s).Index())
}

func (s indexSelector) labelType() SelectorType      { return IndexLabel }
func (s indexSelector) constraintType() SelectorType { return 0 }

func (s indexSelector) isConstraint() bool { return false }

func (s indexSelector) feature(r adt.Runtime) adt.Feature {
	return adt.Feature(s)
}

// an anySelector represents a wildcard option of a particular type.
type anySelector adt.Feature

func (s anySelector) String() string     { return "[_]" }
func (s anySelector) isConstraint() bool { return true }
func (s anySelector) labelType() SelectorType {
	// FeatureTypes are numbered sequentially. SelectorType is a bitmap. As they
	// are defined in the same order, we can go from FeatureType to SelectorType
	// by left shifting. As valid FeatureTypes start at 1, we need to end with
	// a final right shift.
	return SelectorType((1 << adt.Feature(s).Typ()) >> 1)
}
func (s anySelector) constraintType() SelectorType { return PatternConstraint }

func (s anySelector) feature(r adt.Runtime) adt.Feature {
	return adt.Feature(s)
}

type patternSelector struct {
	pattern    Value
	_labelType SelectorType
}

func (s patternSelector) String() string               { return fmt.Sprintf("[%#v]", s.pattern) }
func (s patternSelector) isConstraint() bool           { return true }
func (s patternSelector) labelType() SelectorType      { return s._labelType }
func (s patternSelector) constraintType() SelectorType { return PatternConstraint }
func (s patternSelector) feature(r adt.Runtime) adt.Feature {
	// Only called for non-pattern selectors.
	panic("unreachable")
}

// TODO: allow import paths to be represented?
//
// // ImportPath defines a lookup at the root of an instance. It must be the first
// // element of a Path.
//
//	func ImportPath(s string) Selector {
//		return importSelector(s)
//	}

type constraintSelector struct {
	selector
	constraint SelectorType
}

func (s constraintSelector) labelType() SelectorType {
	return s.selector.labelType()
}

func (s constraintSelector) constraintType() SelectorType {
	return s.constraint
}

func wrapConstraint(s Selector, t SelectorType) Selector {
	sel := s.sel
	switch c := sel.(type) {
	case pathError:
		return s
	case constraintSelector:
		if c.constraint == t {
			return s
		}
		sel = c.selector // unwrap
	}
	return Selector{constraintSelector{sel, t}}
}

// func isOptional(sel selector) bool {
// 	_, ok := sel.(optionalSelector)
// 	return ok
// }

func (s constraintSelector) isConstraint() bool {
	return true
}

func (s constraintSelector) String() string {
	var suffix string
	switch s.constraint {
	case OptionalConstraint:
		suffix = "?"
	case RequiredConstraint:
		suffix = "!"
	}
	return s.selector.String() + suffix
}

// TODO: allow looking up in parent scopes?

// // Parent returns a Selector for looking up in the parent of a current node.
// // Parent selectors may only occur at the start of a Path.
// func Parent() Selector {
// 	return parentSelector{}
// }

// type parentSelector struct{}

// func (p parentSelector) String() string { return "__up" }
// func (p parentSelector) feature(r adt.Runtime) adt.Feature {
// 	return adt.InvalidLabel
// }

type pathError struct {
	errors.Error
}

func (p pathError) String() string               { return "" }
func (p pathError) isConstraint() bool           { return false }
func (p pathError) labelType() SelectorType      { return InvalidSelectorType }
func (p pathError) constraintType() SelectorType { return 0 }
func (p pathError) feature(r adt.Runtime) adt.Feature {
	return adt.InvalidLabel
}

func valueToSel(v adt.Value) Selector {
	switch x := adt.Unwrap(v).(type) {
	case *adt.Num:
		i, err := x.X.Int64()
		if err != nil {
			return Selector{pathError{errors.Promote(err, "invalid number")}}
		}
		return Index(i)
	case *adt.String:
		return Str(x.Str)
	default:
		return Selector{pathError{errors.Newf(token.NoPos, "dynamic selector")}}
	}
}

func featureToSel(f adt.Feature, r adt.Runtime) Selector {
	switch f.Typ() {
	case adt.StringLabel:
		return Str(f.StringValue(r))
	case adt.IntLabel:
		return Index(f.Index())
	case adt.DefinitionLabel:
		return Def(f.IdentString(r))
	case adt.HiddenLabel, adt.HiddenDefinitionLabel:
		ident := f.IdentString(r)
		pkg := f.PkgID(r)
		return Hid(ident, pkg)
	}
	return Selector{pathError{
		errors.Newf(token.NoPos, "unexpected feature type %v", f.Typ()),
	}}
}

func compareSel(a, b selector) int {
	var ac, bc SelectorType
	if c, ok := a.(constraintSelector); ok {
		ac = c.constraint
		a = c.selector
	}
	if c, ok := b.(constraintSelector); ok {
		bc = c.constraint
		b = c.selector
	}
	if c := cmp.Compare(selectorOrd(a), selectorOrd(b)); c != 0 {
		return c
	}
	if c := cmp.Compare(ac, bc); c != 0 {
		return c
	}
	// Both selectors have the same type, so the type assertions on b below cannot panic.
	switch a := a.(type) {
	case stringSelector:
		return cmp.Compare(string(a), string(b.(stringSelector)))
	case definitionSelector:
		return cmp.Compare(string(a), string(b.(definitionSelector)))
	case scopedSelector:
		bs := b.(scopedSelector)
		return cmp.Or(cmp.Compare(a.name, bs.name), cmp.Compare(a.pkg, bs.pkg))
	case indexSelector:
		return cmp.Compare(adt.Feature(a).Index(), adt.Feature(b.(indexSelector)).Index())
	case anySelector:
		return cmp.Compare(adt.Feature(a), adt.Feature(b.(anySelector)))
	case patternSelector:
		return cmp.Compare(a._labelType, b.(patternSelector)._labelType)
	case pathError:
		return 0
	}
	return 0
}

// selectorOrd maps a selector to its sort position by kind:
// regular fields, then definitions, then hidden fields, then indices,
// then pattern-like selectors.
func selectorOrd(s selector) int {
	switch s.(type) {
	case stringSelector:
		return 0
	case definitionSelector:
		return 1
	case scopedSelector:
		return 2
	case indexSelector:
		return 3
	case anySelector:
		return 4
	case patternSelector:
		return 5
	case pathError:
		return 6
	default:
		return 7
	}
}

func featureToSelType(f adt.Feature, at adt.ArcType) (st SelectorType) {
	switch f.Typ() {
	case adt.StringLabel:
		st = StringLabel
	case adt.IntLabel:
		st = IndexLabel
	case adt.DefinitionLabel:
		st = DefinitionLabel
	case adt.HiddenLabel:
		st = HiddenLabel
	case adt.HiddenDefinitionLabel:
		st = HiddenDefinitionLabel
	default:
		panic("unsupported arc type")
	}
	return st | fromArcType(at)
}
