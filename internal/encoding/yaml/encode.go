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

package yaml

import (
	"bytes"
	"encoding/base64"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/encoding/yaml/goccy"
	"cuelang.org/go/internal/encoding/yaml/yamlbase"
)

// Encode converts a CUE AST to YAML.
//
// The given file must only contain values that can be directly supported by
// YAML:
//
//	Type          Restrictions
//	BasicLit
//	UnaryExpr     only - applied to a number literal
//	File          no imports, aliases, or definitions
//	StructLit     no aliases or definitions; one embedded value only if no fields
//	ListLit
//	Field         must be regular; label must be a BasicLit or Ident
//	CommentGroup
//
// TODO: support anchors through Ident.
func Encode(n ast.Node, opts ...EncodeOption) (b []byte, err error) {
	cfg := encodeConfig{indentSequence: true}
	for _, o := range opts {
		o(&cfg)
	}
	if cueexperiment.Flags.YAMLGoccy {
		return goccy.Encode(n, goccy.EncodeOptions{CompactSequences: !cfg.indentSequence})
	}

	y, err := encode(n)
	if err != nil {
		return nil, err
	}
	w := &bytes.Buffer{}
	enc := yaml.NewEncoder(w)
	// Use idiomatic indentation.
	enc.SetIndent(2)
	if cfg.indentSequence {
		enc.DefaultSeqIndent()
	} else {
		enc.CompactSeqIndent()
	}
	if err = enc.Encode(y); err != nil {
		return nil, err
	}
	return w.Bytes(), nil
}

// EncodeOption configures the behavior of [Encode].
type EncodeOption func(*encodeConfig)

type encodeConfig struct {
	indentSequence bool
}

// IndentSequences controls whether sequence (list) elements are indented
// relative to their enclosing mapping key. It defaults to true.
func IndentSequences(indent bool) EncodeOption {
	return func(c *encodeConfig) { c.indentSequence = indent }
}

func encode(n ast.Node) (y *yaml.Node, err error) {
	switch x := n.(type) {
	case *ast.BasicLit:
		y, err = encodeScalar(x)

	case *ast.ListLit:
		y, err = encodeExprs(x.Elts)
		line := x.Lbrack.Line()
		if err == nil && line > 0 && line == x.Rbrack.Line() {
			y.Style = yaml.FlowStyle
		}

	case *ast.StructLit:
		y, err = encodeDecls(x.Elts)
		line := x.Lbrace.Line()
		if err == nil && line > 0 && line == x.Rbrace.Line() {
			y.Style = yaml.FlowStyle
		}

	case *ast.File:
		y, err = encodeDecls(x.Decls)

	case *ast.UnaryExpr:
		b, ok := x.X.(*ast.BasicLit)
		if ok && x.Op == token.SUB && (b.Kind == token.INT || b.Kind == token.FLOAT) {
			y, err = encodeScalar(b)
			if err != nil {
				return nil, err
			}
			if !strings.HasPrefix(y.Value, "-") {
				y.Value = "-" + y.Value
				break
			}
		}
		return nil, errors.Newf(x.Pos(), "yaml: unsupported node %s (%T)", astinternal.DebugStr(x), x)
	default:
		return nil, errors.Newf(x.Pos(), "yaml: unsupported node %s (%T)", astinternal.DebugStr(x), x)
	}
	if err != nil {
		return nil, err
	}
	addDocs(n, y, y)
	return y, nil
}

func encodeScalar(b *ast.BasicLit) (n *yaml.Node, err error) {
	n = &yaml.Node{Kind: yaml.ScalarNode}

	// TODO: use cue.Value and support attributes for setting YAML tags.

	switch b.Kind {
	case token.INT:
		_, ok := new(big.Int).SetString(b.Value, 0)
		if err := setNum(n, b.Value, ok); err != nil {
			return nil, err
		}

	case token.FLOAT:
		_, _, perr := new(big.Float).Parse(b.Value, 0)
		if err := setNum(n, b.Value, perr == nil); err != nil {
			return nil, err
		}

	case token.TRUE, token.FALSE, token.NULL:
		n.Value = b.Value

	case token.STRING:
		info, nStart, _, err := literal.ParseQuotes(b.Value, b.Value)
		if err != nil {
			return nil, err
		}
		str, err := info.Unquote(b.Value[nStart:])
		if err != nil {
			return nil, errors.Newf(b.Pos(), "invalid string literal %q: %v", b.Value, err)
		}
		n.SetString(str)

		switch {
		case !info.IsDouble():
			n.Tag = "!!binary"
			n.Value = base64.StdEncoding.EncodeToString([]byte(str))

		case info.IsMulti():
			// Preserve multi-line format.
			n.Style = yaml.LiteralStyle

		default:
			if yamlbase.IsYAML11NonString(str) {
				n.Style = yaml.DoubleQuotedStyle
			}
		}

	default:
		return nil, errors.Newf(b.Pos(), "unknown literal type %v", b.Kind)
	}
	return n, nil
}

// setNum sets n to the number literal s, kept as written if Go's math/big
// parses it, as decoding s with yaml.Unmarshal would, and normalized otherwise.
func setNum(n *yaml.Node, s string, parsed bool) error {
	if parsed {
		n.Value = s
		return nil
	}

	var ni literal.NumInfo
	if err := literal.ParseNum(s, &ni); err != nil {
		return err
	}
	n.Value = ni.String()
	return nil
}

func encodeExprs(exprs []ast.Expr) (n *yaml.Node, err error) {
	n = &yaml.Node{Kind: yaml.SequenceNode}

	for _, elem := range exprs {
		e, err := encode(elem)
		if err != nil {
			return nil, err
		}
		n.Content = append(n.Content, e)
	}
	return n, nil
}

// extractYAMLTag looks for @yaml(,tag="...") attribute and returns the tag value.
// A verbatim tag "!<uri>" is returned as its bare URI, which yaml.v3 writes
// back as "!<uri>", and percent escapes are decoded, as yaml.v3 adds them.
// Returns an empty string if no @yaml attribute or no tag argument is found.
// Returns an error if the attribute is malformed, or if the attributes
// disagree on the tag.
func extractYAMLTag(attrs []*ast.Attribute) (string, error) {
	tag := ""
	var pos token.Pos
	for _, attr := range attrs {
		if attr.Name() != "yaml" {
			continue
		}
		parsed := internal.ParseAttr(attr)
		if parsed.Err != nil {
			return "", parsed.Err
		}
		val, found, err := parsed.Lookup(1, "tag")
		if err != nil {
			return "", err
		}
		if !found || val == "" {
			continue
		}
		if tag != "" && val != tag {
			return "", errors.Newf(attr.Pos(), "yaml: conflicting tags %q and %q", tag, val)
		}
		tag, pos = val, attr.Pos()
	}
	if !utf8.ValidString(tag) {
		// yaml.v3 loops on a tag which is not valid UTF-8.
		return "", errors.Newf(pos, "yaml: invalid tag %q: not valid UTF-8", tag)
	}
	return nodeTag(tag), nil
}

// nodeTag returns the [yaml.Node.Tag] which yaml.v3 writes as the given
// tag. yaml.v3 writes a node tag starting with "!" as a local tag, and
// any other as a verbatim tag, or with "!!" for the core tags, escaping
// each as it goes. So the brackets of a verbatim tag are dropped, and
// percent escapes are decoded. A tag which yaml.v3 cannot write is kept
// as given: one which decodes as the non-specific tag "!", or as a
// local tag starting with "!!", which yaml.v3 takes for a core tag.
func nodeTag(tag string) string {
	var t string
	if body, ok := strings.CutPrefix(tag, "!!"); ok {
		return "!!" + unescapeTag(body)
	} else if uri, ok := strings.CutPrefix(tag, "!<"); ok && len(uri) > 1 && strings.HasSuffix(uri, ">") {
		t = unescapeTag(uri[:len(uri)-1])
	} else {
		t = unescapeTag(tag)
	}
	if t == "!" || strings.HasPrefix(t, "!!") {
		return tag
	}
	return t
}

// unescapeTag decodes the percent escapes in a tag, each run of which
// must encode a UTF-8 character, as in the YAML parser. Any other "%"
// is kept as is.
func unescapeTag(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); {
		if r, n := unescapeRune(s[i:]); n > 0 {
			sb.WriteRune(r)
			i += n
		} else {
			sb.WriteByte(s[i])
			i++
		}
	}
	return sb.String()
}

// unescapeRune decodes the percent escapes of a UTF-8 character at the
// start of s, returning it and the length of its escapes, or 0 if s does
// not start with one.
func unescapeRune(s string) (rune, int) {
	var buf [utf8.UTFMax]byte
	for n := 0; n < len(buf) && len(s) >= 3*(n+1) && s[3*n] == '%'; n++ {
		b, err := strconv.ParseUint(s[3*n+1:3*n+3], 16, 8)
		if err != nil {
			break
		}
		buf[n] = byte(b)
		if utf8.FullRune(buf[:n+1]) {
			r, size := utf8.DecodeRune(buf[:n+1])
			if r == utf8.RuneError && size <= 1 {
				break
			}
			return r, 3 * (n + 1)
		}
	}
	return 0, 0
}

// encodeDecls converts a sequence of declarations to a value. If it encounters
// an embedded value, it will return this expression. This is more relaxed for
// structs than is currently allowed for CUE, but the expectation is that this
// will be allowed at some point. The input would still be illegal CUE.
func encodeDecls(decls []ast.Decl) (n *yaml.Node, err error) {
	n = &yaml.Node{Kind: yaml.MappingNode}

	docForNext := strings.Builder{}
	var lastHead, lastFoot *yaml.Node
	var attrs []*ast.Attribute
	hasEmbed := false
	for _, d := range decls {
		// [cue.Value.Syntax] emits embedded expressions bare.
		if x, ok := d.(ast.Expr); ok {
			d = &ast.EmbedDecl{Expr: x}
		}
		switch x := d.(type) {
		default:
			return nil, errors.Newf(x.Pos(), "yaml: unsupported node %s (%T)", astinternal.DebugStr(x), x)

		case *ast.Package:
			if len(n.Content) > 0 {
				return nil, errors.Newf(x.Pos(), "invalid package clause")
			}
			continue

		case *ast.CommentGroup:
			docForNext.WriteString(docToYAML(x))
			docForNext.WriteString("\n\n")
			continue

		case *ast.Attribute:
			attrs = append(attrs, x)
			continue

		case *ast.Field:
			if !internal.IsRegularField(x) {
				return nil, errors.Newf(x.TokenPos, "yaml: definition or hidden fields not allowed")
			}
			if x.Constraint != token.ILLEGAL {
				return nil, errors.Newf(x.TokenPos, "yaml: optional fields not allowed")
			}
			if hasEmbed {
				return nil, errors.Newf(x.TokenPos, "yaml: embedding mixed with fields")
			}
			name, _, err := ast.LabelName(x.Label)
			if err != nil {
				return nil, errors.Newf(x.Label.Pos(), "yaml: only literal labels allowed")
			}

			label := &yaml.Node{}
			addDocs(x.Label, label, label)
			label.SetString(name)
			if yamlbase.IsYAML11NonString(name) {
				label.Style = yaml.DoubleQuotedStyle
			}

			value, err := encode(x.Value)
			if err != nil {
				return nil, err
			}

			yamlTag, err := extractYAMLTag(x.Attrs)
			if err != nil {
				return nil, err
			}
			if yamlTag != "" {
				value.Tag = yamlTag
			}

			lastHead = label
			lastFoot = value
			addDocs(x, label, value)
			n.Content = append(n.Content, label)
			n.Content = append(n.Content, value)

		case *ast.EmbedDecl:
			// Encode first, to report an unsupported node as such.
			e, err := encode(x.Expr)
			if err != nil {
				return nil, err
			}
			if hasEmbed {
				return nil, errors.Newf(x.Pos(), "yaml: multiple embedded values")
			}
			hasEmbed = true
			addDocs(x, e, e)
			lastHead = e
			lastFoot = e
			n.Content = append(n.Content, e)
		}
		if docForNext.Len() > 0 {
			docForNext.WriteString(lastHead.HeadComment)
			lastHead.HeadComment = docForNext.String()
			docForNext.Reset()
		}
	}

	if docForNext.Len() > 0 && lastFoot != nil {
		if !strings.HasSuffix(lastFoot.FootComment, "\n") {
			lastFoot.FootComment += "\n"
		}
		n := docForNext.Len()
		lastFoot.FootComment += docForNext.String()[:n-1]
	}

	if hasEmbed {
		n = n.Content[0]
	}
	// Declaration attributes tag the value as a whole; a tag on the
	// enclosing field wins, as the caller applies it afterwards.
	yamlTag, err := extractYAMLTag(attrs)
	if err != nil {
		return nil, err
	}
	if yamlTag != "" {
		n.Tag = yamlTag
	}
	return n, nil
}

// addDocs prefixes head, replaces line and appends foot comments.
func addDocs(n ast.Node, h, f *yaml.Node) {
	head := ""
	isDoc := false
	for _, c := range ast.Comments(n) {
		switch {
		case c.Line:
			f.LineComment = docToYAML(c)

		case c.Position > 0:
			if f.FootComment != "" {
				f.FootComment += "\n\n"
			} else if relPos := c.Pos().RelPos(); relPos == token.NewSection {
				f.FootComment += "\n"
			}
			f.FootComment += docToYAML(c)

		default:
			if head != "" {
				head += "\n\n"
			}
			head += docToYAML(c)
			isDoc = isDoc || c.Doc
		}
	}

	if head != "" {
		if h.HeadComment != "" || !isDoc {
			head += "\n\n"
		}
		h.HeadComment = head + h.HeadComment
	}
}

// docToYAML converts a CUE CommentGroup to a YAML comment string. This ensures
// that comments with empty lines get properly converted.
func docToYAML(c *ast.CommentGroup) string {
	s := c.Text()
	s = strings.TrimSuffix(s, "\n") // always trims
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if l == "" {
			lines[i] = "#"
		} else {
			lines[i] = "# " + l
		}
	}
	return strings.Join(lines, "\n")
}
