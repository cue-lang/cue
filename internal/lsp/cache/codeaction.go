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

package cache

import (
	"bytes"
	"slices"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/internal/golangorgx/tools/diff"
)

// CodeActionConvertToStruct calculates the edits needed to convert from
//
//	a: b: c
//
// to
//
//	a: {
//		b: c
//	}
//
// assuming the cursor is somewhere around `b`. The cursor position
// and file uri are provided by params. A nil [protocol.WorkspaceEdit]
// is returned if the conversion is not possible. If delayEdit is
// true, an empty but non-nil [protocol.WorkspaceEdit] will be
// returned as soon as the params have been successfully validated.
func (w *Workspace) CodeActionConvertToStruct(params *protocol.CodeActionParams, delayEdit bool) *protocol.WorkspaceEdit {
	f, structLit, field := w.structFieldForParams(params)
	if field == nil {
		return nil
	}
	if len(structLit.Elts) != 1 && (structLit.Lbrace.HasAbsPos() || structLit.Rbrace.HasAbsPos()) {
		return nil
	}

	content := f.tokFile.Content()
	lineStartOffsets := f.tokFile.Lines() // Lines is 0-based
	labelStart := field.Pos()
	lineNo := labelStart.Line() - 1 // Line is 1-based, hence the -1
	if lineNo < 0 || lineNo >= len(lineStartOffsets) {
		return nil
	}

	if delayEdit {
		return &protocol.WorkspaceEdit{}
	}

	lineEnding := extractLineEnding(content, lineStartOffsets)
	indent := extractIndent(content, lineStartOffsets[lineNo])

	var contentBuilder strings.Builder
	contentBuilder.Write(content[:labelStart.Offset()])

	contentBuilder.WriteString("{")
	contentBuilder.WriteString(lineEnding)

	fieldEndOffset := field.End().Offset()
	fieldLines := slices.Collect(bytes.Lines(content[field.Pos().Offset():fieldEndOffset]))
	for i, fieldLine := range fieldLines {
		contentBuilder.Write(indent)
		contentBuilder.WriteString("\t")
		isLastLine := i+1 == len(fieldLines)
		if isLastLine {
			// The last field line may or may not have a trailing line
			// ending (because it might be the last line in the file).
			fieldLine = bytes.TrimRight(fieldLine, "\r\n")
		}
		contentBuilder.Write(fieldLine)
		if isLastLine {
			contentBuilder.WriteString(lineEnding)
		}
	}

	contentBuilder.Write(indent)
	contentBuilder.WriteString("}")

	writeRemaining(&contentBuilder, content[fieldEndOffset:], indent, lineEnding)

	return f.replaceContent(contentBuilder.String())
}

// CodeActionConvertFromStruct calculates the edits needed to convert from
//
//	a: {
//		b: c
//	}
//
// to
//
//	a: b: c
//
// assuming the cursor is somewhere around `b`. The cursor position
// and file uri are provided by params. A nil [protocol.WorkspaceEdit]
// is returned if the conversion is not possible. If delayEdit is
// true, an empty but non-nil [protocol.WorkspaceEdit] will be
// returned as soon as the params have been successfully validated.
func (w *Workspace) CodeActionConvertFromStruct(params *protocol.CodeActionParams, delayEdit bool) *protocol.WorkspaceEdit {
	f, structLit, field := w.structFieldForParams(params)
	if field == nil {
		return nil
	}
	// Removing the braces of a closed literal, #{...}, would drop its
	// closedness.
	if len(structLit.Elts) != 1 || !structLit.Lbrace.HasAbsPos() || !structLit.Rbrace.HasAbsPos() || structLit.Hash.IsValid() {
		return nil
	}

	content := f.tokFile.Content()
	lineStartOffsets := f.tokFile.Lines() // Lines is 0-based
	lineNo := structLit.Pos().Line() - 1  // Line is 1-based, hence the -1
	if lineNo < 0 || lineNo >= len(lineStartOffsets) {
		return nil
	}

	if delayEdit {
		return &protocol.WorkspaceEdit{}
	}

	lineEnding := extractLineEnding(content, lineStartOffsets)
	indent := extractIndent(content, lineStartOffsets[lineNo])

	var contentBuilder strings.Builder
	contentBuilder.Write(content[:structLit.Lbrace.Offset()])

	fieldLines := slices.Collect(bytes.Lines(content[field.Pos().Offset():field.End().Offset()]))
	for i, fieldLine := range fieldLines {
		if i > 0 {
			contentBuilder.Write(indent)
			contentBuilder.WriteString("\t")
		}
		fieldLine = bytes.TrimPrefix(fieldLine, indent)
		fieldLine = bytes.TrimRight(fieldLine, "\r\n")
		contentBuilder.Write(fieldLine)
		if isLastLine := i+1 == len(fieldLines); !isLastLine {
			contentBuilder.WriteString(lineEnding)
		}
	}

	writeRemaining(&contentBuilder, content[structLit.Rbrace.Offset()+1:], indent, lineEnding)

	return f.replaceContent(contentBuilder.String())
}

// structFieldForParams returns the CUE file which params refers to, and
// the result of [innermostStructFieldForOffset] for the start of its range.
// The field is nil if there is none.
func (w *Workspace) structFieldForParams(params *protocol.CodeActionParams) (*File, *ast.StructLit, *ast.Field) {
	f := w.GetFile(params.TextDocument.URI)
	if f == nil || !f.isCUE() || f.syntax == nil || f.mapper == nil || f.tokFile == nil {
		return nil, nil, nil
	}

	offset, _, err := f.mapper.RangeOffsets(params.Range)
	if err != nil {
		w.debugLog(err.Error())
		return nil, nil, nil
	}

	structLit, field := innermostStructFieldForOffset(f.syntax, offset)
	return f, structLit, field
}

// writeRemaining writes the content which follows a converted field,
// ensuring that it starts on a new line.
func writeRemaining(b *strings.Builder, remaining, indent []byte, lineEnding string) {
	remaining = bytes.TrimLeft(remaining, ", \t")
	if len(remaining) > 0 && !bytes.HasPrefix(remaining, []byte(lineEnding)) {
		b.WriteString(lineEnding)
		b.Write(indent)
	}
	b.Write(remaining)
}

// replaceContent returns the edit, as a diff, which replaces the content of
// f with newContent. It returns nil if there is no such edit.
func (f *File) replaceContent(newContent string) *protocol.WorkspaceEdit {
	diffEdits := diff.Strings(string(f.tokFile.Content()), newContent)
	edits, err := protocol.EditsFromDiffEdits(f.mapper, diffEdits)
	if err != nil {
		return nil
	}
	docChanges := protocol.TextEditsToDocumentChanges(f.uri, f.tokFile.Revision(), edits)
	return &protocol.WorkspaceEdit{DocumentChanges: docChanges}
}

// innermostStructFieldForOffset returns the innermost [ast.Field]
// (and its enclosing [ast.StructLit]) where the field's label
// contains the given offset.
func innermostStructFieldForOffset(syntax ast.Node, offset int) (structLit *ast.StructLit, field *ast.Field) {
	ast.Walk(syntax,
		// Walk over the AST, traversing into whatever contains the cursor position.
		func(node ast.Node) bool {
			start := node.Pos()
			end := node.End()

			if !start.HasAbsPos() || !end.HasAbsPos() {
				return false
			}
			if !token.WithinInclusive(offset, start, end) {
				return false
			}
			return true
		},

		// We want the inner-most matching field, so on the way back
		// out, capture the first suitable structlit+field.
		func(node ast.Node) {
			if structLit != nil {
				return
			}

			sl, ok := node.(*ast.StructLit)
			if !ok {
				return
			}

			for _, decl := range sl.Elts {
				f, ok := decl.(*ast.Field)
				if !ok {
					continue
				}

				lab := f.Label
				start := lab.Pos()
				end := lab.End()
				if !start.HasAbsPos() || !end.HasAbsPos() {
					continue
				}
				if !token.WithinInclusive(offset, start, end) {
					continue
				}

				structLit = sl
				field = f
				return
			}
		})

	return structLit, field
}

// extractIndent returns the run of space and horizontal tab
// characters in content that start at the lineStartOffset.
func extractIndent(content []byte, lineStartOffset int) []byte {
	for i := lineStartOffset; i < len(content); i++ {
		c := content[i]
		if c != ' ' && c != '\t' {
			return content[lineStartOffset:i]
		}
	}
	return nil
}

// extractLineEnding detects the line ending used in content by
// inspecting the end of the first line. If content only has one line
// then \n is returned.
func extractLineEnding(content []byte, lineStartOffsets []int) string {
	if len(lineStartOffsets) > 1 {
		// be careful: the very first line could be \n only
		offset := lineStartOffsets[1] - 2
		if offset >= 0 && content[offset] == '\r' {
			return "\r\n"
		}
	}
	return "\n"
}
