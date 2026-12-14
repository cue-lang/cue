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

package goccy

import (
	"io"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/encoding/yaml/yamlbase"
)

// ExtractLenient converts YAML in b to an equivalent CUE file while
// tolerating invalid YAML. Like [cuelang.org/go/cue/parser.ParseFile]
// it returns a best-effort, never nil file alongside any errors
// encountered: a document with a syntax error contributes the longest
// token prefix preceding the error that parses on its own, and any
// following documents are still decoded. The first mapping key of a
// document lacking its ":", as while it is being typed, is reported
// but kept along with what follows it, as an embedded identifier,
// which is how the CUE parser reads a field label being typed; it is
// left out if it is not an identifier. This suits editor tooling
// handling files mid-edit; [cuelang.org/go/encoding/yaml.Extract] is
// the strict equivalent.
//
// Each error is an [errors.Error] at the position of the YAML token
// it is about, or at the start of the file if it is about none.
func ExtractLenient(filename string, b []byte) (*ast.File, error) {
	d := NewDecoder(filename, b)
	d.lenient = true
	var a []ast.Expr
	for {
		expr, err := d.Decode()
		if err != nil {
			// Decode never returns an expression alongside an error,
			// and in lenient mode the only error is io.EOF; guard
			// against others regardless.
			if err != io.EOF {
				d.errs = append(d.errs, err)
			}
			break
		}
		a = append(a, expr)
	}
	var errs errors.Error
	for _, err := range d.errs {
		perr, ok := err.(*posError)
		if !ok {
			perr = &posError{msg: err.Error(), pos: d.tokFile.Pos(0, token.NoRelPos)}
		}
		errs = errors.Append(errs, errors.Newf(perr.pos, "%s", perr.msg))
	}
	return yamlbase.ComposeFile(filename, a), errs
}
