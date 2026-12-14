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
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/internal/lsp/hover"
	"cuelang.org/go/internal/pretty"
	"cuelang.org/go/unstable/lsp/eval"
)

// Definition attempts to resolve the given position, within the file
// definitions, to one or more ast nodes, and returns the positions of
// the definitions of those nodes.
func (w *Workspace) Definition(file *File, fe *eval.FileEvaluator, srcMapper *protocol.Mapper, pos protocol.Position) []protocol.Location {
	offset, err := srcMapper.PositionOffset(pos)
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}

	var targets []ast.Node
	for _, node := range fe.DefinitionNodesForOffset(offset) {
		for decl := range node.Decls() {
			if key := decl.Key(); key != nil {
				targets = append(targets, key)
			}
		}
	}
	if len(targets) == 0 {
		return nil
	}

	return w.locationsFor(srcMapper.URI, targets)
}

func (w *Workspace) References(file *File, fe *eval.FileEvaluator, srcMapper *protocol.Mapper, params *protocol.ReferenceParams) []protocol.Location {
	// If UsagesForOffset returns no results, and if it's safe to
	// do so, we back off the Character offset (column number) by 1 and
	// try again. This can help when the caret symbol is a | (as
	// opposed to a block - i.e. it's *between* two characters rather
	// than *over* a single character) and is placed straight after the
	// end of a path element.
	offset, err := srcMapper.PositionOffset(params.Position)
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}

	targets := fe.UsagesForOffset(offset, params.Context.IncludeDeclaration)
	if len(targets) == 0 {
		return nil
	}

	return w.locationsFor(srcMapper.URI, targets)
}

// Hover is very similar to Definition. It attempts to resolve the
// given position, within the file definitions, to one or more ast
// nodes, and returns the doc comments attached to those ast nodes,
// preceded by the signature if the position resolves to a builtin
// function. Additionally, it appends a "Unified with:" section
// showing the expressions with which the value at the position is
// unified; for builtin functions this section is omitted, as the
// signature already describes the value. Any part can be absent; if
// all are, there is no hover.
func (w *Workspace) Hover(file *File, fe *eval.FileEvaluator, srcMapper *protocol.Mapper, pos protocol.Position) *protocol.Hover {
	offset, err := srcMapper.PositionOffset(pos)
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}

	docs := w.hoverDocs(file, fe, offset)
	sig := w.hoverBuiltinSig(fe, offset)
	var value string
	var tooBig bool
	if sig == "" {
		value, tooBig = w.hoverUnifiedValue(fe, offset)
	}
	if docs == "" && sig == "" && value == "" && !tooBig {
		return nil
	}

	var sb strings.Builder
	if sig != "" {
		fmt.Fprintf(&sb, "```cue\n%s\n```", sig)
		if docs != "" {
			sb.WriteString("\n\n")
		}
	}
	sb.WriteString(docs)
	if value != "" || tooBig {
		if docs != "" {
			sb.WriteString("\n\n")
		}
		switch {
		case tooBig:
			sb.WriteString("Unified with: (expression too big)")
		case strings.Contains(value, "\n"):
			// A multi-line value needs a fenced block, on the line after
			// the heading.
			fmt.Fprintf(&sb, "Unified with:\n```cue\n%s\n```", value)
		default:
			fmt.Fprintf(&sb, "Unified with: `%s`", value)
		}
	}

	return &protocol.Hover{
		Contents: protocol.MarkupContent{
			Kind:  protocol.Markdown,
			Value: sb.String(),
		},
	}
}

// hoverDocs returns the doc comments attached to the definitions that
// the file offset resolves to, or "" if there are none.
func (w *Workspace) hoverDocs(file *File, fe *eval.FileEvaluator, offset int) string {
	comments := fe.DocCommentsForOffset(offset)
	if len(comments) == 0 {
		return ""
	}

	tokFile := file.tokFile
	// We sort comments by their location: comments within the same
	// file are sorted by offset, and across different files by
	// filepath, with the exception that comments from the current file
	// come last. The thinking here is that the comments from a remote
	// file are more likely to be not-already-on-screen.
	keys := slices.Collect(maps.Keys(comments))
	slices.SortFunc(keys, func(a, b ast.Node) int {
		aPos, bPos := a.Pos().Position(), b.Pos().Position()
		switch c := cmp.Compare(aPos.Filename, bPos.Filename); {
		case c == 0:
			return cmp.Compare(aPos.Offset, bPos.Offset)
		case aPos.Filename == tokFile.Name():
			// The current file goes last.
			return 1
		case bPos.Filename == tokFile.Name():
			// The current file goes last.
			return -1
		default:
			return c
		}
	})

	// Because in CUE docs can come from several files (and indeed
	// packages), it could be confusing if we smush them all together
	// without showing any provenance. So, for each non-empty comment,
	// we add a link to that comment as a section-footer. This can help
	// provide some context for each section of docs.
	var sb strings.Builder
	for _, key := range keys {
		addLink := false
		for _, cg := range comments[key] {
			text := cg.Text()
			text = strings.TrimRight(text, "\n")
			if text == "" {
				continue
			}
			fmt.Fprintln(&sb, text)
			addLink = true
		}
		if addLink {
			pos := key.Pos().Position()
			fmt.Fprintf(&sb, "([%s line %d](%s#L%d))\n\n", filepath.Base(pos.Filename), pos.Line, protocol.URIFromPath(pos.Filename), pos.Line)
		}
	}

	return strings.TrimRight(sb.String(), "\n")
}

// hoverBuiltinSig returns the signature of the builtin function that
// the given offset resolves to, or "" if the offset does not denote
// one.
func (w *Workspace) hoverBuiltinSig(fe *eval.FileEvaluator, offset int) string {
	for _, node := range fe.DefinitionNodesForOffset(offset) {
		if sig := builtinSig(node); sig != "" {
			return sig
		}
	}
	return ""
}

// builtinSig returns the signature of the standard library function
// the node declares, or "" if it declares none. A name can be declared
// several times, and any one of its declarations may be the signature:
// the standard library's generated definition files declare each
// function as its signature — a function type, or for a builtin usable
// as a validator a disjunction of its validator and call forms — so
// the signature is that declaration rendered back to source. See
// [cuelang.org/go/pkg.Source].
func builtinSig(node *eval.Node) string {
	if node == nil {
		return ""
	}
	for decl := range node.Decls() {
		v, ok := decl.Value().(ast.Expr)
		if !ok || !isSignature(v) {
			continue
		}
		b, err := format.Node(v)
		if err != nil {
			continue
		}
		return string(b)
	}
	return ""
}

// isSignature reports whether an expression declares a function
// signature: a function type, possibly parenthesized, or a disjunction
// with a signature branch, such as the validator forms of the standard
// library definitions.
func isSignature(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.Func:
		return true
	case *ast.ParenExpr:
		return isSignature(x.X)
	case *ast.BinaryExpr:
		return x.Op == token.OR && (isSignature(x.X) || isSignature(x.Y))
	}
	return false
}

// hoverUnifiedValue renders the logical value at the given offset:
// everything the value there is unified with, across all its
// declarations, with references inlined (subject to the normal
// limitations of the LSP evaluator; e.g. patterns aren't matched). It
// returns "" if the offset does not denote a value, and reports
// whether rendering was abandoned because the value was too big to
// display usefully. See [hover.ValueForOffset].
func (w *Workspace) hoverUnifiedValue(fe *eval.FileEvaluator, offset int) (string, bool) {
	expr, tooBig := hover.ValueForOffset(fe, offset)
	if tooBig || expr == nil {
		return "", tooBig
	}
	// The expression carries no position information, so the pretty
	// printer lays it out purely width-driven at its default width.
	b, err := (&pretty.Config{Indent: "  "}).Node(expr)
	if err != nil {
		// The returned bytes are a best-effort rendering even on
		// error.
		w.debugLog(err.Error())
	}
	return strings.TrimSpace(string(b)), false
}

// Completion attempts to resolve the given position, within the file
// definitions, from which subsequent path elements can be suggested.
func (w *Workspace) Completion(file *File, fe *eval.FileEvaluator, srcMapper *protocol.Mapper, pos protocol.Position) *protocol.CompletionList {
	offset, err := srcMapper.PositionOffset(pos)
	if err != nil {
		w.debugLog(err.Error())
		return nil
	}
	content := file.tokFile.Content()
	// The cursor can be after the last character of the file, hence
	// len(content), and not len(content)-1.
	offset = min(offset, len(content))

	completions := fe.CompletionsForOffset(offset)

	isJsonSrc := file.buildFile != nil && file.buildFile.Encoding == build.JSON
	isYamlSrc := file.buildFile != nil && file.buildFile.Encoding == build.YAML

	keyStart := offset
	if isYamlSrc {
		keyStart = yamlKeyStart(content, offset)
	}

	// We must not return a nil list of completions
	completionItems := []protocol.CompletionItem{}

	for completion, names := range completions {
		if len(names) == 0 {
			continue
		}
		if completion.Kind == eval.VariableCompletion && (isJsonSrc || isYamlSrc) {
			// Don't suggest values if we're in a json or yaml file,
			// because they can't have values which are references.
			continue
		}

		if keyStart < offset && completion.Kind == eval.FieldCompletion &&
			completion.Start == offset && completion.End == offset {
			// A key being typed is missing from the syntax tree if
			// the decoder could not keep it, such as when it is not
			// an identifier, and the fields are then suggested as
			// insertions at the cursor. Replace what was typed of
			// the key instead, as happens in a CUE file.
			completion.Start = keyStart
			if !bytes.HasPrefix(content[offset:], []byte(":")) {
				completion.Suffix = ": "
			}
		}

		completionRange, rangeErr := srcMapper.OffsetRange(completion.Start, completion.End)
		if rangeErr != nil {
			w.debugLog(rangeErr.Error())
		}

		if isJsonSrc && completionRange.Start != completionRange.End {
			// If we're in JSON (so field names are quoted) and we're
			// replacing an existing field name (so Start != End), then
			// we should expand the range by 1 each end to cover the
			// existing quotes.
			completionRange.Start.Character -= 1
			completionRange.End.Character += 1
		}

		// According to the LSP spec, TextEdits must be entirely on the
		// same line as offset (the cursor position), and must include
		// offset. If we're in the middle of a selector that's spread
		// over several lines (possibly accidentally), we can't perform
		// an edit.  E.g. (with the cursor position as | ):
		//
		//	x: a.|
		//	y: _
		//
		// Here, the parser will treat this as "x: a.y, _" (and raise an
		// error because it got a : where it expected a newline or ,
		// ). Completions that we offer here will want to try to replace
		// y, but the cursor is on the previous line. It's also very
		// unlikely this is what the user wants. So in this case, we
		// just treat it as a simple insert at the cursor position.

		// Testing shows, and general advice seems to be, that the
		// completions should have their range finish at the current
		// cursor position. This is not ideal as it means replacing
		// existing tokens won't quite work correctly, but not trimming
		// this End causes problematic behaviour in popular editors.
		//
		// TODO: it's possible other fields with protocol.CompletionItem
		// can be used to get the behaviour we really want here.
		completionRange.End = pos

		for name, node := range names {
			if isJsonSrc || !ast.IsValidIdent(name) {
				name = strconv.Quote(name)
			}
			item := protocol.CompletionItem{
				Label: name,
				Kind:  completionItemKind(completion.Kind),
			}
			if sig := builtinSig(node); sig != "" {
				item.Kind = protocol.FunctionCompletion
				item.Detail = sig
			}
			if rangeErr == nil {
				item.TextEdit = &protocol.TextEdit{
					Range:   completionRange,
					NewText: name + completion.Suffix,
				}
			}
			completionItems = append(completionItems, item)
		}
	}

	slices.SortFunc(completionItems, func(a, b protocol.CompletionItem) int {
		if c := cmp.Compare(a.Label, b.Label); c != 0 {
			return c
		}
		return cmp.Compare(a.Kind, b.Kind)
	})

	return &protocol.CompletionList{
		Items: completionItems,
	}
}

// yamlKeyStart returns where the mapping key which is being typed at
// offset starts in the YAML source content, or offset if none is.
// A key is being typed when the cursor follows nothing on its line
// but indentation and the characters of a plain key.
func yamlKeyStart(content []byte, offset int) int {
	lineStart := bytes.LastIndexByte(content[:offset], '\n') + 1
	line := content[lineStart:offset]
	indent := bytes.TrimRightFunc(line, func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '$' || r == '-'
	})
	if len(bytes.TrimLeft(indent, " ")) > 0 {
		return offset
	}
	if bytes.HasPrefix(line[len(indent):], []byte("-")) {
		// This is a sequence entry or a document marker.
		return offset
	}
	return lineStart + len(indent)
}

// completionItemKind maps the kind of an evaluator's completion to the
// kind the protocol gives the items suggested for it. Items with the
// same label are sent in the order of the protocol's kinds, which puts
// a field before a variable.
func completionItemKind(kind eval.CompletionKind) protocol.CompletionItemKind {
	switch kind {
	case eval.FieldCompletion:
		return protocol.FieldCompletion
	case eval.VariableCompletion:
		return protocol.VariableCompletion
	}
	return 0
}

type loadAllPkgs uint8

const (
	LoadNothing loadAllPkgs = iota
	LoadAll
	LoadAllIfNonCue
)

func (w *Workspace) FileEvaluatorForURI(fileUri protocol.DocumentURI, loadExtra loadAllPkgs) (*File, *eval.FileEvaluator, *protocol.Mapper, error) {
	mod, err := w.FindModuleForFile(fileUri)
	if err != nil && err != errModuleNotFound {
		return nil, nil, nil, err
	}

	var e *eval.Evaluator

	if mod != nil {
		if loadExtra == LoadAll {
			mod.loadAllCuePackages()
		}
		ip, _, _ := mod.FindImportPathForFile(fileUri)
		if ip != nil {
			pkg := mod.Package(*ip)
			if pkg != nil {
				if !pkg.isCue && loadExtra == LoadAllIfNonCue {
					mod.loadAllCuePackages()
				}
				e = pkg.eval
			}
		}
	}

	if e == nil {
		if standalone, found := w.standalone.files[fileUri]; found {
			e = standalone.definitions
		}
		if e == nil {
			// NB a standalone file whose content cannot be parsed at
			// all has a nil evaluator.
			return nil, nil, nil, nil
		}
	}

	fe := e.ForFile(fileUri.FilePath())
	if fe == nil {
		return nil, nil, nil, nil
	}

	file := w.GetFile(fileUri)
	if file == nil {
		w.debugLog("file not found: " + string(fileUri))
		return nil, nil, nil, nil
	}
	srcMapper := file.mapper
	if srcMapper == nil || file.tokFile == nil {
		w.debugLog("mapper not found: " + string(fileUri))
		return nil, nil, nil, nil
	}

	return file, fe, srcMapper, nil
}

// locationsFor returns the sorted locations of targets, as found from
// a query within srcUri.
func (w *Workspace) locationsFor(srcUri protocol.DocumentURI, targets []ast.Node) []protocol.Location {
	locations := make([]protocol.Location, 0, len(targets))
	mappers := make(map[*token.File]*protocol.Mapper)
	for _, target := range targets {
		startPos := target.Pos().Position()
		endPos := target.End().Position()

		targetFile := target.Pos().File()
		targetMapper := w.mapperFor(mappers, targetFile)
		if targetMapper == nil {
			// The target may have no mapper, such as a declaration
			// within a standard library package, which has no on-disk
			// location an editor could open. Skip it and report the
			// rest.
			w.debugLog("mapper not found: " + targetFile.Name())
			continue
		}
		r, err := targetMapper.OffsetRange(startPos.Offset, endPos.Offset)
		if err != nil {
			w.debugLog(err.Error())
			continue
		}

		locations = append(locations, protocol.Location{
			URI:   targetMapper.URI,
			Range: r,
		})
	}

	// Although not required by the LSP spec, general advice seems to
	// be that results from the file from which the query was made
	// should come first; everything else follows, sorted by filename
	// then offset.
	slices.SortFunc(locations, func(a, b protocol.Location) int {
		return compareLocations(srcUri, a, b)
	})
	return locations
}

// compareLocations compares a and b.
//
// * If they both come from the same uri, then they are ordered by
// their range starts, then their range ends.
// * Otherwise which ever comes from srcUri comes first.
// * Otherwise they're sorted by uri.
func compareLocations(srcUri protocol.DocumentURI, a, b protocol.Location) int {
	switch c := cmp.Compare(a.URI, b.URI); {
	case c == 0:
		ar, br := a.Range, b.Range
		return cmp.Or(
			cmp.Compare(ar.Start.Line, br.Start.Line),
			cmp.Compare(ar.Start.Character, br.Start.Character),
			cmp.Compare(ar.End.Line, br.End.Line),
			cmp.Compare(ar.End.Character, br.End.Character),
		)
	case a.URI == srcUri:
		return -1
	case b.URI == srcUri:
		return 1
	default:
		return c
	}
}
