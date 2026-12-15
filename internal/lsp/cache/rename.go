// Copyright 2025 CUE Authors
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
	"slices"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/unstable/lsp/eval"
)

// Rename implements the LSP Rename functionality.
func (w *Workspace) Rename(file *File, fe *eval.FileEvaluator, srcMapper *protocol.Mapper, params *protocol.RenameParams) *protocol.WorkspaceEdit {
	offset, err := srcMapper.PositionOffset(params.Position)
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}

	// The name under the cursor tells aliases apart from field names.
	targets := fe.UsagesForOffset(offset, true)
	var srcNames []string
	switch target := nameAt(targets, file.tokFile.Name(), offset).(type) {
	case nil:
		return nil
	case *ast.Ident:
		srcNames = []string{target.Name, literal.Label.Quote(target.Name)}
	case *ast.BasicLit:
		unquoted, err := literal.Unquote(target.Value)
		if err == nil && ast.IsValidIdent(unquoted) {
			srcNames = []string{unquoted, target.Value}
		} else {
			srcNames = []string{target.Value}
		}
	}

	type versionedEdits struct {
		edits   []protocol.TextEdit
		version int32
	}

	changes := make(map[protocol.DocumentURI]*versionedEdits)
	mappers := make(map[*token.File]*protocol.Mapper)
	for _, target := range targets {
		startPos := target.Pos().Position()
		endPos := target.End().Position()

		targetFile := target.Pos().File()
		targetMapper := w.mapperFor(mappers, targetFile)
		if targetMapper == nil {
			w.debugLog("mapper not found: " + targetFile.Name())
			return nil
		}
		r, err := targetMapper.OffsetRange(startPos.Offset, endPos.Offset)
		if err != nil {
			w.debugLog(err.Error())
			return nil
		}
		uri := targetMapper.URI
		name := params.NewName
		switch target := target.(type) {
		case *ast.BasicLit:
			if !slices.Contains(srcNames, target.Value) {
				continue
			}
			if target.Kind == token.STRING {
				name = literal.Label.Quote(name)
			}

		case *ast.Ident:
			if !slices.Contains(srcNames, target.Name) {
				continue
			}
			if !ast.IsValidIdent(name) {
				name = literal.Label.Quote(name)
			}

		default:
			continue
		}
		ve, found := changes[uri]
		if !found {
			ve = &versionedEdits{
				version: targetFile.Revision(),
			}
			changes[uri] = ve
		}
		ve.edits = append(ve.edits, protocol.TextEdit{
			Range:   r,
			NewText: name,
		})
	}

	if len(changes) == 0 {
		return nil
	}

	var docChanges []protocol.DocumentChanges
	for uri, edits := range changes {
		docChanges = append(docChanges, protocol.TextEditsToDocumentChanges(uri, edits.version, edits.edits)...)
	}
	return &protocol.WorkspaceEdit{DocumentChanges: docChanges}
}

// PrepareRename implements the LSP PrepareRename functionality.
func (w *Workspace) PrepareRename(file *File, fe *eval.FileEvaluator, srcMapper *protocol.Mapper, pos protocol.Position) *protocol.PrepareRenamePlaceholder {
	offset, err := srcMapper.PositionOffset(pos)
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}

	// The client wants the range of the whole name, to highlight it.
	target := nameAt(fe.UsagesForOffset(offset, true), file.tokFile.Name(), offset)
	if target == nil {
		return nil
	}
	r, err := srcMapper.OffsetRange(target.Pos().Offset(), target.End().Offset())
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}
	label, _, _ := ast.LabelName(target)
	return &protocol.PrepareRenamePlaceholder{
		Range:       r,
		Placeholder: label,
	}
}

// nameAt returns the identifier or string label among targets which
// spans offset in filename, or nil. Targets span the whole package;
// comparing by filename also matches a stale parse of the file.
func nameAt(targets []ast.Node, filename string, offset int) ast.Label {
	for _, target := range targets {
		if target.Pos().Filename() != filename || !token.WithinInclusive(offset, target.Pos(), target.End()) {
			continue
		}
		switch target := target.(type) {
		case *ast.Ident:
			return target
		case *ast.BasicLit:
			if target.Kind == token.STRING {
				return target
			}
		}
	}
	return nil
}
