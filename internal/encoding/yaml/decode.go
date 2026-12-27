package yaml

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/encoding/yaml/goccy"
	"cuelang.org/go/internal/encoding/yaml/yamlbase"
)

// TODO(mvdan): we should sanity check that the decoder always produces valid CUE,
// as it is possible to construct a cue/ast syntax tree with invalid literals
// or with expressions that will always error, such as `float & 123`.
//
// One option would be to do this as part of the tests; a more general approach
// may be fuzzing, which would find more bugs and work for any decoder,
// although it may be slow as we need to involve the evaluator.

// Decoder is a temporary interface compatible with both the old and new yaml decoders.
type Decoder = yamlbase.Decoder

// decoder wraps a [yaml.Decoder] to extract CUE syntax tree nodes.
type decoder struct {
	yamlbase.Positions

	yamlDecoder yaml.Decoder

	// yamlNonEmpty is true once yamlDecoder tells us the input YAML wasn't empty.
	// Useful so that we can extract "null" when the input is empty.
	yamlNonEmpty bool

	// decodeErr is returned by any further calls to Decode when not nil.
	decodeErr error

	// pendingHeadComments collects the head (preceding) comments
	// from the YAML nodes we are extracting.
	// We can't add comments to a CUE syntax tree node until we've created it,
	// but we need to extract these comments first since they have earlier positions.
	pendingHeadComments []*ast.Comment

	// extractingAliases holds the aliases being expanded, so that we
	// don't loop forever when expanding YAML anchors, and so that we only
	// count the nodes they produce towards [decoder.aliasNodes].
	extractingAliases map[*yaml.Node]bool

	// aliasNodes counts the nodes produced by alias expansion. See [yamlbase.MaxAliasNodes].
	aliasNodes int

	// closings caches [decoder.findClosing] inside aliases, as there may be many.
	closings map[*yaml.Node]int
}

// TODO(mvdan): this can be io.Reader really, except that token.Pos is offset-based,
// so the only way to really have true Offset+Line+Col numbers is to know
// the size of the entire YAML node upfront.
// With json we can use RawMessage to know the size of the input
// before we extract into ast.Expr, but unfortunately, yaml.Node has no size.

// NewDecoder creates a decoder for YAML values to extract CUE syntax tree nodes.
//
// The filename is used for position information in CUE syntax tree nodes
// as well as any errors encountered while decoding YAML.
func NewDecoder(filename string, b []byte) Decoder {
	if cueexperiment.Flags.YAMLGoccy {
		return goccy.NewDecoder(filename, b)
	}
	return newDecoder(filename, b)
}

// newDecoder creates a decoder for YAML values to extract CUE syntax tree nodes.
func newDecoder(filename string, b []byte) *decoder {
	return &decoder{
		Positions:   yamlbase.NewPositions(filename, b, true),
		yamlDecoder: *yaml.NewDecoder(bytes.NewReader(yamlbase.NormalizeBreaks(b))),
	}
}

// Decode consumes a YAML value and returns it as a CUE syntax tree node.
//
// Empty input decodes as a single `*null | _`. A nil node with an io.EOF
// error is returned once no more YAML values are available for decoding.
func (d *decoder) Decode() (ast.Expr, error) {
	if err := d.decodeErr; err != nil {
		return nil, err
	}
	var yn yaml.Node
	if err := d.yamlDecoder.Decode(&yn); err != nil {
		if err == io.EOF {
			// Any further Decode calls must return EOF to avoid an endless loop.
			d.decodeErr = io.EOF

			// If the input is empty, we produce `*null | _` followed by EOF.
			// Note that when the input contains "---", we get an empty document
			// with a null scalar value inside instead.
			if !d.yamlNonEmpty {
				// Attach positions which at least point to the filename.
				return yamlbase.EmptyExpr(d.File.Pos(0, token.NoRelPos)), nil
			}
			// If the input wasn't empty, we already decoded some CUE syntax nodes,
			// so here we should just return io.EOF to stop.
			return nil, io.EOF
		}
		// Unfortunately, yaml.v3's syntax errors are opaque strings,
		// and they only include line numbers in some but not all cases.
		// TODO(mvdan): improve upstream's errors so they are structured
		// and always contain some position information.
		e := err.Error()
		if s, ok := strings.CutPrefix(e, "yaml: line "); ok {
			// From "yaml: line 3: some issue" to "foo.yaml:3: some issue".
			e = d.File.Name() + ":" + s
		} else if s, ok := strings.CutPrefix(e, "yaml:"); ok {
			// From "yaml: some issue" to "foo.yaml: some issue".
			e = d.File.Name() + ":" + s
		} else {
			return nil, err
		}
		err = errors.New(e)
		// Any further Decode calls repeat this error.
		d.decodeErr = err
		return nil, err
	}
	d.yamlNonEmpty = true
	clear(d.closings) // the nodes of any previous document are gone
	return d.extract(&yn)
}

// Unmarshal parses a single YAML value to a CUE expression.
func Unmarshal(filename string, data []byte) (ast.Expr, error) {
	return yamlbase.Unmarshal(NewDecoder(filename, data))
}

// countAliasNode rejects documents whose aliases expand into too large a
// tree; nodes outside an alias map one-to-one to the input, so are not
// counted.
func (d *decoder) countAliasNode(yn *yaml.Node) error {
	if len(d.extractingAliases) > 0 {
		d.aliasNodes++
		if d.aliasNodes > yamlbase.MaxAliasNodes {
			return d.posErrorf(yn, "aliases expand to more than %d nodes", yamlbase.MaxAliasNodes)
		}
	}
	return nil
}

func (d *decoder) extract(yn *yaml.Node) (ast.Expr, error) {
	if err := d.countAliasNode(yn); err != nil {
		return nil, err
	}
	d.addHeadCommentsToPending(yn)
	var expr ast.Expr
	var err error
	switch yn.Kind {
	case yaml.DocumentNode:
		expr, err = d.document(yn)
	case yaml.SequenceNode:
		expr, err = d.sequence(yn)
	case yaml.MappingNode:
		expr, err = d.mapping(yn)
	case yaml.ScalarNode:
		expr, err = d.scalar(yn)
	case yaml.AliasNode:
		expr, err = d.alias(yn)
	default:
		return nil, d.posErrorf(yn, "unknown yaml node kind: %d", yn.Kind)
	}
	if err != nil {
		return nil, err
	}
	d.addCommentsToNode(expr, yn, 1)
	return expr, nil
}

// comments parses a newline-delimited list of YAML "#" comments
// and turns them into a list of cue/ast comments.
func (d *decoder) comments(src string) []*ast.Comment {
	if src == "" {
		return nil
	}
	var comments []*ast.Comment
	for line := range strings.SplitSeq(src, "\n") {
		if line == "" {
			continue // yaml.v3 comments have a trailing newline at times
		}
		comments = append(comments, &ast.Comment{
			// Trim the leading "#".
			// Note that yaml.v3 does not give us comment positions.
			Text: "//" + line[1:],
		})
	}
	return comments
}

// addHeadCommentsToPending parses a node's head comments and adds them to a pending list,
// to be used later by addCommentsToNode once a cue/ast node is constructed.
func (d *decoder) addHeadCommentsToPending(yn *yaml.Node) {
	comments := d.comments(yn.HeadComment)
	// TODO(mvdan): once yaml.v3 records comment positions,
	// we can better ensure that sections separated by empty lines are kept that way.
	// For now, all we can do is approximate by counting lines,
	// and assuming that head comments are not separated from their node.
	// This will be wrong in some cases, moving empty lines, but is better than nothing.
	if len(d.pendingHeadComments) == 0 && len(comments) > 0 {
		c := comments[0]
		if d.LastOffset >= 0 && (yn.Line-len(comments))-d.OffsetLine(d.LastOffset) >= 2 {
			c.Slash = c.Slash.WithRel(token.NewSection)
		}
	}
	d.pendingHeadComments = append(d.pendingHeadComments, comments...)
}

// addCommentsToNode adds any pending head comments, plus a YAML node's line
// and foot comments, to a cue/ast node.
func (d *decoder) addCommentsToNode(n ast.Node, yn *yaml.Node, linePos int8) {
	// cue/ast and cue/format are not able to attach a comment to a node
	// when the comment immediately follows the node.
	// For some nodes like fields, the best we can do is move the comments up.
	// For the root-level struct, we do want to leave comments
	// at the end of the document to be left at the very end.
	//
	// TODO(mvdan): can we do better? for example, support attaching trailing comments to a cue/ast.Node?
	footComments := d.comments(yn.FootComment)
	if _, ok := n.(*ast.StructLit); !ok {
		d.pendingHeadComments = append(d.pendingHeadComments, footComments...)
		footComments = nil
	}
	if comments := d.pendingHeadComments; len(comments) > 0 {
		ast.AddComment(n, &ast.CommentGroup{
			Doc:      true,
			Position: 0,
			List:     comments,
		})
	}
	if comments := d.comments(yn.LineComment); len(comments) > 0 {
		ast.AddComment(n, &ast.CommentGroup{
			Line:     true,
			Position: linePos,
			List:     comments,
		})
	}
	if comments := footComments; len(comments) > 0 {
		ast.AddComment(n, &ast.CommentGroup{
			// After 100 tokens, so that the comment goes after the entire node.
			// TODO(mvdan): this is hacky, can the cue/ast API support trailing comments better?
			Position: 100,
			List:     comments,
		})
	}
	d.pendingHeadComments = nil
}

func (d *decoder) posErrorf(yn *yaml.Node, format string, args ...any) error {
	// TODO(mvdan): use columns as well; for now they are left out to avoid test churn
	// return fmt.Errorf(d.Pos(n).String()+" "+format, args...)
	return fmt.Errorf(d.File.Name()+":"+strconv.Itoa(yn.Line)+": "+format, args...)
}

// yamlOffset converts a YAML node's line and column to a byte offset.
func (d *decoder) yamlOffset(yn *yaml.Node) int {
	return d.Offset(yn.Line, yn.Column)
}

// contentOffset returns the byte offset where a node's content starts.
// For flow-style nodes, that is the opening delimiter (open), past any
// anchor (&name) or tag (!name). Block-style nodes only skip an anchor.
func (d *decoder) contentOffset(yn *yaml.Node, open byte) int {
	offset := d.yamlOffset(yn)
	switch {
	case yn.Style&yaml.FlowStyle != 0:
		if yn.Anchor != "" || yn.Style&yaml.TaggedStyle != 0 {
			offset += max(bytes.IndexByte(d.Src[offset:], open), 0)
		}
	case yn.Anchor != "":
		offset = d.SkipAnchor(offset, yn.Anchor)
	}
	return offset
}

// findClosing returns the offset of the byte closing the flow collection yn,
// whose children are already decoded, and moves LastOffset past it.
func (d *decoder) findClosing(yn *yaml.Node, open, close byte) int {
	if i, ok := d.closings[yn]; ok {
		d.LastOffset = i + 1
		return i
	}
	start := d.contentOffset(yn, open)
	if start == len(d.Src) || d.Src[start] != open {
		return d.LastOffset // a mapping without braces, such as `[a: 1]`
	}
	// Start at the last plain scalar, or past any other last value.
	i := max(d.LastOffset, start+1)
	for start = i; i < len(d.Src) && d.Src[i] != close; i++ {
		// Skip comments. A # inside a plain scalar does not start one.
		if d.Src[i] == '#' && (i == start || strings.IndexByte(" \t\r\n,", d.Src[i-1]) >= 0) {
			i = d.Lines[d.OffsetLine(i)] - 1
		}
	}
	i = min(i, len(d.Src)-1) // not found; shouldn't happen with valid YAML
	d.LastOffset = i + 1
	if len(d.extractingAliases) > 0 {
		if d.closings == nil {
			d.closings = make(map[*yaml.Node]int)
		}
		d.closings[yn] = i
	}
	return i
}

// skipQuoted returns the offset past the next string using the given quotes.
func (d *decoder) skipQuoted(i int, quote byte) int {
	i += max(bytes.IndexByte(d.Src[i:], quote), 0) // skip any anchor or tag
	// An escaped quote such as 'it''s' is the same as two strings in a row.
	for i < len(d.Src) && d.Src[i] == quote {
		for i++; i < len(d.Src) && d.Src[i] != quote; i++ {
			if quote == '"' && d.Src[i] == '\\' {
				i++ // skip escaped character
			}
		}
		i++
	}
	return min(i, len(d.Src))
}

func (d *decoder) document(yn *yaml.Node) (ast.Expr, error) {
	if n := len(yn.Content); n != 1 {
		return nil, d.posErrorf(yn, "yaml document nodes are meant to have one content node but have %d", n)
	}
	return d.extract(yn.Content[0])
}

func (d *decoder) sequence(yn *yaml.Node) (ast.Expr, error) {
	parentScopeEnd := d.ScopeEnd // save before the loop modifies it
	list := &ast.ListLit{
		// Compute the bracket position directly without the side
		// effects of d.Pos. Like struct braces, brackets are a CUE
		// concept with no YAML counterpart in block-style sequences.
		// Use contentOffset to skip past any anchor prefix.
		Lbrack: d.File.Pos(d.contentOffset(yn, '['), token.Blank),
	}

	// Unlike mappings which use d.label for keys, sequences extract
	// elements directly. Advance LastOffset so that element relative
	// positions are computed against the sequence node, not whatever
	// came before it.
	if ynOffset := d.yamlOffset(yn); ynOffset >= d.LastOffset {
		d.LastOffset = ynOffset
	}

	multiline := false
	if len(yn.Content) > 0 {
		multiline = yn.Line < yn.Content[len(yn.Content)-1].Line
	}

	// If a list is empty, or ends with a struct, the closing `]` is on the same line.
	closeSameLine := true
	for i, c := range yn.Content {
		d.ForceNewline = multiline
		// Set the scope end for the element we're about to extract.
		if i+1 < len(yn.Content) {
			d.ScopeEnd = d.ScopeEndBefore(yn.Content[i+1].Line, yn.Content[i+1].HeadComment != "")
		} else {
			d.ScopeEnd = parentScopeEnd
		}
		elem, err := d.extract(c)
		if err != nil {
			return nil, err
		}
		list.Elts = append(list.Elts, elem)
		// A list of structs begins with `[{`, so let it end with `}]`.
		_, closeSameLine = elem.(*ast.StructLit)
	}
	d.ForceNewline = false // still set if the last element had no positions

	if yn.Style&yaml.FlowStyle != 0 {
		// Flow-style sequence: find the actual ']' in the source.
		list.Rbrack = d.File.Pos(d.findClosing(yn, '[', ']'), token.Blank)

	} else if len(yn.Content) > 0 {
		// In block-style, there are no explicit brackets, so we have to
		// guess. We want to be as greedy as possible, so we go one byte
		// before the end of our parent node. This intentionally
		// includes whitespace after the end of this sequence but before
		// the end of our parent.
		rel := token.Blank
		if multiline && !closeSameLine {
			rel = token.Newline
		}
		list.Rbrack = d.File.Pos(parentScopeEnd-1, rel)

	} else {
		list.Rbrack = list.Lbrack
	}
	return list, nil
}

func (d *decoder) mapping(yn *yaml.Node) (ast.Expr, error) {
	parentScopeEnd := d.ScopeEnd // save before insertMap modifies it
	strct := &ast.StructLit{
		Lbrace: d.File.Pos(d.contentOffset(yn, '{'), token.Blank),
	}
	multiline := false
	if len(yn.Content) > 0 {
		multiline = yn.Line < yn.Content[len(yn.Content)-1].Line
	}

	if err := d.insertMap(yn, strct, false, nil); err != nil {
		return nil, err
	}
	yamlbase.LayoutFields(strct, multiline, yn.Style&yaml.FlowStyle != 0)

	if yn.Style&yaml.FlowStyle != 0 {
		// Flow-style mapping: find the actual '}' in the source.
		strct.Rbrace = d.File.Pos(d.findClosing(yn, '{', '}'), token.Blank)

	} else if len(yn.Content) > 0 {
		// In block-style, there are no explicit braces, so we have to
		// guess. We want to be as greedy as possible, so we go one byte
		// before the end of our parent node. This intentionally
		// includes whitespace after the end of this mapping but before
		// the end of our parent.
		strct.Rbrace = d.File.Pos(parentScopeEnd-1, token.Blank)

	} else {
		strct.Rbrace = strct.Lbrace
	}
	return strct, nil
}

func (d *decoder) insertMap(yn *yaml.Node, m *ast.StructLit, mergeValues bool, ownKeys map[string]bool) error {
	// A mapping's own keys take precedence over merged ones regardless of
	// their order, so track them when there is a merge key to leave out any
	// merged key which collides with one.
	merging := mergeValues
	if !merging && slices.ContainsFunc(yn.Content, isMerge) {
		ownKeys = make(map[string]bool)
	}
	parentScopeEnd := d.ScopeEnd
	l := len(yn.Content)
outer:
	for i := 0; i < l; i += 2 {
		yk, yv := yn.Content[i], yn.Content[i+1]
		d.addHeadCommentsToPending(yk)

		// Set the scope end for the value we're about to extract.
		if i+2 < l {
			d.ScopeEnd = d.ScopeEndBefore(yn.Content[i+2].Line, yn.Content[i+2].HeadComment != "")
		} else {
			d.ScopeEnd = parentScopeEnd
		}

		if isMerge(yk) {
			mergeValues = true
			if err := d.merge(yv, m, ownKeys); err != nil {
				return err
			}
			continue
		}

		field := &ast.Field{}
		label, err := d.label(yk)
		if err != nil {
			return err
		}
		var key string
		if ownKeys != nil {
			key = yamlbase.LabelStr(label)
			if merging && ownKeys[key] {
				continue
			}
			if !merging {
				ownKeys[key] = true
			}
		}
		d.addCommentsToNode(field, yk, 2)
		field.Label = label

		if mergeValues {
			for _, decl := range m.Elts {
				f := decl.(*ast.Field)
				name, _, err := ast.LabelName(f.Label)
				if err == nil && name == key {
					f.Value, err = d.extract(yv)
					if err != nil {
						return err
					}
					continue outer
				}
			}
		}

		value, err := d.extract(yv)
		if err != nil {
			return err
		}
		field.Value = value

		m.Elts = append(m.Elts, field)
	}
	return nil
}

func (d *decoder) merge(yn *yaml.Node, m *ast.StructLit, ownKeys map[string]bool) error {
	// A merged mapping may be anywhere in the source, so reset LastOffset for it.
	// Then continue from the end of the merge value, for any comment after it.
	defer func(saved int) { d.LastOffset = max(d.LastOffset, saved) }(max(d.LastOffset, d.yamlOffset(yn)))
	d.LastOffset = -1

	// Merging maps without fields extracts no nodes, so count merges too.
	if err := d.countAliasNode(yn); err != nil {
		return err
	}
	switch yn.Kind {
	case yaml.MappingNode:
		if err := d.insertMap(yn, m, true, ownKeys); err != nil {
			return err
		}
		if yn.Style&yaml.FlowStyle != 0 {
			// Move past the '}', as mapping looks for that of its parent.
			d.findClosing(yn, '{', '}')
		}
		return nil
	case yaml.AliasNode:
		if err := d.enterAlias(yn); err != nil {
			return err
		}
		defer delete(d.extractingAliases, yn)
		return d.merge(yn.Alias, m, ownKeys)
	case yaml.SequenceNode:
		// Step backwards as earlier nodes take precedence.
		for _, c := range slices.Backward(yn.Content) {
			if err := d.merge(c, m, ownKeys); err != nil {
				return err
			}
		}
		return nil
	default:
		return d.posErrorf(yn, "map merge requires map or sequence of maps as the value")
	}
}

func (d *decoder) label(yn *yaml.Node) (ast.Label, error) {
	pos := d.Pos(d.yamlOffset(yn))

	var expr ast.Expr
	var err error
	var value string
	switch yn.Kind {
	case yaml.ScalarNode:
		if tag := scalarTag(yn); tag == strTag || tag == timestampTag {
			// The key is a string as is; avoid quoting it as a literal.
			label := ast.NewStringLabel(yn.Value)
			ast.SetPos(label, pos)
			return label, nil
		}
		expr, err = d.scalar(yn)
		value = yn.Value
	case yaml.AliasNode:
		if yn.Alias.Kind != yaml.ScalarNode {
			return nil, d.posErrorf(yn, "invalid map key: %v", yn.Alias.ShortTag())
		}
		expr, err = d.alias(yn)
		value = yn.Alias.Value
	default:
		return nil, d.posErrorf(yn, "invalid map key: %v", yn.ShortTag())
	}
	if err != nil {
		return nil, err
	}

	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind != token.STRING {
			// With incoming YAML like `Null: 1`, the key scalar is normalized to "null".
			value = expr.Value
		}
		label := ast.NewStringLabel(value)
		ast.SetPos(label, pos)
		return label, nil
	default:
		return nil, d.posErrorf(yn, "invalid label "+value)
	}
}

const (
	// TODO(mvdan): The strings below are from yaml.v3; should we be relying on upstream somehow?
	nullTag      = "!!null"
	boolTag      = "!!bool"
	strTag       = "!!str"
	intTag       = "!!int"
	floatTag     = "!!float"
	timestampTag = "!!timestamp"
	binaryTag    = "!!binary"
	mergeTag     = "!!merge"
)

// rxAnyOctalYaml11 uses the implicit tag resolution regular expression for base-8 integers
// from YAML's 1.1 spec, but including the 8 and 9 digits which aren't valid for octal integers.
var rxAnyOctalYaml11 = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[-+]?0[0-9_]+$`)
})

// isBigInt reports whether yaml.v3 would resolve the plain scalar s as
// an integer if it had no 64-bit limit: s starts with a sign or a digit,
// and without underscores, it is an integer as [strconv.ParseInt] with
// base 0 accepts.
func isBigInt(s string) bool {
	if s == "" || strings.IndexByte("+-0123456789", s[0]) < 0 {
		return false
	}
	s = strings.ReplaceAll(s, "_", "")
	if s[0] == '+' || s[0] == '-' {
		s = s[1:]
	}
	digits := "0123456789"
	if len(s) > 1 && s[0] == '0' {
		switch s[1] {
		case 'x', 'X':
			digits, s = "0123456789abcdefABCDEF", s[2:]
		case 'b', 'B':
			digits, s = "01", s[2:]
		case 'o', 'O':
			digits, s = "01234567", s[2:]
		default:
			digits = "01234567"
		}
	}
	return s != "" && strings.Trim(s, digits) == ""
}

// scalarTag returns the tag which the scalar yn is decoded as.
func scalarTag(yn *yaml.Node) string {
	tag := yn.ShortTag()
	tagged := yn.Style&yaml.TaggedStyle != 0
	// A zero style means an untagged plain scalar.
	if yn.Style == 0 && (tag == floatTag || tag == strTag) && isBigInt(yn.Value) {
		// yaml.v3 resolves integers which do not fit in 64 bits as floats
		// or strings, but YAML and CUE integers have no size limit.
		tag = intTag
	} else if !tagged && tag == floatTag && rxAnyOctalYaml11().MatchString(yn.Value) {
		// If the value looks like a YAML 1.1 octal literal, the input
		// was like `01289` and not a valid octal integer. The safest
		// thing to do, and what most YAML decoders do, is to interpret
		// it as a string.
		tag = strTag
	}
	return tag
}

func (d *decoder) scalar(yn *yaml.Node) (ast.Expr, error) {
	tag := scalarTag(yn)
	tagged := yn.Style&yaml.TaggedStyle != 0
	offset := d.yamlOffset(yn)
	pos := d.Pos(offset)
	// Move past quoted strings, which may use many lines or hold any brackets.
	switch yn.Style &^ yaml.TaggedStyle {
	case yaml.DoubleQuotedStyle:
		d.LastOffset = max(d.LastOffset, d.skipQuoted(offset, '"'))
	case yaml.SingleQuotedStyle:
		d.LastOffset = max(d.LastOffset, d.skipQuoted(offset, '\''))
	}
	switch tag {
	// TODO: use parse literal or parse expression instead.
	case timestampTag:
		return &ast.BasicLit{
			ValuePos: pos,
			Kind:     token.STRING,
			Value:    literal.String.Quote(yn.Value),
		}, nil
	case strTag:
		return &ast.BasicLit{
			ValuePos: pos,
			Kind:     token.STRING,
			Value:    literal.String.WithOptionalTabIndent(1).WithOptionalHashes().Quote(yn.Value),
		}, nil

	case binaryTag:
		data, err := base64.StdEncoding.DecodeString(yn.Value)
		if err != nil {
			return nil, d.posErrorf(yn, "!!binary value contains invalid base64 data")
		}
		return &ast.BasicLit{
			ValuePos: pos,
			Kind:     token.STRING,
			Value:    literal.Bytes.Quote(string(data)),
		}, nil

	case boolTag:
		t := false
		switch yn.Value {
		// TODO(mvdan): The strings below are from yaml.v3; should we be relying on upstream somehow?
		case "true", "True", "TRUE":
			t = true
		}
		lit := ast.NewBool(t)
		lit.ValuePos = pos
		return lit, nil

	case intTag:
		expr, err := yamlbase.IntExpr(pos, yn.Value)
		if err != nil {
			return nil, d.posErrorf(yn, "%v", err)
		}
		return expr, nil

	case floatTag:
		if num, ok := yamlbase.SpecialFloats[yn.Value]; ok {
			return yamlbase.MakeNum(pos, num, token.FLOAT), nil
		}
		expr, err := yamlbase.FloatExpr(pos, yn.Value, tagged)
		if err != nil {
			return nil, d.posErrorf(yn, "%v", err)
		}
		return expr, nil

	case nullTag:
		return &ast.BasicLit{
			ValuePos: pos.WithRel(token.Blank),
			Kind:     token.NULL,
			Value:    "null",
		}, nil
	default:
		return nil, d.posErrorf(yn, "cannot unmarshal tag %q", tag)
	}
}

// enterAlias marks the alias yn, which may be a value or a merge key, as
// being expanded, rejecting an alias which is already being expanded.
// The caller deletes yn from [decoder.extractingAliases] once expanded.
func (d *decoder) enterAlias(yn *yaml.Node) error {
	if d.extractingAliases[yn] {
		// TODO this could actually be allowed in some circumstances.
		return d.posErrorf(yn, "anchor %q value contains itself", yn.Value)
	}
	if d.extractingAliases == nil {
		d.extractingAliases = make(map[*yaml.Node]bool)
	}
	d.extractingAliases[yn] = true
	return nil
}

func (d *decoder) alias(yn *yaml.Node) (ast.Expr, error) {
	if err := d.enterAlias(yn); err != nil {
		return nil, err
	}
	defer delete(d.extractingAliases, yn)

	start := d.yamlOffset(yn)
	return d.AtAlias(start, start+len(yn.Value), func() (ast.Expr, error) {
		return d.extract(yn.Alias)
	})
}

func isMerge(yn *yaml.Node) bool {
	// TODO(mvdan): The boolean logic below is from yaml.v3; should we be relying on upstream somehow?
	return yn.Kind == yaml.ScalarNode && yn.Value == "<<" && (yn.Tag == "" || yn.Tag == "!" || yn.ShortTag() == mergeTag)
}
