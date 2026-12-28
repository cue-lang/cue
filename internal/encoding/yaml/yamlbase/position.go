// Copyright 2026 The CUE Authors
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

package yamlbase

import (
	"bytes"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
)

// Positions tracks the source positions given to the CUE syntax tree nodes
// decoded from a YAML input.
type Positions struct {
	Src  []byte
	File *token.File
	// Lines holds the offset of the start of each line,
	// followed by the length of Src.
	Lines []int
	// runeOffsets is like Lines for each character, or nil if Src is ASCII.
	runeOffsets []int

	// LastOffset is the byte offset of the last position given out by
	// [Positions.Pos], used for working out relative positions such as
	// [token.NewSection]. This offset can only increase, moving forward
	// in the file. A value of -1 means no position has been recorded
	// yet.
	LastOffset int

	// ForceNewline puts the next element of a multi-line sequence on a new line.
	ForceNewline bool

	// ScopeEnd is the byte offset (exclusive) bounding the current
	// node's extent in the source. Used to compute Rbrace positions
	// for struct literals: the Rbrace is placed at offset ScopeEnd-1
	// (typically the \n ending the last line before the next content).
	ScopeEnd int
}

// NewPositions returns the state to decode src from its start.
// See [lineStarts] for yaml11Breaks.
func NewPositions(filename string, src []byte, yaml11Breaks bool) Positions {
	file := token.NewFile(filename, 0, len(src))
	lines := lineStarts(src, yaml11Breaks)
	file.SetLines(lines)
	p := Positions{
		Src:        src,
		File:       file,
		Lines:      append(lines, len(src)),
		LastOffset: -1,
		ScopeEnd:   len(src),
	}
	if count := utf8.RuneCount(src); count < len(src) {
		p.runeOffsets = make([]int, 0, count+1)
		for i := range string(src) {
			p.runeOffsets = append(p.runeOffsets, i)
		}
		p.runeOffsets = append(p.runeOffsets, len(src))
	}
	return p
}

// Offset converts a 1-indexed line and column to a byte offset within Src.
// Both YAML parsers count columns in characters.
func (p *Positions) Offset(line, column int) int {
	start := p.Lines[p.clampLine(line)-1]
	if p.runeOffsets == nil {
		return min(start+column-1, len(p.Src))
	}
	i, _ := slices.BinarySearch(p.runeOffsets, start)
	return p.runeOffsets[min(i+column, len(p.runeOffsets))-1]
}

// clampLine keeps a line within Src, as yaml.v3 may find more of them in UTF-16.
func (p *Positions) clampLine(line int) int {
	return min(max(line, 1), len(p.Lines))
}

// OffsetLine returns a 1-indexed line number for the given byte offset.
func (p *Positions) OffsetLine(offset int) int {
	// The number of line starts at or before the offset is its line number.
	line, _ := slices.BinarySearch(p.Lines, offset+1)
	return line
}

// Pos converts a byte offset to a cue/ast position, and updates LastOffset.
// The result has no relative position if the offset is before LastOffset.
func (p *Positions) Pos(offset int) token.Pos {
	pos := p.File.Pos(offset, token.NoRelPos)

	if p.ForceNewline {
		p.ForceNewline = false
		pos = pos.WithRel(token.Newline)
	} else if p.LastOffset >= 0 {
		// Such as with goccy at a key which has an anchor or tag, or is an alias.
		if offset < p.LastOffset {
			return pos
		}
		switch lines := p.OffsetLine(offset) - p.OffsetLine(p.LastOffset); {
		case lines >= 2:
			pos = pos.WithRel(token.NewSection)
		case lines == 1:
			pos = pos.WithRel(token.Newline)
		case offset > p.LastOffset:
			pos = pos.WithRel(token.Blank)
		default:
			pos = pos.WithRel(token.NoSpace)
		}
	}
	p.LastOffset = offset
	return pos
}

// IsBlankLine reports whether the 0-indexed line contains only whitespace.
func (p *Positions) IsBlankLine(lineIdx int) bool {
	return len(bytes.Trim(p.Src[p.Lines[lineIdx]:p.Lines[lineIdx+1]], " \t\r\n")) == 0
}

// IsCommentLine reports whether the 0-indexed line is a comment-only
// line (optional leading whitespace followed by '#').
func (p *Positions) IsCommentLine(lineIdx int) bool {
	line := p.Src[p.Lines[lineIdx]:p.Lines[lineIdx+1]]
	return bytes.HasPrefix(bytes.TrimLeft(line, " \t"), []byte("#"))
}

// ScopeEndBefore computes the scope end before the YAML node starting at
// the given 1-indexed line, excluding the node's head comments and their
// surrounding blank lines from the scope. This ensures that comments
// belonging to the next sibling are not consumed by the current node's
// scope.
func (p *Positions) ScopeEndBefore(line int, hasHeadComments bool) int {
	line = p.clampLine(line)
	if !hasHeadComments {
		return p.Lines[line-1]
	}
	// Walk backwards from the line before the node, skipping blank lines
	// and then comment lines that belong to the node's head comments.
	lineIdx := line - 2 // 0-indexed line just before the node
	for lineIdx >= 0 && p.IsBlankLine(lineIdx) {
		lineIdx--
	}
	for lineIdx >= 0 && p.IsCommentLine(lineIdx) {
		lineIdx--
	}
	return p.Lines[lineIdx+1]
}

// SkipAnchor returns the offset where the block-style collection after the
// anchor at the given offset starts. We want to be as greedy as possible,
// so stop right after the first newline past the anchor, or at the first
// non-whitespace, whichever is sooner.
func (p *Positions) SkipAnchor(offset int, name string) int {
	offset += 1 + len(name) // skip '&' and anchor name
	for ; offset < len(p.Src); offset++ {
		switch p.Src[offset] {
		case ' ', '\t':
		case '\n', '\r':
			return offset + 1
		default:
			return offset
		}
	}
	return offset
}

// AtAlias calls extract to expand the alias spanning the given offsets.
// The aliased node is earlier in the source, so LastOffset is reset for the call,
// and then continues from the end of the alias.
func (p *Positions) AtAlias(start, end int, extract func() (ast.Expr, error)) (ast.Expr, error) {
	lastOffset, scopeEnd := p.LastOffset, p.ScopeEnd
	p.LastOffset = -1 // no position yet, so Pos produces valid positions for the alias's children
	node, err := extract()
	p.LastOffset, p.ScopeEnd = max(lastOffset, end), scopeEnd
	if err != nil {
		return nil, err
	}

	// Comments after the aliased node stay with its anchor.
	// Those before it may be the alias's own.
	ast.SetComments(node, slices.DeleteFunc(ast.Comments(node), func(cg *ast.CommentGroup) bool {
		return !cg.Doc
	}))

	// For container types, override brace/bracket positions to reflect
	// the alias reference site (*name), not the anchor definition site.
	// The alias is where this value logically appears in the document.
	switch n := node.(type) {
	case *ast.StructLit:
		n.Lbrace = p.File.Pos(start, token.Blank)
		n.Rbrace = p.File.Pos(end, token.Blank)
	case *ast.ListLit:
		n.Lbrack = p.File.Pos(start, token.Blank)
		n.Rbrack = p.File.Pos(end, token.Blank)
	}
	return node, nil
}

// LayoutFields starts all fields of a mapping on a new line, or none of them
// if it is in flow style and neither its source nor any field is multi-line.
// Their own lines do not matter, as fields from a merge key may be anywhere.
func LayoutFields(m *ast.StructLit, multiline, flow bool) {
	rel := token.Newline
	if !multiline && !slices.ContainsFunc(m.Elts, isMultilineDecl) {
		switch {
		case flow:
			rel = token.Blank
		case len(m.Elts) < 2:
			return // a single field such as `- a: 1` depends on what is around it
		}
	}
	for _, decl := range m.Elts {
		ast.SetRelPos(decl, rel)
	}
}

// isMultilineDecl is like [isMultiline], ignoring a line break before decl.
func isMultilineDecl(decl ast.Decl) bool {
	field, ok := decl.(*ast.Field)
	return len(ast.Comments(decl)) > 0 || (ok && isMultiline(field.Value))
}

// isMultiline reports whether a decoded value has any comments or line breaks,
// including one before it.
func isMultiline(x ast.Expr) bool {
	if len(ast.Comments(x)) > 0 || x.Pos().IsNewline() {
		return true
	}
	switch x := x.(type) {
	case *ast.BasicLit:
		return strings.Contains(x.Value, "\n")
	case *ast.ListLit:
		return slices.ContainsFunc(x.Elts, isMultiline)
	case *ast.StructLit:
		return len(x.Elts) > 0 && x.Elts[0].Pos().IsNewline()
	}
	return false
}

// Decoder decodes the documents of a YAML stream into CUE expressions.
type Decoder interface {
	// Decode consumes a YAML value and returns it as a CUE syntax tree node.
	Decode() (ast.Expr, error)
}

// Unmarshal decodes the only YAML value in d.
func Unmarshal(d Decoder) (ast.Expr, error) {
	n, err := d.Decode()
	if err != nil {
		return nil, err
	}
	// TODO(mvdan): decoding the entire next value is unnecessary;
	// consider either a "More" or "Done" method to tell if we are at EOF,
	// or splitting the Decode method into two variants.
	// This should use proper error values with positions as well.
	if n2, err := d.Decode(); err == nil {
		return nil, fmt.Errorf("%s: expected a single YAML document", n2.Pos())
	} else if err != io.EOF {
		return nil, fmt.Errorf("expected a single YAML document: %v", err)
	}
	return n, nil
}
