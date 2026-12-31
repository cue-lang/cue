// Copyright 2019 The CUE Authors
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

// Package yaml converts YAML encodings to and from CUE. When converting to CUE,
// comments and position information are retained.
package yaml

import (
	"bytes"
	"io"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	cueyaml "cuelang.org/go/internal/encoding/yaml"
	"cuelang.org/go/internal/encoding/yaml/yamlbase"
	"cuelang.org/go/internal/source"
	"cuelang.org/go/internal/value"
)

// Extract parses the YAML specified by src to a CUE expression. If
// there's more than one document, the documents will be returned as a
// list. The src argument may be a nil, string, []byte, or io.Reader. If
// src is nil, the result of reading the file specified by filename will
// be used.
//
// The result can be converted to a [cue.Value] via [cue.Context.BuildFile].
func Extract(filename string, src any) (*ast.File, error) {
	data, err := source.ReadAll(filename, src)
	if err != nil {
		return nil, err
	}
	a := []ast.Expr{}
	d := cueyaml.NewDecoder(filename, data)
	for {
		expr, err := d.Decode()
		if err != nil {
			if err != io.EOF {
				return nil, err
			}
			if expr != nil {
				a = append(a, expr)
			}
			break
		}
		a = append(a, expr)
	}
	return yamlbase.ComposeFile(filename, a), nil
}

// Encode returns the YAML encoding of v.
//
// The encoding is valid YAML 1.2, and decodes back to v both with this
// package and with any decoder following YAML 1.2's core schema.
// The decoder selected by CUE_EXPERIMENT=yamlgoccy is an exception, as it
// rejects some valid YAML, such as literal blocks of only newlines.
// Strings are also quoted wherever YAML 1.1 decoders, or the widely used
// go-yaml decoders, would read them as values of other types, such as
// "yes", "0755", or "0X1F", and numbers are written in a form which they
// read as numbers, such as 15 for 0o17 and 1.0E+3 for 1e3.
//
// A @yaml(,tag=T) attribute tags the encoding of the value it applies
// to: T must either be a local tag, starting with "!", or a global tag
// given as a URI. Decoders may reject tags they do not recognize.
func Encode(v cue.Value) ([]byte, error) {
	if err := v.Validate(cue.Concrete(true)); err != nil {
		return nil, err
	}
	// Note that we use [cue.Concrete] in this package, which expands all references.
	// If we want YAML to encode with anchors in the future, we can change this.
	n := v.Syntax(cue.Concrete(true))
	b, err := cueyaml.Encode(n)
	return b, err
}

// EncodeStream returns the YAML encoding of iter, where consecutive values
// of iter are separated with a `---`.
func EncodeStream(iter cue.Iterator) ([]byte, error) {
	// TODO: return an io.Reader and allow asynchronous processing.
	buf := &bytes.Buffer{}
	for i := 0; iter.Next(); i++ {
		if i > 0 {
			buf.WriteString("---\n")
		}
		b, err := Encode(iter.Value())
		if err != nil {
			return nil, err
		}
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

// NewDecoder configures a YAML decoder. The path is used to associate position
// information with each node.
//
// Use the Decoder's Extract method to extract YAML values one at a time.
// For YAML streams with multiple documents separated by `---`, each call to
// Extract will return the next document.
func NewDecoder(path string, src io.Reader) *Decoder {
	b, err := source.ReadAll(path, src)
	return &Decoder{
		dec:        cueyaml.NewDecoder(path, b),
		readAllErr: err,
	}
}

// A Decoder converts YAML values to CUE.
type Decoder struct {
	dec        cueyaml.Decoder
	readAllErr error
}

// Extract converts the current YAML value to a CUE ast. It returns [io.EOF]
// if the input has been exhausted.
//
// For YAML streams with multiple documents separated by `---`, each call to
// Extract will return the next document as a separate CUE expression.
//
// The result can be converted to a [cue.Value] via [cue.Context.BuildExpr].
func (d *Decoder) Extract() (ast.Expr, error) {
	if d.readAllErr != nil {
		return nil, d.readAllErr
	}
	return d.dec.Decode()
}

// Validate validates the YAML and confirms it matches the constraints
// specified by v. For YAML streams, all values must match v.
func Validate(b []byte, v cue.Value) error {
	ctx := value.OpContext(v)
	_, err := cueyaml.Validate(ctx, b, v)
	return err
}
