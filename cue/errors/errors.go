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

// Package errors defines shared types for handling CUE errors.
//
// The pivotal error type in CUE packages is the interface type Error.
// The information available in such errors can be most easily retrieved using
// the Path, Positions, and Print functions.
package errors

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"cuelang.org/go/cue/token"
)

// New is a convenience wrapper for [errors.New] in the core library.
// It does not return a CUE error.
func New(msg string) error {
	return errors.New(msg)
}

// Unwrap returns the result of calling the Unwrap method on err, if err
// implements Unwrap. Otherwise, Unwrap returns nil.
func Unwrap(err error) error {
	return errors.Unwrap(err)
}

// Is reports whether any error in err's chain matches target.
//
// An error is considered to match a target if it is equal to that target or if
// it implements a method Is(error) bool such that Is(target) returns true.
func Is(err, target error) bool {
	return errors.Is(err, target)
}

// As finds the first error in err's chain that matches the type to which target
// points, and if so, sets the target to its value and returns true. An error
// matches a type if it is assignable to the target type, or if it has a method
// As(interface{}) bool such that As(target) returns true. As will panic if
// target is not a non-nil pointer to a type which implements error or is of
// interface type.
//
// The As method should set the target to its value and return true if err
// matches the type to which target points.
func As(err error, target interface{}) bool {
	return errors.As(err, target)
}

// A Message implements the error interface as well as Msg to allow
// internationalized messages. A Message is typically used as an embedding
// in a CUE message.
type Message struct {
	format string
	args   []interface{}
}

// NewMessagef creates an error message for human consumption. The arguments
// are for later consumption, allowing the message to be localized at a later
// time. The passed argument list should not be modified.
func NewMessagef(format string, args ...interface{}) Message {
	if false {
		// Let go vet know that we're expecting printf-like arguments.
		_ = fmt.Sprintf(format, args...)
	}
	return Message{format: format, args: args}
}

// NewMessage creates an error message for human consumption.
//
// Deprecated: Use [NewMessagef] instead.
//
//go:fix inline
func NewMessage(format string, args []interface{}) Message {
	return NewMessagef(format, args...)
}

// Msg returns a printf-style format string and its arguments for human
// consumption.
func (m *Message) Msg() (format string, args []interface{}) {
	return m.format, m.args
}

func (m *Message) Error() string {
	return fmt.Sprintf(m.format, m.args...)
}

// Error is the common error message.
type Error interface {
	// Position returns the primary position of an error. If multiple positions
	// contribute equally, this reflects one of them.
	Position() token.Pos

	// InputPositions reports positions that contributed to an error, including
	// the expressions resulting in the conflict, as well as values that were
	// the input to this expression. The result must not be modified.
	InputPositions() []token.Pos

	// Error reports the error message without position information.
	Error() string

	// Path returns the path into the data tree where the error occurred.
	// This path may be nil if the error is not associated with such a location.
	Path() []string

	// Msg returns the unformatted error message and its arguments for human
	// consumption.
	Msg() (format string, args []interface{})
}

// Positions returns the printable positions returned by an error,
// sorted by relevance when possible and with duplicates removed.
func Positions(err error) []token.Pos {
	e, ok := errors.AsType[Error](err)
	if !ok {
		return nil
	}

	a := make([]token.Pos, 0, 3)

	pos := e.Position()
	if pos.File() != nil {
		a = append(a, pos)
	}
	sortOffset := len(a)

	for _, p := range e.InputPositions() {
		if p.File() != nil && p != pos {
			a = append(a, p)
		}
	}

	// TODO if the Error we found wraps another error that itself
	// has positions, we won't return them here but perhaps we should?

	slices.SortFunc(a[sortOffset:], token.Pos.Compare)
	return slices.Compact(a)
}

// comparePosWithNoPosFirst wraps [token.Pos.Compare] to place [token.NoPos] first,
// which is currently required for errors to be sorted correctly.
// TODO: give all errors valid positions so that we can use the standard sorting directly.
func comparePosWithNoPosFirst(a, b token.Pos) int {
	if a == b {
		return 0
	} else if !a.IsValid() {
		return -1
	} else if !b.IsValid() {
		return +1
	}
	return token.Pos.Compare(a, b)
}

// Path returns the path of an Error if err is of that type.
func Path(err error) []string {
	if e, ok := errors.AsType[Error](err); ok {
		return e.Path()
	}
	return nil
}

// Newf creates an Error with the associated position and message.
func Newf(p token.Pos, format string, args ...interface{}) Error {
	return &posError{
		pos:     p,
		Message: NewMessagef(format, args...),
	}
}

// Wrapf creates an Error with the associated position and message. The provided
// error is added for inspection context.
func Wrapf(err error, p token.Pos, format string, args ...interface{}) Error {
	pErr := &posError{
		pos:     p,
		Message: NewMessagef(format, args...),
	}
	return Wrap(pErr, err)
}

// Wrap creates a new error where child is a subordinate error of parent.
// If child is list of Errors, the result will itself be a list of errors
// where child is a subordinate error of each parent.
func Wrap(parent Error, child error) Error {
	if child == nil {
		return parent
	}
	a, ok := child.(list)
	if !ok {
		return &wrapped{parent, child}
	}
	b := make(list, len(a))
	for i, err := range a {
		b[i] = &wrapped{parent, err}
	}
	return b
}

type wrapped struct {
	main Error
	wrap error
}

// Error implements the error interface.
func (e *wrapped) Error() string {
	switch msg := e.main.Error(); {
	case e.wrap == nil:
		return msg
	case msg == "":
		return e.wrap.Error()
	default:
		return fmt.Sprintf("%s: %s", msg, e.wrap)
	}
}

func (e *wrapped) Is(target error) bool {
	return Is(e.main, target)
}

func (e *wrapped) As(target interface{}) bool {
	return As(e.main, target)
}

func (e *wrapped) Msg() (format string, args []interface{}) {
	return e.main.Msg()
}

func (e *wrapped) Path() []string {
	if p := e.main.Path(); p != nil {
		return p
	}
	return Path(e.wrap)
}

func (e *wrapped) InputPositions() []token.Pos {
	// Do not append to the parent's positions, which other errors share.
	return slices.Concat(e.main.InputPositions(), Positions(e.wrap))
}

func (e *wrapped) Position() token.Pos {
	if p := e.main.Position(); p.IsValid() {
		return p
	}
	if wrap, ok := e.wrap.(Error); ok {
		return wrap.Position()
	}
	return token.NoPos
}

func (e *wrapped) Unwrap() error { return e.wrap }

func (e *wrapped) Cause() error { return e.wrap }

// Promote converts a regular Go error to an Error if it isn't already one.
func Promote(err error, msg string) Error {
	switch x := err.(type) {
	case Error:
		return x
	default:
		return Wrapf(err, token.NoPos, "%s", msg)
	}
}

var _ Error = &posError{}

// In a list, an error is represented by a *posError.
// The position pos, if valid, points to the beginning of
// the offending token, and the error condition is described
// by Message.
type posError struct {
	pos token.Pos
	Message
}

func (e *posError) Path() []string              { return nil }
func (e *posError) InputPositions() []token.Pos { return nil }
func (e *posError) Position() token.Pos         { return e.pos }

// Append combines two errors, flattening lists as necessary.
//
// Note: this may mutate a if it is already a list, so
// must not be used if a might have been shared across multiple
// goroutines. It does not mutate b, even once the result is appended to.
func Append(a, b Error) Error {
	switch x := a.(type) {
	case nil:
		if l, ok := b.(list); ok {
			// Appending to the result must not write to b.
			return slices.Clip(l)
		}
		return b
	case list:
		return appendToList(x, b)
	}
	// Preserve order of errors, with room for b so that appending it
	// does not grow the list again.
	n := 1
	switch b := b.(type) {
	case nil:
	case list:
		n += len(b)
	default:
		n++
	}
	l := make(list, 1, n)
	l[0] = a
	return appendToList(l, b)
}

// Errors reports the individual errors associated with an error, which is
// the error itself if there is only one or, if the underlying type is list,
// its individual elements. If the given error is not an Error, it will be
// promoted to one. The result must not be modified.
func Errors(err error) []Error {
	if err == nil {
		return nil
	}
	var listErr list
	var errorErr Error
	switch {
	case As(err, &listErr):
		// TODO if err itself wraps a list, then the wrapping
		// error information will be lost here.
		return slices.Clip(listErr)
	case As(err, &errorErr):
		// TODO similar error loss here.
		return []Error{errorErr}
	default:
		return []Error{Promote(err, "")}
	}
}

func appendToList(a list, err Error) list {
	switch x := err.(type) {
	case nil:
		return a
	case list:
		if len(a) == 0 {
			// Appending to the result must not write to err.
			return slices.Clip(x)
		}
		for _, e := range x {
			a = appendToList(a, e)
		}
		return a
	default:
		if slices.Contains(a, err) {
			return a
		}
		return append(a, err)
	}
}

// list is a list of Errors.
// The zero value for a list is an empty list ready to use.
type list []Error

// Unwrap returns the errors in the list, so that [errors.Is] and
// [errors.As] look at each of them.
func (p list) Unwrap() []error {
	errs := make([]error, len(p))
	for i, e := range p {
		errs[i] = e
	}
	return errs
}

// Sanitize sorts multiple errors and merges duplicates on a best effort basis:
// errors sharing a position, path, and message become the first of them,
// with the positions of all of them.
// If err represents a single or no error, it returns the error as is.
func Sanitize(err Error) Error {
	if err == nil {
		return nil
	}
	if l, ok := err.(list); ok {
		a := l.sanitize()
		if len(a) == 1 {
			return a[0]
		}
		return a
	}
	return err
}

func (p list) sanitize() list {
	if p == nil {
		return p
	}
	a := slices.Clone(p)
	a.removeMultiples()
	return a
}

// removeMultiples sorts the list and merges duplicates as described in
// [Sanitize].
//
// Messages are rendered only to disambiguate errors that share a position and
// path, and each such error is rendered exactly once; errors with a unique
// position and path, the common case, are never rendered. This matters because
// rendering fully formats the message and can be expensive.
func (p *list) removeMultiples() {
	a := *p
	if len(a) <= 1 {
		return
	}
	// keyed pairs an error with what it is sorted and merged by, each fetched
	// just once, as an error may build its path on each call.
	type keyed struct {
		err  Error
		pos  token.Pos
		path []string // only for errors sharing a position
		msg  string   // only for errors sharing a position and path
	}
	ks := make([]keyed, len(a))
	for i, e := range a {
		ks[i] = keyed{err: e, pos: e.Position()}
	}
	// Sort stably, so that any potential duplicates end up adjacent in their
	// original order, and merging keeps the first of them.
	slices.SortStableFunc(ks, func(x, y keyed) int {
		return comparePosWithNoPosFirst(x.pos, y.pos)
	})
	for i := 0; i < len(ks); {
		j := i + 1
		for j < len(ks) && ks[i].pos == ks[j].pos {
			j++
		}
		if run := ks[i:j]; len(run) > 1 {
			for k := range run {
				run[k].path = run[k].err.Path()
			}
			slices.SortStableFunc(run, func(x, y keyed) int {
				return slices.Compare(x.path, y.path)
			})
		}
		i = j
	}

	out := make(list, 0, len(ks))
	for i := 0; i < len(ks); {
		// Find the group sharing a position and path with ks[i].
		j := i + 1
		for j < len(ks) && ks[i].pos == ks[j].pos &&
			slices.Equal(ks[i].path, ks[j].path) {
			j++
		}
		group := ks[i:j]
		if len(group) > 1 {
			for k := range group {
				group[k].msg = group[k].err.Error()
			}
			slices.SortStableFunc(group, func(x, y keyed) int {
				return cmp.Compare(x.msg, y.msg)
			})
		}
		for k := 0; k < len(group); {
			first := group[k].err
			l := k + 1
			for l < len(group) && group[l].msg == group[k].msg {
				l++
			}
			if l-k == 1 {
				out = append(out, first)
			} else {
				m := &mergedError{cueError: first}
				for _, r := range group[k+1 : l] {
					m.others = append(m.others, r.err.InputPositions()...)
				}
				out = append(out, m)
			}
			k = l
		}
		i = j
	}
	*p = out
}

// mergedError stands for the first of a group of duplicate errors, with the
// input positions of all of them. Like [pathlessError], it unwraps past the
// first error so that [writeErr] prints its message once.
//
// It holds the positions of the other errors and not the errors themselves,
// which may keep large values alive, such as each failed disjunct.
type mergedError struct {
	cueError             // the first of the errors
	others   []token.Pos // the input positions of the rest when merged
}

// InputPositions is computed on each call, as positions may be added to the
// first error after merging.
func (e *mergedError) InputPositions() []token.Pos {
	ps := slices.Concat(e.cueError.InputPositions(), e.others)
	// Pos.Compare does not order invalid positions; drop them like [Positions].
	ps = slices.DeleteFunc(ps, func(p token.Pos) bool { return p.File() == nil })
	slices.SortFunc(ps, token.Pos.Compare)
	return slices.Compact(ps)
}

func (e *mergedError) Unwrap() error        { return Unwrap(e.cueError) }
func (e *mergedError) Is(target error) bool { return Is(e.cueError, target) }
func (e *mergedError) As(target any) bool   { return As(e.cueError, target) }

// Unmerged returns the first of the errors that e merges, which stands for
// all of them. Other packages reach it through an interface.
func (e *mergedError) Unmerged() Error { return e.cueError }

// A list implements the error interface by returning the
// string for the first error in the list, followed by how many more
// there are.
func (p list) Error() string {
	// TODO in general Error.Msg does not include the message
	// from errors that are wrapped (see [wrapped.Msg], which does
	// not include any text from the wrapped error), so this implementation
	// of Error means that we might lose information when
	// just printing an error list with regular %v.
	format, args := p.Msg()
	return fmt.Sprintf(format, args...)
}

// pathlessError wraps an Error to suppress its path, for use as a
// format argument when the path is already provided by the caller.
type pathlessError struct{ cueError }
type cueError = Error // alias to avoid field name conflicting with Error() method

func (e pathlessError) Path() []string { return nil }
func (e pathlessError) Unwrap() error  { return Unwrap(e.cueError) }

// Msg reports the unformatted error message for the first error, if any.
func (p list) Msg() (format string, args []interface{}) {
	switch len(p) {
	case 0:
		return "no errors", nil
	case 1:
		return p[0].Msg()
	}
	// Wrap p[0] to suppress its path. The list's own Path() already
	// returns p[0].Path(), so including the path in the format arg
	// would cause it to appear twice in the output.
	return "%s (and %d more errors)", []interface{}{pathlessError{p[0]}, len(p) - 1}
}

// Position reports the primary position for the first error, if any.
func (p list) Position() token.Pos {
	if len(p) == 0 {
		return token.NoPos
	}
	return p[0].Position()
}

// InputPositions reports the input positions for the first error, if any.
func (p list) InputPositions() []token.Pos {
	if len(p) == 0 {
		return nil
	}
	return p[0].InputPositions()
}

// Path reports the path location of the first error, if any.
func (p list) Path() []string {
	if len(p) == 0 {
		return nil
	}
	return p[0].Path()
}

// Err returns an error equivalent to this error list.
// If the list is empty, Err returns nil.
func (p list) Err() error {
	if len(p) == 0 {
		return nil
	}
	return p
}

// A Config defines parameters for printing.
type Config struct {
	// Format formats the given string and arguments and writes it to w.
	// It is used for all printing.
	Format func(w io.Writer, format string, args ...interface{})

	// Cwd is the current working directory. Filename positions are taken
	// relative to this path.
	Cwd string

	// ToSlash sets whether to use Unix paths. Mostly used for testing.
	ToSlash bool

	// OmitPath removes the path prefix from error messages.
	OmitPath bool

	// Printer is used internally to detect printing cycles.
	// ReplaceArg may replace an argument to an error message.
	Printer interface {
		ReplaceArg(x any) (r any, wasReplaced bool)
	}
}

var zeroConfig = &Config{}

// Print is a utility function that prints a list of errors to w,
// one error per line, if the err parameter is a list. Otherwise
// it prints the err string.
func Print(w io.Writer, err error, cfg *Config) {
	if cfg == nil {
		cfg = zeroConfig
	}
	for _, e := range list(Errors(err)).sanitize() {
		printError(w, e, cfg)
	}
}

// Details is a convenience wrapper for Print to return the error text as a
// string.
func Details(err error, cfg *Config) string {
	var b strings.Builder
	Print(&b, err, cfg)
	return b.String()
}

// String generates a short message from a given Error.
func String(err Error) string {
	var b strings.Builder
	writeErr(&b, err, zeroConfig)
	return b.String()
}

// StringWithConfig generates a short message from a given Error, using the
// provided configuration.
func StringWithConfig(err Error, cfg *Config) string {
	var b strings.Builder
	writeErr(&b, err, cfg)
	return b.String()
}

func writeErr(w io.Writer, err Error, cfg *Config) {
	if !cfg.OmitPath {
		if path := strings.Join(err.Path(), "."); path != "" {
			_, _ = io.WriteString(w, path)
			_, _ = io.WriteString(w, ": ")
		}
	}

	for {
		u := errors.Unwrap(err)

		msg, args := err.Msg()

		// Just like [printError] does when printing one position per line,
		// make sure that any position formatting arguments print as relative paths.
		//
		// Note that [Error.Msg] isn't clear about whether we should treat args as read-only,
		// so we make a copy if we need to replace any arguments.
		didCopy := false
		for i, arg := range args {
			var alt any
			switch arg := arg.(type) {
			case token.Pos:
				pos := arg.Position()
				pos.Filename = relPath(pos.Filename, cfg)
				alt = pos
			case token.Position:
				pos := arg
				pos.Filename = relPath(pos.Filename, cfg)
				alt = pos
			default:
				if cfg.Printer == nil {
					// We should always do something. Consider replacing
					// vertices with a path if this is not set.
					continue
				}
				var replaced bool
				alt, replaced = cfg.Printer.ReplaceArg(arg)
				if !replaced {
					continue
				}
			}
			if !didCopy {
				args = slices.Clone(args)
				didCopy = true
			}
			args[i] = alt
		}

		n, _ := fmt.Fprintf(w, msg, args...)

		if u == nil {
			break
		}

		if n > 0 {
			_, _ = io.WriteString(w, ": ")
		}
		err, _ = u.(Error)
		if err == nil {
			fmt.Fprint(w, u)
			break
		}
	}
}

func defaultFprintf(w io.Writer, format string, args ...interface{}) {
	fmt.Fprintf(w, format, args...)
}

func printError(w io.Writer, err error, cfg *Config) {
	if err == nil {
		return
	}
	fprintf := cfg.Format
	if fprintf == nil {
		fprintf = defaultFprintf
	}

	if e, ok := err.(Error); ok {
		writeErr(w, e, cfg)
	} else {
		fprintf(w, "%v", err)
	}

	positions := Positions(err)
	if len(positions) == 0 {
		fprintf(w, "\n")
		return
	}
	fprintf(w, ":\n")
	for _, p := range positions {
		pos := p.Position()
		path := relPath(pos.Filename, cfg)
		fprintf(w, "    %s", path)
		if pos.IsValid() {
			if path != "" {
				fprintf(w, ":")
			}
			fprintf(w, "%d:%d", pos.Line, pos.Column)
		}
		fprintf(w, "\n")
	}
}

func relPath(path string, cfg *Config) string {
	if cfg.Cwd != "" {
		if p, err := filepath.Rel(cfg.Cwd, path); err == nil {
			path = p
			// Some IDEs (e.g. VSCode) only recognize a path if it starts
			// with a dot. This also helps to distinguish between local
			// files and builtin packages.
			if !strings.HasPrefix(path, ".") {
				path = fmt.Sprintf(".%c%s", filepath.Separator, path)
			}
		}
	}
	if cfg.ToSlash {
		path = filepath.ToSlash(path)
	}
	return path
}
