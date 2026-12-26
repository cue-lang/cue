// Copyright 2019 CUE Authors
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

package protobuf

import (
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
)

func protoToCUE(typ string) ast.Expr {
	t, ok := scalars[typ]
	if !ok {
		return nil
	}
	return ast.NewPredeclared(t)
}

var scalars = map[string]string{
	// Differing
	"sint32":   "int32",
	"sint64":   "int64",
	"fixed32":  "uint32",
	"fixed64":  "uint64",
	"sfixed32": "int32",
	"sfixed64": "int64",

	// Identical to CUE
	"int32":  "int32",
	"int64":  "int64",
	"uint32": "uint32",
	"uint64": "uint64",

	"double": "float64",
	"float":  "float32",

	"bool":   "bool",
	"string": "string",
	"bytes":  "bytes",
}

func (p *protoConverter) setBuiltin(from string, to func() ast.Expr, pkg *protoConverter) {
	p.scope[0][from] = mapping{to, pkg}
}

// setWrapper maps a wrapper message to the nullable CUE type typ.
func (p *protoConverter) setWrapper(from, typ string) {
	p.setBuiltin(from, func() ast.Expr {
		return ast.NewBinExpr(token.OR, ast.NewNull(), ast.NewPredeclared(typ))
	}, nil)
}

var (
	pkgTime    = &protoConverter{cuePkgPath: "time"}
	importTime = ast.NewImport(nil, "time")
)

func (p *protoConverter) mapBuiltinPackage(file string) (found bool) {
	// Map some builtin types to their JSON/CUE mappings.
	switch file {
	case "cueproto/cue.proto",
		"cue/cue.proto": // the import path used before v0.18
		return true
	case "google/protobuf/struct.proto":
		p.setBuiltin("google.protobuf.Struct", func() ast.Expr {
			return ast.NewStruct(&ast.Ellipsis{})
		}, nil)

		p.setBuiltin("google.protobuf.Value", func() ast.Expr {
			return ast.NewIdent("_")
		}, nil)

		p.setBuiltin("google.protobuf.NullValue", func() ast.Expr {
			return ast.NewNull()
		}, nil)

		p.setBuiltin("google.protobuf.ListValue", func() ast.Expr {
			return ast.NewList(&ast.Ellipsis{})
		}, nil)

		return true

	case "google/protobuf/empty.proto":
		p.setBuiltin("google.protobuf.Empty", func() ast.Expr {
			// TODO: teach encoding/openapi about closed structs;
			// it encodes this one as any object.
			return ast.NewCall(ast.NewPredeclared("close"), ast.NewStruct())
		}, nil)
		return true

	case "google/protobuf/duration.proto":
		f := func() ast.Expr {
			time := &ast.Ident{Name: "time", Node: importTime}
			return ast.NewSel(time, "Duration")
		}
		p.setBuiltin("google.protobuf.Duration", f, pkgTime)
		return true

	case "google/protobuf/timestamp.proto":
		f := func() ast.Expr {
			time := &ast.Ident{Name: "time", Node: importTime}
			return ast.NewSel(time, "Time")
		}
		p.setBuiltin("google.protobuf.Timestamp", f, pkgTime)
		return true

	case "google/protobuf/any.proto":
		// TODO: technically, the value should be `_` (anything), but that
		// will not convert to a valid OpenAPI value. In practice, all
		// "well-known" types except wrapper types (which will likely not
		// be used here) are represented as strings.
		//
		// In Structural OpenAPI this type cannot be represented.
		p.setBuiltin("google.protobuf.Any", func() ast.Expr {
			typ := &ast.Field{Label: ast.NewString("@type"), Value: ast.NewPredeclared("string")}
			ast.AddComment(typ, &ast.CommentGroup{Doc: true, List: []*ast.Comment{
				{Text: `// A URL/resource name that uniquely identifies the type of the serialized protocol buffer message. This string must contain at least one "/" character. The last segment of the URL's path must represent the fully qualified name of the type (as in ` + "`type.googleapis.com/google.protobuf.Duration`" + `). The name should be in a canonical form (e.g., leading "." is not accepted).`},
				{Text: `// The remaining fields of this object correspond to fields of the proto messsage. If the embedded message is well-known and has a custom JSON representation, that representation is assigned to the 'value' field.`},
			}})
			return ast.NewStruct(typ)
		}, nil)
		return true

	case "google/protobuf/wrappers.proto":
		p.setWrapper("google.protobuf.DoubleValue", "float")
		p.setWrapper("google.protobuf.FloatValue", "float")
		p.setWrapper("google.protobuf.Int64Value", "int64")
		p.setWrapper("google.protobuf.UInt64Value", "uint64")
		p.setWrapper("google.protobuf.Int32Value", "int32")
		p.setWrapper("google.protobuf.UInt32Value", "uint32")
		p.setWrapper("google.protobuf.BoolValue", "bool")
		p.setWrapper("google.protobuf.StringValue", "string")
		p.setWrapper("google.protobuf.BytesValue", "bytes")
		return true
	}
	return false
}
