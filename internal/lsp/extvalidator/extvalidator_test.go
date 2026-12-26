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

package extvalidator

import (
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/internal/lsp/fscache"
	extproto "cuelang.org/go/unstable/lspaux/protocol"
)

type resultRecorder struct {
	ResponseHandler
	msg *extproto.EvalResultMsg
}

func (r *resultRecorder) Result(msg *extproto.EvalResultMsg) { r.msg = msg }

// TestEvalResultCoordinates checks that the paths in an external validator's
// errors, which are relative to the repository, turn into the URIs of the
// files which were sent to it, and that any other paths are dropped.
func TestEvalResultCoordinates(t *testing.T) {
	dir := t.TempDir()
	files := []string{"plain.cue", "sub/plain.cue", "sub dir/100% #1.cue"}
	for _, name := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		qt.Assert(t, qt.IsNil(os.MkdirAll(filepath.Dir(path), 0o777)))
		qt.Assert(t, qt.IsNil(os.WriteFile(path, []byte("x: 1\n"), 0o666)))
	}

	rootURI := protocol.URIFromPath(dir)
	fs := fscache.NewOverlayFS(fscache.NewCUECachedFS())
	versionedURIs, err := addFS(zip.NewWriter(io.Discard), fs, rootURI, files)
	qt.Assert(t, qt.IsNil(err))

	var recorder resultRecorder
	v := &Validator{
		rootURI: rootURI,
		conn:    &conn{debugLog: func(string) {}},
		cur: &validation{
			handler:       &recorder,
			versionedURIs: versionedURIs,
			requestId:     "1",
		},
	}
	msg := &extproto.EvalResultMsg{
		RequestID: "1",
		Errors:    []extproto.EvalError{{Message: "some error"}},
	}
	for _, name := range append(files, "missing.cue") {
		msg.Errors[0].Coordinates = append(msg.Errors[0].Coordinates, extproto.FileCoordinate{Path: name})
	}
	qt.Assert(t, qt.IsNil(v.evalResult(msg)))

	var got []string
	for _, coord := range recorder.msg.Errors[0].Coordinates {
		got = append(got, coord.Path)
	}
	// The path which needs escaping in a URI is wrongly dropped.
	qt.Assert(t, qt.DeepEquals(got, []string{
		string(rootURI) + "/plain.cue",
		string(rootURI) + "/sub/plain.cue",
	}))
}
