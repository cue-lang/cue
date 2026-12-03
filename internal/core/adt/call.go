// Copyright 2025 CUE Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     https://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package adt

import (
	"cuelang.org/go/cue/token"
)

// A BuiltinCallContext holds all relevant information for a function call to
// be executed. It is only valid during the call, and must not be kept
// afterwards.
type BuiltinCallContext struct {
	ctx         *OpContext
	call        *CallExpr
	builtin     *Builtin
	args        []Value // on [OpContext.builtinArgs]
	rawArgs     []Value
	isValidator bool
}

func (c BuiltinCallContext) OpContext() *OpContext {
	return c.ctx
}

// NonConcrete reports whether the builtin supports non-concrete arguments.
func (c BuiltinCallContext) NonConcrete() bool {
	return c.builtin != nil && c.builtin.NonConcrete
}

func (c BuiltinCallContext) Pos() token.Pos {
	if c.call != nil {
		return Pos(c.call)
	}
	return Pos(c.builtin)
}

func (c BuiltinCallContext) Value(i int) Value {
	return c.args[i]
}

// RawValue returns the ith argument like Value, except that if the argument
// as evaluated was a wrapper vertex of that same final argument, such as the
// one close() produces to record closedness, it returns the wrapper instead.
//
// In all other cases it returns exactly Value(i). In particular, this holds
// for an argument that was rewritten after evaluation, for instance by a
// parameter constraint of an attached function type, a per-disjunct call, or
// a filled-in default, so that RawValue never exposes a stale argument.
func (c BuiltinCallContext) RawValue(i int) Value {
	arg := c.args[i]
	if i >= len(c.rawArgs) {
		return arg
	}
	raw, ok := c.rawArgs[i].(*Vertex)
	if !ok || raw == arg {
		return arg
	}
	if v, ok := arg.(*Vertex); !ok || Unwrap(raw) != Value(v) {
		return arg
	}
	return raw
}

// NumParams returns the total number of parameters to this function.
func (c BuiltinCallContext) NumParams() int {
	return len(c.args)
}

func (c BuiltinCallContext) AddPositions(err *ValueError) {
	for _, v := range c.args {
		err.AddPosition(v)
	}
}

// NumArgs returns the number of arguments passed to this function call.
// Unlike NumParams which returns the count of evaluated args, NumArgs returns
// the count directly from the call expression, which is needed for VarArgs
// builtins where the number of args may exceed the declared params.
func (c BuiltinCallContext) NumArgs() int {
	return len(c.call.Args)
}

// Arg returns the nth argument expression. The value is evaluated and any
// cycle information is accumulated in the context. This allows cycles in
// arguments to be detected.
//
// This method of getting an argument should be used when the argument is used
// as a schema and may contain cycles.
func (c BuiltinCallContext) Arg(i int) Value {
	rawIndex := i
	// If the call context represents a validator call, the argument will be
	// offset by 1.
	if c.isValidator {
		if i == 0 {
			return c.Errf("Arg may not be called for 0th argument of validator")
		}
		i--
	}
	x := c.call.Args[i]

	// Evaluate the source expression to keep its cycle information in the
	// context. For an ordinary call, rawCall may already have narrowed the
	// corresponding value with constraints from an attached function type;
	// return that value so schema-aware builtins observe the same argument as
	// other builtin accessors. RawFunc calls do not populate args and retain
	// the legacy source-expression result.
	v := c.ctx.EvaluateKeepState(x)
	if rawIndex < len(c.args) && c.args[rawIndex] != nil {
		return c.args[rawIndex]
	}
	return v
}

// Expr returns the nth argument expression without evaluating it.
func (c BuiltinCallContext) Expr(i int) Expr {
	// If the call context represents a validator call, the argument will be
	// offset by 1.
	if c.isValidator {
		if i == 0 {
			return c.Errf("Expr may not be called for 0th argument of validator")
		}
		i--
	}
	x := c.call.Args[i]

	return x
}

func (c BuiltinCallContext) Errf(format string, args ...interface{}) *Bottom {
	return c.ctx.NewErrf(format, args...)
}
