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

package adt

import (
	"bytes"
	"strings"
)

var checkConcrete = &ValidateConfig{
	Concrete: true,
	Final:    true,
}

// errOnDiffType is a special value that is used as a source to BinOp to
// indicate that the operation is not supported for the operands of different
// kinds.
var errOnDiffType = &UnaryExpr{}

// BinOpBool is like [BinOp] but it avoids allocating a [Bool] for boolean operators
// such as [EqualOp].
func BinOpBool(c *OpContext, node Node, op Op, left, right Value) bool {
	// The caller doesn't need a full [Value], so to save allocations,
	// use a nil source to ensure that [OpContext.newBool] won't allocate.
	// This swap seems fine given that OpContext is not meant for concurrent use.
	src := c.src
	c.src = nil
	defer func() { c.src = src }()

	v := BinOp(c, node, op, left, right)
	b, ok := v.(*Bool)
	return ok && b.B
}

// BinOp handles all operations except AndOp and OrOp. This includes processing
// unary comparators such as '<4' and '=~"foo"'.
//
// The node argument is the adt node corresponding to the binary expression. It
// is used to determine the source position of the operation, which in turn is
// used to determine the experiment context.
//
// A boolean result for a [BoundValue] node has no source, as its callers,
// [BoundValue.validate] and [BinOpBool], only read whether it is true.
//
// BinOp returns nil if not both left and right are concrete.
func BinOp(c *OpContext, node Node, op Op, left, right Value) Value {
	p := Pos(node)
	leftKind := left.Kind()
	rightKind := right.Kind()

	if err := validateValue(c, left, checkConcrete); err != nil {
		const msg = "invalid left-hand value to '%s' (type %s): %v"
		// TODO: Wrap bottom instead of using NewErrf?
		b := c.NewErrf(msg, op, leftKind, err.Err)
		b.Code = err.Code
		return b
	}
	if err := validateValue(c, right, checkConcrete); err != nil {
		const msg = "invalid right-hand value to '%s' (type %s): %v"
		b := c.NewErrf(msg, op, rightKind, err.Err)
		b.Code = err.Code
		return b
	}

	if err := CombineErrors(c.src, left, right); err != nil {
		return err
	}

	switch op {
	case EqualOp:
		switch {
		case leftKind&NumberKind != 0 && rightKind&NumberKind != 0:
			return cmpTonode(c, node, op, c.Num(left, op).X.Cmp(&c.Num(right, op).X))

		case leftKind != rightKind:
			if p.Experiment().StructCmp ||
				// compatibility with !structCmp:
				leftKind == NullKind || rightKind == NullKind {
				return c.opBool(node, false)
			}

		case leftKind == NullKind:
			return c.opBool(node, true)

		case leftKind == BoolKind:
			return c.opBool(node, c.BoolValue(left) == c.BoolValue(right))

		case leftKind == StringKind:
			// normalize?
			return cmpTonode(c, node, op, strings.Compare(c.StringValue(left), c.StringValue(right)))

		case leftKind == BytesKind:
			return cmpTonode(c, node, op, bytes.Compare(c.bytesValue(left, op), c.bytesValue(right, op)))

		case leftKind == ListKind:
			return c.opBool(node, Equal(c, left, right, RegularOnly|IgnoreOptional))

		case !p.Experiment().StructCmp:
		case leftKind == StructKind:
			return c.opBool(node, Equal(c, left, right, RegularOnly|IgnoreOptional))
		}

	case NotEqualOp:
		switch {
		case leftKind&NumberKind != 0 && rightKind&NumberKind != 0:
			return cmpTonode(c, node, op, c.Num(left, op).X.Cmp(&c.Num(right, op).X))

		case leftKind != rightKind:
			if p.Experiment().StructCmp ||
				// compatibility with !structCmp:
				leftKind == NullKind ||
				rightKind == NullKind {
				return c.opBool(node, true)
			}

		case leftKind == NullKind:
			return c.opBool(node, false)

		case leftKind == BoolKind:
			return c.opBool(node, c.boolValue(left, op) != c.boolValue(right, op))

		case leftKind == StringKind:
			// normalize?
			return cmpTonode(c, node, op, strings.Compare(c.StringValue(left), c.StringValue(right)))

		case leftKind == BytesKind:
			return cmpTonode(c, node, op, bytes.Compare(c.bytesValue(left, op), c.bytesValue(right, op)))

		case leftKind == ListKind:
			return c.opBool(node, !Equal(c, left, right, RegularOnly|IgnoreOptional))

		case !p.Experiment().StructCmp:
		case leftKind == StructKind:
			return c.opBool(node, !Equal(c, left, right, RegularOnly|IgnoreOptional))
		}

	case LessThanOp, LessEqualOp, GreaterEqualOp, GreaterThanOp:
		switch {
		case leftKind == StringKind && rightKind == StringKind:
			// normalize?
			return cmpTonode(c, node, op, strings.Compare(c.stringValue(left, op), c.stringValue(right, op)))

		case leftKind == BytesKind && rightKind == BytesKind:
			return cmpTonode(c, node, op, bytes.Compare(c.bytesValue(left, op), c.bytesValue(right, op)))

		case leftKind&NumberKind != 0 && rightKind&NumberKind != 0:
			// n := c.newNum(left, right)
			return cmpTonode(c, node, op, c.Num(left, op).X.Cmp(&c.Num(right, op).X))
		}

	case BoolAndOp:
		return c.opBool(node, c.boolValue(left, op) && c.boolValue(right, op))

	case BoolOrOp:
		return c.opBool(node, c.boolValue(left, op) || c.boolValue(right, op))

	case MatchOp:
		// if y.re == nil {
		// 	// This really should not happen, but leave in for safety.
		// 	b, err := Regexp.MatchString(str, x.str)
		// 	if err != nil {
		// 		return c.Errf(Src, "error parsing Regexp: %v", err)
		// 	}
		// 	return boolTonode(Src, b)
		// }
		return c.opBool(node, c.regexp(right).MatchString(c.stringValue(left, op)))

	case NotMatchOp:
		return c.opBool(node, !c.regexp(right).MatchString(c.stringValue(left, op)))

	case AddOp:
		switch {
		case leftKind&NumberKind != 0 && rightKind&NumberKind != 0:
			return c.Add(c.Num(left, op), c.Num(right, op))

		case leftKind == StringKind && rightKind == StringKind:
			return c.NewString(c.StringValue(left) + c.StringValue(right))

		case leftKind == BytesKind && rightKind == BytesKind:
			ba := c.bytesValue(left, op)
			bb := c.bytesValue(right, op)
			b := make([]byte, len(ba)+len(bb))
			copy(b, ba)
			copy(b[len(ba):], bb)
			return c.newBytes(b)

		case leftKind == ListKind && rightKind == ListKind:
			return c.NewErrf("Addition of lists is superseded by list.Concat; see https://cuelang.org/e/v0.11-list-arithmetic")
		}

	case SubtractOp:
		return c.Sub(c.Num(left, op), c.Num(right, op))

	case MultiplyOp:
		switch {
		// float
		case leftKind&NumberKind != 0 && rightKind&NumberKind != 0:
			return c.Mul(c.Num(left, op), c.Num(right, op))

		case leftKind == StringKind && rightKind == IntKind:
			const as = "string multiplication"
			return c.NewString(strings.Repeat(c.stringValue(left, as), c.repeatCount(right, as)))

		case leftKind == IntKind && rightKind == StringKind:
			const as = "string multiplication"
			return c.NewString(strings.Repeat(c.stringValue(right, as), c.repeatCount(left, as)))

		case leftKind == BytesKind && rightKind == IntKind:
			const as = "bytes multiplication"
			return c.newBytes(bytes.Repeat(c.bytesValue(left, as), c.repeatCount(right, as)))

		case leftKind == IntKind && rightKind == BytesKind:
			const as = "bytes multiplication"
			return c.newBytes(bytes.Repeat(c.bytesValue(right, as), c.repeatCount(left, as)))

		case leftKind == IntKind && rightKind == ListKind:
			fallthrough
		case leftKind == ListKind && rightKind == IntKind:
			return c.NewErrf("Multiplication of lists is superseded by list.Repeat; see https://cuelang.org/e/v0.11-list-arithmetic")
		}

	case FloatQuotientOp:
		if leftKind&NumberKind != 0 && rightKind&NumberKind != 0 {
			return c.Quo(c.Num(left, op), c.Num(right, op))
		}
	}

	return c.NewErrf("invalid operands %s and %s to '%s' (type %s and %s)",
		left, right, op, left.Kind(), right.Kind())
}

// MaxRepeatCount bounds the repeat count accepted by string and bytes
// multiplication and by the strings.Repeat and list.Repeat builtins.
// Realistic uses repeat only a small number of times, so the limit is
// generous; it keeps the count well within a non-negative int, so
// [strings.Repeat] and [bytes.Repeat] cannot be handed a count that would
// make them panic, and it bounds the memory a single repetition allocates.
const MaxRepeatCount = 1_000_000

// repeatCount returns the count for string or bytes multiplication, reporting
// an error and returning 0 if it exceeds [MaxRepeatCount].
func (c *OpContext) repeatCount(v Value, as string) int {
	n := c.uint64(v, as)
	if n > MaxRepeatCount {
		c.AddErrf("%s count %d exceeds limit of %d", as, n, MaxRepeatCount)
		return 0
	}
	return int(n)
}

func cmpTonode(c *OpContext, node Node, op Op, r int) Value {
	result := false
	switch op {
	case LessThanOp:
		result = r == -1
	case LessEqualOp:
		result = r != 1
	case EqualOp, AndOp:
		result = r == 0
	case NotEqualOp:
		result = r != 0
	case GreaterEqualOp:
		result = r != -1
	case GreaterThanOp:
		result = r == 1
	}
	return c.opBool(node, result)
}
