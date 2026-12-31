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

// Package yamlbase holds the parts of converting between YAML and CUE
// which do not depend on a YAML implementation, shared by the
// go.yaml.in/yaml/v3 based [cuelang.org/go/internal/encoding/yaml]
// and the goccy/go-yaml based
// [cuelang.org/go/internal/encoding/yaml/goccy].
package yamlbase

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
)

// ComposeFile assembles decoded YAML document expressions into a CUE
// file: the fields of a single mapping document become the file's
// declarations, any other single document is embedded, and a document
// stream becomes an embedded list.
func ComposeFile(filename string, docs []ast.Expr) *ast.File {
	f := &ast.File{Filename: filename}
	switch len(docs) {
	case 0:
	case 1:
		switch x := docs[0].(type) {
		case *ast.StructLit:
			f.Decls = x.Elts
		default:
			f.Decls = []ast.Decl{&ast.EmbedDecl{Expr: x}}
		}
	default:
		f.Decls = []ast.Decl{&ast.EmbedDecl{Expr: &ast.ListLit{Elts: docs}}}
	}
	return f
}

// EmptyExpr returns the `*null | _` which empty input decodes as, with
// all of its nodes at pos.
func EmptyExpr(pos token.Pos) ast.Expr {
	return &ast.BinaryExpr{
		Op:    token.OR,
		OpPos: pos,
		X: &ast.UnaryExpr{
			Op:    token.MUL,
			OpPos: pos,
			X: &ast.BasicLit{
				Kind:     token.NULL,
				ValuePos: pos,
				Value:    "null",
			},
		},
		Y: &ast.Ident{
			Name:    "_",
			NamePos: pos,
		},
	}
}

// TagAttr returns the tag which any @yaml(,tag=...) attributes in attrs
// declare, and the position of the last such attribute. The tag is empty
// if there are none.
func TagAttr(attrs []*ast.Attribute) (string, token.Pos, error) {
	tag := ""
	var pos token.Pos
	for _, attr := range attrs {
		if attr.Name() != "yaml" {
			continue
		}
		parsed := internal.ParseAttr(attr)
		if parsed.Err != nil {
			return "", token.NoPos, parsed.Err
		}
		val, found, err := parsed.Lookup(1, "tag")
		if err != nil {
			return "", token.NoPos, err
		}
		if !found || val == "" {
			continue
		}
		if tag != "" && val != tag {
			return "", token.NoPos, errors.Newf(attr.Pos(), "yaml: conflicting tags %q and %q", tag, val)
		}
		tag, pos = val, attr.Pos()
	}
	return tag, pos, nil
}

// SpecialFloats maps the plain scalar spellings of infinities and NaN
// to their decoded forms.
var SpecialFloats = map[string]string{
	".inf": "+Inf", ".Inf": "+Inf", ".INF": "+Inf",
	"+.inf": "+Inf", "+.Inf": "+Inf", "+.INF": "+Inf",
	"-.inf": "-Inf", "-.Inf": "-Inf", "-.INF": "-Inf",
	".nan": "NaN", ".NaN": "NaN", ".NAN": "NaN",
}

// IntExpr converts a YAML integer literal to a CUE expression.
// If YAML accepted an invalid integer, we pass it along to ensure
// CUE will fail.
func IntExpr(pos token.Pos, value string) (ast.Expr, error) {
	value = YAML11OctalToCUE(value)
	var info literal.NumInfo
	// We make the assumption that any valid YAML integer literal will be a valid
	// CUE integer literal as well, with the only exception of octal numbers above.
	if err := literal.ParseNum(value, &info); err != nil {
		return nil, fmt.Errorf("cannot decode %q as %s: %v", value, "!!int", err)
	} else if !info.IsInt() {
		return nil, fmt.Errorf("cannot decode %q as %s: not a literal number", value, "!!int")
	}
	return MakeNum(pos, value, token.INT), nil
}

// FloatExpr converts a YAML float literal to a CUE expression. When the
// literal has an explicit or implied !!float tag but looks like an
// integer, it is unified with "number" to record the fact that it was
// represented as a float. Don't unify with float, as `float & 123` is
// invalid, and there's no need to forbid representing the number as an
// integer either.
func FloatExpr(pos token.Pos, value string, explicitTag bool) (ast.Expr, error) {
	// Convert YAML 1.1 octal, like with integers.
	value = YAML11OctalToCUE(value)
	var info literal.NumInfo
	// We make the assumption that any valid YAML float literal will be a valid
	// CUE float literal as well, with the only exception of Inf/NaN and octal above.
	// Note that `!!float 123` is allowed.
	if err := literal.ParseNum(value, &info); err != nil {
		return nil, fmt.Errorf("cannot decode %q as %s: %v", value, "!!float", err)
	}
	if explicitTag && !strings.ContainsAny(value, ".eEiInN") {
		// TODO: number(v) when we have conversions
		//
		// TODO(mvdan): would it be better to turn `!!float 123` into `123.0`
		// rather than `number & 123`? Note that `float & 123` is an error.
		return &ast.BinaryExpr{
			X:     &ast.Ident{NamePos: pos, Name: "number"},
			OpPos: pos.WithRel(token.Blank),
			Op:    token.AND,
			Y:     MakeNum(pos.WithRel(token.Blank), value, token.INT),
		}, nil
	}
	return MakeNum(pos, value, token.FLOAT), nil
}

// MakeNum returns a CUE number literal of the given kind for val,
// wrapped in a unary minus if val is negative.
func MakeNum(pos token.Pos, val string, kind token.Token) (expr ast.Expr) {
	val, negative := strings.CutPrefix(val, "-")
	expr = &ast.BasicLit{
		ValuePos: pos,
		Kind:     kind,
		Value:    val,
	}
	if negative {
		expr = &ast.UnaryExpr{
			OpPos: pos,
			Op:    token.SUB,
			X:     expr,
		}
	}
	return expr
}

// YAML11OctalToCUE converts a YAML 1.1 octal literal like 0777 or
// -0777 to CUE form. Other values, such as floats with a leading zero
// digit like 01289.5, are returned unchanged.
func YAML11OctalToCUE(value string) string {
	sign, digits := "", value
	if len(digits) > 0 && (digits[0] == '+' || digits[0] == '-') {
		sign, digits = digits[:1], digits[1:]
	}
	rest, ok := strings.CutPrefix(digits, "0")
	if !ok || rest == "" {
		return value
	}
	for _, c := range rest {
		if (c < '0' || c > '7') && c != '_' {
			return value
		}
	}
	return sign + "0o" + rest
}

// NormalizeNum returns the CUE number literal b in a decimal form which both
// YAML 1.1 and 1.2 read as a number, such as 15 for 0o17 and 1.0E+3 for 1e3.
// YAML 1.1 requires an exponent to have a sign and follow a decimal point.
//
// TODO: consider giving users control over the notation, such as keeping 0o17
// if they only need YAML 1.2. The exporter only keeps it within lists.
func NormalizeNum(b *ast.BasicLit) (string, error) {
	var info literal.NumInfo
	if err := literal.ParseNum(b.Value, &info); err != nil {
		return "", errors.Newf(b.Pos(), "invalid number literal %q: %v", b.Value, err)
	}
	mantissa, exponent, ok := strings.Cut(info.String(), "e")
	if strings.HasSuffix(mantissa, ".") {
		mantissa += "0"
	}
	if !ok {
		return mantissa, nil
	}
	if !strings.Contains(mantissa, ".") {
		mantissa += ".0"
	}
	if !strings.ContainsAny(exponent, "+-") {
		exponent = "+" + exponent
	}
	return mantissa + "E" + exponent, nil
}

// IsYAML11NonString reports whether YAML 1.1 decoders read the plain
// scalar str as a value other than a string, such as a boolean, a
// number, or a timestamp, or fail to decode it.
func IsYAML11NonString(str string) bool {
	if legacyStrings[str] {
		return true
	}
	// The regular expressions can only match strings starting with one
	// of these bytes; skip them otherwise.
	return str != "" && strings.IndexByte("-+0123456789:. \t", str[0]) >= 0 &&
		(useQuote().MatchString(str) || rxYAML11Number().MatchString(str))
}

// rxYAML11Number matches the integers and floats of YAML 1.1, using the
// regular expressions of PyYAML, its reference implementation.
var rxYAML11Number = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^(?:` +
		// Integers.
		`[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|` +
		`[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+|` +
		// Floats.
		`[-+]?[0-9][0-9_]*\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9_]+(?:[eE][-+][0-9]+)?|` +
		`[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN)` +
		`)$`)
})

// This regular expression conservatively matches any date, time string,
// or base60 float.
var useQuote = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[\-+0-9:\. \t]+([-:]|[tT])[\-+0-9:\. \t]+[zZ]?$`)
})

// legacyStrings contains a map of fixed strings with special meaning for any
// type in the YAML Tag registry (https://yaml.org/type/index.html) as used
// in YAML 1.1.
//
// These strings are always double quoted upon export to allow for
// backward compatibility with YAML 1.1 parsers.
var legacyStrings = map[string]bool{
	"y":     true,
	"Y":     true,
	"yes":   true,
	"Yes":   true,
	"YES":   true,
	"n":     true,
	"N":     true,
	"t":     true,
	"T":     true,
	"f":     true,
	"F":     true,
	"no":    true,
	"No":    true,
	"NO":    true,
	"true":  true,
	"True":  true,
	"TRUE":  true,
	"false": true,
	"False": true,
	"FALSE": true,
	"on":    true,
	"On":    true,
	"ON":    true,
	"off":   true,
	"Off":   true,
	"OFF":   true,

	// The default value key, which PyYAML fails to decode.
	"=": true,

	// Non-standard.
	".Nan": true,
}

// MaxAliasNodes bounds the nodes produced by alias expansion. Each alias
// reference expands into a fresh subtree, so wide fan-out can produce a
// tree far larger than the input. Realistic documents use little or no
// aliasing, so this limit is generous.
const MaxAliasNodes = 50_000

// labelStr returns the name of a field label, or "" if it is neither
// an identifier nor a string.
func labelStr(l ast.Label) string {
	switch l := l.(type) {
	case *ast.Ident:
		return l.Name
	case *ast.BasicLit:
		s, _ := literal.Unquote(l.Value)
		return s
	}
	return ""
}

// NormalizeBreaks returns src with LF line breaks, which keeps its meaning as
// well as the line and column of each token. With CRLF, yaml.v3 misplaces some
// comments, and goccy counts and folds some line breaks as two;
// see https://github.com/goccy/go-yaml/issues/560.
func NormalizeBreaks(src []byte) []byte {
	if bytes.IndexByte(src, '\r') < 0 ||
		// UTF-16, where these bytes may be part of other characters.
		bytes.HasPrefix(src, []byte("\xff\xfe")) || bytes.HasPrefix(src, []byte("\xfe\xff")) {
		return src
	}
	src = bytes.ReplaceAll(src, []byte("\r\n"), []byte("\n"))
	return bytes.ReplaceAll(src, []byte("\r"), []byte("\n"))
}

// lineStarts returns the start offset of each line in src, for
// [token.File.SetLines]. Lines end at LF, CR, or CRLF, and with
// yaml11Breaks also at NEL, LS, or PS, so that a decoder can count
// lines as its parser does.
func lineStarts(src []byte, yaml11Breaks bool) []int {
	var lines []int
	next := 0 // the start of the line to add, or -1
	for i := 0; i < len(src); {
		if next >= 0 {
			lines = append(lines, next)
			next = -1
		}
		r, size := utf8.DecodeRune(src[i:])
		i += size
		switch {
		case r == '\r' && i < len(src) && src[i] == '\n':
			i++
			next = i
		case r == '\r', r == '\n':
			next = i
		case yaml11Breaks && (r == '\u0085' || r == '\u2028' || r == '\u2029'):
			next = i
		}
	}
	return lines
}

// MergeKey returns a placeholder for a merge key with the given value,
// and the comments before and after it. Any comments on the value are kept too.
// Decoders add it to a mapping like any field, for [ResolveMerges] to replace.
// It returns nil unless the value is a mapping or a sequence of them.
func MergeKey(value ast.Expr, before, after []*ast.Comment) ast.Decl {
	merged := &ast.StructLit{}
	var add func(ast.Expr) bool
	add = func(value ast.Expr) bool {
		for _, cg := range ast.Comments(value) {
			// A comment at the end of a mapping goes with its last field.
			if m, ok := value.(*ast.StructLit); ok && len(m.Elts) > 0 && !cg.Doc && !cg.Line {
				AddDocComments(m.Elts[len(m.Elts)-1], nil, cg.List)
			} else {
				before = append(before, cg.List...)
			}
		}
		switch value := value.(type) {
		case *ast.StructLit:
			merged.Elts = append(merged.Elts, value.Elts...)
			return true
		case *ast.ListLit:
			// Step backwards as earlier elements take precedence.
			for _, elem := range slices.Backward(value.Elts) {
				if !add(elem) {
					return false
				}
			}
			return true
		}
		return false
	}
	if !add(value) {
		return nil
	}
	decl := &ast.EmbedDecl{Expr: merged}
	if len(before)+len(after) > 0 {
		AddDocComments(decl, before, after)
	}
	return decl
}

// mergedFields returns the struct inside a [MergeKey], or nil for any other
// declaration, including the embedded identifier for a key being typed.
func mergedFields(decl ast.Decl) *ast.StructLit {
	if embed, ok := decl.(*ast.EmbedDecl); ok {
		merged, _ := embed.Expr.(*ast.StructLit)
		return merged
	}
	return nil
}

// ResolveMerges replaces each [MergeKey] in m with the fields that it adds.
// The mapping's own fields take precedence over merged ones in any order.
// A field which overrides an earlier one takes its place, comments included.
//
// The comments of a merge key go before the first field that it adds.
// If there is none, they go before the next field, or else before m itself.
func ResolveMerges(m *ast.StructLit) {
	size, found := len(m.Elts), false
	for _, decl := range m.Elts {
		if merged := mergedFields(decl); merged != nil {
			size += len(merged.Elts)
			found = true
		}
	}
	if !found {
		return
	}
	elts := make([]ast.Decl, 0, size)
	const own = -1
	index := make(map[string]int, size) // of each merged field in elts, or own
	comments := make(map[int][]*ast.Comment)
	for _, decl := range m.Elts {
		merged := mergedFields(decl)
		if merged == nil {
			if field, ok := decl.(*ast.Field); ok {
				key := labelStr(field.Label)
				i, found := index[key]
				index[key] = own
				if found && i != own {
					elts[i] = field
					continue
				}
			}
			elts = append(elts, decl)
			continue
		}
		for _, cg := range ast.Comments(decl) {
			comments[len(elts)] = append(comments[len(elts)], cg.List...)
		}
		for _, decl := range merged.Elts {
			ast.SetRelPos(decl, token.NoRelPos) // laid out as part of m
			if field, ok := decl.(*ast.Field); ok {
				key := labelStr(field.Label)
				if i, found := index[key]; found {
					if i != own {
						elts[i] = field
					}
					continue
				}
				index[key] = len(elts)
			}
			elts = append(elts, decl)
		}
	}
	m.Elts = elts
	// Any of the fields may have been replaced until now.
	for i, list := range comments {
		var n ast.Node = m
		if i < len(elts) {
			n = elts[i]
		}
		AddDocComments(n, list, nil)
	}
}

// AddDocComments adds comments before and after any others which precede a node.
func AddDocComments(n ast.Node, before, after []*ast.Comment) {
	for _, cg := range ast.Comments(n) {
		if cg.Doc {
			cg.List = slices.Concat(before, cg.List, after)
			return
		}
	}
	ast.AddComment(n, &ast.CommentGroup{Doc: true, List: slices.Concat(before, after)})
}
