// Copyright 2018 The CUE Authors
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

package cue

import (
	"slices"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/core/adt"
)

func (v Value) toErr(b *adt.Bottom) (err errors.Error) {
	errs := errors.Errors(b.Err)
	if len(errs) > 1 {
		for _, e := range errs {
			bb := *b
			bb.Err = e
			err = errors.Append(err, &valueError{v: v, err: &bb})
		}
		return err
	}
	return &valueError{v: v, err: b}
}

// toErrs returns the errors of bs as by [Value.toErr], sorted and merged by
// [errors.Sanitize], as many vertices may hold the same error.
//
// TODO(perf): this is quadratic in the number of errors, as [errors.Append]
// looks for each error among those before it.
func (v Value) toErrs(bs []*adt.Bottom) errors.Error {
	// Add permanent errors first, so that repeated errors of which any is
	// permanent merge into a permanent one, as merging keeps the first.
	var all errors.Error
	for _, incomplete := range []bool{false, true} {
		for _, b := range bs {
			if b.IsIncomplete() == incomplete {
				all = errors.Append(all, v.toErr(b))
			}
		}
	}
	all = errors.Sanitize(all)
	list := errors.Errors(all)
	isMerged := func(e errors.Error) bool { _, ok := e.(merged); return ok }
	if !slices.ContainsFunc(list, isMerged) {
		return all
	}
	// Keep merged errors as valueErrors, with a Bottom holding the merged
	// error, so that type assertions find the Bottom and builtins using it
	// keep all the positions.
	var errs errors.Error
	for _, e := range list {
		var ve *valueError
		if isMerged(e) && errors.As(e, &ve) {
			b := *ve.err
			b.Err = e
			e = &valueError{v: v, err: &b}
		}
		errs = errors.Append(errs, e)
	}
	return errs
}

var _ errors.Error = &valueError{}

// A valueError is returned as a result of evaluating a value.
type valueError struct {
	v   Value
	err *adt.Bottom
}

func (e *valueError) Unwrap() error {
	if e.err.Err == nil {
		return nil
	}
	return errors.Unwrap(e.err.Err)
}

func (e *valueError) Bottom() *adt.Bottom { return e.err }

func (e *valueError) Error() string {
	return errors.String(e)
}

func (e *valueError) Position() token.Pos {
	if e.err.Err != nil {
		return e.err.Err.Position()
	}
	return adt.Pos(e.err)
}

func (e *valueError) InputPositions() []token.Pos {
	if e.err.Err == nil {
		return nil
	}
	return e.err.Err.InputPositions()
}

func (e *valueError) Msg() (string, []interface{}) {
	if e.err.Err == nil {
		return "", nil
	}
	return e.err.Err.Msg()
}

func (e *valueError) Path() (a []string) {
	if e.err.Err != nil {
		a = e.err.Err.Path()
		if a != nil {
			return a
		}
	}
	return pathToStrings(e.v.Path())
}

var errNotExists = &adt.Bottom{
	Code:      adt.IncompleteError,
	NotExists: true,
	Err:       errors.Newf(token.NoPos, "undefined value"),
}

// IsIncomplete reports whether err is an incomplete error.
// Incomplete errors occur when a value cannot be fully evaluated
// due to missing information, such as unresolved references or
// incomplete disjunctions. These errors may be acceptable in
// non-concrete contexts.
//
// If the error returned by [Value.Err] is incomplete but the value
// still exists (i.e., [Value.Exists] returns true), it typically means
// the value is valid CUE but not fully resolved. In such cases,
// [Value.Validate] with default options will return nil.
//
// An error wrapping other errors, such as one returned by
// [Value.Validate], is incomplete only if all the errors it wraps are.
// Errors which do not come from evaluating a value, such as those
// made with [errors.Newf], are never incomplete.
func IsIncomplete(err error) bool {
	switch x := err.(type) {
	case nil:
		return false
	case bottomer:
		return x.Bottom().IsIncomplete()
	case merged:
		return IsIncomplete(x.Unmerged())
	case interface{ Unwrap() []error }:
		return allIncomplete(x.Unwrap())
	case interface{ Unwrap() error }:
		// TODO: a permanent error wrapping an incomplete one, as with
		// [errors.Wrap], should be permanent.
		return IsIncomplete(x.Unwrap())
	}
	return false
}

func allIncomplete(errs []error) bool {
	for _, e := range errs {
		if !IsIncomplete(e) {
			return false
		}
	}
	return len(errs) > 0
}

// merged is implemented by an error which [errors.Sanitize] merged from many;
// the first of them stands for all.
type merged interface {
	Unmerged() errors.Error
}

// bottomer is implemented by errors which carry an [adt.Bottom],
// such as [valueError] and [marshalError].
type bottomer interface {
	error
	Bottom() *adt.Bottom
}

func mkErr(src adt.Node, args ...interface{}) *adt.Bottom {
	var e *adt.Bottom
	var code adt.ErrorCode = -1
outer:
	for i, a := range args {
		switch x := a.(type) {
		case adt.ErrorCode:
			code = x
		case *adt.Bottom:
			e = adt.CombineErrors(nil, e, x)
		case []*adt.Bottom:
			for _, b := range x {
				e = adt.CombineErrors(nil, e, b)
			}
		case errors.Error:
			e = adt.CombineErrors(nil, e, &adt.Bottom{Err: x})
		case adt.Expr:
		case string:
			args := args[i+1:]
			// Do not expand message so that errors can be localized.
			pos := adt.Pos(src)
			if code < 0 {
				code = 0
			}
			e = adt.CombineErrors(nil, e, &adt.Bottom{
				Code: code,
				Err:  errors.Newf(pos, x, args...),
			})
			break outer
		}
	}
	if code >= 0 {
		e.Code = code
	}
	return e
}
