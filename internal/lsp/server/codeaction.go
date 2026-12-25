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

package server

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"

	"cuelang.org/go/internal/golangorgx/gopls/protocol"
)

// supportedCodeActions lists the code action kinds which the server
// provides, in sorted order.
var supportedCodeActions = []protocol.CodeActionKind{
	protocol.RefactorRewriteConvertFromStruct,
	protocol.RefactorRewriteConvertToFromStruct,
	protocol.RefactorRewriteConvertToStruct,
	protocol.SourceOrganizeImports,
}

func (s *server) CodeAction(ctx context.Context, params *protocol.CodeActionParams) ([]protocol.CodeAction, error) {
	// delayEdit means the client supports a subsequent round-trip to
	// the server in order to resolve the `edit` property of a chosen
	// code action. This allows us to avoid potentially expensive
	// calculations of edits (diffs) before the user has chosen any
	// code action.
	delayEdit := slices.Contains(s.options.CodeActionResolveOptions, "edit")
	var raw json.RawMessage
	if delayEdit {
		// The client will send this raw data back to us in any
		// subsequent call to ResolveCodeAction. For simplicity, we
		// reuse the params we've received.
		data, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		raw = json.RawMessage(data)
	}

	var codeActions []protocol.CodeAction
	// add offers action if edit, the change it makes, is possible.
	add := func(edit *protocol.WorkspaceEdit, action protocol.CodeAction) {
		if edit == nil {
			return
		}
		if delayEdit {
			action.Data = &raw
		} else {
			action.Edit = edit
		}
		codeActions = append(codeActions, action)
	}

	convertToStructEdit := s.workspace.CodeActionConvertToStruct(params, delayEdit)
	add(convertToStructEdit, protocol.CodeAction{
		Title: "Add surrounding struct braces",
		Kind:  protocol.RefactorRewriteConvertToStruct,
	})

	convertFromStructEdit := s.workspace.CodeActionConvertFromStruct(params, delayEdit)
	add(convertFromStructEdit, protocol.CodeAction{
		Title: "Remove surrounding struct braces",
		Kind:  protocol.RefactorRewriteConvertFromStruct,
	})

	// "Toggle surrounding struct braces" exists so it can be bound to a
	// single keystroke for the 0 <-> 1 brace cycle. If "Remove..." is
	// available at the cursor it is used; otherwise "Add..." is used.
	// The two primitives above remain available so users can still
	// deepen nesting explicitly.
	add(cmp.Or(convertFromStructEdit, convertToStructEdit), protocol.CodeAction{
		Title:       "Toggle surrounding struct braces",
		Kind:        protocol.RefactorRewriteConvertToFromStruct,
		IsPreferred: true,
	})

	organizeImportsEdit, err := s.workspace.CodeActionOrganizeImports(ctx, params, delayEdit)
	if err != nil {
		return nil, err
	}
	add(organizeImportsEdit, protocol.CodeAction{
		Title: "Organize Imports",
		Kind:  protocol.SourceOrganizeImports,
	})

	return codeActions, nil
}

func (s *server) ResolveCodeAction(ctx context.Context, action *protocol.CodeAction) (*protocol.CodeAction, error) {
	if action.Data == nil {
		return nil, nil
	}
	var params protocol.CodeActionParams
	err := json.Unmarshal(*action.Data, &params)
	if err != nil {
		return nil, err
	}

	var edit *protocol.WorkspaceEdit
	switch action.Kind {
	case protocol.RefactorRewriteConvertToStruct:
		edit = s.workspace.CodeActionConvertToStruct(&params, false)
	case protocol.RefactorRewriteConvertFromStruct:
		edit = s.workspace.CodeActionConvertFromStruct(&params, false)
	case protocol.RefactorRewriteConvertToFromStruct:
		edit = s.workspace.CodeActionConvertFromStruct(&params, false)
		if edit == nil {
			edit = s.workspace.CodeActionConvertToStruct(&params, false)
		}
	case protocol.SourceOrganizeImports:
		edit, err = s.workspace.CodeActionOrganizeImports(ctx, &params, false)
	default:
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	action.Edit = edit
	return action, nil
}
