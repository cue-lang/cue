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

package pkg

import (
	"encoding/json"
	"fmt"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/compile"
	"cuelang.org/go/internal/core/convert"
)

// A Builtin is a Builtin function or constant.
//
// A function may return and a constant may be any of the following types:
//
//	error (translates to bottom)
//	nil   (translates to null)
//	bool
//	int*
//	uint*
//	float64
//	string
//	*big.Float
//	*big.Int
//
//	For any of the above, including interface{} and these types recursively:
//	[]T
//	map[string]T
type Builtin struct {
	Name        string
	Pkg         adt.Feature
	Params      []Param
	Result      adt.Kind
	NonConcrete bool
	Func        func(c CallCtxt) (any, error) // c by value, so as not to allocate it
	Const       string
}

type Param struct {
	Kind  adt.Kind
	Value adt.Value // input constraint (may be nil)
}

type Package struct {
	Native []*Builtin
	CUE    string
}

func (p *Package) MustCompile(ctx *adt.OpContext, importPath string) *adt.Vertex {
	obj := &adt.Vertex{}
	pkgLabel := ctx.StringLabel(importPath)
	st := &adt.StructLit{}
	if len(p.Native) > 0 {
		obj.AddConjunct(adt.MakeRootConjunct(nil, st))
	}
	for _, bref := range p.Native {
		// Set [Builtin.Pkg] on a copy, so that MustCompile is safe for
		// concurrent use.
		b := *bref

		b.Pkg = pkgLabel

		f := ctx.StringLabel(b.Name) // never starts with _
		// n := &node{baseValue: newBase(imp.Path)}
		var v adt.Expr
		if b.Const != "" {
			v = mustParseConstBuiltin(ctx, b.Name, b.Const)
		} else {
			v = ToBuiltin(&b)
		}
		st.Decls = append(st.Decls, &adt.Field{
			Label: f,
			Value: v,
		})
	}

	// Parse builtin CUE. The blob is parsed as a file rather than as an
	// expression so that it can carry file-level attributes: an experiment
	// such as @experiment(functions) has no other place to be declared, and
	// without it the syntax it enables is rejected. Its declarations unify
	// with the natives above.
	if p.CUE != "" {
		f, err := parser.ParseFile(importPath, p.CUE)
		if err != nil {
			panic(fmt.Errorf("could not parse %v: %v", p.CUE, err))
		}
		v, err := compile.Files(nil, ctx.Runtime, importPath, f)
		if err != nil {
			panic(fmt.Errorf("could not compile %v: %v", p.CUE, err))
		}
		for _, c := range v.Conjuncts {
			obj.AddConjunct(c)
		}
	}

	// We could compile lazily, but this is easier for debugging.
	if err := obj.Err(ctx); err != nil {
		panic(err.Err)
	}

	// A builtin's declared signature is part of the builtin itself: replace
	// the conjuncts of each builtin field, the raw builtin and its signature,
	// by their unification, so that any use of the field sees the builtin
	// together with its parameter labels and defaults, whatever it is
	// unified with.
	for _, a := range obj.Arcs {
		if b, ok := a.BaseValue.(*adt.Builtin); ok && len(b.Types) > 0 {
			a.Conjuncts = []adt.Conjunct{adt.MakeRootConjunct(nil, b)}
		}
	}

	return obj
}

// ToBuiltin converts a Builtin into an adt.Builtin.
func ToBuiltin(b *Builtin) *adt.Builtin {
	params := make([]adt.Param, len(b.Params))
	for i, p := range b.Params {
		params[i].Value = p.Value
		if params[i].Value == nil {
			params[i].Value = &adt.BasicType{K: p.Kind}
		}
	}

	x := &adt.Builtin{
		Params:      params,
		Result:      b.Result,
		NonConcrete: b.NonConcrete,
		Package:     b.Pkg,
		Name:        b.Name,
	}
	x.CacheBareValidator()
	x.Func = func(call adt.BuiltinCallContext) (ret adt.Expr) {
		ctx := call.OpContext()

		defer func() {
			if err := recover(); err != nil {
				ret = processErr(ctx, err, ret)
			}
		}()
		result, err := b.Func(CallCtxt{BuiltinCallContext: call})
		if err != nil {
			// A validation error only matters to a validator.
			if _, ok := err.(ValidationError); !ok || ctx.IsValidator() {
				return processErr(ctx, err, nil)
			}
		}
		switch v := result.(type) {
		case nil:
			// Validators may return a nil in case validation passes.
			return nil
		case *adt.Bottom:
			// deal with API limitation: catch nil interface issue.
			if v != nil {
				return v
			}
			return nil
		case adt.Value:
			return v
		case Bottomer:
			// deal with API limitation: catch nil interface issue.
			if b := v.Bottom(); b != nil {
				return b
			}
			return nil
		case bool:
			// Only whether a validator holds is read, so its result
			// need not carry the position of the call.
			if ctx.IsValidator() && !ctx.HasErr() {
				if v {
					return adt.StaticBoolTrue
				}
				return adt.StaticBoolFalse
			}
		}
		return convert.FromGoValue(ctx, result, true)
	}
	return x
}

// newConstBuiltin parses and creates any CUE expression that does not have
// fields.
func mustParseConstBuiltin(ctx adt.Runtime, name, val string) adt.Expr {
	expr, err := parser.ParseExpr("<builtin:"+name+">", val)
	if err != nil {
		panic(err)
	}
	c, err := compile.Expr(nil, ctx, "_", expr)
	if err != nil {
		panic(err)
	}
	return c.Expr()

}

func processErr(ctx *adt.OpContext, errVal any, ret adt.Expr) adt.Expr {
	// A Bottomer holding no Bottom is handled like any other error below.
	if b, ok := errVal.(Bottomer); ok && b.Bottom() != nil {
		errVal = b.Bottom()
	}
	switch err := errVal.(type) {
	case nil:
	case ValidationError:
		if ctx.IsValidator() {
			ret = err.B
		}
	case *adt.Bottom:
		ret = err
	case callError:
		ret = err.b
	case *json.MarshalerError:
		// A failed marshal is an error even when what it wraps is not,
		// such as a validation error outside a validator.
		if ret = processErr(ctx, err.Err, nil); ret == nil {
			ret = &adt.Bottom{Err: errors.Promote(err, "")}
		}
	case errors.Error:
		// Convert lists of errors to a combined Bottom error.
		if list := errors.Errors(err); len(list) != 0 && list[0] != errVal {
			var errs *adt.Bottom
			for _, err := range list {
				if b, ok := processErr(ctx, err, nil).(*adt.Bottom); ok {
					errs = adt.CombineErrors(nil, errs, b)
				}
			}
			if errs != nil {
				return errs
			}
		}

		ret = &adt.Bottom{Err: err}
	case error:
		// TODO: store the underlying error explicitly
		ret = &adt.Bottom{Err: errors.Promote(err, "")}
	case string, fmt.Stringer:
		// A string or a stringer likely used as a panic value.
		ret = &adt.Bottom{
			Err: errors.Newf(ctx.Pos(), "%s", err),
		}
	default:
		// Some other value used when panicking; likely a bug.
		ret = &adt.Bottom{
			Err: errors.Newf(ctx.Pos(), "BUG: non-stringifiable %T", err),
		}
	}
	return ret
}
