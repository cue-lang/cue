// SPDX-License-Identifier: Apache-2.0 AND BSD-3-Clause
// Copyright 2018 The CUE Authors
// Copyright The Go Authors.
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

// Parts of this file are derived from Go's strings package.

// Package strings implements simple functions to manipulate UTF-8 encoded
// strings.
//
// Some of the functions in this package are specifically intended as
// validators. For instance, MaxRunes as used in this CUE program
//
//	import "strings"
//
//	myString: strings.MaxRunes(5)
//
// specifies that the myString should be at most 5 code points.
package strings

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"cuelang.org/go/internal/pkg"

	"cuelang.org/go/internal/core/adt"
)

// ByteAt reports the ith byte of the underlying byte slice.
func ByteAt(b []byte, i int) (byte, error) {
	if i < 0 || i >= len(b) {
		return 0, fmt.Errorf("index out of range")
	}
	return b[i], nil
}

// ByteSlice reports the bytes of the underlying byte slice from the start
// index up to but not including the end index.
func ByteSlice(b []byte, start, end int) ([]byte, error) {
	if start < 0 || start > end || end > len(b) {
		return nil, fmt.Errorf("index out of range")
	}
	return b[start:end], nil
}

// Runes returns the Unicode code points of the given string.
func Runes(s string) []rune {
	return []rune(s)
}

// Repeat returns a new string consisting of count copies of the string s.
func Repeat(s string, count int) (string, error) {
	if count < 0 {
		return "", fmt.Errorf("negative count")
	}
	if count > adt.MaxRepeatCount {
		return "", fmt.Errorf("count %d exceeds limit of %d", count, adt.MaxRepeatCount)
	}
	return strings.Repeat(s, count), nil
}

// MinRunes reports whether the number of runes (Unicode codepoints) in a string
// is at least a certain minimum. MinRunes can be used as a validator to
// accept all strings for which this property holds.
func MinRunes(s string, min int) pkg.Validator {
	// TODO: CUE strings cannot be invalid UTF-8. In case this changes, we need
	// to use the following conversion to count properly:
	// s, _ = unicodeenc.UTF8.NewDecoder().String(s)
	return utf8.RuneCountInString(s) >= min
}

// MaxRunes reports whether the number of runes (Unicode codepoints) in a string
// exceeds a certain maximum. MaxRunes can be used as a validator to
// accept all strings for which this property holds.
func MaxRunes(s string, max int) pkg.Validator {
	// See comment in MinRunes implementation.
	return utf8.RuneCountInString(s) <= max
}

// ToTitle returns a copy of the string s with all Unicode letters that begin
// words mapped to their title case.
func ToTitle(s string) string {
	// Use a closure here to remember state.
	// Hackish but effective. Depends on Map scanning in order and calling
	// the closure once per rune.
	prev := ' '
	return strings.Map(
		func(r rune) rune {
			if unicode.IsSpace(prev) {
				prev = r
				return unicode.ToTitle(r)
			}
			prev = r
			return r
		},
		s)
}

// ToCamel returns a copy of the string s with all Unicode letters that begin
// words mapped to lower case.
func ToCamel(s string) string {
	// Use a closure here to remember state.
	// Hackish but effective. Depends on Map scanning in order and calling
	// the closure once per rune.
	prev := ' '
	return strings.Map(
		func(r rune) rune {
			if unicode.IsSpace(prev) {
				prev = r
				return unicode.ToLower(r)
			}
			prev = r
			return r
		},
		s)
}

// SliceRunes returns a string of the underlying string data from the start index
// up to but not including the end index.
func SliceRunes(s string, start, end int) (string, error) {
	if start < 0 || start > end {
		return "", fmt.Errorf("index out of range")
	}
	// Find the byte offsets of the start and end runes, so that valid UTF-8
	// is sliced without allocating.
	bs, n := len(s), 0
	for i, r := range s {
		if n == start {
			bs = i
		}
		if n == end {
			return s[bs:i], nil
		}
		if r == utf8.RuneError {
			// Invalid UTF-8 or a literal U+FFFD.
			return sliceRunesSlow(s, start, end)
		}
		n++
	}
	if end > n {
		return "", fmt.Errorf("index out of range")
	}
	return s[bs:], nil
}

// sliceRunesSlow is [SliceRunes] via a rune conversion,
// which replaces each invalid byte with U+FFFD.
func sliceRunesSlow(s string, start, end int) (string, error) {
	runes := []rune(s)
	if end > len(runes) {
		return "", fmt.Errorf("index out of range")
	}
	return string(runes[start:end]), nil
}
