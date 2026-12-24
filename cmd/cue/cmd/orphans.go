// Copyright 2020 CUE Authors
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

package cmd

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/encoding/protobuf/jsonpb"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/astinternal"
	"cuelang.org/go/internal/encoding"
	"cuelang.org/go/internal/filetypes"
)

// This file contains logic for placing orphan files within a CUE namespace.

func (b *buildPlan) usePlacement() bool {
	return b.perFile || b.useList || len(b.path) > 0
}

func (b *buildPlan) parsePlacementFlags() error {
	cmd := b.cmd
	// Flags which only exist for `cue import`.
	if b.importing {
		b.perFile = flagFiles.Bool(cmd)
	}
	b.useList = flagList.Bool(cmd)
	b.useContext = flagWithContext.Bool(cmd)

	version := parser.Version(b.encConfig.TargetLanguageVersion)
	for _, str := range flagPath.StringArray(cmd) {
		l, err := parser.ParseExpr("--path", str, version)
		if err != nil {
			labels, err := parseFullPath(str, version)
			if err != nil {
				return fmt.Errorf(
					`labels must be expressions (-l foo -l 'strings.ToLower(bar)') or full paths (-l '"foo": "\(strings.ToLower(bar))":) : %v`, err)
			}
			b.path = append(b.path, labels...)
			continue
		}

		b.path = append(b.path, &ast.ParenExpr{X: l})
	}

	if !b.importing && !b.perFile && !b.useList && len(b.path) == 0 {
		if b.useContext {
			return fmt.Errorf(
				"flag %q must be used with at least one of flag %q, %q, or %q",
				flagWithContext, flagPath, flagList, flagFiles,
			)
		}
	} else if len(b.schemaExprs) > 0 {
		return fmt.Errorf(
			"cannot combine --%s flag with flag %q, %q, or %q",
			flagSchema, flagPath, flagList, flagFiles,
		)
	}
	return nil
}

// checkImported returns any error in the current document of d, which decodes f,
// as importing prints its syntax without evaluating it.
func checkImported(ctx *cue.Context, f *build.File, d *encoding.Decoder) error {
	if _, ok := filetypes.LookupCodec(string(f.Encoding)); ok {
		return nil // may refer to its package
	}
	if d.SourceExpr() == nil {
		return nil // generated from Protobuf
	}
	switch d.Interpretation() {
	case build.JSONSchema, build.OpenAPI:
		return nil // already evaluated
	}
	return ctx.BuildExpr(d.SourceExpr()).Err()
}

func (b *buildPlan) placeOrphans(i *build.Instance, a []*decoderInfo) error {
	// With no orphan files to place, --package just renames the output package,
	// which the encoder handles; skip the clash check below, which is only
	// meaningful when orphan data is merged into the instance.
	if len(a) == 0 {
		return nil
	}

	pkg := b.encConfig.PkgName
	if pkg == "" {
		pkg = i.PkgName
	} else if pkg != "" && i.PkgName != "" && i.PkgName != pkg && !flagForce.Bool(b.cmd) {
		return fmt.Errorf(
			"%q flag clashes with existing package name (%s vs %s)",
			flagPackage, pkg, i.PkgName,
		)
	}

	var files []*ast.File

	for _, di := range a {
		if !i.User && !b.matchFile(filepath.Base(di.file.Filename)) {
			continue
		}

		d := di.dec(b)

		var objs []*ast.File
		// srcs holds each object's pre-interpretation source, aligned with
		// objs; see placeOrphans.
		var srcs []ast.Expr

		// Only files that can stream need to be filtered.
		for ; !d.Done(); d.Next() {
			var f *ast.File
			if b.importing {
				// Placing at a path already evaluates.
				if len(b.path) == 0 {
					if err := checkImported(b.cmd.ctx, di.file, d); err != nil {
						return err
					}
				}
				f = d.File() // imported files get printed, not only evaluated
			} else {
				f = d.EvalFile()
			}
			if f != nil {
				f.Filename = newName(d.Filename(), 0)
				objs = append(objs, f)
				srcs = append(srcs, d.SourceExpr())
			}
		}
		if err := d.Err(); err != nil {
			return err
		}
		d.Close()

		if b.perFile {
			for i, obj := range objs {
				f, err := placeOrphans(b, d, pkg, srcs[i:i+1], obj)
				if err != nil {
					return err
				}
				f.Filename = newName(d.Filename(), i)
				files = append(files, f)
			}
			continue
		}
		// TODO: consider getting rid of this requirement. It is important that
		// import will catch conflicts ahead of time then, though, and report
		// this message as a possible solution if there are conflicts.
		if b.importing && len(objs) > 1 && len(b.path) == 0 && !b.useList {
			return fmt.Errorf(
				"%s, %s, or %s flag needed to handle multiple objects in file %s",
				flagPath, flagList, flagFiles, shortFile(i.Root, di.file))
		}

		if !b.useList && len(b.path) == 0 && !b.useContext {
			for _, f := range objs {
				if pkg := b.encConfig.PkgName; pkg != "" {
					setPackage(f, pkg, false)
				}
				files = append(files, f)
			}
		} else {
			// TODO: handle imports correctly, i.e. for proto.
			f, err := placeOrphans(b, d, pkg, srcs, objs...)
			if err != nil {
				return err
			}
			f.Filename = newName(d.Filename(), 0)
			files = append(files, f)
		}
	}

	b.imported = append(b.imported, files...)
	for _, f := range files {
		if err := i.AddSyntax(f); err != nil {
			return err
		}
	}
	return nil
}

// resolveLabels evaluates the -l/--path flags into the labels and path they
// describe, evaluating expression labels within scope. It is shared by
// placeOrphans and placeValue.
func (b *buildPlan) resolveLabels(scope cue.Value) ([]ast.Label, cue.Path, error) {
	ctx := b.cmd.ctx
	var labels []ast.Label
	for _, label := range b.path {
		switch x := label.(type) {
		case *ast.Ident, *ast.BasicLit:
		case ast.Expr:
			if p, ok := x.(*ast.ParenExpr); ok {
				x = p.X // unwrap for better error messages
			}
			l := ctx.BuildExpr(x, cue.InferBuiltins(true), cue.Scope(scope))
			switch l.Kind() {
			case cue.StringKind:
				syn, ok := l.Syntax().(ast.Label)
				if !ok {
					return nil, cue.Path{}, fmt.Errorf(
						`expression is not a valid label: %v`, astinternal.DebugStr(x))
				}
				label = syn

			default:
				var arg any = l
				if err := l.Err(); err != nil {
					arg = err
				}
				return nil, cue.Path{}, fmt.Errorf(
					`error evaluating label %v: %v`, astinternal.DebugStr(x), arg)
			}
		}
		ast.SetPos(label, token.NoPos)
		labels = append(labels, label)
	}

	sels := make([]cue.Selector, len(labels))
	for i, label := range labels {
		sels[i] = cue.Label(label)
	}
	return labels, cue.MakePath(sels...), nil
}

// placeValue wraps v in the nested struct described by the -l/--path flags;
// it is the value-side counterpart to placeOrphans. It is a no-op without -l,
// or when orphan files are present: there the flags are already consumed by
// placeOrphans, so wrapping again would double-wrap.
func (b *buildPlan) placeValue(v cue.Value) (cue.Value, error) {
	if len(b.path) == 0 || len(b.orphaned) > 0 || len(b.imported) > 0 {
		return v, nil
	}
	_, path, err := b.resolveLabels(v)
	if err != nil {
		return v, err
	}
	wrapped := b.cmd.ctx.CompileString("{}").FillPath(path, v)
	return wrapped, wrapped.Err()
}

func setPackage(f *ast.File, name string, overwrite bool) {
	if pkg, _ := internal.Package(f); pkg != nil {
		if !overwrite || pkg.Name.Name == name {
			return
		}
		ident := ast.NewIdent(name)
		astutil.CopyMeta(ident, pkg.Name)
		return
	}

	decls := make([]ast.Decl, len(f.Decls)+1)
	k := 0
	for _, d := range f.Decls {
		if _, ok := d.(*ast.CommentGroup); ok {
			decls[k] = d
			k++
			continue
		}
		break
	}
	decls[k] = &ast.Package{Name: ast.NewIdent(name)}
	copy(decls[k+1:], f.Decls[k:])
	f.Decls = decls
}

func placeOrphans(b *buildPlan, d *encoding.Decoder, pkg string, srcs []ast.Expr, objs ...*ast.File) (*ast.File, error) {
	f := &ast.File{}
	filename := d.Filename()

	index := newIndex()

objsLoop:
	for i, file := range objs {
		if i == 0 {
			astutil.CopyMeta(f, file)
		}
		expr := internal.ToExpr(file)

		var path cue.Path
		var labels []ast.Label

		switch {
		case len(b.path) > 0:

			lit, _ := expr.(*ast.BasicLit)
			isNull := lit != nil && lit.Value == "null"
			expr := expr
			if b.useContext {
				// data holds the original source data, so labels can
				// reference source fields such as data.title.
				expr = ast.NewStruct(
					"data", srcs[i],
					"filename", ast.NewString(filename),
					"index", ast.NewLit(token.INT, strconv.Itoa(i)),
					"recordCount", ast.NewLit(token.INT, strconv.Itoa(len(objs))),
				)
			}
			inst := b.cmd.ctx.BuildExpr(expr)
			if err := inst.Err(); err != nil {
				return nil, err
			}

			var err error
			labels, path, err = b.resolveLabels(inst)
			if err != nil {
				// A null object has no fields for a label to reference; skip it.
				if isNull {
					continue objsLoop
				}
				return nil, err
			}
		}

		switch d.Interpretation() {
		case build.ProtobufJSON:
			v := b.instance.Value().LookupPath(path)
			if b.useList {
				v = v.LookupPath(cue.MakePath(cue.AnyIndex))
			}
			if !v.Exists() {
				break
			}
			if err := jsonpb.NewDecoder(v).RewriteFile(file); err != nil {
				return nil, err
			}
			// The rewrite may omit fields of file.
			expr = internal.ToExpr(file)
		}

		if b.useList {
			// A doc decoded from a multi-document stream carries the
			// per-document separator (the blank line / NewSection the
			// decoder derives from the `---` gaps) as its leading
			// RelPos. Remove it to avoid a leading stray blank line.
			leadElem := ast.Node(expr)
			if sl, ok := expr.(*ast.StructLit); ok && !sl.Lbrace.IsValid() && len(sl.Elts) > 0 {
				// A braceless StructLit takes its leading position from
				// its first element, so clear that instead.
				leadElem = sl.Elts[0]
			}
			ast.SetRelPos(leadElem, token.NoRelPos)
			idx := index
			for _, e := range labels {
				idx = idx.label(e)
			}
			if idx.field.Value == nil {
				idx.field.Value = &ast.ListLit{
					Lbrack: token.NoSpace.Pos(),
					Rbrack: token.NoSpace.Pos(),
				}
			}
			list := idx.field.Value.(*ast.ListLit)
			list.Elts = append(list.Elts, expr)
		} else if len(labels) == 0 {
			obj, ok := expr.(*ast.StructLit)
			if !ok {
				if _, ok := expr.(*ast.ListLit); ok {
					return nil, fmt.Errorf("expected struct as object root, did you mean to use the --list flag?")
				}
				return nil, fmt.Errorf("cannot map non-struct to object root")
			}
			f.Decls = append(f.Decls, obj.Elts...)
		} else {
			field := &ast.Field{Label: labels[0]}
			f.Decls = append(f.Decls, field)
			if pkg, _ := internal.Package(file); pkg != nil {
				astutil.CopyComments(field, pkg)
			}
			for _, e := range labels[1:] {
				newField := &ast.Field{Label: e}
				newVal := ast.NewStruct(newField)
				field.Value = newVal
				field = newField
			}
			field.Value = expr
		}
	}

	if pkg != "" {
		setPackage(f, pkg, false)
	}

	if b.useList {
		switch x := index.field.Value.(type) {
		case *ast.StructLit:
			f.Decls = append(f.Decls, x.Elts...)
		case *ast.ListLit:
			f.Decls = append(f.Decls, &ast.EmbedDecl{Expr: x})
		case nil:
			f.Decls = append(f.Decls, ast.NewList())
		default:
			panic(fmt.Sprintf("unexpected type %T", x))
		}
	}

	return f, astutil.SanitizeFiles([]*ast.File{f})
}

func parseFullPath(exprs string, version parser.Option) (p []ast.Label, err error) {
	// A full path is a colon-terminated label sequence, e.g. "foo: bar:".
	if !strings.HasSuffix(strings.TrimSpace(exprs), ":") {
		return p, fmt.Errorf("path %q must end with a colon", exprs)
	}
	// The "_" filler makes the colon-terminated path parse; it is the
	// deepest value, dropped below.
	f, err := parser.ParseFile("--path", exprs+"_", version)
	if err != nil {
		return p, fmt.Errorf("parser error in path %q: %v", exprs, err)
	}

	if len(f.Decls) != 1 {
		return p, errors.New("path flag must be a space-separated sequence of labels")
	}

	for d := f.Decls[0]; ; {
		field, ok := d.(*ast.Field)
		if !ok {
			// This should never happen
			return p, fmt.Errorf("path %q is not a sequence of labels", exprs)
		}

		switch x := field.Label.(type) {
		case *ast.Ident, *ast.BasicLit:
			p = append(p, x)

		case ast.Expr:
			p = append(p, &ast.ParenExpr{X: x})

		default:
			return p, fmt.Errorf("unsupported label type %T", x)
		}

		v, ok := field.Value.(*ast.StructLit)
		if !ok {
			break
		}

		if len(v.Elts) != 1 {
			return p, errors.New("path value may not contain a struct")
		}

		d = v.Elts[0]
	}
	return p, nil
}

type listIndex struct {
	index map[string]*listIndex
	field *ast.Field
}

func newIndex() *listIndex {
	return &listIndex{
		index: map[string]*listIndex{},
		field: &ast.Field{},
	}
}

func (x *listIndex) label(label ast.Label) *listIndex {
	key := astinternal.DebugStr(label)
	idx := x.index[key]
	if idx == nil {
		if x.field.Value == nil {
			x.field.Value = &ast.StructLit{}
		}
		obj := x.field.Value.(*ast.StructLit)
		newField := &ast.Field{Label: label}
		obj.Elts = append(obj.Elts, newField)
		idx = &listIndex{
			index: map[string]*listIndex{},
			field: newField,
		}
		x.index[key] = idx
	}
	return idx
}

func newName(filename string, i int) string {
	if filename == "-" {
		return filename
	}
	ext := filepath.Ext(filename)
	filename = filename[:len(filename)-len(ext)]
	if i > 0 {
		filename += fmt.Sprintf("-%d", i)
	}
	filename += ".cue"
	return filename
}
