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
	"bytes"
	"io"
	"math"
	"math/big"
	"strings"

	"github.com/cockroachdb/apd/v3"

	"cuelang.org/go/cue"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/value"
)

// CallCtxt is passed to builtin implementations that need to use a cue.Value. This is an internal type. Its interface may change.
//
// [Builtin.Func] gets a copy, so an error its methods set in Err is only
// reported if Func returns it. Like its [adt.BuiltinCallContext], it is only
// valid during the call.
type CallCtxt struct {
	adt.BuiltinCallContext
	Err error
}

// Do returns whether the call should be done.
func (c *CallCtxt) Do() bool {
	return c.Err == nil
}

// Schema returns the ith argument as a [cue.Value], without requiring it to be concrete.
//
// TODO: Schema should use [adt.BuiltinCallContext.Expr] to capture cycle information.
// However, this only makes sense if functions also use the same OpContext for
// further evaluation. We should enforce as we port the old calls.
func (c *CallCtxt) Schema(i int) Schema {
	v := c.Arg(i)
	return value.Make(c.OpContext(), v)
}

// scalarOf returns the concrete scalar of x if x is a vertex holding one,
// with or without fields, and x otherwise. Unlike a vertex still being
// evaluated, the scalar needs no finalizing from a new OpContext.
func scalarOf(x adt.Value) adt.Value {
	if w, ok := x.(*adt.Vertex); ok {
		w = w.DerefValue()
		if y, _ := w.BaseValue.(adt.Value); adt.IsConcreteScalar(y) {
			return y
		}
	}
	return x
}

// Value returns a finalized cue.Value for the ith argument. It uses the
// non-unwrapped argument so that closedness recorded by a close() wrapper
// remains observable.
func (c *CallCtxt) Value(i int) cue.Value {
	arg := c.BuiltinCallContext.RawValue(i)
	if w, ok := arg.(*adt.Vertex); ok && !w.IsFinal() {
		// TODO(perf): this is a stopgap for scalars. The root cause is that
		// Encode finalizes w with a new OpContext; see [value.Make].
		if s := w.ScalarCopy(); s != nil {
			arg = s
		}
	}
	v := value.Make(c.OpContext(), arg)
	if c.NonConcrete() {
		// In case NonConcrete is false, the concreteness is already checked
		// at call time. We may want to use finalize semantics in both cases,
		// though.
		_, f := value.ToInternal(v)
		f = f.ToDataAll(c.OpContext())
		v = value.Make(c.OpContext(), f)
	}
	if !v.IsConcrete() {
		// An incomplete error says why the argument is not concrete; report that.
		_, x := value.ToInternal(v)
		if b := x.Bottom(); b != nil {
			c.Err = callError{b}
		} else {
			c.errcf(adt.IncompleteError, "non-concrete argument %d", i)
		}
	}
	return v
}

func (c *CallCtxt) Struct(i int) Struct {
	x := c.BuiltinCallContext.Value(i)
	if c.NonConcrete() {
		x = adt.ConcreteDefault(x)
	}
	switch v, ok := x.(*adt.Vertex); {
	case ok && !v.IsList():
		v.CompleteArcsRecursive(c.OpContext())
		return Struct{v}

	case v != nil:
		x = v.Value()
	}
	if x.Kind()&adt.StructKind == 0 {
		var err error
		if b, ok := x.(*adt.Bottom); ok {
			err = callError{b}
		}
		c.invalidArgType(x, i, "struct", err)
	} else {
		c.errcf(adt.IncompleteError, "non-concrete struct for argument %d", i)
	}
	return Struct{}
}

func (c *CallCtxt) Int(i int) int {
	return int(c.intValue(i, math.MinInt, math.MaxInt, "int"))
}
func (c *CallCtxt) Int8(i int) int8 {
	return int8(c.intValue(i, math.MinInt8, math.MaxInt8, "int8"))
}
func (c *CallCtxt) Int16(i int) int16 {
	return int16(c.intValue(i, math.MinInt16, math.MaxInt16, "int16"))
}
func (c *CallCtxt) Int32(i int) int32 {
	return int32(c.intValue(i, math.MinInt32, math.MaxInt32, "int32"))
}
func (c *CallCtxt) Rune(i int) rune {
	return rune(c.intValue(i, math.MinInt32, math.MaxInt32, "rune"))
}
func (c *CallCtxt) Int64(i int) int64 {
	return c.intValue(i, math.MinInt64, math.MaxInt64, "int64")
}

func (c *CallCtxt) intValue(i int, minVal, maxVal int64, typ string) int64 {
	arg := c.BuiltinCallContext.Value(i)
	if num, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Num); num != nil && num.K == adt.IntKind {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		if n, ok := num.Int64(); ok && n >= minVal && n <= maxVal {
			return n
		}
	}
	x := value.Make(c.OpContext(), arg)
	n, err := x.Int(nil)
	if err != nil {
		c.invalidArgType(arg, i, typ, err)
		return 0
	}
	if n.IsInt64() {
		if v := n.Int64(); v >= minVal && v <= maxVal {
			return v
		}
	}
	c.errf(err, "int %s overflows %s in argument %d",
		n, typ, i)
	return 0
}

func (c *CallCtxt) Uint(i int) uint {
	return uint(c.uintValue(i, math.MaxUint, "uint"))
}
func (c *CallCtxt) Uint8(i int) uint8 {
	return uint8(c.uintValue(i, math.MaxUint8, "uint8"))
}
func (c *CallCtxt) Byte(i int) uint8 {
	return byte(c.uintValue(i, math.MaxUint8, "byte"))
}
func (c *CallCtxt) Uint16(i int) uint16 {
	return uint16(c.uintValue(i, math.MaxUint16, "uint16"))
}
func (c *CallCtxt) Uint32(i int) uint32 {
	return uint32(c.uintValue(i, math.MaxUint32, "uint32"))
}
func (c *CallCtxt) Uint64(i int) uint64 {
	return c.uintValue(i, math.MaxUint64, "uint64")
}

func (c *CallCtxt) uintValue(i int, maxVal uint64, typ string) uint64 {
	arg := c.BuiltinCallContext.Value(i)
	if num, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Num); num != nil && num.K == adt.IntKind {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		if n, ok := num.Uint64(); ok && n <= maxVal {
			return n
		}
	}
	x := value.Make(c.OpContext(), arg)
	n, err := x.Int(nil)
	if err != nil || n.Sign() < 0 {
		c.invalidArgType(arg, i, typ, err)
		return 0
	}
	if n.IsUint64() {
		if v := n.Uint64(); v <= maxVal {
			return v
		}
	}
	c.errf(err, "int %s overflows %s in argument %d",
		n, typ, i)
	return 0
}

func (c *CallCtxt) Decimal(i int) *apd.Decimal {
	if num := c.Num(i); num != nil {
		return &num.X
	}
	return nil
}

// Num returns argument i as a number along with its kind, which tells an
// integer apart from a float that happens to be integral.
func (c *CallCtxt) Num(i int) *adt.Num {
	arg := c.BuiltinCallContext.Value(i)
	if num, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Num); num != nil {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		return num
	}
	x := value.Make(c.OpContext(), arg)
	res, err := x.Decimal()
	if err != nil {
		c.invalidArgType(arg, i, "number", err)
		return nil
	}
	return &adt.Num{X: *res, K: x.Kind() & adt.NumberKind}
}

func (c *CallCtxt) Float64(i int) float64 {
	arg := c.BuiltinCallContext.Value(i)
	if num, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Num); num != nil {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		if f, err := num.X.Float64(); err == nil {
			return f
		}
	}
	x := value.Make(c.OpContext(), arg)
	res, err := x.Float64()
	if err != nil {
		c.invalidArgType(arg, i, "float64", err)
		return 0
	}
	return res
}

func (c *CallCtxt) BigInt(i int) *big.Int {
	arg := c.BuiltinCallContext.Value(i)
	if num, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Num); num != nil {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		return num.BigInt(nil)
	}
	x := value.Make(c.OpContext(), arg)
	n, err := x.Int(nil)
	if err != nil {
		c.invalidArgType(arg, i, "int", err)
		return nil
	}
	return n
}

var ten = big.NewInt(10)

func (c *CallCtxt) BigFloat(i int) *big.Float {
	arg := c.BuiltinCallContext.Value(i)
	if num, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Num); num != nil {
		arg = num
	}
	x := value.Make(c.OpContext(), arg)
	var mant big.Int
	exp, err := x.MantExp(&mant)
	if err != nil {
		c.invalidArgType(arg, i, "float", err)
		return nil
	}
	f := &big.Float{}
	f.SetInt(&mant)
	if exp != 0 {
		var g big.Float
		e := big.NewInt(int64(exp))
		f.Mul(f, g.SetInt(e.Exp(ten, e, nil)))
	}
	return f
}

func (c *CallCtxt) String(i int) string {
	arg := c.BuiltinCallContext.Value(i)
	if str, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.String); str != nil {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		return str.Str
	}
	x := value.Make(c.OpContext(), arg)
	v, err := x.String()
	if err != nil {
		c.invalidArgType(arg, i, "string", err)
		return ""
	}
	return v
}

func (c *CallCtxt) Bytes(i int) []byte {
	arg := c.BuiltinCallContext.Value(i)
	// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
	switch x := scalarOf(c.OpContext().EvaluateKeepState(arg)).(type) {
	case *adt.Bytes:
		return x.B
	case *adt.String:
		return []byte(x.Str)
	}
	x := value.Make(c.OpContext(), arg)
	v, err := x.Bytes()
	if err != nil {
		c.invalidArgType(arg, i, "bytes", err)
		return nil
	}
	return v
}

func (c *CallCtxt) Reader(i int) io.Reader {
	arg := c.BuiltinCallContext.Value(i)
	switch x := scalarOf(c.OpContext().EvaluateKeepState(arg)).(type) {
	case *adt.String:
		return strings.NewReader(x.Str)
	case *adt.Bytes:
		return bytes.NewReader(x.B)
	}
	x := value.Make(c.OpContext(), arg)
	r, err := x.Reader()
	if err != nil {
		c.invalidArgType(arg, i, "bytes|string", err)
		return nil
	}
	return r
}

func (c *CallCtxt) Bool(i int) bool {
	arg := c.BuiltinCallContext.Value(i)
	if b, _ := scalarOf(c.OpContext().EvaluateKeepState(arg)).(*adt.Bool); b != nil {
		// In the happy path, avoid converting to the public [cue.Value] API, which is wasteful.
		return b.B
	}
	x := value.Make(c.OpContext(), arg)
	b, err := x.Bool()
	if err != nil {
		c.invalidArgType(arg, i, "bool", err)
		return false
	}
	return b
}

func (c *CallCtxt) List(i int) (a []cue.Value) {
	arg := c.BuiltinCallContext.Value(i)
	x := value.Make(c.OpContext(), arg)
	v, err := x.List()
	if err != nil {
		c.invalidArgType(arg, i, "list", err)
		return a
	}
	for v.Next() {
		a = append(a, v.Value())
	}
	return a
}

func (c *CallCtxt) CueList(i int) List {
	v := c.getList(i)
	if v == nil {
		return List{}
	}
	// A list is open to builtins only if it has an ellipsis: a data list
	// without one is open to unification under the OpenLists experiment, but
	// its evaluated length is fixed.
	m := v.BaseValue.(*adt.ListMarker)
	return List{v, m.IsOpen && !m.NoEllipsis}
}

func (c *CallCtxt) getList(i int) *adt.Vertex {
	x := c.BuiltinCallContext.Value(i)
	if c.NonConcrete() {
		x = adt.ConcreteDefault(x)
	}
	switch v, ok := x.(*adt.Vertex); {
	case ok && v.IsList():
		v.Finalize(c.OpContext())
		if err := v.Bottom(); err != nil {
			c.Err = callError{err}
			return nil
		}
		return v

	case v != nil:
		x = v.Value()
	}

	if x.Kind()&adt.ListKind == 0 {
		var err error
		if b, ok := x.(*adt.Bottom); ok {
			err = callError{b}
		}
		c.invalidArgType(x, i, "list", err)
	} else {
		c.errcf(adt.IncompleteError, "non-concrete list for argument %d", i)
	}
	return nil
}

// NumList returns argument i as a list of numbers along with their kinds; see
// [CallCtxt.Num].
func (c *CallCtxt) NumList(i int) (a []*adt.Num) {
	v := c.getList(i)
	if v == nil {
		return nil
	}
	a = make([]*adt.Num, 0, len(v.Arcs))

	j := 0
	for w := range v.Elems() {
		switch x := adt.Unwrap(adt.ConcreteDefault(w.Value())).(type) {
		case *adt.Num:
			a = append(a, x)

		case *adt.Bottom:
			if x.IsIncomplete() {
				c.Err = callError{x}
				return nil
			}

		default:
			if k := w.Kind(); k&adt.NumberKind == 0 {
				err := c.OpContext().NewErrf(
					"invalid list element %d in argument %d to call: cannot use value %v (%s) as number",
					j, i, w, k)
				c.Err = callError{err}
				return a
			}

			c.errcf(adt.IncompleteError,
				"non-concrete value %v for element %d of number list argument %d",
				w, j, i)
			return nil
		}
		j++
	}
	return a
}

func (c *CallCtxt) StringList(i int) (a []string) {
	v := c.getList(i)
	if v == nil {
		return nil
	}
	a = make([]string, 0, len(v.Arcs))

	j := 0
	for w := range v.Elems() {
		switch x := adt.Unwrap(adt.ConcreteDefault(w.Value())).(type) {
		case *adt.String:
			a = append(a, x.Str)

		case *adt.Bottom:
			if x.IsIncomplete() {
				c.Err = callError{x}
				return nil
			}

		default:
			if k := w.Kind(); k&adt.StringKind == 0 {
				err := c.OpContext().NewErrf(
					"invalid list element %d in argument %d to call: cannot use value %v (%s) as string",
					j, i, w, k)
				c.Err = callError{err}
				return a
			}

			c.errcf(adt.IncompleteError,
				"non-concrete value %v for element %d of string list argument %d",
				w, j, i)
			return nil
		}
		j++
	}
	return a
}
