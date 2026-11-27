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

package strings_test

import (
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/pkg/internal/builtintest"
	"cuelang.org/go/pkg/strings"
)

func TestBuiltin(t *testing.T) {
	builtintest.Run("strings", t)
}

// CUE source cannot hold invalid UTF-8, but the Go API can.
func TestSliceRunesInvalidUTF8(t *testing.T) {
	for _, tc := range []struct {
		s          string
		start, end int
		want       string
	}{
		{"a\xffb", 1, 2, "\uFFFD"},
		{"a\xffb", 0, 3, "a\uFFFDb"},
		{"a\xffb", 2, 3, "b"},
		{"\xff\xfeñ", 1, 3, "\uFFFDñ"},
	} {
		got, err := strings.SliceRunes(tc.s, tc.start, tc.end)
		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.Equals(got, tc.want), qt.Commentf("%q[%d:%d]", tc.s, tc.start, tc.end))
	}
}
