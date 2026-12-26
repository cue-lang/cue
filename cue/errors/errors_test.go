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

package errors_test

import (
	"bytes"
	"fmt"
	"slices"
	"testing"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
)

// TODO this foundational package could do with a bunch more tests.

// posError is an [errors.Error] with a position and a message,
// like those created by [errors.Newf].
type posError struct {
	pos token.Pos
	errors.Message
}

func (e *posError) Path() []string              { return nil }
func (e *posError) InputPositions() []token.Pos { return nil }
func (e *posError) Position() token.Pos         { return e.pos }

// countingError is a [posError] that counts how often its message is rendered
// via Error, so tests can assert that [errors.Sanitize] only renders errors it
// must compare to deduplicate. It overrides Path and InputPositions, which
// posError leaves nil.
type countingError struct {
	posError
	path    []string
	inputs  []token.Pos
	renders int
}

func (e *countingError) Path() []string              { return e.path }
func (e *countingError) InputPositions() []token.Pos { return e.inputs }

func (e *countingError) Error() string {
	e.renders++
	return e.posError.Error()
}

// TestRemoveMultiplesRenders records how many times [errors.Sanitize] renders
// each error in a list while sorting and deduplicating it, along with which
// errors survive and the rendered result. Rendering fully formats an error's
// message, so the counts are worth pinning: a change to how errors are
// deduplicated or rendered shows its effect as updates here.
//
// Each error sharing a position and path with another is rendered exactly
// once, and errors with a unique position and path are never rendered.
func TestRemoveMultiplesRenders(t *testing.T) {
	f := token.NewFile("test", 0, 100)
	pos := func(offset int) token.Pos { return f.Pos(offset, token.NoRelPos) }
	newErr := func(p token.Pos, msg string, path ...string) *countingError {
		return &countingError{posError: posError{pos: p, Message: errors.NewMessagef("%s", msg)}, path: path}
	}
	withInputs := func(e *countingError, inputs ...token.Pos) *countingError {
		e.inputs = inputs
		return e
	}

	type testCase struct {
		*countingError
		wantKept    bool // whether the error survives deduplication
		wantRenders int  // expected number of Error calls
	}
	tests := []testCase{
		{newErr(pos(10), "unique position and path", "a"), true, 0},
		{newErr(pos(15), "unique with a multi-element path", "a", "b"), true, 0},
		{newErr(pos(20), "shares position 20 but has a different path", "z"), true, 0},
		{newErr(pos(20), "shares position 20 but has a longer path", "b", "x"), true, 0},
		{newErr(pos(20), "distinct at position 20 path b (first by message)", "b"), true, 1},
		{newErr(pos(20), "distinct at position 20 path b (second by message)", "b"), true, 1},
		{newErr(pos(30), "identical errors at position 30 path c", "c"), true, 1},
		{newErr(pos(30), "identical errors at position 30 path c", "c"), false, 1},
		{newErr(pos(40), "one of three distinct at position 40 path d (first)", "d"), true, 1},
		{newErr(pos(40), "one of three distinct at position 40 path d (second)", "d"), true, 1},
		{newErr(pos(40), "one of three distinct at position 40 path d (third)", "d"), true, 1},
		{newErr(token.NoPos, "invalid position, grouped regardless of path (first)"), true, 1},
		{newErr(token.NoPos, "invalid position, grouped regardless of path (second)"), true, 1},
		{newErr(token.NoPos, "invalid position, grouped regardless of path (third)"), true, 1},
		{withInputs(newErr(pos(50), "identical errors at position 50 path e, merged", "e"), pos(60)), true, 1},
		{withInputs(newErr(pos(50), "identical errors at position 50 path e, merged", "e"), pos(70)), false, 1},
	}
	// Enough identical errors that sorting reorders them unless it is stable,
	// so that the first of them is kept, with overlapping input positions.
	firstF := len(tests)
	for i := range 20 {
		e := newErr(pos(80), "identical errors at position 80 path f", "f")
		if i == 0 {
			withInputs(e, pos(90), pos(95))
		} else {
			withInputs(e, pos(95), pos(99))
		}
		tests = append(tests, testCase{e, i == 0, 1})
	}

	var err errors.Error
	for _, tt := range tests {
		err = errors.Append(err, tt.countingError)
	}
	err = errors.Sanitize(err)
	l := errors.Errors(err)

	for i, tt := range tests {
		msg := tt.posError.Error() // not counted as a render
		kept := slices.ContainsFunc(l, func(e errors.Error) bool {
			return errors.Is(e, tt.countingError)
		})
		if kept != tt.wantKept {
			t.Errorf("error %q (#%d): kept = %v, want %v", msg, i, kept, tt.wantKept)
		}
		if tt.renders != tt.wantRenders {
			t.Errorf("error %q (#%d): rendered %d times, want %d", msg, i, tt.renders, tt.wantRenders)
		}
	}

	// A merged error lists each input position of the errors it merges once,
	// including those added to them since.
	first := tests[firstF].countingError
	first.inputs = append(first.inputs, pos(97))
	merged := l[len(l)-1] // position 80 sorts last
	if got, want := merged.InputPositions(), []token.Pos{pos(90), pos(95), pos(97), pos(99)}; !slices.Equal(got, want) {
		t.Errorf("input positions of merged error: got %v, want %v", got, want)
	}

	// The surviving errors must be sorted by position, then path, then
	// message, with duplicates merged into one error with all their positions.
	want := `invalid position, grouped regardless of path (first)
invalid position, grouped regardless of path (second)
invalid position, grouped regardless of path (third)
a: unique position and path:
    test:1:11
a.b: unique with a multi-element path:
    test:1:16
b: distinct at position 20 path b (first by message):
    test:1:21
b: distinct at position 20 path b (second by message):
    test:1:21
b.x: shares position 20 but has a longer path:
    test:1:21
z: shares position 20 but has a different path:
    test:1:21
c: identical errors at position 30 path c:
    test:1:31
d: one of three distinct at position 40 path d (first):
    test:1:41
d: one of three distinct at position 40 path d (second):
    test:1:41
d: one of three distinct at position 40 path d (third):
    test:1:41
e: identical errors at position 50 path e, merged:
    test:1:51
    test:1:61
    test:1:71
f: identical errors at position 80 path f:
    test:1:81
    test:1:91
    test:1:96
    test:1:98
    test:1:100
`
	if got := errors.Details(err, nil); got != want {
		t.Errorf("deduplicated errors:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestPrintError(t *testing.T) {
	f := token.NewFile("test.cue", 0, 100)
	f.SetLinesForContent([]byte("a: 1\nb: 2\n"))
	posA := f.Pos(3, token.NoRelPos)
	posB := f.Pos(8, token.NoRelPos)

	tests := []struct {
		name  string
		err   error
		wantW string
	}{{
		name:  "SimplePromoted",
		err:   errors.Promote(fmt.Errorf("hello"), "msg"),
		wantW: "msg: hello\n",
	}, {
		name:  "PromoteWithPercent",
		err:   errors.Promote(fmt.Errorf("hello"), "msg%s"),
		wantW: "msg%s: hello\n",
	}, {
		name:  "PromoteWithEmptyString",
		err:   errors.Promote(fmt.Errorf("hello"), ""),
		wantW: "hello\n",
	}, {
		name:  "TwoErrors",
		err:   errors.Append(errors.Promote(fmt.Errorf("hello"), "x"), errors.Promote(fmt.Errorf("goodbye"), "y")),
		wantW: "x: hello\ny: goodbye\n",
	}, {
		name:  "WrappedSingle",
		err:   fmt.Errorf("wrap: %w", errors.Promote(fmt.Errorf("hello"), "x")),
		wantW: "x: hello\n",
	}, {
		name: "WrappedMultiple",
		err: fmt.Errorf("wrap: %w",
			errors.Append(errors.Promote(fmt.Errorf("hello"), "x"), errors.Promote(fmt.Errorf("goodbye"), "y")),
		),
		wantW: "x: hello\ny: goodbye\n",
	}, {
		name:  "Position",
		err:   errors.Newf(posB, "hello"),
		wantW: "hello:\n    test.cue:2:4\n",
	}, {
		name:  "WrappedPosition",
		err:   errors.Wrapf(errors.Newf(posB, "inner"), posA, "outer"),
		wantW: "outer: inner:\n    test.cue:1:4\n    test.cue:2:4\n",
	}, {
		name:  "TwoErrorsSortedByPosition",
		err:   errors.Append(errors.Newf(posB, "second"), errors.Newf(posA, "first")),
		wantW: "first:\n    test.cue:1:4\nsecond:\n    test.cue:2:4\n",
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := &bytes.Buffer{}
			errors.Print(w, tt.err, nil)
			if gotW := w.String(); gotW != tt.wantW {
				t.Errorf("unexpected PrintError result\ngot %q\nwant %q", gotW, tt.wantW)
			}
		})
	}
}

func TestListUnwrap(t *testing.T) {
	a := &posError{Message: errors.NewMessagef("a")}
	b := &posError{Message: errors.NewMessagef("b")}
	err := errors.Append(a, b)

	got := err.(interface{ Unwrap() []error }).Unwrap()
	if want := []error{a, b}; !slices.Equal(got, want) {
		t.Errorf("Unwrap() = %v, want %v", got, want)
	}
	if !errors.Is(err, b) {
		t.Errorf("Is(err, b) = false, want true")
	}
	var pe *posError
	if !errors.As(err, &pe) || pe != a {
		t.Errorf("As(err, &pe) gave %v, want %v", pe, a)
	}
}

// TestAppendSharedList checks that an error which [errors.Append] returns for
// a list given as its second argument can be appended to without affecting
// the list, nor any other error made from it.
func TestAppendSharedList(t *testing.T) {
	newErr := func(msg string) errors.Error {
		return &posError{Message: errors.NewMessagef("%s", msg)}
	}
	// Three appends leave the list with spare capacity.
	s1, s2, s3 := newErr("s1"), newErr("s2"), newErr("s3")
	shared := errors.Append(errors.Append(s1, s2), s3)

	a, b := newErr("a"), newErr("b")
	gotA := errors.Append(errors.Append(nil, shared), a)
	gotB := errors.Append(errors.Append(nil, shared), b)
	for _, test := range []struct {
		name string
		got  errors.Error
		want []errors.Error
	}{
		{"shared", shared, []errors.Error{s1, s2, s3}},
		{"a", gotA, []errors.Error{s1, s2, s3, a}},
		{"b", gotB, []errors.Error{s1, s2, s3, b}},
	} {
		if got := errors.Errors(test.got); !slices.Equal(got, test.want) {
			t.Errorf("%s: got %v, want %v", test.name, got, test.want)
		}
	}
}

// inputsError is a [posError] with input positions, which it returns without
// copying them, like the evaluator's errors do.
type inputsError struct {
	posError
	inputs []token.Pos
}

func (e *inputsError) InputPositions() []token.Pos { return e.inputs }

// TestWrappedInputPositionsSharedParent checks the input positions of errors
// wrapping the same parent, whose own input positions have spare capacity.
func TestWrappedInputPositionsSharedParent(t *testing.T) {
	f := token.NewFile("x.cue", 0, 100)
	pos := func(off int) token.Pos { return f.Pos(off, token.NoRelPos) }

	inputs := make([]token.Pos, 1, 4)
	inputs[0] = pos(1)
	parent := &inputsError{inputs: inputs}
	c1 := errors.Newf(pos(10), "c1")
	c2 := errors.Newf(pos(20), "c2")
	w := errors.Errors(errors.Wrap(parent, errors.Append(c1, c2)))

	got1 := w[0].InputPositions()
	got2 := w[1].InputPositions()
	// Computing got2 leaves got1 unchanged.
	if want := []token.Pos{pos(1), pos(10)}; !slices.Equal(got1, want) {
		t.Errorf("first InputPositions() = %v, want %v", got1, want)
	}
	if want := []token.Pos{pos(1), pos(20)}; !slices.Equal(got2, want) {
		t.Errorf("second InputPositions() = %v, want %v", got2, want)
	}
}
