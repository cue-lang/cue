// Copyright 2025 CUE Authors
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

package eval_test

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/inject/embed"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/lsp/rangeset"
	"cuelang.org/go/unstable/lsp/eval"
	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"
)

// TestEval and the tests named after it share one kind of test case. They are
// separate functions as the compiler is much slower for a single huge one.
func TestEval(t *testing.T) {
	testCases{
		{
			name: "Selector_Implicit_ViaRoot",
			archive: `-- a.cue --
x: y: a.b
a: b: 5
a: b: 6
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "a"): {ln(2, 1, "a"), ln(3, 1, "a")},
				ln(1, 1, "b"): {ln(2, 1, "b"), ln(3, 1, "b")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},
				ln(2, 1, "a"): {self, ln(3, 1, "a")},
				ln(2, 1, "b"): {self, ln(3, 1, "b")},
				ln(3, 1, "a"): {self, ln(2, 1, "a")},
				ln(3, 1, "b"): {self, ln(2, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "x"}},
				or1(2):     {f: []string{"y"}, e: []string{"a", "x"}},
				or(3, 5):   {f: []string{"y"}},
				or(5, 8):   {e: []string{"a", "x", "y"}},
				or(8, 10):  {e: []string{"b"}},
				or(10, 12): {f: []string{"a", "x"}},
				or1(12):    {f: []string{"b"}, e: []string{"a", "x"}},
				or(13, 15): {f: []string{"b"}},
				or1(15):    {e: []string{"a", "b", "x"}},
				or1(17):    {e: []string{"a", "b", "x"}},
				or(18, 20): {f: []string{"a", "x"}},
				or1(20):    {f: []string{"b"}, e: []string{"a", "x"}},
				or(21, 23): {f: []string{"b"}},
				or1(23):    {e: []string{"a", "b", "x"}},
				or1(25):    {e: []string{"a", "b", "x"}},
			},
		},

		{
			name: "Selector_Implicit_ViaNonRoot",
			archive: `-- a.cue --
w: {
	x: y: a.b
	a: b: 5
}
w: a: b: 6
`,

			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {ln(3, 1, "a"), ln(5, 1, "a")},
				ln(2, 1, "b"): {ln(3, 1, "b"), ln(5, 1, "b")},

				ln(1, 1, "w"): {self, ln(5, 1, "w")},
				ln(2, 1, "x"): {self},
				ln(2, 1, "y"): {self},
				ln(3, 1, "a"): {self, ln(5, 1, "a")},
				ln(3, 1, "b"): {self, ln(5, 1, "b")},
				ln(5, 1, "a"): {self, ln(3, 1, "a")},
				ln(5, 1, "b"): {self, ln(3, 1, "b")},
				ln(5, 1, "w"): {self, ln(1, 1, "w")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"w"}},
				or(2, 6):   {f: []string{"a", "x"}, e: []string{"w"}},
				or(6, 8):   {f: []string{"a", "x"}},
				or1(8):     {f: []string{"y"}, e: []string{"a", "w", "x"}},
				or(9, 11):  {f: []string{"y"}},
				or(11, 14): {e: []string{"a", "w", "x", "y"}},
				or(14, 16): {e: []string{"b"}},
				or1(16):    {f: []string{"a", "x"}, e: []string{"w"}},
				or(17, 19): {f: []string{"a", "x"}},
				or1(19):    {f: []string{"b"}, e: []string{"a", "w", "x"}},
				or(20, 22): {f: []string{"b"}},
				or1(22):    {e: []string{"a", "b", "w", "x"}},
				or1(24):    {e: []string{"a", "b", "w", "x"}},
				or1(25):    {f: []string{"a", "x"}, e: []string{"w"}},
				or(27, 29): {f: []string{"w"}},
				or1(29):    {f: []string{"a", "x"}, e: []string{"w"}},
				or(30, 32): {f: []string{"a", "x"}},
				or1(32):    {f: []string{"b"}, e: []string{"a", "w"}},
				or(33, 35): {f: []string{"b"}},
				or1(35):    {e: []string{"a", "b", "w"}},
				or1(37):    {e: []string{"a", "b", "w"}},
			},
		},

		{
			name: "Pointer_Chasing_Implicit",
			archive: `-- a.cue --
x1: f: 3
x2: f: 4
y: x1
y: x2
z: y
out1: z
out2: z.f
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "x1"): {ln(1, 1, "x1")},
				ln(4, 1, "x2"): {ln(2, 1, "x2")},
				ln(5, 1, "y"):  {ln(3, 1, "y"), ln(4, 1, "y")},
				ln(6, 1, "z"):  {ln(5, 1, "z")},
				ln(7, 1, "z"):  {ln(5, 1, "z")},
				ln(7, 1, "f"):  {ln(1, 1, "f"), ln(2, 1, "f")},

				ln(1, 1, "x1"):   {self},
				ln(1, 1, "f"):    {self},
				ln(2, 1, "x2"):   {self},
				ln(2, 1, "f"):    {self},
				ln(3, 1, "y"):    {self, ln(4, 1, "y")},
				ln(4, 1, "y"):    {self, ln(3, 1, "y")},
				ln(5, 1, "z"):    {self},
				ln(6, 1, "out1"): {self},
				ln(7, 1, "out2"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 3):   {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or1(3):     {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(4, 6):   {f: []string{"f"}},
				or1(6):     {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or1(8):     {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or(9, 12):  {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or1(12):    {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(13, 15): {f: []string{"f"}},
				or1(15):    {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or1(17):    {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or(18, 20): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(20, 24): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(24, 26): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(26, 30): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(30, 32): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(32, 35): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(35, 40): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(40, 43): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(43, 48): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(48, 51): {e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(51, 53): {e: []string{"f"}},
			},
		},

		{
			name: "Pointer_Chasing_Explicit",
			archive: `-- a.cue --
x1: f: 3
x2: f: 4
y: x1 & x2
z: y
out1: z
out2: z.f
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "x1"): {ln(1, 1, "x1")},
				ln(3, 1, "x2"): {ln(2, 1, "x2")},
				ln(4, 1, "y"):  {ln(3, 1, "y")},
				ln(5, 1, "z"):  {ln(4, 1, "z")},
				ln(6, 1, "z"):  {ln(4, 1, "z")},
				ln(6, 1, "f"):  {ln(1, 1, "f"), ln(2, 1, "f")},

				ln(1, 1, "x1"):   {self},
				ln(1, 1, "f"):    {self},
				ln(2, 1, "x2"):   {self},
				ln(2, 1, "f"):    {self},
				ln(3, 1, "y"):    {self},
				ln(4, 1, "z"):    {self},
				ln(5, 1, "out1"): {self},
				ln(6, 1, "out2"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 3):   {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or1(3):     {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(4, 6):   {f: []string{"f"}},
				or1(6):     {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or1(8):     {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or(9, 12):  {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or1(12):    {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(13, 15): {f: []string{"f"}},
				or1(15):    {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or1(17):    {e: []string{"f", "out1", "out2", "x1", "x2", "y", "z"}},
				or(18, 20): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(20, 24): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(24, 26): {e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(26, 29): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(29, 31): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(31, 34): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(34, 39): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(39, 42): {f: []string{"f"}, e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(42, 47): {f: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(47, 50): {e: []string{"out1", "out2", "x1", "x2", "y", "z"}},
				or(50, 52): {e: []string{"f"}},
			},
		},

		{
			name: "Binary_Operand_Paths",
			archive: `-- a.cue --
a: {foo: 1, bar: 2}
d: {baz: 3}
u: a.foo & d.baz
j: a.bar | d.baz
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "a"):   {ln(1, 1, "a")},
				ln(3, 1, "foo"): {ln(1, 1, "foo")},
				ln(3, 1, "d"):   {ln(2, 1, "d")},
				ln(3, 1, "baz"): {ln(2, 1, "baz")},
				ln(4, 1, "a"):   {ln(1, 1, "a")},
				ln(4, 1, "bar"): {ln(1, 1, "bar")},
				ln(4, 1, "d"):   {ln(2, 1, "d")},
				ln(4, 1, "baz"): {ln(2, 1, "baz")},

				ln(1, 1, "a"):   {self},
				ln(1, 1, "foo"): {self},
				ln(1, 1, "bar"): {self},
				ln(2, 1, "d"):   {self},
				ln(2, 1, "baz"): {self},
				ln(3, 1, "u"):   {self},
				ln(4, 1, "j"):   {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "d", "j", "u"}},
				or(2, 4):   {f: []string{"bar", "foo"}, e: []string{"a", "d", "j", "u"}},
				or(4, 8):   {f: []string{"bar", "foo"}},
				or1(8):     {e: []string{"a", "bar", "d", "foo", "j", "u"}},
				or1(10):    {e: []string{"a", "bar", "d", "foo", "j", "u"}},
				or1(11):    {f: []string{"bar", "foo"}, e: []string{"a", "d", "j", "u"}},
				or(12, 16): {f: []string{"bar", "foo"}},
				or1(16):    {e: []string{"a", "bar", "d", "foo", "j", "u"}},
				or1(18):    {e: []string{"a", "bar", "d", "foo", "j", "u"}},
				or(20, 22): {f: []string{"a", "d", "j", "u"}},
				or(22, 24): {f: []string{"baz"}, e: []string{"a", "d", "j", "u"}},
				or(24, 28): {f: []string{"baz"}},
				or1(28):    {e: []string{"a", "baz", "d", "j", "u"}},
				or1(30):    {e: []string{"a", "baz", "d", "j", "u"}},
				or(32, 34): {f: []string{"a", "d", "j", "u"}},
				or(34, 37): {e: []string{"a", "d", "j", "u"}},
				or(37, 41): {e: []string{"bar", "foo"}},
				or(41, 45): {e: []string{"a", "d", "j", "u"}},
				or(45, 49): {e: []string{"baz"}},
				or(49, 51): {f: []string{"a", "d", "j", "u"}},
				or(51, 54): {e: []string{"a", "d", "j", "u"}},
				or(54, 58): {e: []string{"bar", "foo"}},
				or(58, 62): {e: []string{"a", "d", "j", "u"}},
				or(62, 66): {e: []string{"baz"}},
			},
		},

		{
			name: "Field_Attribute",
			archive: `-- a.cue --
a: {foo: 1, bar: 2}
x: a.foo @attr(unused)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"):   {ln(1, 1, "a")},
				ln(2, 1, "foo"): {ln(1, 1, "foo")},

				ln(1, 1, "a"):   {self},
				ln(1, 1, "foo"): {self},
				ln(1, 1, "bar"): {self},
				ln(2, 1, "x"):   {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "x"}},
				or(2, 4):   {f: []string{"bar", "foo"}, e: []string{"a", "x"}},
				or(4, 8):   {f: []string{"bar", "foo"}},
				or1(8):     {e: []string{"a", "bar", "foo", "x"}},
				or1(10):    {e: []string{"a", "bar", "foo", "x"}},
				or1(11):    {f: []string{"bar", "foo"}, e: []string{"a", "x"}},
				or(12, 16): {f: []string{"bar", "foo"}},
				or1(16):    {e: []string{"a", "bar", "foo", "x"}},
				or1(18):    {e: []string{"a", "bar", "foo", "x"}},
				or(20, 22): {f: []string{"a", "x"}},
				or(22, 25): {e: []string{"a", "x"}},
				or(25, 29): {e: []string{"bar", "foo"}},
				or1(42):    {e: []string{"a", "x"}},
			},
		},

		{
			name: "Pointer_Chasing_Forwards_and_Back",
			archive: `-- a.cue --
x: a.b

c: b: 5
d: b: int
a: c & d

y: a.b
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "a"): {ln(5, 1, "a")},
				ln(1, 1, "b"): {ln(3, 1, "b"), ln(4, 1, "b")},

				ln(5, 1, "c"): {ln(3, 1, "c")},
				ln(5, 1, "d"): {ln(4, 1, "d")},

				ln(7, 1, "a"): {ln(5, 1, "a")},
				ln(7, 1, "b"): {ln(3, 1, "b"), ln(4, 1, "b")},

				ln(1, 1, "x"): {self},

				ln(3, 1, "c"): {self},
				ln(3, 1, "b"): {self},

				ln(4, 1, "d"): {self},
				ln(4, 1, "b"): {self},

				ln(5, 1, "a"): {self},
				ln(7, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c", "d", "x", "y"}},
				or(2, 5):   {e: []string{"a", "c", "d", "x", "y"}},
				or(5, 7):   {e: []string{"b"}},
				or(7, 10):  {f: []string{"a", "c", "d", "x", "y"}},
				or1(10):    {f: []string{"b"}, e: []string{"a", "c", "d", "x", "y"}},
				or(11, 13): {f: []string{"b"}},
				or1(13):    {e: []string{"a", "b", "c", "d", "x", "y"}},
				or1(15):    {e: []string{"a", "b", "c", "d", "x", "y"}},
				or(16, 18): {f: []string{"a", "c", "d", "x", "y"}},
				or1(18):    {f: []string{"b"}, e: []string{"a", "c", "d", "x", "y"}},
				or(19, 21): {f: []string{"b"}},
				or(21, 26): {e: []string{"a", "b", "c", "d", "x", "y"}},
				or(26, 28): {f: []string{"a", "c", "d", "x", "y"}},
				or(28, 31): {f: []string{"b"}, e: []string{"a", "c", "d", "x", "y"}},
				or(31, 33): {e: []string{"a", "c", "d", "x", "y"}},
				or(33, 35): {f: []string{"b"}, e: []string{"a", "c", "d", "x", "y"}},
				or(35, 38): {f: []string{"a", "c", "d", "x", "y"}},
				or(38, 41): {e: []string{"a", "c", "d", "x", "y"}},
				or(41, 43): {e: []string{"b"}},
			},
		},

		{
			name: "Inner_Reference_Explicit",
			archive: `-- a.cue --
x: y: int
z: x & {
  y: 3
  w: y
}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"): {ln(1, 1, "x")},
				ln(4, 1, "y"): {ln(3, 1, "y"), ln(1, 1, "y")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},

				ln(2, 1, "z"): {self},
				ln(3, 1, "y"): {self, ln(1, 1, "y")},
				ln(4, 1, "w"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "z"}},
				or1(2):     {f: []string{"y"}, e: []string{"x", "z"}},
				or(3, 5):   {f: []string{"y"}},
				or(5, 10):  {e: []string{"x", "y", "z"}},
				or(10, 12): {f: []string{"x", "z"}},
				or(12, 15): {f: []string{"w", "y"}, e: []string{"x", "z"}},
				or(15, 17): {e: []string{"x", "z"}},
				or(17, 21): {f: []string{"w", "y"}, e: []string{"x", "z"}},
				or(21, 23): {f: []string{"w", "y"}},
				or1(23):    {e: []string{"w", "x", "y", "z"}},
				or1(25):    {e: []string{"w", "x", "y", "z"}},
				or(26, 28): {f: []string{"w", "y"}, e: []string{"x", "z"}},
				or(28, 30): {f: []string{"w", "y"}},
				or(30, 33): {e: []string{"w", "x", "y", "z"}},
				or1(33):    {f: []string{"w", "y"}, e: []string{"x", "z"}},
			},
		},

		{
			name: "Inner_Reference_Implicit",
			archive: `-- a.cue --
x: y: int
z: x
z: {
  y: 3
  w: y
}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"): {ln(1, 1, "x")},
				ln(5, 1, "y"): {ln(4, 1, "y"), ln(1, 1, "y")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},

				ln(2, 1, "z"): {self, ln(3, 1, "z")},
				ln(3, 1, "z"): {self, ln(2, 1, "z")},
				ln(4, 1, "y"): {self, ln(1, 1, "y")},
				ln(5, 1, "w"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "z"}},
				or1(2):     {f: []string{"y"}, e: []string{"x", "z"}},
				or(3, 5):   {f: []string{"y"}},
				or(5, 10):  {e: []string{"x", "y", "z"}},
				or(10, 12): {f: []string{"x", "z"}},
				or(12, 15): {f: []string{"w", "y"}, e: []string{"x", "z"}},
				or(15, 17): {f: []string{"x", "z"}},
				or(17, 22): {f: []string{"w", "y"}, e: []string{"x", "z"}},
				or(22, 24): {f: []string{"w", "y"}},
				or1(24):    {e: []string{"w", "x", "y", "z"}},
				or1(26):    {e: []string{"w", "x", "y", "z"}},
				or(27, 29): {f: []string{"w", "y"}, e: []string{"x", "z"}},
				or(29, 31): {f: []string{"w", "y"}},
				or(31, 34): {e: []string{"w", "x", "y", "z"}},
				or1(34):    {f: []string{"w", "y"}, e: []string{"x", "z"}},
			},
		},

		{
			name: "Inner_Reference_Implicit_Parent",
			archive: `-- a.cue --
a: b: c: int
x: a
x: b: {c: 3, d: c}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {ln(1, 1, "a")},

				ln(3, 2, "c"): {ln(3, 1, "c"), ln(1, 1, "c")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},

				ln(2, 1, "x"): {self, ln(3, 1, "x")},
				ln(3, 1, "x"): {self, ln(2, 1, "x")},

				ln(3, 1, "b"): {self, ln(1, 1, "b")},
				ln(3, 1, "c"): {self, ln(1, 1, "c")},
				ln(3, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "x"}},
				or1(2):     {f: []string{"b"}, e: []string{"a", "x"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {f: []string{"c"}, e: []string{"a", "b", "x"}},
				or(6, 8):   {f: []string{"c"}},
				or(8, 13):  {e: []string{"a", "b", "c", "x"}},
				or(13, 15): {f: []string{"a", "x"}},
				or(15, 18): {f: []string{"b"}, e: []string{"a", "x"}},
				or(18, 20): {f: []string{"a", "x"}},
				or1(20):    {f: []string{"b"}, e: []string{"a", "x"}},
				or(21, 23): {f: []string{"b"}},
				or(23, 25): {f: []string{"c", "d"}, e: []string{"a", "b", "x"}},
				or(25, 27): {f: []string{"c", "d"}},
				or1(27):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(29):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(30):    {f: []string{"c", "d"}, e: []string{"a", "b", "x"}},
				or(31, 33): {f: []string{"c", "d"}},
				or(33, 36): {e: []string{"a", "b", "c", "d", "x"}},
			},
		},

		{
			name: "Embedding",
			archive: `-- a.cue --
x: y: z: 3
o: { p: 4, x.y }
q: o.z
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"): {ln(1, 1, "x")},
				ln(2, 1, "y"): {ln(1, 1, "y")},
				ln(3, 1, "o"): {ln(2, 1, "o")},
				ln(3, 1, "z"): {ln(1, 1, "z")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},
				ln(1, 1, "z"): {self},
				ln(2, 1, "o"): {self},
				ln(2, 1, "p"): {self},
				ln(3, 1, "q"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"o", "q", "x"}},
				or1(2):     {f: []string{"y"}, e: []string{"o", "q", "x"}},
				or(3, 5):   {f: []string{"y"}},
				or1(5):     {f: []string{"z"}, e: []string{"o", "q", "x", "y"}},
				or(6, 8):   {f: []string{"z"}},
				or1(8):     {e: []string{"o", "q", "x", "y", "z"}},
				or1(10):    {e: []string{"o", "q", "x", "y", "z"}},
				or(11, 13): {f: []string{"o", "q", "x"}},
				or(13, 16): {f: []string{"p", "z"}, e: []string{"o", "q", "x"}},
				or(16, 18): {f: []string{"p", "z"}},
				or1(18):    {e: []string{"o", "p", "q", "x"}},
				or1(20):    {e: []string{"o", "p", "q", "x"}},
				or1(21):    {f: []string{"p", "z"}, e: []string{"o", "q", "x"}},
				or(22, 24): {e: []string{"o", "p", "q", "x"}},
				or(24, 26): {e: []string{"y"}},
				or1(26):    {f: []string{"p", "z"}, e: []string{"o", "q", "x"}},
				or(28, 30): {f: []string{"o", "q", "x"}},
				or(30, 33): {e: []string{"o", "q", "x"}},
				or(33, 35): {e: []string{"p", "z"}},
			},
		},

		{
			name: "Embedding...",
			archive: `-- a.cue --
x: y: z: 3
o: { p: 4, x.y... }
q: o.z
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"): {ln(1, 1, "x")},
				ln(2, 1, "y"): {ln(1, 1, "y")},
				ln(3, 1, "o"): {ln(2, 1, "o")},
				ln(3, 1, "z"): {ln(1, 1, "z")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},
				ln(1, 1, "z"): {self},
				ln(2, 1, "o"): {self},
				ln(2, 1, "p"): {self},
				ln(3, 1, "q"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"o", "q", "x"}},
				or1(2):     {f: []string{"y"}, e: []string{"o", "q", "x"}},
				or(3, 5):   {f: []string{"y"}},
				or1(5):     {f: []string{"z"}, e: []string{"o", "q", "x", "y"}},
				or(6, 8):   {f: []string{"z"}},
				or1(8):     {e: []string{"o", "q", "x", "y", "z"}},
				or1(10):    {e: []string{"o", "q", "x", "y", "z"}},
				or(11, 13): {f: []string{"o", "q", "x"}},
				or(13, 16): {f: []string{"p", "z"}, e: []string{"o", "q", "x"}},
				or(16, 18): {f: []string{"p", "z"}},
				or1(18):    {e: []string{"o", "p", "q", "x"}},
				or1(20):    {e: []string{"o", "p", "q", "x"}},
				or1(21):    {f: []string{"p", "z"}, e: []string{"o", "q", "x"}},
				or(22, 24): {e: []string{"o", "p", "q", "x"}},
				or(24, 26): {e: []string{"y"}},
				or(26, 29): {e: []string{"o", "p", "q", "x"}},
				or1(29):    {f: []string{"p", "z"}, e: []string{"o", "q", "x"}},
				or(31, 33): {f: []string{"o", "q", "x"}},
				or(33, 36): {e: []string{"o", "q", "x"}},
				or(36, 38): {e: []string{"p", "z"}},
			},
		},

		{
			name: "Embedded_Scopes",
			archive: `-- a.cue --
x: {
	{a: b, y: z}
	{b: _, a: b, z: _}
	z: 3
}`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "z"): {ln(3, 1, "z"), ln(4, 1, "z")},

				ln(3, 2, "b"): {ln(3, 1, "b")},

				ln(1, 1, "x"): {self},
				ln(2, 1, "a"): {self, ln(3, 1, "a")},
				ln(2, 1, "y"): {self},
				ln(3, 1, "b"): {self},
				ln(3, 1, "a"): {self, ln(2, 1, "a")},
				ln(3, 1, "z"): {self, ln(4, 1, "z")},
				ln(4, 1, "z"): {self, ln(3, 1, "z")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x"}},
				or(2, 6):   {f: []string{"a", "b", "y", "z"}, e: []string{"x"}},
				or1(6):     {f: []string{"a", "b", "y", "z"}, e: []string{"x", "z"}},
				or(7, 9):   {f: []string{"a", "b", "y", "z"}},
				or(9, 12):  {e: []string{"a", "x", "y", "z"}},
				or1(12):    {f: []string{"a", "b", "y", "z"}, e: []string{"x", "z"}},
				or(13, 15): {f: []string{"a", "b", "y", "z"}},
				or(15, 18): {e: []string{"a", "x", "y", "z"}},
				or1(19):    {f: []string{"a", "b", "y", "z"}, e: []string{"x"}},
				or1(20):    {f: []string{"a", "b", "y", "z"}, e: []string{"x", "z"}},
				or(21, 23): {f: []string{"a", "b", "y", "z"}},
				or(23, 26): {e: []string{"a", "b", "x", "z"}},
				or1(26):    {f: []string{"a", "b", "y", "z"}, e: []string{"x", "z"}},
				or(27, 29): {f: []string{"a", "b", "y", "z"}},
				or(29, 32): {e: []string{"a", "b", "x", "z"}},
				or1(32):    {f: []string{"a", "b", "y", "z"}, e: []string{"x", "z"}},
				or(33, 35): {f: []string{"a", "b", "y", "z"}},
				or(35, 38): {e: []string{"a", "b", "x", "z"}},
				or1(39):    {f: []string{"a", "b", "y", "z"}, e: []string{"x"}},
				or(40, 42): {f: []string{"a", "b", "y", "z"}},
				or1(42):    {e: []string{"x", "z"}},
				or1(44):    {e: []string{"x", "z"}},
				or1(45):    {f: []string{"a", "b", "y", "z"}, e: []string{"x"}},
			},
		},

		{
			name: "Embedded_Dependency_Simple",
			archive: `-- a.cue --
a: b: c: {
	c.d
	e
}

e: d: {x: 1}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "c"): {ln(1, 1, "c")},
				ln(2, 1, "d"): {ln(6, 1, "d")},
				ln(3, 1, "e"): {ln(6, 1, "e")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},

				ln(6, 1, "e"): {self},
				ln(6, 1, "d"): {self},
				ln(6, 1, "x"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "e"}},
				or1(2):     {f: []string{"b"}, e: []string{"a", "e"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {f: []string{"c"}, e: []string{"a", "b", "e"}},
				or(6, 8):   {f: []string{"c"}},
				or(8, 12):  {f: []string{"d", "x"}, e: []string{"a", "b", "c", "e"}},
				or(12, 14): {e: []string{"a", "b", "c", "e"}},
				or(14, 16): {e: []string{"d", "x"}},
				or(16, 20): {f: []string{"d", "x"}, e: []string{"a", "b", "c", "e"}},
				or(21, 24): {f: []string{"a", "e"}},
				or1(24):    {f: []string{"d"}, e: []string{"a", "e"}},
				or(25, 27): {f: []string{"d"}},
				or(27, 29): {f: []string{"x"}, e: []string{"a", "d", "e"}},
				or(29, 31): {f: []string{"x"}},
				or1(31):    {e: []string{"a", "d", "e", "x"}},
				or1(33):    {e: []string{"a", "d", "e", "x"}},
			},
		},

		{
			name: "Embedded_Dependency_Complex",
			archive: `-- a.cue --
a: b: c: {
	e
	c.d
	f
}

e: d: {x: 1}
f: d: {y: 1}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "e"): {ln(7, 1, "e")},
				ln(3, 1, "c"): {ln(1, 1, "c")},
				ln(3, 1, "d"): {ln(7, 1, "d"), ln(8, 1, "d")},
				ln(4, 1, "f"): {ln(8, 1, "f")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},

				ln(7, 1, "e"): {self},
				ln(7, 1, "d"): {self},
				ln(7, 1, "x"): {self},

				ln(8, 1, "f"): {self},
				ln(8, 1, "d"): {self},
				ln(8, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "e", "f"}},
				or1(2):     {f: []string{"b"}, e: []string{"a", "e", "f"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {f: []string{"c"}, e: []string{"a", "b", "e", "f"}},
				or(6, 8):   {f: []string{"c"}},
				or(8, 15):  {f: []string{"d", "x", "y"}, e: []string{"a", "b", "c", "e", "f"}},
				or(15, 17): {e: []string{"a", "b", "c", "e", "f"}},
				or(17, 19): {e: []string{"d", "x", "y"}},
				or(19, 23): {f: []string{"d", "x", "y"}, e: []string{"a", "b", "c", "e", "f"}},
				or(24, 27): {f: []string{"a", "e", "f"}},
				or1(27):    {f: []string{"d"}, e: []string{"a", "e", "f"}},
				or(28, 30): {f: []string{"d"}},
				or(30, 32): {f: []string{"x"}, e: []string{"a", "d", "e", "f"}},
				or(32, 34): {f: []string{"x"}},
				or1(34):    {e: []string{"a", "d", "e", "f", "x"}},
				or1(36):    {e: []string{"a", "d", "e", "f", "x"}},
				or(38, 40): {f: []string{"a", "e", "f"}},
				or1(40):    {f: []string{"d"}, e: []string{"a", "e", "f"}},
				or(41, 43): {f: []string{"d"}},
				or(43, 45): {f: []string{"y"}, e: []string{"a", "d", "e", "f"}},
				or(45, 47): {f: []string{"y"}},
				or1(47):    {e: []string{"a", "d", "e", "f", "y"}},
				or1(49):    {e: []string{"a", "d", "e", "f", "y"}},
			},
		},

		{
			name: "Embedded_Dependency_Mutual",
			archive: `-- a.cue --
c: {x.y, e}
x: {c.d, f}
e: d: a: 1
f: y: b: 2
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "x"): {ln(2, 1, "x")},
				ln(1, 1, "y"): {ln(4, 1, "y")},
				ln(1, 1, "e"): {ln(3, 1, "e")},

				ln(2, 1, "c"): {ln(1, 1, "c")},
				ln(2, 1, "d"): {ln(3, 1, "d")},
				ln(2, 1, "f"): {ln(4, 1, "f")},

				ln(1, 1, "c"): {self},
				ln(2, 1, "x"): {self},

				ln(3, 1, "e"): {self},
				ln(3, 1, "d"): {self},
				ln(3, 1, "a"): {self},

				ln(4, 1, "f"): {self},
				ln(4, 1, "y"): {self},
				ln(4, 1, "b"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"c", "e", "f", "x"}},
				or(2, 4):   {f: []string{"b", "d"}, e: []string{"c", "e", "f", "x"}},
				or(4, 6):   {e: []string{"c", "e", "f", "x"}},
				or(6, 8):   {e: []string{"a", "y"}},
				or(8, 11):  {f: []string{"b", "d"}, e: []string{"c", "e", "f", "x"}},
				or(12, 14): {f: []string{"c", "e", "f", "x"}},
				or(14, 16): {f: []string{"a", "y"}, e: []string{"c", "e", "f", "x"}},
				or(16, 18): {e: []string{"c", "e", "f", "x"}},
				or(18, 20): {e: []string{"b", "d"}},
				or(20, 23): {f: []string{"a", "y"}, e: []string{"c", "e", "f", "x"}},
				or(24, 26): {f: []string{"c", "e", "f", "x"}},
				or1(26):    {f: []string{"d"}, e: []string{"c", "e", "f", "x"}},
				or(27, 29): {f: []string{"d"}},
				or1(29):    {f: []string{"a"}, e: []string{"c", "d", "e", "f", "x"}},
				or(30, 32): {f: []string{"a"}},
				or1(32):    {e: []string{"a", "c", "d", "e", "f", "x"}},
				or1(34):    {e: []string{"a", "c", "d", "e", "f", "x"}},
				or(35, 37): {f: []string{"c", "e", "f", "x"}},
				or1(37):    {f: []string{"y"}, e: []string{"c", "e", "f", "x"}},
				or(38, 40): {f: []string{"y"}},
				or1(40):    {f: []string{"b"}, e: []string{"c", "e", "f", "x", "y"}},
				or(41, 43): {f: []string{"b"}},
				or1(43):    {e: []string{"b", "c", "e", "f", "x", "y"}},
				or1(45):    {e: []string{"b", "c", "e", "f", "x", "y"}},
			},
		},

		{
			name: "String_Literal",
			archive: `-- a.cue --
x: y: a.b
a: b: 5
"a": b: 6
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "a"): {ln(2, 1, "a"), ln(3, 1, `"a"`)},
				ln(1, 1, "b"): {ln(2, 1, "b"), ln(3, 1, "b")},

				ln(1, 1, "x"):   {self},
				ln(1, 1, "y"):   {self},
				ln(2, 1, "a"):   {self, ln(3, 1, `"a"`)},
				ln(2, 1, "b"):   {self, ln(3, 1, "b")},
				ln(3, 1, `"a"`): {self, ln(2, 1, "a")},
				ln(3, 1, "b"):   {self, ln(2, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "x"}},
				or1(2):     {f: []string{"y"}, e: []string{"a", "x"}},
				or(3, 5):   {f: []string{"y"}},
				or(5, 8):   {e: []string{"a", "x", "y"}},
				or(8, 10):  {e: []string{"b"}},
				or(10, 12): {f: []string{"a", "x"}},
				or1(12):    {f: []string{"b"}, e: []string{"a", "x"}},
				or(13, 15): {f: []string{"b"}},
				or1(15):    {e: []string{"a", "b", "x"}},
				or1(17):    {e: []string{"a", "b", "x"}},
				or1(18):    {f: []string{"a", "x"}},
				or(19, 22): {e: []string{"a", "x"}},
				or1(22):    {f: []string{"b"}, e: []string{"a", "x"}},
				or(23, 25): {f: []string{"b"}},
				or1(25):    {e: []string{"a", "b", "x"}},
				or1(27):    {e: []string{"a", "b", "x"}},
			},
		},

		{
			name: "Interpolation_Value",
			archive: `-- a.cue --
a: {foo: 1}
d: "\(a)-\(a.foo)"
o: d.foo
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"):   {ln(1, 1, "a")},
				ln(2, 2, "a"):   {ln(1, 1, "a")},
				ln(2, 1, "foo"): {ln(1, 1, "foo")},
				ln(3, 1, "d"):   {ln(2, 1, "d")},
				ln(3, 1, "foo"): {},

				ln(1, 1, "a"):   {self},
				ln(1, 1, "foo"): {self},
				ln(2, 1, "d"):   {self},
				ln(3, 1, "o"):   {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "d", "o"}},
				or(2, 4):   {f: []string{"foo"}, e: []string{"a", "d", "o"}},
				or(4, 8):   {f: []string{"foo"}},
				or1(8):     {e: []string{"a", "d", "foo", "o"}},
				or1(10):    {e: []string{"a", "d", "foo", "o"}},
				or(12, 14): {f: []string{"a", "d", "o"}},
				or1(14):    {e: []string{"a", "d", "o"}},
				or(18, 20): {f: []string{"foo"}, e: []string{"a", "d", "o"}},
				or(23, 25): {e: []string{"a", "d", "o"}},
				or(25, 29): {e: []string{"foo"}},
				or1(30):    {e: []string{"a", "d", "o"}},
				or(31, 33): {f: []string{"a", "d", "o"}},
				or(33, 36): {e: []string{"a", "d", "o"}},
			},
		},

		{
			name: "List_Index",
			archive: `-- a.cue --
x: [{a: 5}, {b: 6}]
y: x[1].b`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"):  {ln(1, 1, "x")},
				ln(2, 1, "1]"): {ln(1, 2, "{")},
				ln(2, 1, "b"):  {ln(1, 1, "b")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or(2, 4):   {e: []string{"x", "y"}},
				or1(4):     {f: []string{"a"}, e: []string{"x", "y"}},
				or(5, 7):   {f: []string{"a"}},
				or1(7):     {e: []string{"a", "x", "y"}},
				or1(9):     {e: []string{"a", "x", "y"}},
				or1(11):    {e: []string{"x", "y"}},
				or1(12):    {f: []string{"b"}, e: []string{"x", "y"}},
				or(13, 15): {f: []string{"b"}},
				or1(15):    {e: []string{"b", "x", "y"}},
				or1(17):    {e: []string{"b", "x", "y"}},
				or1(19):    {e: []string{"x", "y"}},
				or(20, 22): {f: []string{"x", "y"}},
				or(22, 25): {e: []string{"x", "y"}},
				or(28, 30): {e: []string{"b"}},
			},
		},

		{
			name: "List_Index_Ellipsis",
			archive: `-- a.cue --
x: [{a: 5}, {b: 6}, ...{a: 4}]
y: x[17].a`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"):   {ln(1, 1, "x")},
				ln(2, 1, "17]"): {ln(1, 1, "...")},
				ln(2, 1, "a"):   {ln(1, 2, "a")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 2, "a"): {self},

				ln(2, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or(2, 4):   {e: []string{"x", "y"}},
				or1(4):     {f: []string{"a"}, e: []string{"x", "y"}},
				or(5, 7):   {f: []string{"a"}},
				or1(7):     {e: []string{"a", "x", "y"}},
				or1(9):     {e: []string{"a", "x", "y"}},
				or1(11):    {e: []string{"x", "y"}},
				or1(12):    {f: []string{"b"}, e: []string{"x", "y"}},
				or(13, 15): {f: []string{"b"}},
				or1(15):    {e: []string{"b", "x", "y"}},
				or1(17):    {e: []string{"b", "x", "y"}},
				or1(19):    {e: []string{"x", "y"}},
				or(20, 24): {f: []string{"a"}, e: []string{"x", "y"}},
				or(24, 26): {f: []string{"a"}},
				or1(26):    {e: []string{"a", "x", "y"}},
				or1(28):    {e: []string{"a", "x", "y"}},
				or1(30):    {e: []string{"x", "y"}},
				or(31, 33): {f: []string{"x", "y"}},
				or(33, 36): {e: []string{"x", "y"}},
				or(40, 42): {e: []string{"a"}},
			},
		},

		{
			name: "List_Index_Ellipsis_Indirect",
			archive: `-- a.cue --
x: [{a: 5}, {b: 6}, ...z]
y: x[17].a
z: a: 4`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "z"):   {ln(3, 1, "z")},
				ln(2, 1, "x"):   {ln(1, 1, "x")},
				ln(2, 1, "17]"): {ln(1, 1, "...")},
				ln(2, 1, "a"):   {ln(3, 1, "a")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "y"): {self},

				ln(3, 1, "z"): {self},
				ln(3, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y", "z"}},
				or(2, 4):   {e: []string{"x", "y", "z"}},
				or1(4):     {f: []string{"a"}, e: []string{"x", "y", "z"}},
				or(5, 7):   {f: []string{"a"}},
				or1(7):     {e: []string{"a", "x", "y", "z"}},
				or1(9):     {e: []string{"a", "x", "y", "z"}},
				or1(11):    {e: []string{"x", "y", "z"}},
				or1(12):    {f: []string{"b"}, e: []string{"x", "y", "z"}},
				or(13, 15): {f: []string{"b"}},
				or1(15):    {e: []string{"b", "x", "y", "z"}},
				or1(17):    {e: []string{"b", "x", "y", "z"}},
				or1(19):    {e: []string{"x", "y", "z"}},
				or(20, 25): {f: []string{"a"}, e: []string{"x", "y", "z"}},
				or1(25):    {e: []string{"x", "y", "z"}},
				or(26, 28): {f: []string{"x", "y", "z"}},
				or(28, 31): {e: []string{"x", "y", "z"}},
				or(35, 37): {e: []string{"a"}},
				or(37, 39): {f: []string{"x", "y", "z"}},
				or1(39):    {f: []string{"a"}, e: []string{"x", "y", "z"}},
				or(40, 42): {f: []string{"a"}},
				or1(42):    {e: []string{"a", "x", "y", "z"}},
				or1(44):    {e: []string{"a", "x", "y", "z"}},
			},
		},

		{
			name: "Ellipsis_Explicit",
			archive: `-- a.cue --
l: [...{x: int}]
d: l & [{x: 3}, {x: 4}]
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {ln(1, 1, "l")},

				ln(1, 1, "l"): {self},
				ln(1, 1, "x"): {self},

				ln(2, 1, "d"): {self},
				ln(2, 1, "x"): {self, ln(1, 1, "x")},
				ln(2, 2, "x"): {self, ln(1, 1, "x")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d", "l"}},
				or(2, 4):   {e: []string{"d", "l"}},
				or(4, 8):   {f: []string{"x"}, e: []string{"d", "l"}},
				or(8, 10):  {f: []string{"x"}},
				or(10, 15): {e: []string{"d", "l", "x"}},
				or1(16):    {e: []string{"d", "l"}},
				or(17, 19): {f: []string{"d", "l"}},
				or(19, 25): {e: []string{"d", "l"}},
				or1(25):    {f: []string{"x"}, e: []string{"d", "l"}},
				or(26, 28): {f: []string{"x"}},
				or1(28):    {e: []string{"d", "l", "x"}},
				or1(30):    {e: []string{"d", "l", "x"}},
				or1(32):    {e: []string{"d", "l"}},
				or1(33):    {f: []string{"x"}, e: []string{"d", "l"}},
				or(34, 36): {f: []string{"x"}},
				or1(36):    {e: []string{"d", "l", "x"}},
				or1(38):    {e: []string{"d", "l", "x"}},
				or1(40):    {e: []string{"d", "l"}},
			},
		},

		{
			name: "Ellipsis_Implicit",
			archive: `-- a.cue --
d: [...{x: int}]
d: [{x: 3}, {x: 4}]
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "d"): {self, ln(2, 1, "d")},
				ln(1, 1, "x"): {self},

				ln(2, 1, "d"): {self, ln(1, 1, "d")},
				ln(2, 1, "x"): {self, ln(1, 1, "x")},
				ln(2, 2, "x"): {self, ln(1, 1, "x")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d"}},
				or(2, 4):   {e: []string{"d"}},
				or(4, 8):   {f: []string{"x"}, e: []string{"d"}},
				or(8, 10):  {f: []string{"x"}},
				or(10, 15): {e: []string{"d", "x"}},
				or1(16):    {e: []string{"d"}},
				or(17, 19): {f: []string{"d"}},
				or(19, 21): {e: []string{"d"}},
				or1(21):    {f: []string{"x"}, e: []string{"d"}},
				or(22, 24): {f: []string{"x"}},
				or1(24):    {e: []string{"d", "x"}},
				or1(26):    {e: []string{"d", "x"}},
				or1(28):    {e: []string{"d"}},
				or1(29):    {f: []string{"x"}, e: []string{"d"}},
				or(30, 32): {f: []string{"x"}},
				or1(32):    {e: []string{"d", "x"}},
				or1(34):    {e: []string{"d", "x"}},
				or1(36):    {e: []string{"d"}},
			},
		},

		{
			name: "List_Index_Ellipsis_Mixed",
			archive: `-- a.cue --
x: [{a: 5}, {b: 6}, ...{a: 4}]
y: [...z]
z: a: int
o: x & y
p: o[0].a
q: o[3].a`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "z"):  {ln(3, 1, "z")},
				ln(4, 1, "x"):  {ln(1, 1, "x")},
				ln(4, 1, "y"):  {ln(2, 1, "y")},
				ln(5, 1, "o"):  {ln(4, 1, "o")},
				ln(5, 1, "0]"): {ln(1, 1, "{"), ln(2, 1, "...")},
				ln(5, 1, "a"):  {ln(1, 1, "a"), ln(3, 1, "a")},
				ln(6, 1, "o"):  {ln(4, 1, "o")},
				ln(6, 1, "3]"): {ln(1, 1, "..."), ln(2, 1, "...")},
				ln(6, 1, "a"):  {ln(1, 2, "a"), ln(3, 1, "a")},

				ln(1, 1, "x"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 2, "a"): {self},

				ln(2, 1, "y"): {self},

				ln(3, 1, "z"): {self},
				ln(3, 1, "a"): {self},

				ln(4, 1, "o"): {self},
				ln(5, 1, "p"): {self},
				ln(6, 1, "q"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"o", "p", "q", "x", "y", "z"}},
				or(2, 4):   {e: []string{"o", "p", "q", "x", "y", "z"}},
				or1(4):     {f: []string{"a"}, e: []string{"o", "p", "q", "x", "y", "z"}},
				or(5, 7):   {f: []string{"a"}},
				or1(7):     {e: []string{"a", "o", "p", "q", "x", "y", "z"}},
				or1(9):     {e: []string{"a", "o", "p", "q", "x", "y", "z"}},
				or1(11):    {e: []string{"o", "p", "q", "x", "y", "z"}},
				or1(12):    {f: []string{"b"}, e: []string{"o", "p", "q", "x", "y", "z"}},
				or(13, 15): {f: []string{"b"}},
				or1(15):    {e: []string{"b", "o", "p", "q", "x", "y", "z"}},
				or1(17):    {e: []string{"b", "o", "p", "q", "x", "y", "z"}},
				or1(19):    {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(20, 24): {f: []string{"a"}, e: []string{"o", "p", "q", "x", "y", "z"}},
				or(24, 26): {f: []string{"a"}},
				or1(26):    {e: []string{"a", "o", "p", "q", "x", "y", "z"}},
				or1(28):    {e: []string{"a", "o", "p", "q", "x", "y", "z"}},
				or1(30):    {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(31, 33): {f: []string{"o", "p", "q", "x", "y", "z"}},
				or(33, 35): {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(35, 40): {f: []string{"a"}, e: []string{"o", "p", "q", "x", "y", "z"}},
				or1(40):    {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(41, 43): {f: []string{"o", "p", "q", "x", "y", "z"}},
				or1(43):    {f: []string{"a"}, e: []string{"o", "p", "q", "x", "y", "z"}},
				or(44, 46): {f: []string{"a"}},
				or(46, 51): {e: []string{"a", "o", "p", "q", "x", "y", "z"}},
				or(51, 53): {f: []string{"o", "p", "q", "x", "y", "z"}},
				or(53, 60): {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(60, 62): {f: []string{"o", "p", "q", "x", "y", "z"}},
				or(62, 65): {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(68, 70): {e: []string{"a"}},
				or(70, 72): {f: []string{"o", "p", "q", "x", "y", "z"}},
				or(72, 75): {e: []string{"o", "p", "q", "x", "y", "z"}},
				or(78, 80): {e: []string{"a"}},
			},
		},

		{
			name: "StringLit_Conjunction",
			archive: `-- a.cue --
c: {a: b, "b": x: 3} & {b: x: 3, z: b.x}
b: e: 7
d: c.b.x
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(2, 1, "b")},
				ln(1, 4, "b"): {ln(1, 1, `"b"`), ln(1, 3, "b")},
				ln(1, 3, "x"): {ln(1, 1, "x"), ln(1, 2, "x")},
				ln(3, 1, "c"): {ln(1, 1, "c")},
				ln(3, 1, "b"): {ln(1, 1, `"b"`), ln(1, 3, "b")},
				ln(3, 1, "x"): {ln(1, 1, "x"), ln(1, 2, "x")},

				ln(1, 1, "a"):   {self},
				ln(1, 1, "c"):   {self},
				ln(1, 1, "x"):   {self, ln(1, 2, "x")},
				ln(1, 1, "z"):   {self},
				ln(1, 1, `"b"`): {self, ln(1, 3, "b")},
				ln(1, 2, "x"):   {self, ln(1, 1, "x")},
				ln(1, 3, "b"):   {self, ln(1, 1, `"b"`)},

				ln(2, 1, "b"): {self},
				ln(2, 1, "e"): {self},
				ln(3, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b", "c", "d"}},
				or(2, 4):   {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(4, 6):   {f: []string{"a", "b", "z"}},
				or(6, 9):   {f: []string{"e"}, e: []string{"a", "b", "c", "d"}},
				or1(9):     {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or1(10):    {f: []string{"a", "b", "z"}},
				or(11, 14): {e: []string{"a", "b", "z"}},
				or1(14):    {f: []string{"x"}, e: []string{"a", "b", "c", "d"}},
				or(15, 17): {f: []string{"x"}},
				or1(17):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(19):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(23):    {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(24, 26): {f: []string{"a", "b", "z"}},
				or1(26):    {f: []string{"x"}, e: []string{"b", "c", "d", "z"}},
				or(27, 29): {f: []string{"x"}},
				or1(29):    {e: []string{"b", "c", "d", "x", "z"}},
				or1(31):    {e: []string{"b", "c", "d", "x", "z"}},
				or1(32):    {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(33, 35): {f: []string{"a", "b", "z"}},
				or(35, 38): {e: []string{"b", "c", "d", "z"}},
				or(38, 40): {e: []string{"x"}},
				or(41, 43): {f: []string{"b", "c", "d"}},
				or1(43):    {f: []string{"e"}, e: []string{"b", "c", "d"}},
				or(44, 46): {f: []string{"e"}},
				or1(46):    {e: []string{"b", "c", "d", "e"}},
				or1(48):    {e: []string{"b", "c", "d", "e"}},
				or(49, 51): {f: []string{"b", "c", "d"}},
				or(51, 54): {e: []string{"b", "c", "d"}},
				or(54, 56): {e: []string{"a", "b", "z"}},
				or(56, 58): {e: []string{"x"}},
			},
		},

		{
			name: "StringLit_Nested",
			archive: `-- a.cue --
b: {
  a: 7
  "b": {
    c: b.a
    a: 12
  }
}`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "b"): {ln(1, 1, "b")},
				ln(4, 1, "a"): {ln(2, 1, "a")},

				ln(1, 1, "b"):   {self},
				ln(2, 1, "a"):   {self},
				ln(3, 1, `"b"`): {self},
				ln(4, 1, "c"):   {self},
				ln(5, 1, "a"):   {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b"}},
				or(2, 7):   {f: []string{"a", "b"}, e: []string{"b"}},
				or(7, 9):   {f: []string{"a", "b"}},
				or1(9):     {e: []string{"a", "b"}},
				or1(11):    {e: []string{"a", "b"}},
				or(12, 14): {f: []string{"a", "b"}, e: []string{"b"}},
				or1(14):    {f: []string{"a", "b"}},
				or(15, 18): {e: []string{"a", "b"}},
				or(18, 25): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(25, 27): {f: []string{"a", "c"}},
				or(27, 30): {e: []string{"a", "b", "c"}},
				or(30, 32): {e: []string{"a", "b"}},
				or(32, 36): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(36, 38): {f: []string{"a", "c"}},
				or1(38):    {e: []string{"a", "b", "c"}},
				or1(41):    {e: []string{"a", "b", "c"}},
				or(42, 45): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or1(46):    {f: []string{"a", "b"}, e: []string{"b"}},
			},
		},

		{
			name: "StringLit_Nested_Promotion",
			archive: `-- a.cue --
b: {
  a: 7
  "b": {
    c: b.a
    a: 12
  }
  b: _
}`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "b"): {ln(3, 1, `"b"`), ln(7, 1, "b")},
				ln(4, 1, "a"): {ln(5, 1, "a")},

				ln(1, 1, "b"):   {self},
				ln(2, 1, "a"):   {self},
				ln(3, 1, `"b"`): {self, ln(7, 1, "b")},
				ln(4, 1, "c"):   {self},
				ln(5, 1, "a"):   {self},
				ln(7, 1, "b"):   {self, ln(3, 1, `"b"`)},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b"}},
				or(2, 7):   {f: []string{"a", "b"}, e: []string{"b"}},
				or(7, 9):   {f: []string{"a", "b"}},
				or1(9):     {e: []string{"a", "b"}},
				or1(11):    {e: []string{"a", "b"}},
				or(12, 14): {f: []string{"a", "b"}, e: []string{"b"}},
				or1(14):    {f: []string{"a", "b"}},
				or(15, 18): {e: []string{"a", "b"}},
				or(18, 25): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(25, 27): {f: []string{"a", "c"}},
				or(27, 30): {e: []string{"a", "b", "c"}},
				or(30, 32): {e: []string{"a", "c"}},
				or(32, 36): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(36, 38): {f: []string{"a", "c"}},
				or1(38):    {e: []string{"a", "b", "c"}},
				or1(41):    {e: []string{"a", "b", "c"}},
				or(42, 45): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(46, 48): {f: []string{"a", "b"}, e: []string{"b"}},
				or(48, 50): {f: []string{"a", "b"}},
				or(50, 53): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or1(53):    {f: []string{"a", "b"}, e: []string{"b"}},
			},
		},

		{
			name: "StringLit_Nested_RedHerring",
			archive: `-- a.cue --
b: {
  a: 7
  "b": {
    c: b.a
    a: 12
  }
}
b: b: _`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "b"): {ln(1, 1, "b"), ln(8, 1, "b")},
				ln(4, 1, "a"): {ln(2, 1, "a")},

				ln(1, 1, "b"):   {self, ln(8, 1, "b")},
				ln(2, 1, "a"):   {self},
				ln(3, 1, `"b"`): {self, ln(8, 2, "b")},
				ln(4, 1, "c"):   {self},
				ln(5, 1, "a"):   {self},

				ln(8, 1, "b"): {self, ln(1, 1, "b")},
				ln(8, 2, "b"): {self, ln(3, 1, `"b"`)},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b"}},
				or(2, 7):   {f: []string{"a", "b"}, e: []string{"b"}},
				or(7, 9):   {f: []string{"a", "b"}},
				or1(9):     {e: []string{"a", "b"}},
				or1(11):    {e: []string{"a", "b"}},
				or(12, 14): {f: []string{"a", "b"}, e: []string{"b"}},
				or1(14):    {f: []string{"a", "b"}},
				or(15, 18): {e: []string{"a", "b"}},
				or(18, 25): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(25, 27): {f: []string{"a", "c"}},
				or(27, 30): {e: []string{"a", "b", "c"}},
				or(30, 32): {e: []string{"a", "b"}},
				or(32, 36): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or(36, 38): {f: []string{"a", "c"}},
				or1(38):    {e: []string{"a", "b", "c"}},
				or1(41):    {e: []string{"a", "b", "c"}},
				or(42, 45): {f: []string{"a", "c"}, e: []string{"a", "b"}},
				or1(46):    {f: []string{"a", "b"}, e: []string{"b"}},
				or(48, 50): {f: []string{"b"}},
				or1(50):    {f: []string{"a", "b"}, e: []string{"b"}},
				or(51, 53): {f: []string{"a", "b"}},
				or(53, 56): {f: []string{"a", "c"}, e: []string{"b"}},
			},
		},

		{
			name: "Inline_Struct_Selector",
			archive: `-- a.cue --
a: {in: {x: 5}, out: in}.out.x`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "in"):  {ln(1, 1, "in")},
				ln(1, 2, "out"): {ln(1, 1, "out")},
				ln(1, 2, "x"):   {ln(1, 1, "x")},

				ln(1, 1, "a"):   {self},
				ln(1, 1, "in"):  {self},
				ln(1, 1, "x"):   {self},
				ln(1, 1, "out"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {e: []string{"a"}},
				or1(3):     {f: []string{"in", "out"}, e: []string{"a"}},
				or(4, 7):   {f: []string{"in", "out"}},
				or(7, 9):   {f: []string{"x"}, e: []string{"a", "in", "out"}},
				or(9, 11):  {f: []string{"x"}},
				or1(11):    {e: []string{"a", "in", "out", "x"}},
				or1(13):    {e: []string{"a", "in", "out", "x"}},
				or1(15):    {f: []string{"in", "out"}, e: []string{"a"}},
				or(16, 20): {f: []string{"in", "out"}},
				or(20, 24): {f: []string{"x"}, e: []string{"a", "in", "out"}},
				or(25, 29): {e: []string{"in", "out"}},
				or(29, 31): {e: []string{"x"}},
			},
		},

		{
			name: "Inline_Struct_Selector_Nested",
			archive: `-- a.cue --
a: b: {
    c: d: {
        g: h: m.n
        i: g
        j: i
    }.j
    e: c
    f: e
}.f
k: l: a.b.d.h
m: n: o: 33`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "m"): {ln(11, 1, "m")},
				ln(3, 1, "n"): {ln(11, 1, "n")},

				ln(4, 1, "g"): {ln(3, 1, "g")},
				ln(5, 1, "i"): {ln(4, 1, "i")},
				ln(6, 1, "j"): {ln(5, 1, "j")},
				ln(7, 1, "c"): {ln(2, 1, "c")},
				ln(8, 1, "e"): {ln(7, 1, "e")},
				ln(9, 1, "f"): {ln(8, 1, "f")},

				ln(10, 1, "a"): {ln(1, 1, "a")},
				ln(10, 1, "b"): {ln(1, 1, "b")},
				ln(10, 1, "d"): {ln(2, 1, "d")},
				ln(10, 1, "h"): {ln(3, 1, "h")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "c"): {self},
				ln(2, 1, "d"): {self},

				ln(3, 1, "g"): {self},
				ln(3, 1, "h"): {self},

				ln(4, 1, "i"): {self},
				ln(5, 1, "j"): {self},

				ln(7, 1, "e"): {self},
				ln(8, 1, "f"): {self},

				ln(10, 1, "k"): {self},
				ln(10, 1, "l"): {self},

				ln(11, 1, "m"): {self},
				ln(11, 1, "n"): {self},
				ln(11, 1, "o"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):     {f: []string{"a", "k", "m"}},
				or1(2):       {f: []string{"b"}, e: []string{"a", "k", "m"}},
				or(3, 5):     {f: []string{"b"}},
				or1(5):       {f: []string{"d"}, e: []string{"a", "b", "k", "m"}},
				or(6, 12):    {f: []string{"c", "e", "f"}, e: []string{"a", "b", "k", "m"}},
				or(12, 14):   {f: []string{"c", "e", "f"}},
				or1(14):      {f: []string{"d"}, e: []string{"a", "b", "c", "e", "f", "k", "m"}},
				or(15, 17):   {f: []string{"d"}},
				or1(17):      {f: []string{"h"}, e: []string{"a", "b", "c", "d", "e", "f", "k", "m"}},
				or(18, 28):   {f: []string{"g", "i", "j"}, e: []string{"a", "b", "c", "d", "e", "f", "k", "m"}},
				or(28, 30):   {f: []string{"g", "i", "j"}},
				or1(30):      {f: []string{"h"}, e: []string{"a", "b", "c", "d", "e", "f", "g", "i", "j", "k", "m"}},
				or(31, 33):   {f: []string{"h"}},
				or1(33):      {f: []string{"o"}, e: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "m"}},
				or(34, 36):   {e: []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "m"}},
				or(36, 38):   {e: []string{"n"}},
				or(38, 46):   {f: []string{"g", "i", "j"}, e: []string{"a", "b", "c", "d", "e", "f", "k", "m"}},
				or(46, 48):   {f: []string{"g", "i", "j"}},
				or(48, 51):   {f: []string{"h"}, e: []string{"a", "b", "c", "d", "e", "f", "g", "i", "j", "k", "m"}},
				or(51, 59):   {f: []string{"g", "i", "j"}, e: []string{"a", "b", "c", "d", "e", "f", "k", "m"}},
				or(59, 61):   {f: []string{"g", "i", "j"}},
				or(61, 64):   {f: []string{"h"}, e: []string{"a", "b", "c", "d", "e", "f", "g", "i", "j", "k", "m"}},
				or(64, 69):   {f: []string{"g", "i", "j"}, e: []string{"a", "b", "c", "d", "e", "f", "k", "m"}},
				or(70, 72):   {e: []string{"g", "i", "j"}},
				or(72, 76):   {f: []string{"c", "e", "f"}, e: []string{"a", "b", "k", "m"}},
				or(76, 78):   {f: []string{"c", "e", "f"}},
				or(78, 81):   {f: []string{"d"}, e: []string{"a", "b", "c", "e", "f", "k", "m"}},
				or(81, 85):   {f: []string{"c", "e", "f"}, e: []string{"a", "b", "k", "m"}},
				or(85, 87):   {f: []string{"c", "e", "f"}},
				or(87, 90):   {f: []string{"d"}, e: []string{"a", "b", "c", "e", "f", "k", "m"}},
				or1(90):      {f: []string{"c", "e", "f"}, e: []string{"a", "b", "k", "m"}},
				or(92, 94):   {e: []string{"c", "e", "f"}},
				or(94, 96):   {f: []string{"a", "k", "m"}},
				or1(96):      {f: []string{"l"}, e: []string{"a", "k", "m"}},
				or(97, 99):   {f: []string{"l"}},
				or1(99):      {f: []string{"o"}, e: []string{"a", "k", "l", "m"}},
				or(100, 102): {e: []string{"a", "k", "l", "m"}},
				or(102, 104): {e: []string{"b"}},
				or(104, 106): {e: []string{"d"}},
				or(106, 108): {e: []string{"h"}},
				or(108, 110): {f: []string{"a", "k", "m"}},
				or1(110):     {f: []string{"n"}, e: []string{"a", "k", "m"}},
				or(111, 113): {f: []string{"n"}},
				or1(113):     {f: []string{"o"}, e: []string{"a", "k", "m", "n"}},
				or(114, 116): {f: []string{"o"}},
				or1(116):     {e: []string{"a", "k", "m", "n", "o"}},
				or1(119):     {e: []string{"a", "k", "m", "n", "o"}},
			},
		},

		{
			name: "Inline_List_Index_LiteralConst",
			archive: `-- a.cue --
a: [7, {b: 3}, true][1].b`,
			// If the index is a literal const we do resolve it.
			expectDefinitions: map[position][]position{
				ln(1, 1, "1]"): {ln(1, 1, "{")},
				ln(1, 2, "b"):  {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or(2, 4):   {e: []string{"a"}},
				or(5, 7):   {e: []string{"a"}},
				or1(7):     {f: []string{"b"}, e: []string{"a"}},
				or(8, 10):  {f: []string{"b"}},
				or1(10):    {e: []string{"a", "b"}},
				or1(12):    {e: []string{"a", "b"}},
				or1(14):    {e: []string{"a"}},
				or(19, 21): {e: []string{"a"}},
				or(24, 26): {e: []string{"b"}},
			},
		},

		{
			name: "Inline_List_Index_Dynamic",
			archive: `-- a.cue --
a: [7, {b: 3}, true][n].b
n: 1
`,
			// Even the slightest indirection defeats indexing
			expectDefinitions: map[position][]position{
				ln(1, 1, "["): {},
				ln(1, 1, "n"): {ln(2, 1, "n")},
				ln(1, 1, "]"): {},
				ln(1, 2, "b"): {},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "n"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "n"}},
				or(2, 4):   {e: []string{"a", "n"}},
				or(5, 7):   {e: []string{"a", "n"}},
				or1(7):     {f: []string{"b"}, e: []string{"a", "n"}},
				or(8, 10):  {f: []string{"b"}},
				or1(10):    {e: []string{"a", "b", "n"}},
				or1(12):    {e: []string{"a", "b", "n"}},
				or1(14):    {e: []string{"a", "n"}},
				or(19, 26): {e: []string{"a", "n"}},
				or(26, 28): {f: []string{"a", "n"}},
				or1(28):    {e: []string{"a", "n"}},
				or1(30):    {e: []string{"a", "n"}},
			},
		},

		{
			name: "StringLit_Struct_Index_LiteralConst",
			archive: `-- a.cue --
x: "a b": z: 5
y: x["a b"].z`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"):      {ln(1, 1, "x")},
				ln(2, 1, `"a b"]`): {ln(1, 1, `"a b"`)},
				ln(2, 1, "z"):      {ln(1, 1, "z")},

				ln(1, 1, "x"):     {self},
				ln(1, 1, `"a b"`): {self},
				ln(1, 1, "z"):     {self},

				ln(2, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or1(2):     {f: []string{"a b"}, e: []string{"x", "y"}},
				or1(3):     {f: []string{"a b"}},
				or(4, 9):   {e: []string{"a b"}},
				or1(9):     {f: []string{"z"}, e: []string{"a b", "x", "y"}},
				or(10, 12): {f: []string{"z"}},
				or1(12):    {e: []string{"a b", "x", "y", "z"}},
				or1(14):    {e: []string{"a b", "x", "y", "z"}},
				or(15, 17): {f: []string{"x", "y"}},
				or(17, 20): {e: []string{"x", "y"}},
				or(20, 27): {e: []string{"a b"}},
				or(27, 29): {e: []string{"z"}},
			},
		},

		{
			name: "Inline_Disjunction_Internal",
			archive: `-- a.cue --
a: ({b: c, c: 3} | {c: 4}).c`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "c"): {ln(1, 2, "c"), ln(1, 3, "c")},
				ln(1, 4, "c"): {ln(1, 2, "c"), ln(1, 3, "c")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 2, "c"): {self, ln(1, 3, "c")},
				ln(1, 3, "c"): {self, ln(1, 2, "c")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {e: []string{"a"}},
				or(3, 5):   {f: []string{"b", "c"}, e: []string{"a"}},
				or(5, 7):   {f: []string{"b", "c"}},
				or(7, 10):  {e: []string{"a", "b", "c"}},
				or1(10):    {f: []string{"b", "c"}, e: []string{"a"}},
				or(11, 13): {f: []string{"b", "c"}},
				or1(13):    {e: []string{"a", "b", "c"}},
				or1(15):    {e: []string{"a", "b", "c"}},
				or1(19):    {f: []string{"b", "c"}, e: []string{"a"}},
				or(20, 22): {f: []string{"b", "c"}},
				or1(22):    {e: []string{"a", "c"}},
				or1(24):    {e: []string{"a", "c"}},
				or1(26):    {e: []string{"a"}},
				or(27, 29): {e: []string{"b", "c"}},
			},
		},

		{
			name: "Cycle_Simple2",
			archive: `-- a.cue --
a: b
b: a`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(2, 1, "b")},
				ln(2, 1, "a"): {ln(1, 1, "a")},

				ln(1, 1, "a"): {self},
				ln(2, 1, "b"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):  {f: []string{"a", "b"}},
				or(2, 5):  {e: []string{"a", "b"}},
				or(5, 7):  {f: []string{"a", "b"}},
				or(7, 10): {e: []string{"a", "b"}},
			},
		},

		{
			name: "Cycle_Simple3",
			archive: `-- a.cue --
a: b
b: c
c: a`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(2, 1, "b")},
				ln(2, 1, "c"): {ln(3, 1, "c")},
				ln(3, 1, "a"): {ln(1, 1, "a")},

				ln(1, 1, "a"): {self},
				ln(2, 1, "b"): {self},
				ln(3, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "b", "c"}},
				or(2, 5):   {e: []string{"a", "b", "c"}},
				or(5, 7):   {f: []string{"a", "b", "c"}},
				or(7, 10):  {e: []string{"a", "b", "c"}},
				or(10, 12): {f: []string{"a", "b", "c"}},
				or(12, 15): {e: []string{"a", "b", "c"}},
			},
		},

		// These "structural" cycles are errors in the evaluator. But
		// there's no reason we can't resolve them.
		{
			name: "Cycle_Structural_Simple",
			archive: `-- a.cue --
a: b: c: a`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "a"): {ln(1, 1, "a")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):  {f: []string{"a"}},
				or1(2):    {f: []string{"b"}, e: []string{"a"}},
				or(3, 5):  {f: []string{"b"}},
				or1(5):    {f: []string{"c"}, e: []string{"a", "b"}},
				or(6, 8):  {f: []string{"c"}},
				or(8, 11): {f: []string{"b"}, e: []string{"a", "b", "c"}},
			},
		},

		{
			name: "Structural_Simple_Selector",
			archive: `-- a.cue --
a: b: c: a.b`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "a"): {ln(1, 1, "a")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {f: []string{"b"}, e: []string{"a"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {f: []string{"c"}, e: []string{"a", "b"}},
				or(6, 8):   {f: []string{"c"}},
				or1(8):     {f: []string{"c"}, e: []string{"a", "b", "c"}},
				or(9, 11):  {e: []string{"a", "b", "c"}},
				or(11, 13): {e: []string{"b"}},
			},
		},

		// A path in one operand of an explicit unification refers to a
		// field declared in a sibling operand. The operands share p's
		// navigable, and the p.x.s operand's frame is evaluated first:
		// resolving its path traverses p's navigable whilst that
		// navigable is mid-evaluation; [navigable.eval] must therefore
		// evaluate the pending {x: s: 3} frame before the path can find
		// x (see navigable.frameEvalCursor).
		{
			name: "Cycle_Sibling_Operand",
			archive: `-- a.cue --
p: p.x.s & {x: s: 3}`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "p"): {ln(1, 1, "p")},
				ln(1, 1, "x"): {ln(1, 2, "x")},
				ln(1, 1, "s"): {ln(1, 2, "s")},

				ln(1, 1, "p"): {self},
				ln(1, 2, "x"): {self},
				ln(1, 2, "s"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"p"}},
				or(2, 4):   {f: []string{"x"}, e: []string{"p"}},
				or1(4):     {e: []string{"p"}},
				or(5, 7):   {e: []string{"x"}},
				or(7, 9):   {e: []string{"s"}},
				or(9, 11):  {e: []string{"p"}},
				or1(11):    {f: []string{"x"}, e: []string{"p"}},
				or(12, 14): {f: []string{"x"}},
				or1(14):    {f: []string{"s"}, e: []string{"p", "x"}},
				or(15, 17): {f: []string{"s"}},
				or1(17):    {e: []string{"p", "s", "x"}},
				or1(19):    {e: []string{"p", "s", "x"}},
			},
		},

		{
			name: "Cycle_Structural_Complex",
			archive: `-- a.cue --
y: [string]: b: y
x: y
x: c: x
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "y"): {ln(1, 1, "y")},
				ln(2, 1, "y"): {ln(1, 1, "y")},
				ln(3, 2, "x"): {ln(2, 1, "x"), ln(3, 1, "x")},

				ln(1, 1, "y"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "x"): {self, ln(3, 1, "x")},

				ln(3, 1, "x"): {self, ln(2, 1, "x")},
				ln(3, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or1(2):     {e: []string{"x", "y"}},
				or(4, 11):  {e: []string{"x", "y"}},
				or1(12):    {f: []string{"b"}, e: []string{"x", "y"}},
				or(13, 15): {f: []string{"b"}},
				or(15, 18): {e: []string{"b", "x", "y"}},
				or(18, 20): {f: []string{"x", "y"}},
				or(20, 23): {f: []string{"c"}, e: []string{"x", "y"}},
				or(23, 25): {f: []string{"x", "y"}},
				or1(25):    {f: []string{"c"}, e: []string{"x", "y"}},
				or(26, 28): {f: []string{"c"}},
				or(28, 31): {f: []string{"c"}, e: []string{"c", "x", "y"}},
			},
		},
	}.run(t)
}

func TestEvalAliases(t *testing.T) {
	testCases{
		{
			name:        "Alias_Plain_Label_Internal",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=a: {b: 3, c: l.b}`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "a")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "l"): {ln(1, 1, "a")},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(0):     {f: []string{"a"}},
				or1(1):     {e: []string{"a", "l"}},
				or(2, 4):   {f: []string{"a"}},
				or(4, 6):   {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(6, 8):   {f: []string{"b", "c"}},
				or1(8):     {e: []string{"a", "b", "c", "l"}},
				or1(10):    {e: []string{"a", "b", "c", "l"}},
				or1(11):    {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(12, 14): {f: []string{"b", "c"}},
				or(14, 17): {e: []string{"a", "b", "c", "l"}},
				or(17, 19): {e: []string{"b", "c"}},
			},
		},

		{
			name:        "Alias_Plain_Label_Internal_Implicit",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=a: b: 3
a: c: l.b`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {ln(1, 1, "a"), ln(2, 1, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b")},

				ln(1, 1, "l"): {ln(1, 1, "a"), ln(2, 1, "a")},
				ln(1, 1, "a"): {self, ln(2, 1, "a")},
				ln(1, 1, "b"): {self},

				ln(2, 1, "a"): {self, ln(1, 1, "a")},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(0):     {f: []string{"a"}},
				or1(1):     {e: []string{"a", "l"}},
				or(2, 4):   {f: []string{"a"}},
				or1(4):     {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(5, 7):   {f: []string{"b", "c"}},
				or1(7):     {e: []string{"a", "b", "l"}},
				or1(9):     {e: []string{"a", "b", "l"}},
				or(10, 12): {f: []string{"a"}},
				or1(12):    {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(13, 15): {f: []string{"b", "c"}},
				or(15, 18): {e: []string{"a", "c", "l"}},
				or(18, 20): {e: []string{"b", "c"}},
			},
		},

		{
			name:        "Alias_Plain_Label_Internal_Implicit_Reversed",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: b: 3
l=a: c: l.b`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "l"): {ln(1, 1, "a"), ln(2, 1, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self, ln(2, 1, "a")},
				ln(1, 1, "b"): {self},

				ln(2, 1, "l"): {ln(2, 1, "a"), ln(1, 1, "a")},
				ln(2, 1, "a"): {self, ln(1, 1, "a")},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(3, 5):   {f: []string{"b", "c"}},
				or1(5):     {e: []string{"a", "b", "l"}},
				or1(7):     {e: []string{"a", "b", "l"}},
				or1(8):     {f: []string{"a"}},
				or1(9):     {e: []string{"a", "l"}},
				or(10, 12): {f: []string{"a"}},
				or1(12):    {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(13, 15): {f: []string{"b", "c"}},
				or(15, 18): {e: []string{"a", "c", "l"}},
				or(18, 20): {e: []string{"b", "c"}},
			},
		},

		{
			name:        "Alias_Plain_Label_External",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=a: b: 3
c: l.b`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {ln(1, 1, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b")},

				ln(1, 1, "l"): {ln(1, 1, "a")},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(0):     {f: []string{"a", "c"}},
				or1(1):     {e: []string{"a", "c", "l"}},
				or(2, 4):   {f: []string{"a", "c"}},
				or1(4):     {f: []string{"b"}, e: []string{"a", "c", "l"}},
				or(5, 7):   {f: []string{"b"}},
				or1(7):     {e: []string{"a", "b", "c", "l"}},
				or1(9):     {e: []string{"a", "b", "c", "l"}},
				or(10, 12): {f: []string{"a", "c"}},
				or(12, 15): {e: []string{"a", "c", "l"}},
				or(15, 17): {e: []string{"b"}},
			},
		},

		{
			name:        "Alias_Plain_Label_Scoping",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: {
	l=b: {c: l.d, d: 3}
	e: l.d
}
a: f: l.d
h: a.l
`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "l"): {ln(2, 1, "b")},
				ln(2, 1, "d"): {ln(2, 2, "d")},
				ln(3, 1, "l"): {ln(2, 1, "b")},
				ln(3, 1, "d"): {ln(2, 2, "d")},
				ln(5, 1, "l"): {},
				ln(5, 1, "d"): {},
				ln(6, 1, "a"): {ln(1, 1, "a"), ln(5, 1, "a")},
				ln(6, 1, "l"): {},
				ln(1, 1, "a"): {self, ln(5, 1, "a")},

				ln(2, 1, "l"): {ln(2, 1, "b")},
				ln(2, 1, "b"): {self},
				ln(2, 1, "c"): {self},
				ln(2, 2, "d"): {self},

				ln(3, 1, "e"): {self},

				ln(5, 1, "a"): {self, ln(1, 1, "a")},
				ln(5, 1, "f"): {self},

				ln(6, 1, "h"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "h"}},
				or(2, 6):   {f: []string{"b", "e", "f"}, e: []string{"a", "h"}},
				or1(6):     {f: []string{"b", "e", "f"}},
				or1(7):     {e: []string{"b", "e", "f"}},
				or(8, 10):  {f: []string{"b", "e", "f"}},
				or(10, 12): {f: []string{"c", "d"}, e: []string{"a", "b", "e", "h", "l"}},
				or(12, 14): {f: []string{"c", "d"}},
				or(14, 17): {e: []string{"a", "b", "c", "d", "e", "h", "l"}},
				or(17, 19): {e: []string{"c", "d"}},
				or1(19):    {f: []string{"c", "d"}, e: []string{"a", "b", "e", "h", "l"}},
				or(20, 22): {f: []string{"c", "d"}},
				or1(22):    {e: []string{"a", "b", "c", "d", "e", "h", "l"}},
				or1(24):    {e: []string{"a", "b", "c", "d", "e", "h", "l"}},
				or1(26):    {f: []string{"b", "e", "f"}, e: []string{"a", "h"}},
				or(27, 29): {f: []string{"b", "e", "f"}},
				or(29, 32): {e: []string{"a", "b", "e", "h", "l"}},
				or(32, 34): {e: []string{"c", "d"}},
				or1(34):    {f: []string{"b", "e", "f"}, e: []string{"a", "h"}},
				or(36, 38): {f: []string{"a", "h"}},
				or1(38):    {f: []string{"b", "e", "f"}, e: []string{"a", "h"}},
				or(39, 41): {f: []string{"b", "e", "f"}},
				or(41, 44): {e: []string{"a", "f", "h"}},
				or(46, 48): {f: []string{"a", "h"}},
				or(48, 51): {e: []string{"a", "h"}},
				or(51, 53): {e: []string{"b", "e", "f"}},
			},
		},

		{
			name:        "Alias_Dynamic_Label_Internal",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=(a): {b: 3, c: l.b}`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "l")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(1):     {e: []string{"l"}},
				or(3, 5):   {e: []string{"l"}},
				or(6, 8):   {f: []string{"b", "c"}, e: []string{"l"}},
				or(8, 10):  {f: []string{"b", "c"}},
				or1(10):    {e: []string{"b", "c", "l"}},
				or1(12):    {e: []string{"b", "c", "l"}},
				or1(13):    {f: []string{"b", "c"}, e: []string{"l"}},
				or(14, 16): {f: []string{"b", "c"}},
				or(16, 19): {e: []string{"b", "c", "l"}},
				or(19, 21): {e: []string{"b", "c"}},
			},
		},

		{
			name:        "Alias_Dynamic_Label_Internal_Implicit",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=(a): b: 3
(a): c: l.b`,
			// We do not attempt to compute equivalence of
			// expressions. Therefore we don't consider the two `(a)`
			// keys to be the same.
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {ln(1, 1, "l")},
				ln(2, 1, "b"): {ln(1, 1, "b")},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(1):     {e: []string{"l"}},
				or(3, 5):   {e: []string{"l"}},
				or1(6):     {f: []string{"b"}, e: []string{"l"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"b", "l"}},
				or1(11):    {e: []string{"b", "l"}},
				or(13, 15): {e: []string{"l"}},
				or1(16):    {f: []string{"c"}, e: []string{"l"}},
				or(17, 19): {f: []string{"c"}},
				or(19, 22): {e: []string{"c", "l"}},
				or(22, 24): {e: []string{"b"}},
			},
		},

		{
			name:        "Alias_Dynamic_Label_Internal_Implicit_Reversed",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
(a): b: 3
l=(a): c: l.b`,
			// Because we don't compute equivalence of expressions, we do
			// not link the two `(a)` keys, and so we cannot resolve the
			// b in l.b.
			expectDefinitions: map[position][]position{
				ln(2, 2, "l"): {ln(2, 1, "l")},
				ln(2, 1, "b"): {},

				ln(1, 1, "b"): {self},
				ln(2, 1, "l"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(1, 3):   {e: []string{"l"}},
				or1(4):     {f: []string{"b"}, e: []string{"l"}},
				or(5, 7):   {f: []string{"b"}},
				or1(7):     {e: []string{"b", "l"}},
				or1(9):     {e: []string{"b", "l"}},
				or1(11):    {e: []string{"l"}},
				or(13, 15): {e: []string{"l"}},
				or1(16):    {f: []string{"c"}, e: []string{"l"}},
				or(17, 19): {f: []string{"c"}},
				or(19, 22): {e: []string{"c", "l"}},
				or(22, 24): {e: []string{"c"}},
			},
		},

		{
			name:        "Alias_Dynamic_Label_External",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=(a): b: 3
c: l.b`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {ln(1, 1, ("l"))},
				ln(2, 1, "b"): {ln(1, 1, ("b"))},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(0):     {f: []string{"c"}},
				or1(1):     {e: []string{"c", "l"}},
				or(3, 5):   {e: []string{"c", "l"}},
				or1(6):     {f: []string{"b"}, e: []string{"c", "l"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"b", "c", "l"}},
				or1(11):    {e: []string{"b", "c", "l"}},
				or(12, 14): {f: []string{"c"}},
				or(14, 17): {e: []string{"c", "l"}},
				or(17, 19): {e: []string{"b"}},
			},
		},

		{
			name:        "Alias_Pattern_Label_Internal",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=[a]: {b: 3, c: l.b}`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "l")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(1):     {e: []string{"l"}},
				or(3, 5):   {e: []string{"l"}},
				or(6, 8):   {f: []string{"b", "c"}, e: []string{"l"}},
				or(8, 10):  {f: []string{"b", "c"}},
				or1(10):    {e: []string{"b", "c", "l"}},
				or1(12):    {e: []string{"b", "c", "l"}},
				or1(13):    {f: []string{"b", "c"}, e: []string{"l"}},
				or(14, 16): {f: []string{"b", "c"}},
				or(16, 19): {e: []string{"b", "c", "l"}},
				or(19, 21): {e: []string{"b", "c"}},
			},
		},

		{
			name:        "Alias_Pattern_Label_Internal_Implicit",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=[a]: b: 3
[a]: c: l.b`,
			// We do not attempt to compute equivalence of
			// patterns. Therefore we don't consider the two `[a]`
			// patterns to be the same. Because this style of alias is
			// only visible within the key's value, no part of l.b can be
			// resolved.
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {},
				ln(2, 1, "b"): {},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(1):     {e: []string{"l"}},
				or(3, 5):   {e: []string{"l"}},
				or1(6):     {f: []string{"b"}, e: []string{"l"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"b", "l"}},
				or1(11):    {e: []string{"b", "l"}},
				or(16, 19): {f: []string{"c"}},
				or(19, 22): {e: []string{"c"}},
			},
		},

		{
			name:        "Alias_Pattern_Label_Internal_Implicit_Reversed",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
[a]: b: 3
l=[a]: c: l.b`,
			// Again, the two [a] patterns are not merged. The l of l.b
			// can be resolved, but not the b.
			expectDefinitions: map[position][]position{
				ln(2, 2, "l"): {ln(2, 1, "l")},
				ln(2, 1, "b"): {},

				ln(2, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(4, 7):   {f: []string{"b"}},
				or1(7):     {e: []string{"b"}},
				or1(9):     {e: []string{"b"}},
				or1(11):    {e: []string{"l"}},
				or(13, 15): {e: []string{"l"}},
				or1(16):    {f: []string{"c"}, e: []string{"l"}},
				or(17, 19): {f: []string{"c"}},
				or(19, 22): {e: []string{"c", "l"}},
				or(22, 24): {e: []string{"c"}},
			},
		},

		{
			name:        "Alias_Pattern_Label_External",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
l=[a]: b: 3
c: l.b`,
			// This type of alias is only visible within the key's
			// value. So the use of l.b in c does not resolve.
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {},
				ln(2, 1, "b"): {},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(0):     {f: []string{"c"}},
				or1(1):     {e: []string{"c", "l"}},
				or(3, 5):   {e: []string{"c", "l"}},
				or1(6):     {f: []string{"b"}, e: []string{"c", "l"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"b", "c", "l"}},
				or1(11):    {e: []string{"b", "c", "l"}},
				or(12, 14): {f: []string{"c"}},
				or(14, 17): {e: []string{"c"}},
			},
		},

		{
			name:        "Alias_Pattern_Expr_Internal",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
[l=a]: {b: 3, c: l, d: l.b}`,
			// This type of alias binds l to the key. So c: l will work,
			// but for the b in d: l.b there is no resolution.
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "l")},
				ln(1, 3, "l"): {ln(1, 1, "l")},
				ln(1, 2, "b"): {},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
				ln(1, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(3, 5):   {e: []string{"l"}},
				or(6, 8):   {f: []string{"b", "c", "d"}, e: []string{"l"}},
				or(8, 10):  {f: []string{"b", "c", "d"}},
				or1(10):    {e: []string{"b", "c", "d", "l"}},
				or1(12):    {e: []string{"b", "c", "d", "l"}},
				or1(13):    {f: []string{"b", "c", "d"}, e: []string{"l"}},
				or(14, 16): {f: []string{"b", "c", "d"}},
				or(16, 19): {e: []string{"b", "c", "d", "l"}},
				or1(19):    {f: []string{"b", "c", "d"}, e: []string{"l"}},
				or(20, 22): {f: []string{"b", "c", "d"}},
				or(22, 25): {e: []string{"b", "c", "d", "l"}},
			},
		},

		{
			name:        "Alias_Pattern_Expr_Internal_Implicit",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
[l=a]: b: 3
[a]: c: l`,
			// We do not attempt to compute equivalence of
			// patterns. Therefore we don't consider the two `[a]`
			// patterns to be the same. Because this style of alias is
			// only visible within the key's value, no part of l.b can be
			// resolved.
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(3, 5):   {e: []string{"l"}},
				or1(6):     {f: []string{"b"}, e: []string{"l"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"b", "l"}},
				or1(11):    {e: []string{"b", "l"}},
				or(16, 19): {f: []string{"c"}},
				or(19, 22): {e: []string{"c"}},
			},
		},

		{
			name:        "Alias_Pattern_Expr_External",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
[l=a]: b: 3
c: l`,
			// This type of alias is only visible within the key's
			// value. So the use of l.b in c does not resolve.
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {},

				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 3):   {f: []string{"c"}},
				or(3, 5):   {e: []string{"c", "l"}},
				or1(6):     {f: []string{"b"}, e: []string{"c", "l"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"b", "c", "l"}},
				or1(11):    {e: []string{"b", "c", "l"}},
				or(12, 14): {f: []string{"c"}},
				or(14, 17): {e: []string{"c"}},
			},
		},

		{
			name:        "Alias_Pattern_Key_Value",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
v=[k=string]: {a: _, b: v.a, c: k.a}
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "v"): {ln(1, 1, "v")},
				ln(1, 2, "a"): {ln(1, 1, "a")},
				ln(1, 2, "k"): {ln(1, 1, "k")},
				ln(1, 3, "a"): {}, // Explicitly assert the k.a doesn't resolve to anything

				ln(1, 1, "v"): {self},
				ln(1, 1, "k"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or1(1):     {e: []string{"k", "v"}},
				or(5, 12):  {e: []string{"k", "v"}},
				or(13, 15): {f: []string{"a", "b", "c"}, e: []string{"k", "v"}},
				or(15, 17): {f: []string{"a", "b", "c"}},
				or(17, 20): {e: []string{"a", "b", "c", "k", "v"}},
				or1(20):    {f: []string{"a", "b", "c"}, e: []string{"k", "v"}},
				or(21, 23): {f: []string{"a", "b", "c"}},
				or(23, 26): {e: []string{"a", "b", "c", "k", "v"}},
				or(26, 28): {e: []string{"a", "b", "c"}},
				or1(28):    {f: []string{"a", "b", "c"}, e: []string{"k", "v"}},
				or(29, 31): {f: []string{"a", "b", "c"}},
				or(31, 34): {e: []string{"a", "b", "c", "k", "v"}},
			},
		},

		{
			name: "Pattern_Plain",
			archive: `-- a.cue --
foo: 3
[string]: bar: foo
`,
			// The pattern contributes no fields (we never match names
			// against patterns), but its value is traversable: the use
			// of foo within it resolves as usual.
			expectDefinitions: map[position][]position{
				ln(2, 1, "foo"): {ln(1, 1, "foo")},

				ln(1, 1, "foo"): {self},
				ln(2, 1, "bar"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 4):   {f: []string{"foo"}},
				or1(4):     {e: []string{"foo"}},
				or1(6):     {e: []string{"foo"}},
				or1(7):     {f: []string{"foo"}},
				or(8, 15):  {e: []string{"foo"}},
				or1(16):    {f: []string{"bar"}, e: []string{"foo"}},
				or(17, 21): {f: []string{"bar"}},
				or(21, 26): {e: []string{"bar", "foo"}},
			},
		},

		{
			name:       "Pattern_EmptyLabel",
			parseError: `square bracket must have exactly one element`,
			archive: `-- a.cue --
foo: 3
[]: bar: foo
`,
			// A pattern constraint whose label has no element is invalid
			// CUE, but is an everyday state mid-edit: the parser reports
			// an error and produces a partial AST containing a
			// zero-element ListLit label.
			expectDefinitions: map[position][]position{
				ln(2, 1, "foo"): {ln(1, 1, "foo")},

				ln(1, 1, "foo"): {self},
				ln(2, 1, "bar"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 4):   {f: []string{"foo"}},
				or1(4):     {e: []string{"foo"}},
				or1(6):     {e: []string{"foo"}},
				or1(7):     {f: []string{"foo"}},
				or1(10):    {f: []string{"bar"}, e: []string{"foo"}},
				or(11, 15): {f: []string{"bar"}},
				or(15, 20): {e: []string{"bar", "foo"}},
			},
		},

		{
			name: "Dynamic_Plain",
			archive: `-- a.cue --
foo: "x"
(foo): bar: foo
"a\(foo)b": baz: foo
`,
			// The dynamic fields contribute no fields (we never compute
			// their names), but both their name expressions and their
			// values are traversable: every use of foo resolves as
			// usual.
			expectDefinitions: map[position][]position{
				ln(2, 1, "foo"): {ln(1, 1, "foo")},
				ln(2, 2, "foo"): {ln(1, 1, "foo")},
				ln(3, 1, "foo"): {ln(1, 1, "foo")},
				ln(3, 2, "foo"): {ln(1, 1, "foo")},

				ln(1, 1, "foo"): {self},
				ln(2, 1, "bar"): {self},
				ln(3, 1, "baz"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 4):   {f: []string{"foo"}},
				or1(4):     {e: []string{"foo"}},
				or1(8):     {e: []string{"foo"}},
				or1(9):     {f: []string{"foo"}},
				or(10, 14): {e: []string{"foo"}},
				or1(15):    {f: []string{"bar"}, e: []string{"foo"}},
				or(16, 20): {f: []string{"bar"}},
				or(20, 25): {e: []string{"bar", "foo"}},
				or1(25):    {f: []string{"foo"}},
				or(29, 33): {e: []string{"foo"}},
				or1(36):    {f: []string{"baz"}, e: []string{"foo"}},
				or(37, 41): {f: []string{"baz"}},
				or(41, 46): {e: []string{"baz", "foo"}},
			},
		},

		{
			name: "Field_Optional_Required",
			archive: `-- a.cue --
opt?: x
req!: x
opt: 3
x: 7
`,
			// Optionality does not affect evaluation: `opt?: x` declares
			// `opt` exactly as `opt: 3` does, so the two declarations
			// resolve to each other.
			expectDefinitions: map[position][]position{
				ln(1, 1, "x"): {ln(4, 1, "x")},
				ln(2, 1, "x"): {ln(4, 1, "x")},

				ln(1, 1, "opt"): {self, ln(3, 1, "opt")},
				ln(2, 1, "req"): {self},
				ln(3, 1, "opt"): {self, ln(1, 1, "opt")},
				ln(4, 1, "x"):   {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 4):   {f: []string{"opt", "req", "x"}},
				or(5, 8):   {e: []string{"opt", "req", "x"}},
				or(8, 12):  {f: []string{"opt", "req", "x"}},
				or(13, 16): {e: []string{"opt", "req", "x"}},
				or(16, 20): {f: []string{"opt", "req", "x"}},
				or1(20):    {e: []string{"opt", "req", "x"}},
				or1(22):    {e: []string{"opt", "req", "x"}},
				or(23, 25): {f: []string{"opt", "req", "x"}},
				or1(25):    {e: []string{"opt", "req", "x"}},
				or1(27):    {e: []string{"opt", "req", "x"}},
			},
		},

		{
			name: "AliasV2_Value_External",
			archive: `-- a.cue --
@experiment(aliasv2)
"-foo"~a: b: 42
x: a.b + 1
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "a"): {ln(2, 1, `"-foo"`)},
				ln(3, 1, "b"): {ln(2, 1, "b")},

				ln(2, 1, `"-foo"`): {self},
				ln(2, 1, "a"):      {ln(2, 1, `"-foo"`)},
				ln(2, 1, "b"):      {self},
				ln(3, 1, "x"):      {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 22): {f: []string{"-foo", "x"}},
				or(22, 30): {e: []string{"-foo", "a", "x"}},
				or1(30):    {f: []string{"b"}, e: []string{"-foo", "a", "x"}},
				or(31, 33): {f: []string{"b"}},
				or1(33):    {e: []string{"-foo", "a", "b", "x"}},
				or1(36):    {e: []string{"-foo", "a", "b", "x"}},
				or(37, 39): {f: []string{"-foo", "x"}},
				or(39, 42): {e: []string{"-foo", "a", "x"}},
				or(42, 44): {e: []string{"b"}},
				or(44, 46): {e: []string{"-foo", "a", "x"}},
				or1(47):    {e: []string{"-foo", "a", "x"}},
			},
		},

		{
			name: "AliasV2_Key_Value_External",
			archive: `-- a.cue --
@experiment(aliasv2)
a: [string]~(L,V): {
	name: L
	x:  V.y
	y:  5
}
a: b: _
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "L"): {ln(2, 1, "L")},
				ln(4, 1, "V"): {ln(2, 1, "V")},
				ln(4, 1, "y"): {ln(5, 1, "y")},

				ln(2, 1, "a"): {self, ln(7, 1, "a")},
				ln(2, 1, "L"): {self},
				ln(2, 1, "V"): {self},

				ln(3, 1, "name"): {self},
				ln(4, 1, "x"):    {self},
				ln(5, 1, "y"):    {self},

				ln(7, 1, "a"): {self, ln(2, 1, "a")},
				ln(7, 1, "b"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 23): {f: []string{"a"}},
				or1(23):    {f: []string{"b"}, e: []string{"a"}},
				or1(24):    {f: []string{"b"}},
				or(25, 32): {e: []string{"L", "V", "a"}},
				or(34, 36): {f: []string{"b"}},
				or(36, 38): {e: []string{"L", "V", "a"}},
				or(39, 43): {f: []string{"name", "x", "y"}, e: []string{"L", "V", "a"}},
				or(43, 48): {f: []string{"name", "x", "y"}},
				or(48, 51): {e: []string{"L", "V", "a", "name", "x", "y"}},
				or1(51):    {f: []string{"name", "x", "y"}, e: []string{"L", "V", "a"}},
				or(52, 54): {f: []string{"name", "x", "y"}},
				or(54, 58): {e: []string{"L", "V", "a", "name", "x", "y"}},
				or(58, 60): {e: []string{"name", "x", "y"}},
				or1(60):    {f: []string{"name", "x", "y"}, e: []string{"L", "V", "a"}},
				or(61, 63): {f: []string{"name", "x", "y"}},
				or(63, 65): {e: []string{"L", "V", "a", "name", "x", "y"}},
				or1(66):    {e: []string{"L", "V", "a", "name", "x", "y"}},
				or1(67):    {f: []string{"name", "x", "y"}, e: []string{"L", "V", "a"}},
				or(69, 71): {f: []string{"a"}},
				or1(71):    {f: []string{"b"}, e: []string{"a"}},
				or(72, 74): {f: []string{"b"}},
				or(74, 77): {e: []string{"a", "b"}},
			},
		},

		{
			name:        "Alias_Expr_Internal",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: l={b: 3, c: l.b}`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "l")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {f: []string{"b", "c"}, e: []string{"a"}},
				or(3, 5):   {f: []string{"b", "c"}},
				or1(5):     {e: []string{"a"}},
				or(6, 8):   {f: []string{"b", "c"}},
				or1(8):     {e: []string{"a", "b", "c", "l"}},
				or1(10):    {e: []string{"a", "b", "c", "l"}},
				or1(11):    {e: []string{"a"}},
				or(12, 14): {f: []string{"b", "c"}},
				or(14, 17): {e: []string{"a", "b", "c", "l"}},
				or(17, 19): {e: []string{"b", "c"}},
				or1(19):    {e: []string{"a"}},
			},
		},

		{
			name:        "Alias_Expr_Internal_Explicit",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: l={b: 3} & {c: l.b}`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "l")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {f: []string{"b", "c"}, e: []string{"a"}},
				or(3, 5):   {f: []string{"b", "c"}},
				or1(5):     {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(6, 8):   {f: []string{"b", "c"}},
				or1(8):     {e: []string{"a", "b", "l"}},
				or1(10):    {e: []string{"a", "b", "l"}},
				or1(14):    {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(15, 17): {f: []string{"b", "c"}},
				or(17, 20): {e: []string{"a", "c", "l"}},
				or(20, 22): {e: []string{"b", "c"}},
			},
		},

		{
			name:        "Alias_Expr_Internal_Explicit_Paren",
			langVersion: oldAliasVersion,
			// The previous test case works because it's parsed like
			// this:
			archive: `-- a.cue --
a: l=({b: 3} & {c: l.b})`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "l"): {ln(1, 1, "l")},
				ln(1, 2, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {f: []string{"b", "c"}, e: []string{"a"}},
				or(3, 5):   {f: []string{"b", "c"}},
				or1(5):     {e: []string{"a"}},
				or1(6):     {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(7, 9):   {f: []string{"b", "c"}},
				or1(9):     {e: []string{"a", "b", "l"}},
				or1(11):    {e: []string{"a", "b", "l"}},
				or1(15):    {f: []string{"b", "c"}, e: []string{"a", "l"}},
				or(16, 18): {f: []string{"b", "c"}},
				or(18, 21): {e: []string{"a", "c", "l"}},
				or(21, 23): {e: []string{"b", "c"}},
				or1(24):    {e: []string{"a"}},
			},
		},

		{
			name:        "Alias_Expr_External",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: l={b: 3}
c: l.b
d: a.b`,
			// This type of alias is only visible within the value.
			expectDefinitions: map[position][]position{
				ln(2, 1, "l"): {},
				ln(2, 1, "b"): {},
				ln(3, 1, "a"): {ln(1, 1, "a")},
				ln(3, 1, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "l"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "c"): {self},
				ln(3, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c", "d"}},
				or1(2):     {f: []string{"b"}, e: []string{"a", "c", "d"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {e: []string{"a", "c", "d"}},
				or(6, 8):   {f: []string{"b"}},
				or1(8):     {e: []string{"a", "b", "c", "d", "l"}},
				or1(10):    {e: []string{"a", "b", "c", "d", "l"}},
				or1(11):    {e: []string{"a", "c", "d"}},
				or(12, 14): {f: []string{"a", "c", "d"}},
				or(14, 17): {e: []string{"a", "c", "d"}},
				or(19, 21): {f: []string{"a", "c", "d"}},
				or(21, 24): {e: []string{"a", "c", "d"}},
				or(24, 26): {e: []string{"b"}},
			},
		},

		{
			name:        "Alias_Expr_Call",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: n=(2 * (div(n, 2))) | error("\(n) is not even")
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "n"): {ln(1, 1, "n")},
				ln(1, 3, "n"): {ln(1, 1, "n")},

				ln(1, 1, "n"): {self},
				ln(1, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {e: []string{"a"}},
				or1(5):     {e: []string{"a", "n"}},
				or(7, 18):  {e: []string{"a", "n"}},
				or(19, 31): {e: []string{"a", "n"}},
				or(34, 36): {e: []string{"a", "n"}},
				or(49, 51): {e: []string{"a", "n"}},
			},
		},
	}.run(t)
}

func TestEvalExpressions(t *testing.T) {
	testCases{
		{
			name: "Call_Arg_Expr",
			archive: `-- a.cue --
c: (f({a: b, b: 3})).g
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(1, 2, "b")},

				ln(1, 1, "c"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 2, "b"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"c"}},
				or(2, 6):   {e: []string{"c"}},
				or1(6):     {f: []string{"a", "b"}, e: []string{"c"}},
				or(7, 9):   {f: []string{"a", "b"}},
				or(9, 12):  {e: []string{"a", "b", "c"}},
				or1(12):    {f: []string{"a", "b"}, e: []string{"c"}},
				or(13, 15): {f: []string{"a", "b"}},
				or1(15):    {e: []string{"a", "b", "c"}},
				or1(17):    {e: []string{"a", "b", "c"}},
				or(19, 21): {e: []string{"c"}},
			},
		},

		{
			name: "Call_Close",
			archive: `-- a.cue --
a: close({b: _})
c: a.b
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {ln(1, 1, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c"}},
				or(2, 10):  {f: []string{"b"}, e: []string{"a", "c"}},
				or(10, 12): {f: []string{"b"}},
				or(12, 15): {e: []string{"a", "b", "c"}},
				or1(16):    {e: []string{"a", "c"}},
				or(17, 19): {f: []string{"a", "c"}},
				or(19, 22): {e: []string{"a", "c"}},
				or(22, 24): {e: []string{"b"}},
			},
		},

		{
			name: "Call_Close_Indirect",
			archive: `-- a.cue --
a: klose({b: _})
c: a.b
klose: close
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "klose"): {ln(3, 1, "klose")},
				ln(2, 1, "a"):     {ln(1, 1, "a")},
				ln(2, 1, "b"):     {ln(1, 1, "b")},

				ln(1, 1, "a"):     {self},
				ln(1, 1, "b"):     {self},
				ln(2, 1, "c"):     {self},
				ln(3, 1, "klose"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c", "klose"}},
				or(2, 10):  {f: []string{"b"}, e: []string{"a", "c", "klose"}},
				or(10, 12): {f: []string{"b"}},
				or(12, 15): {e: []string{"a", "b", "c", "klose"}},
				or1(16):    {e: []string{"a", "c", "klose"}},
				or(17, 19): {f: []string{"a", "c", "klose"}},
				or(19, 22): {e: []string{"a", "c", "klose"}},
				or(22, 24): {e: []string{"b"}},
				or(24, 30): {f: []string{"a", "c", "klose"}},
				or(30, 37): {e: []string{"a", "c", "klose"}},
			},
		},

		{
			name: "Call_Close_Double_Indirect",
			archive: `-- a.cue --
a: klose(d)
c: a.b
klose: close
d: b: _
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "klose"): {ln(3, 1, "klose")},
				ln(1, 1, "d"):     {ln(4, 1, "d")},
				ln(2, 1, "a"):     {ln(1, 1, "a")},
				ln(2, 1, "b"):     {ln(4, 1, "b")},

				ln(1, 1, "a"):     {self},
				ln(2, 1, "c"):     {self},
				ln(3, 1, "klose"): {self},
				ln(4, 1, "d"):     {self},
				ln(4, 1, "b"):     {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c", "d", "klose"}},
				or(2, 11):  {f: []string{"b"}, e: []string{"a", "c", "d", "klose"}},
				or1(11):    {e: []string{"a", "c", "d", "klose"}},
				or(12, 14): {f: []string{"a", "c", "d", "klose"}},
				or(14, 17): {e: []string{"a", "c", "d", "klose"}},
				or(17, 19): {e: []string{"b"}},
				or(19, 25): {f: []string{"a", "c", "d", "klose"}},
				or(25, 32): {e: []string{"a", "c", "d", "klose"}},
				or(32, 34): {f: []string{"a", "c", "d", "klose"}},
				or1(34):    {f: []string{"b"}, e: []string{"a", "c", "d", "klose"}},
				or(35, 37): {f: []string{"b"}},
				or(37, 40): {e: []string{"a", "b", "c", "d", "klose"}},
			},
		},

		{
			name: "Disjunction_Simple",
			archive: `-- a.cue --
d: {a: b: 3} | {a: b: 4, c: 5}
o: d.a.b
p: d.c
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "d"): {ln(1, 1, "d")},
				ln(2, 1, "a"): {ln(1, 1, "a"), ln(1, 2, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b"), ln(1, 2, "b")},
				ln(3, 1, "d"): {ln(1, 1, "d")},
				ln(3, 1, "c"): {ln(1, 1, "c")},

				ln(1, 1, "d"): {self},
				ln(1, 1, "a"): {self, ln(1, 2, "a")},
				ln(1, 1, "b"): {self, ln(1, 2, "b")},
				ln(1, 2, "a"): {self, ln(1, 1, "a")},
				ln(1, 2, "b"): {self, ln(1, 1, "b")},
				ln(1, 1, "c"): {self},

				ln(2, 1, "o"): {self},
				ln(3, 1, "p"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d", "o", "p"}},
				or(2, 4):   {f: []string{"a", "c"}, e: []string{"d", "o", "p"}},
				or(4, 6):   {f: []string{"a", "c"}},
				or1(6):     {f: []string{"b"}, e: []string{"a", "d", "o", "p"}},
				or(7, 9):   {f: []string{"b"}},
				or1(9):     {e: []string{"a", "b", "d", "o", "p"}},
				or1(11):    {e: []string{"a", "b", "d", "o", "p"}},
				or1(15):    {f: []string{"a", "c"}, e: []string{"d", "o", "p"}},
				or(16, 18): {f: []string{"a", "c"}},
				or1(18):    {f: []string{"b"}, e: []string{"a", "c", "d", "o", "p"}},
				or(19, 21): {f: []string{"b"}},
				or1(21):    {e: []string{"a", "b", "c", "d", "o", "p"}},
				or1(23):    {e: []string{"a", "b", "c", "d", "o", "p"}},
				or1(24):    {f: []string{"a", "c"}, e: []string{"d", "o", "p"}},
				or(25, 27): {f: []string{"a", "c"}},
				or1(27):    {e: []string{"a", "c", "d", "o", "p"}},
				or1(29):    {e: []string{"a", "c", "d", "o", "p"}},
				or(31, 33): {f: []string{"d", "o", "p"}},
				or(33, 36): {e: []string{"d", "o", "p"}},
				or(36, 38): {e: []string{"a", "c"}},
				or(38, 40): {e: []string{"b"}},
				or(40, 42): {f: []string{"d", "o", "p"}},
				or(42, 45): {e: []string{"d", "o", "p"}},
				or(45, 47): {e: []string{"a", "c"}},
			},
		},

		{
			name: "Disjunction_Default",
			archive: `-- a.cue --
d: *{a: b: 3} | {a: b: 4, c: 5}
e: *d | {f: 6}
o: e.a.b
p: d.c
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "d"): {ln(1, 1, "d")},
				ln(3, 1, "e"): {ln(2, 1, "e")},
				ln(3, 1, "a"): {ln(1, 1, "a"), ln(1, 2, "a")},
				ln(3, 1, "b"): {ln(1, 1, "b"), ln(1, 2, "b")},
				ln(4, 1, "d"): {ln(1, 1, "d")},
				ln(4, 1, "c"): {ln(1, 1, "c")},

				ln(1, 1, "d"): {self},
				ln(1, 1, "a"): {self, ln(1, 2, "a")},
				ln(1, 1, "b"): {self, ln(1, 2, "b")},
				ln(1, 2, "a"): {self, ln(1, 1, "a")},
				ln(1, 2, "b"): {self, ln(1, 1, "b")},
				ln(1, 1, "c"): {self},

				ln(2, 1, "e"): {self},
				ln(2, 1, "f"): {self},
				ln(3, 1, "o"): {self},
				ln(4, 1, "p"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d", "e", "o", "p"}},
				or(2, 5):   {f: []string{"a", "c"}, e: []string{"d", "e", "o", "p"}},
				or(5, 7):   {f: []string{"a", "c"}},
				or1(7):     {f: []string{"b"}, e: []string{"a", "d", "e", "o", "p"}},
				or(8, 10):  {f: []string{"b"}},
				or1(10):    {e: []string{"a", "b", "d", "e", "o", "p"}},
				or1(12):    {e: []string{"a", "b", "d", "e", "o", "p"}},
				or(14, 16): {e: []string{"d", "e", "o", "p"}},
				or1(16):    {f: []string{"a", "c"}, e: []string{"d", "e", "o", "p"}},
				or(17, 19): {f: []string{"a", "c"}},
				or1(19):    {f: []string{"b"}, e: []string{"a", "c", "d", "e", "o", "p"}},
				or(20, 22): {f: []string{"b"}},
				or1(22):    {e: []string{"a", "b", "c", "d", "e", "o", "p"}},
				or1(24):    {e: []string{"a", "b", "c", "d", "e", "o", "p"}},
				or1(25):    {f: []string{"a", "c"}, e: []string{"d", "e", "o", "p"}},
				or(26, 28): {f: []string{"a", "c"}},
				or1(28):    {e: []string{"a", "c", "d", "e", "o", "p"}},
				or1(30):    {e: []string{"a", "c", "d", "e", "o", "p"}},
				or(32, 34): {f: []string{"d", "e", "o", "p"}},
				or(34, 38): {f: []string{"a", "c", "f"}, e: []string{"d", "e", "o", "p"}},
				or(38, 40): {e: []string{"d", "e", "o", "p"}},
				or1(40):    {f: []string{"a", "c", "f"}, e: []string{"d", "e", "o", "p"}},
				or(41, 43): {f: []string{"a", "c", "f"}},
				or1(43):    {e: []string{"d", "e", "f", "o", "p"}},
				or1(45):    {e: []string{"d", "e", "f", "o", "p"}},
				or(47, 49): {f: []string{"d", "e", "o", "p"}},
				or(49, 52): {e: []string{"d", "e", "o", "p"}},
				or(52, 54): {e: []string{"a", "c", "f"}},
				or(54, 56): {e: []string{"b"}},
				or(56, 58): {f: []string{"d", "e", "o", "p"}},
				or(58, 61): {e: []string{"d", "e", "o", "p"}},
				or(61, 63): {e: []string{"a", "c"}},
			},
		},

		{
			name: "Disjunction_Inline",
			archive: `-- a.cue --
d: ({a: b: 3} | {a: b: 4}) & {c: 5}
o: d.a.b
p: d.c
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "d"): {ln(1, 1, "d")},
				ln(2, 1, "a"): {ln(1, 1, "a"), ln(1, 2, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b"), ln(1, 2, "b")},
				ln(3, 1, "d"): {ln(1, 1, "d")},
				ln(3, 1, "c"): {ln(1, 1, "c")},

				ln(1, 1, "d"): {self},
				ln(1, 1, "a"): {self, ln(1, 2, "a")},
				ln(1, 1, "b"): {self, ln(1, 2, "b")},
				ln(1, 2, "a"): {self, ln(1, 1, "a")},
				ln(1, 2, "b"): {self, ln(1, 1, "b")},
				ln(1, 1, "c"): {self},

				ln(2, 1, "o"): {self},
				ln(3, 1, "p"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d", "o", "p"}},
				or(2, 5):   {f: []string{"a", "c"}, e: []string{"d", "o", "p"}},
				or(5, 7):   {f: []string{"a", "c"}},
				or1(7):     {f: []string{"b"}, e: []string{"a", "d", "o", "p"}},
				or(8, 10):  {f: []string{"b"}},
				or1(10):    {e: []string{"a", "b", "d", "o", "p"}},
				or1(12):    {e: []string{"a", "b", "d", "o", "p"}},
				or1(16):    {f: []string{"a", "c"}, e: []string{"d", "o", "p"}},
				or(17, 19): {f: []string{"a", "c"}},
				or1(19):    {f: []string{"b"}, e: []string{"a", "d", "o", "p"}},
				or(20, 22): {f: []string{"b"}},
				or1(22):    {e: []string{"a", "b", "d", "o", "p"}},
				or1(24):    {e: []string{"a", "b", "d", "o", "p"}},
				or(26, 29): {e: []string{"d", "o", "p"}},
				or1(29):    {f: []string{"a", "c"}, e: []string{"d", "o", "p"}},
				or(30, 32): {f: []string{"a", "c"}},
				or1(32):    {e: []string{"c", "d", "o", "p"}},
				or1(34):    {e: []string{"c", "d", "o", "p"}},
				or(36, 38): {f: []string{"d", "o", "p"}},
				or(38, 41): {e: []string{"d", "o", "p"}},
				or(41, 43): {e: []string{"a", "c"}},
				or(43, 45): {e: []string{"b"}},
				or(45, 47): {f: []string{"d", "o", "p"}},
				or(47, 50): {e: []string{"d", "o", "p"}},
				or(50, 52): {e: []string{"a", "c"}},
			},
		},

		{
			name: "Disjunction_Chained",
			archive: `-- a.cue --
d1: {a: 1} | {a: 2}
d2: {a: 3} | {a: 4}
o: (d1 & d2).a
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "d1"): {ln(1, 1, "d1")},
				ln(3, 1, "d2"): {ln(2, 1, "d2")},
				ln(3, 1, "a"):  {ln(1, 1, "a"), ln(1, 2, "a"), ln(2, 1, "a"), ln(2, 2, "a")},

				ln(1, 1, "d1"): {self},
				ln(1, 1, "a"):  {self, ln(1, 2, "a")},
				ln(1, 2, "a"):  {self, ln(1, 1, "a")},

				ln(2, 1, "d2"): {self},
				ln(2, 1, "a"):  {self, ln(2, 2, "a")},
				ln(2, 2, "a"):  {self, ln(2, 1, "a")},

				ln(3, 1, "o"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 3):   {f: []string{"d1", "d2", "o"}},
				or(3, 5):   {f: []string{"a"}, e: []string{"d1", "d2", "o"}},
				or(5, 7):   {f: []string{"a"}},
				or1(7):     {e: []string{"a", "d1", "d2", "o"}},
				or1(9):     {e: []string{"a", "d1", "d2", "o"}},
				or1(13):    {f: []string{"a"}, e: []string{"d1", "d2", "o"}},
				or(14, 16): {f: []string{"a"}},
				or1(16):    {e: []string{"a", "d1", "d2", "o"}},
				or1(18):    {e: []string{"a", "d1", "d2", "o"}},
				or(20, 23): {f: []string{"d1", "d2", "o"}},
				or(23, 25): {f: []string{"a"}, e: []string{"d1", "d2", "o"}},
				or(25, 27): {f: []string{"a"}},
				or1(27):    {e: []string{"a", "d1", "d2", "o"}},
				or1(29):    {e: []string{"a", "d1", "d2", "o"}},
				or1(33):    {f: []string{"a"}, e: []string{"d1", "d2", "o"}},
				or(34, 36): {f: []string{"a"}},
				or1(36):    {e: []string{"a", "d1", "d2", "o"}},
				or1(38):    {e: []string{"a", "d1", "d2", "o"}},
				or(40, 42): {f: []string{"d1", "d2", "o"}},
				or1(42):    {e: []string{"d1", "d2", "o"}},
				or(43, 47): {f: []string{"a"}, e: []string{"d1", "d2", "o"}},
				or(47, 49): {e: []string{"d1", "d2", "o"}},
				or(49, 52): {f: []string{"a"}, e: []string{"d1", "d2", "o"}},
				or1(52):    {e: []string{"d1", "d2", "o"}},
				or(53, 55): {e: []string{"a"}},
			},
		},

		{
			name: "Disjunction_Selected",
			archive: `-- a.cue --
d: {x: 17} | string
r: d & {x: int}
out: r.x
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "d"): {ln(1, 1, "d")},
				ln(3, 1, "r"): {ln(2, 1, "r")},
				ln(3, 1, "x"): {ln(1, 1, "x"), ln(2, 1, "x")},

				ln(1, 1, "d"): {self},
				ln(1, 1, "x"): {self}, // note non-symmetric!

				ln(2, 1, "r"): {self},
				ln(2, 1, "x"): {self, ln(1, 1, "x")},

				ln(3, 1, "out"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d", "out", "r"}},
				or(2, 4):   {f: []string{"x"}, e: []string{"d", "out", "r"}},
				or(4, 6):   {f: []string{"x"}},
				or1(6):     {e: []string{"d", "out", "r", "x"}},
				or1(9):     {e: []string{"d", "out", "r", "x"}},
				or(11, 13): {e: []string{"d", "out", "r"}},
				or(13, 20): {f: []string{"x"}, e: []string{"d", "out", "r"}},
				or(20, 22): {f: []string{"d", "out", "r"}},
				or(22, 25): {f: []string{"x"}, e: []string{"d", "out", "r"}},
				or(25, 27): {e: []string{"d", "out", "r"}},
				or1(27):    {f: []string{"x"}, e: []string{"d", "out", "r"}},
				or(28, 30): {f: []string{"x"}},
				or(30, 35): {e: []string{"d", "out", "r", "x"}},
				or(36, 40): {f: []string{"d", "out", "r"}},
				or(40, 43): {e: []string{"d", "out", "r"}},
				or(43, 45): {e: []string{"x"}},
			},
		},

		{
			name: "Disjunction_Scopes",
			archive: `-- a.cue --
c: {a: b} | {b: 3}
b: 7
d: c.b
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(2, 1, "b")},
				ln(3, 1, "c"): {ln(1, 1, "c")},
				ln(3, 1, "b"): {ln(1, 2, "b")},

				ln(1, 1, "c"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 2, "b"): {self},

				ln(2, 1, "b"): {self},
				ln(3, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b", "c", "d"}},
				or(2, 4):   {f: []string{"a", "b"}, e: []string{"b", "c", "d"}},
				or(4, 6):   {f: []string{"a", "b"}},
				or(6, 9):   {e: []string{"a", "b", "c", "d"}},
				or1(12):    {f: []string{"a", "b"}, e: []string{"b", "c", "d"}},
				or(13, 15): {f: []string{"a", "b"}},
				or1(15):    {e: []string{"b", "c", "d"}},
				or1(17):    {e: []string{"b", "c", "d"}},
				or(19, 21): {f: []string{"b", "c", "d"}},
				or1(21):    {e: []string{"b", "c", "d"}},
				or1(23):    {e: []string{"b", "c", "d"}},
				or(24, 26): {f: []string{"b", "c", "d"}},
				or(26, 29): {e: []string{"b", "c", "d"}},
				or(29, 31): {e: []string{"a", "b"}},
			},
		},

		{
			name: "Disjunction_Looping",
			archive: `-- a.cue --
a: ({b: c.d, d: 3} & {}) | {x: _} | {y: _} | {z: _} | {d: 4}
c: a
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "c"): {ln(2, 1, "c")},
				ln(1, 1, "d"): {ln(1, 2, "d"), ln(1, 3, "d")},
				ln(2, 1, "a"): {ln(1, 1, "a")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 2, "d"): {self, ln(1, 3, "d")},
				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},
				ln(1, 1, "z"): {self},
				ln(1, 3, "d"): {self, ln(1, 2, "d")},

				ln(2, 1, "c"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c"}},
				or(2, 5):   {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(5, 7):   {f: []string{"b", "d", "x", "y", "z"}},
				or(7, 10):  {e: []string{"a", "b", "c", "d"}},
				or(10, 12): {e: []string{"b", "d", "x", "y", "z"}},
				or1(12):    {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(13, 15): {f: []string{"b", "d", "x", "y", "z"}},
				or1(15):    {e: []string{"a", "b", "c", "d"}},
				or1(17):    {e: []string{"a", "b", "c", "d"}},
				or(21, 23): {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(24, 27): {e: []string{"a", "c"}},
				or1(27):    {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(28, 30): {f: []string{"b", "d", "x", "y", "z"}},
				or(30, 33): {e: []string{"a", "c", "x"}},
				or(34, 36): {e: []string{"a", "c"}},
				or1(36):    {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(37, 39): {f: []string{"b", "d", "x", "y", "z"}},
				or(39, 42): {e: []string{"a", "c", "y"}},
				or(43, 45): {e: []string{"a", "c"}},
				or1(45):    {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(46, 48): {f: []string{"b", "d", "x", "y", "z"}},
				or(48, 51): {e: []string{"a", "c", "z"}},
				or(52, 54): {e: []string{"a", "c"}},
				or1(54):    {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
				or(55, 57): {f: []string{"b", "d", "x", "y", "z"}},
				or1(57):    {e: []string{"a", "c", "d"}},
				or1(59):    {e: []string{"a", "c", "d"}},
				or(61, 63): {f: []string{"a", "c"}},
				or(63, 66): {f: []string{"b", "d", "x", "y", "z"}, e: []string{"a", "c"}},
			},
		},

		{
			name: "Conjunction_Scopes",
			archive: `-- a.cue --
c: {a: b} & {b: 3}
b: 7
d: c.b
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(2, 1, "b")},
				ln(3, 1, "c"): {ln(1, 1, "c")},
				ln(3, 1, "b"): {ln(1, 2, "b")},

				ln(1, 1, "c"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 2, "b"): {self},

				ln(2, 1, "b"): {self},
				ln(3, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b", "c", "d"}},
				or(2, 4):   {f: []string{"a", "b"}, e: []string{"b", "c", "d"}},
				or(4, 6):   {f: []string{"a", "b"}},
				or(6, 9):   {e: []string{"a", "b", "c", "d"}},
				or1(12):    {f: []string{"a", "b"}, e: []string{"b", "c", "d"}},
				or(13, 15): {f: []string{"a", "b"}},
				or1(15):    {e: []string{"b", "c", "d"}},
				or1(17):    {e: []string{"b", "c", "d"}},
				or(19, 21): {f: []string{"b", "c", "d"}},
				or1(21):    {e: []string{"b", "c", "d"}},
				or1(23):    {e: []string{"b", "c", "d"}},
				or(24, 26): {f: []string{"b", "c", "d"}},
				or(26, 29): {e: []string{"b", "c", "d"}},
				or(29, 31): {e: []string{"a", "b"}},
			},
		},

		{
			name: "Conjunction_MoreScopes",
			archive: `-- a.cue --
x: {
	{a: int, b: a}
	a: 2
} & {
	a: >1
}
y: x.a`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "a"): {ln(2, 1, "a"), ln(3, 1, "a"), ln(5, 1, "a")},
				ln(7, 1, "x"): {ln(1, 1, "x")},
				ln(7, 1, "a"): {ln(2, 1, "a"), ln(3, 1, "a"), ln(5, 1, "a")},

				ln(1, 1, "x"): {self},

				ln(2, 1, "a"): {self, ln(3, 1, "a"), ln(5, 1, "a")},
				ln(2, 1, "b"): {self},

				ln(3, 1, "a"): {self, ln(2, 1, "a"), ln(5, 1, "a")},
				ln(5, 1, "a"): {self, ln(2, 1, "a"), ln(3, 1, "a")},
				ln(7, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or(2, 6):   {f: []string{"a", "b"}, e: []string{"x", "y"}},
				or1(6):     {f: []string{"a", "b"}, e: []string{"a", "x", "y"}},
				or(7, 9):   {f: []string{"a", "b"}},
				or(9, 14):  {e: []string{"a", "b", "x", "y"}},
				or1(14):    {f: []string{"a", "b"}, e: []string{"a", "x", "y"}},
				or(15, 17): {f: []string{"a", "b"}},
				or(17, 20): {e: []string{"a", "b", "x", "y"}},
				or1(21):    {f: []string{"a", "b"}, e: []string{"x", "y"}},
				or(22, 24): {f: []string{"a", "b"}},
				or1(24):    {e: []string{"a", "x", "y"}},
				or1(26):    {e: []string{"a", "x", "y"}},
				or1(27):    {f: []string{"a", "b"}, e: []string{"x", "y"}},
				or(31, 34): {f: []string{"a", "b"}, e: []string{"x", "y"}},
				or(34, 36): {f: []string{"a", "b"}},
				or(36, 38): {e: []string{"a", "x", "y"}},
				or1(39):    {e: []string{"a", "x", "y"}},
				or1(40):    {f: []string{"a", "b"}, e: []string{"x", "y"}},
				or(42, 44): {f: []string{"x", "y"}},
				or(44, 47): {e: []string{"x", "y"}},
				or(47, 49): {e: []string{"a", "b"}},
			},
		},

		{
			name: "Conjunction_EvenMoreScopes",
			archive: `-- a.cue --
c: {a: b, b: x: 3} & {b: x: 3, z: b.x}
b: 7
d: c.b.x`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "b"): {ln(1, 2, "b"), ln(1, 3, "b")},
				ln(1, 4, "b"): {ln(1, 2, "b"), ln(1, 3, "b")},
				ln(1, 3, "x"): {ln(1, 1, "x"), ln(1, 2, "x")},
				ln(3, 1, "c"): {ln(1, 1, "c")},
				ln(3, 1, "b"): {ln(1, 2, "b"), ln(1, 3, "b")},
				ln(3, 1, "x"): {ln(1, 1, "x"), ln(1, 2, "x")},

				ln(1, 1, "c"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 2, "b"): {self, ln(1, 3, "b")},
				ln(1, 1, "x"): {self, ln(1, 2, "x")},
				ln(1, 3, "b"): {self, ln(1, 2, "b")},
				ln(1, 2, "x"): {self, ln(1, 1, "x")},
				ln(1, 1, "z"): {self},

				ln(2, 1, "b"): {self},
				ln(3, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b", "c", "d"}},
				or(2, 4):   {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(4, 6):   {f: []string{"a", "b", "z"}},
				or(6, 9):   {f: []string{"x"}, e: []string{"a", "b", "c", "d"}},
				or1(9):     {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(10, 12): {f: []string{"a", "b", "z"}},
				or1(12):    {f: []string{"x"}, e: []string{"a", "b", "c", "d"}},
				or(13, 15): {f: []string{"x"}},
				or1(15):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(17):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(21):    {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(22, 24): {f: []string{"a", "b", "z"}},
				or1(24):    {f: []string{"x"}, e: []string{"b", "c", "d", "z"}},
				or(25, 27): {f: []string{"x"}},
				or1(27):    {e: []string{"b", "c", "d", "x", "z"}},
				or1(29):    {e: []string{"b", "c", "d", "x", "z"}},
				or1(30):    {f: []string{"a", "b", "z"}, e: []string{"b", "c", "d"}},
				or(31, 33): {f: []string{"a", "b", "z"}},
				or(33, 36): {e: []string{"b", "c", "d", "z"}},
				or(36, 38): {e: []string{"x"}},
				or(39, 41): {f: []string{"b", "c", "d"}},
				or1(41):    {e: []string{"b", "c", "d"}},
				or1(43):    {e: []string{"b", "c", "d"}},
				or(44, 46): {f: []string{"b", "c", "d"}},
				or(46, 49): {e: []string{"b", "c", "d"}},
				or(49, 51): {e: []string{"a", "b", "z"}},
				or(51, 53): {e: []string{"x"}},
			},
		},

		{
			name: "Conjunction_Selector",
			archive: `-- a.cue --
b: ({a: 6} & {a: int}).a
`,
			expectDefinitions: map[position][]position{
				ln(1, 3, "a"): {ln(1, 1, "a"), ln(1, 2, "a")},

				ln(1, 1, "b"): {self},
				ln(1, 1, "a"): {self, ln(1, 2, "a")},
				ln(1, 2, "a"): {self, ln(1, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"b"}},
				or1(2):     {e: []string{"b"}},
				or(3, 5):   {f: []string{"a"}, e: []string{"b"}},
				or(5, 7):   {f: []string{"a"}},
				or1(7):     {e: []string{"a", "b"}},
				or1(9):     {e: []string{"a", "b"}},
				or1(13):    {f: []string{"a"}, e: []string{"b"}},
				or(14, 16): {f: []string{"a"}},
				or(16, 21): {e: []string{"a", "b"}},
				or1(22):    {e: []string{"b"}},
				or(23, 25): {e: []string{"a"}},
			},
		},

		{
			name: "Binary_Expr",
			archive: `-- a.cue --
c: ({a: 6, d: a} + {b: a}).g
a: 12
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "a"): {ln(1, 1, "a")},
				ln(1, 3, "a"): {ln(2, 1, "a")},

				ln(1, 1, "c"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "d"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "c"}},
				or(2, 4):   {e: []string{"a", "c"}},
				or1(4):     {f: []string{"a", "d"}, e: []string{"a", "c"}},
				or(5, 7):   {f: []string{"a", "d"}},
				or1(7):     {e: []string{"a", "c", "d"}},
				or1(9):     {e: []string{"a", "c", "d"}},
				or1(10):    {f: []string{"a", "d"}, e: []string{"a", "c"}},
				or(11, 13): {f: []string{"a", "d"}},
				or(13, 16): {e: []string{"a", "c", "d"}},
				or(17, 19): {e: []string{"a", "c"}},
				or1(19):    {f: []string{"b"}, e: []string{"a", "c"}},
				or(20, 22): {f: []string{"b"}},
				or(22, 25): {e: []string{"a", "b", "c"}},
				or1(26):    {e: []string{"a", "c"}},
				or(29, 31): {f: []string{"a", "c"}},
				or1(31):    {e: []string{"a", "c"}},
				or1(34):    {e: []string{"a", "c"}},
			},
		},

		{
			name: "Import_Builtin_Call",
			archive: `-- a.cue --
import "magic"

x: magic.Merlin(y)
y: "wand"
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "magic"):  {ln(1, 1, `"magic"`)},
				ln(3, 1, "Merlin"): {},
				ln(3, 1, "y"):      {ln(4, 1, "y")},

				ln(3, 1, "x"): {self},
				ln(4, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 7):   {f: []string{"x", "y"}},
				or(15, 18): {f: []string{"x", "y"}},
				or(18, 25): {e: []string{"magic", "x", "y"}},
				or(32, 35): {e: []string{"magic", "x", "y"}},
				or(35, 37): {f: []string{"x", "y"}},
				or1(37):    {e: []string{"magic", "x", "y"}},
				or1(44):    {e: []string{"magic", "x", "y"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				ln(1, 1, `"magic"`): {true: []position{self}},
			},
		},

		{
			name: "Import_alias",
			archive: `-- a.cue --
import wand "magic"

x: wand.foo
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "wand"): {ln(1, 1, "wand")},
				ln(3, 1, "foo"):  {},

				ln(3, 1, "x"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 7):   {f: []string{"x"}},
				or(20, 23): {f: []string{"x"}},
				or(23, 29): {e: []string{"wand", "x"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				ln(1, 1, "wand"): {true: []position{self}},
			},
		},

		{
			name: "Interpolation_Simple",
			archive: `-- a.cue --
a: 5
b: c
c: x: true
d: "4+\(a) > 0?\(b.x)"
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "c"): {ln(3, 1, "c")},
				ln(4, 1, "a"): {ln(1, 1, "a")},
				ln(4, 1, "b"): {ln(2, 1, "b")},
				ln(4, 1, "x"): {ln(3, 1, "x")},

				ln(1, 1, "a"): {self},
				ln(2, 1, "b"): {self},
				ln(3, 1, "c"): {self},
				ln(3, 1, "x"): {self},
				ln(4, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "b", "c", "d"}},
				or1(2):     {e: []string{"a", "b", "c", "d"}},
				or1(4):     {e: []string{"a", "b", "c", "d"}},
				or(5, 7):   {f: []string{"a", "b", "c", "d"}},
				or(7, 10):  {f: []string{"x"}, e: []string{"a", "b", "c", "d"}},
				or(10, 12): {f: []string{"a", "b", "c", "d"}},
				or1(12):    {f: []string{"x"}, e: []string{"a", "b", "c", "d"}},
				or(13, 15): {f: []string{"x"}},
				or1(15):    {e: []string{"a", "b", "c", "d", "x"}},
				or1(20):    {e: []string{"a", "b", "c", "d", "x"}},
				or(21, 23): {f: []string{"a", "b", "c", "d"}},
				or1(23):    {e: []string{"a", "b", "c", "d"}},
				or(29, 31): {e: []string{"a", "b", "c", "d"}},
				or(38, 40): {e: []string{"a", "b", "c", "d"}},
				or(40, 42): {e: []string{"x"}},
				or1(43):    {e: []string{"a", "b", "c", "d"}},
			},
		},

		{
			name: "Interpolation_Field",
			archive: `-- a.cue --
a: 5
"five\(a)": hello
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {ln(1, 1, "a")},

				ln(1, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {e: []string{"a"}},
				or1(4):     {e: []string{"a"}},
				or1(5):     {f: []string{"a"}},
				or(12, 14): {e: []string{"a"}},
				or(16, 23): {e: []string{"a"}},
			},
		},

		{
			name: "Interpolation_Expr",
			archive: `-- a.cue --
y: "\({a: 3, b: a}.b) \(a)"
a: 12
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "a"): {ln(1, 1, "a")},
				ln(1, 2, "b"): {ln(1, 1, "b")},
				ln(1, 3, "a"): {ln(2, 1, "a")},

				ln(1, 1, "y"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(2, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "y"}},
				or1(2):     {e: []string{"a", "y"}},
				or1(6):     {f: []string{"a", "b"}, e: []string{"a", "y"}},
				or(7, 9):   {f: []string{"a", "b"}},
				or1(9):     {e: []string{"a", "b", "y"}},
				or1(11):    {e: []string{"a", "b", "y"}},
				or1(12):    {f: []string{"a", "b"}, e: []string{"a", "y"}},
				or(13, 15): {f: []string{"a", "b"}},
				or(15, 18): {e: []string{"a", "b", "y"}},
				or(19, 21): {e: []string{"a", "b"}},
				or(24, 26): {e: []string{"a", "y"}},
				or1(27):    {e: []string{"a", "y"}},
				or(28, 30): {f: []string{"a", "y"}},
				or1(30):    {e: []string{"a", "y"}},
				or1(33):    {e: []string{"a", "y"}},
			},
		},

		{
			name: "MultiByte_Expression",
			archive: `-- a.cue --
x: "💩" + y
y: "sticks"
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "y"): {ln(2, 1, "y")},

				ln(1, 1, "x"): {self},
				ln(2, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or1(2):     {e: []string{"x", "y"}},
				or(9, 14):  {e: []string{"x", "y"}},
				or(14, 16): {f: []string{"x", "y"}},
				or1(16):    {e: []string{"x", "y"}},
				or1(25):    {e: []string{"x", "y"}},
			},
		},

		{
			name: "MultiByte_Index",
			archive: `-- a.cue --
x: {"💩": "sticks"}
y: x["💩"]
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"):    {ln(1, 1, "x")},
				ln(2, 1, `"💩"]`): {ln(1, 1, `"💩"`)},

				ln(1, 1, "x"):   {self},
				ln(1, 1, `"💩"`): {self},

				ln(2, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or(2, 4):   {f: []string{"💩"}, e: []string{"x", "y"}},
				or1(4):     {f: []string{"💩"}},
				or(5, 11):  {e: []string{"💩"}},
				or1(11):    {e: []string{"x", "y", "💩"}},
				or1(20):    {e: []string{"x", "y", "💩"}},
				or(22, 24): {f: []string{"x", "y"}},
				or(24, 27): {e: []string{"x", "y"}},
				or(27, 35): {e: []string{"💩"}},
			},
		},

		{
			name: "MultiByte_Selector",
			archive: `-- a.cue --
x: {"💩": "sticks"}
y: x."💩"
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"):   {ln(1, 1, "x")},
				ln(2, 1, `"💩"`): {ln(1, 1, `"💩"`)},

				ln(1, 1, "x"):   {self},
				ln(1, 1, `"💩"`): {self},

				ln(2, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y"}},
				or(2, 4):   {f: []string{"💩"}, e: []string{"x", "y"}},
				or1(4):     {f: []string{"💩"}},
				or(5, 11):  {e: []string{"💩"}},
				or1(11):    {e: []string{"x", "y", "💩"}},
				or1(20):    {e: []string{"x", "y", "💩"}},
				or(22, 24): {f: []string{"x", "y"}},
				or(24, 27): {e: []string{"x", "y"}},
				or(27, 34): {e: []string{"💩"}},
			},
		},
	}.run(t)
}

func TestEvalComprehensions(t *testing.T) {
	testCases{
		{
			name:        "Comprehension_If",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
a: 17
b: 3
l=x: {
	if a < 10 {
		c: b
	}
	z: l.c
}
y: x.c`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "a"): {ln(1, 1, "a")},
				ln(5, 1, "b"): {ln(2, 1, "b")},
				ln(7, 1, "l"): {ln(3, 1, "x")},
				ln(7, 1, "c"): {ln(5, 1, "c")},
				ln(9, 1, "x"): {ln(3, 1, "x")},
				ln(9, 1, "c"): {ln(5, 1, "c")},

				ln(1, 1, "a"): {self},
				ln(2, 1, "b"): {self},
				ln(3, 1, "l"): {ln(3, 1, "x")},
				ln(3, 1, "x"): {self},
				ln(5, 1, "c"): {self},
				ln(7, 1, "z"): {self},
				ln(9, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "b", "x", "y"}},
				or1(2):     {e: []string{"a", "b", "l", "x", "y"}},
				or1(5):     {e: []string{"a", "b", "l", "x", "y"}},
				or(6, 8):   {f: []string{"a", "b", "x", "y"}},
				or1(8):     {e: []string{"a", "b", "l", "x", "y"}},
				or1(10):    {e: []string{"a", "b", "l", "x", "y"}},
				or1(11):    {f: []string{"a", "b", "x", "y"}},
				or1(12):    {e: []string{"a", "b", "l", "x", "y"}},
				or(13, 15): {f: []string{"a", "b", "x", "y"}},
				or(15, 22): {f: []string{"c", "z"}, e: []string{"a", "b", "l", "x", "y"}},
				or(22, 26): {e: []string{"a", "b", "l", "x", "y", "z"}},
				or1(28):    {e: []string{"a", "b", "l", "x", "y", "z"}},
				or(29, 33): {f: []string{"c", "z"}, e: []string{"a", "b", "l", "x", "y", "z"}},
				or(33, 35): {f: []string{"c", "z"}},
				or(35, 38): {e: []string{"a", "b", "c", "l", "x", "y", "z"}},
				or(38, 40): {f: []string{"c", "z"}, e: []string{"a", "b", "l", "x", "y", "z"}},
				or1(41):    {f: []string{"c", "z"}, e: []string{"a", "b", "l", "x", "y"}},
				or(42, 44): {f: []string{"c", "z"}},
				or(44, 47): {e: []string{"a", "b", "l", "x", "y", "z"}},
				or(47, 49): {e: []string{"c", "z"}},
				or1(49):    {f: []string{"c", "z"}, e: []string{"a", "b", "l", "x", "y"}},
				or(51, 53): {f: []string{"a", "b", "x", "y"}},
				or(53, 56): {e: []string{"a", "b", "l", "x", "y"}},
				or(56, 58): {e: []string{"c", "z"}},
			},
		},

		{
			name: "Comprehension_Let",
			archive: `-- a.cue --
a: b: c: 17
let x=a.b
y: x.c
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {ln(1, 1, "a")},
				ln(2, 1, "b"): {ln(1, 1, "b")},
				ln(3, 1, "x"): {ln(2, 1, "x")},
				ln(3, 1, "c"): {ln(1, 1, "c")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},
				ln(1, 1, "c"): {self},

				ln(2, 1, "x"): {self},
				ln(3, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "y"}},
				or1(2):     {f: []string{"b"}, e: []string{"a", "x", "y"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {f: []string{"c"}, e: []string{"a", "b", "x", "y"}},
				or(6, 8):   {f: []string{"c"}},
				or1(8):     {e: []string{"a", "b", "c", "x", "y"}},
				or1(11):    {e: []string{"a", "b", "c", "x", "y"}},
				or(12, 18): {f: []string{"a", "y"}},
				or(18, 20): {e: []string{"a", "x", "y"}},
				or(20, 22): {e: []string{"b"}},
				or(22, 24): {f: []string{"a", "y"}},
				or(24, 27): {e: []string{"a", "x", "y"}},
				or(27, 29): {e: []string{"c"}},
			},
		},

		{
			name: "Comprehension_Let_Scoped",
			archive: `-- a.cue --
a: {
	let b=17
	c: b
}
a: d: b
o: a.b
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "b"): {ln(2, 1, "b")},
				ln(5, 1, "b"): {},
				ln(6, 1, "a"): {ln(1, 1, "a"), ln(5, 1, "a")},
				ln(6, 1, "b"): {},

				ln(1, 1, "a"): {self, ln(5, 1, "a")},
				ln(2, 1, "b"): {self},
				ln(3, 1, "c"): {self},

				ln(5, 1, "a"): {self, ln(1, 1, "a")},
				ln(5, 1, "d"): {self},

				ln(6, 1, "o"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a", "o"}},
				or(2, 10):  {f: []string{"c", "d"}, e: []string{"a", "o"}},
				or(10, 12): {f: []string{"c", "d"}},
				or1(14):    {e: []string{"a", "b", "c", "o"}},
				or1(15):    {f: []string{"c", "d"}, e: []string{"a", "o"}},
				or(16, 18): {f: []string{"c", "d"}},
				or(18, 21): {e: []string{"a", "b", "c", "o"}},
				or1(21):    {f: []string{"c", "d"}, e: []string{"a", "o"}},
				or(23, 25): {f: []string{"a", "o"}},
				or1(25):    {f: []string{"c", "d"}, e: []string{"a", "o"}},
				or(26, 28): {f: []string{"c", "d"}},
				or(28, 31): {e: []string{"a", "d", "o"}},
				or(31, 33): {f: []string{"a", "o"}},
				or(33, 36): {e: []string{"a", "o"}},
				or(36, 38): {e: []string{"c", "d"}},
			},
		},

		{
			name: "Comprehension_For",
			archive: `-- a.cue --
a: { x: 1, y: 2, z: 3}
b: { x: 4, y: 5, z: 6}
o: {
	for k, v in a {
		(k): v * b[k]
		p: v
	}
}
q: o.p
r: o.k
`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "a"):  {ln(1, 1, "a")},
				ln(5, 1, "k"):  {ln(4, 1, "k")},
				ln(5, 1, "v"):  {ln(4, 1, "v")},
				ln(5, 1, "b"):  {ln(2, 1, "b")},
				ln(5, 2, "k"):  {ln(4, 1, "k")},
				ln(6, 1, "v"):  {ln(4, 1, "v")},
				ln(9, 1, "o"):  {ln(3, 1, "o")},
				ln(9, 1, "p"):  {ln(6, 1, "p")},
				ln(10, 1, "o"): {ln(3, 1, "o")},
				ln(10, 1, "k"): {},

				ln(1, 1, "a"): {self},
				ln(1, 1, "x"): {self},
				ln(1, 1, "y"): {self},
				ln(1, 1, "z"): {self},

				ln(2, 1, "b"): {self},
				ln(2, 1, "x"): {self},
				ln(2, 1, "y"): {self},
				ln(2, 1, "z"): {self},

				ln(3, 1, "o"): {self},

				ln(4, 1, "k"): {self},
				ln(4, 1, "v"): {self},

				ln(6, 1, "p"):  {self},
				ln(9, 1, "q"):  {self},
				ln(10, 1, "r"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):     {f: []string{"a", "b", "o", "q", "r"}},
				or(2, 5):     {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(5, 7):     {f: []string{"x", "y", "z"}},
				or1(7):       {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(9):       {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(10):      {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(11, 13):   {f: []string{"x", "y", "z"}},
				or1(13):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(15):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(16):      {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(17, 19):   {f: []string{"x", "y", "z"}},
				or1(19):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(21):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or(23, 25):   {f: []string{"a", "b", "o", "q", "r"}},
				or(25, 28):   {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(28, 30):   {f: []string{"x", "y", "z"}},
				or1(30):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(32):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(33):      {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(34, 36):   {f: []string{"x", "y", "z"}},
				or1(36):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(38):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(39):      {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(40, 42):   {f: []string{"x", "y", "z"}},
				or1(42):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or1(44):      {e: []string{"a", "b", "o", "q", "r", "x", "y", "z"}},
				or(46, 48):   {f: []string{"a", "b", "o", "q", "r"}},
				or(48, 56):   {f: []string{"p"}, e: []string{"a", "b", "o", "q", "r"}},
				or1(58):      {e: []string{"a", "b", "o", "q", "r"}},
				or(61, 64):   {e: []string{"a", "b", "k", "o", "q", "r"}},
				or(64, 66):   {f: []string{"x", "y", "z"}, e: []string{"a", "b", "o", "q", "r"}},
				or(66, 70):   {f: []string{"p"}, e: []string{"a", "b", "k", "o", "q", "r", "v"}},
				or1(70):      {f: []string{"p"}},
				or(71, 73):   {e: []string{"a", "b", "k", "o", "p", "q", "r", "v"}},
				or(74, 84):   {e: []string{"a", "b", "k", "o", "p", "q", "r", "v"}},
				or(84, 86):   {f: []string{"p"}, e: []string{"a", "b", "k", "o", "q", "r", "v"}},
				or(86, 88):   {f: []string{"p"}},
				or(88, 91):   {e: []string{"a", "b", "k", "o", "p", "q", "r", "v"}},
				or(91, 93):   {f: []string{"p"}, e: []string{"a", "b", "k", "o", "q", "r", "v"}},
				or1(94):      {f: []string{"p"}, e: []string{"a", "b", "o", "q", "r"}},
				or(96, 98):   {f: []string{"a", "b", "o", "q", "r"}},
				or(98, 101):  {e: []string{"a", "b", "o", "q", "r"}},
				or(101, 103): {e: []string{"p"}},
				or(103, 105): {f: []string{"a", "b", "o", "q", "r"}},
				or(105, 108): {e: []string{"a", "b", "o", "q", "r"}},
				or(108, 110): {e: []string{"p"}},
			},
		},

		{
			name: "Comprehension_For_ForwardsReference",
			archive: `-- a.cue --
for a, b in foo.bar {}
foo: bar: "baz"`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "foo"): {ln(2, 1, "foo")},
				ln(1, 1, "bar"): {ln(2, 1, "bar")},

				ln(1, 1, "a"): {self},
				ln(1, 1, "b"): {self},

				ln(2, 1, "foo"): {self},
				ln(2, 1, "bar"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 4):   {f: []string{"foo"}},
				or1(6):     {e: []string{"foo"}},
				or(9, 12):  {e: []string{"a", "foo"}},
				or(12, 16): {e: []string{"foo"}},
				or(16, 20): {e: []string{"bar"}},
				or(20, 22): {f: []string{"foo"}, e: []string{"a", "b", "foo"}},
				or(23, 27): {f: []string{"foo"}},
				or1(27):    {f: []string{"bar"}, e: []string{"foo"}},
				or(28, 32): {f: []string{"bar"}},
				or1(32):    {e: []string{"bar", "foo"}},
				or1(38):    {e: []string{"bar", "foo"}},
			},
		},

		{
			name: "Comprehension_For_Scopes",
			archive: `-- a.cue --
x: {
	for k, v in k {v: k}
}
k: {}
`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "k"): {ln(4, 1, "k")},
				ln(2, 3, "k"): {ln(2, 1, "k")},

				ln(1, 1, "x"): {self},

				ln(2, 1, "k"): {self},
				ln(2, 1, "v"): {self},
				ln(2, 2, "v"): {self},

				ln(4, 1, "k"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"k", "x"}},
				or(2, 10):  {f: []string{"v"}, e: []string{"k", "x"}},
				or1(12):    {e: []string{"k", "x"}},
				or(15, 20): {e: []string{"k", "x"}},
				or1(20):    {f: []string{"v"}, e: []string{"k", "v", "x"}},
				or(21, 23): {f: []string{"v"}},
				or(23, 26): {e: []string{"k", "v", "x"}},
				or1(27):    {f: []string{"v"}, e: []string{"k", "x"}},
				or(29, 31): {f: []string{"k", "x"}},
				or(31, 34): {e: []string{"k", "x"}},
			},
		},

		{
			name: "Comprehension_Mixed_Scopes",
			archive: `-- a.cue --
g: [for x in [1, 2]
let x = x+1
let x = x+1 {
    {h: x}
}]
i: g[0].h`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "x"): {ln(1, 1, "x")},
				ln(3, 2, "x"): {ln(2, 1, "x")},
				ln(4, 1, "x"): {ln(3, 1, "x")},
				ln(6, 1, "g"): {ln(1, 1, "g")},

				ln(1, 1, "g"): {self},
				ln(1, 1, "x"): {self},

				ln(2, 1, "x"): {self},
				ln(3, 1, "x"): {self},
				ln(4, 1, "h"): {self},

				ln(6, 1, "i"):  {self},
				ln(6, 1, "0]"): {ln(1, 1, "for")},
				ln(6, 1, "h"):  {ln(4, 1, "h")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"g", "i"}},
				or(2, 4):   {e: []string{"g", "i"}},
				or1(4):     {f: []string{"h"}, e: []string{"g", "i"}},
				or(5, 8):   {e: []string{"g", "i"}},
				or(10, 14): {e: []string{"g", "i"}},
				or(15, 17): {e: []string{"g", "i"}},
				or(18, 20): {e: []string{"g", "i"}},
				or(20, 24): {e: []string{"g", "i", "x"}},
				or(26, 30): {e: []string{"g", "i", "x"}},
				or(31, 36): {e: []string{"g", "i", "x"}},
				or(38, 42): {e: []string{"g", "i", "x"}},
				or1(43):    {e: []string{"g", "i", "x"}},
				or(44, 51): {f: []string{"h"}, e: []string{"g", "i", "x"}},
				or(51, 53): {f: []string{"h"}},
				or(53, 56): {e: []string{"g", "h", "i", "x"}},
				or1(57):    {f: []string{"h"}, e: []string{"g", "i", "x"}},
				or1(59):    {e: []string{"g", "i"}},
				or(60, 62): {f: []string{"g", "i"}},
				or(62, 65): {e: []string{"g", "i"}},
				or(68, 70): {e: []string{"h"}},
			},
		},
	}.run(t)
}

func TestEvalPackages(t *testing.T) {
	testCases{
		{
			name: "Definitions",
			archive: `-- a.cue --
#x: y: #z: 3
o: #x & #x.y.z
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#x"): {ln(1, 1, "#x")},
				ln(2, 2, "#x"): {ln(1, 1, "#x")},
				ln(2, 1, "y"):  {ln(1, 1, "y")},

				ln(1, 1, "#x"): {self},
				ln(1, 1, "y"):  {self},
				ln(1, 1, "#z"): {self},

				ln(2, 1, "o"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 3):   {f: []string{"#x", "o"}},
				or1(3):     {f: []string{"y"}, e: []string{"#x", "o"}},
				or(4, 6):   {f: []string{"y"}},
				or1(6):     {f: []string{"#z"}, e: []string{"#x", "o", "y"}},
				or(7, 10):  {f: []string{"#z"}},
				or1(10):    {e: []string{"#x", "#z", "o", "y"}},
				or1(12):    {e: []string{"#x", "#z", "o", "y"}},
				or(13, 15): {f: []string{"#x", "o"}},
				or(15, 19): {f: []string{"y"}, e: []string{"#x", "o"}},
				or(19, 24): {e: []string{"#x", "o"}},
				or(24, 26): {e: []string{"y"}},
				or(26, 28): {e: []string{"#z"}},
			},
		},

		{
			name: "Package_Level_Scopes",
			archive: `-- a.cue --
x: {
	{b: _} & {c: b}
	b: _
}

y: {
	{b: _} & {c: b}
}

{d: _} & {e: d}

{g: _} & {h: g}
g: _
`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "b"):  {ln(2, 1, "b"), ln(3, 1, "b")},
				ln(12, 2, "g"): {ln(12, 1, "g"), ln(13, 1, "g")},

				ln(1, 1, "x"): {self},
				ln(2, 1, "c"): {self},
				ln(2, 1, "b"): {self, ln(3, 1, "b")},
				ln(3, 1, "b"): {self, ln(2, 1, "b")},

				ln(6, 1, "y"): {self},

				ln(7, 1, "b"): {self},
				ln(7, 1, "c"): {self},

				ln(10, 1, "d"): {self},
				ln(10, 1, "e"): {self},

				ln(12, 1, "g"): {self, ln(13, 1, "g")},
				ln(12, 1, "h"): {self},
				ln(13, 1, "g"): {self, ln(12, 1, "g")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(2, 6):   {f: []string{"b", "c"}, e: []string{"g", "x", "y"}},
				or1(6):     {f: []string{"b", "c"}, e: []string{"b", "g", "x", "y"}},
				or(7, 9):   {f: []string{"b", "c"}},
				or(9, 12):  {e: []string{"b", "g", "x", "y"}},
				or1(15):    {f: []string{"b", "c"}, e: []string{"b", "g", "x", "y"}},
				or(16, 18): {f: []string{"b", "c"}},
				or(18, 21): {e: []string{"b", "c", "g", "x", "y"}},
				or1(22):    {f: []string{"b", "c"}, e: []string{"g", "x", "y"}},
				or(23, 25): {f: []string{"b", "c"}},
				or(25, 28): {e: []string{"b", "g", "x", "y"}},
				or1(28):    {f: []string{"b", "c"}, e: []string{"g", "x", "y"}},
				or(30, 33): {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(33, 38): {f: []string{"b", "c"}, e: []string{"g", "x", "y"}},
				or(38, 40): {f: []string{"b", "c"}},
				or(40, 43): {e: []string{"b", "g", "x", "y"}},
				or1(46):    {f: []string{"b", "c"}, e: []string{"g", "x", "y"}},
				or(47, 49): {f: []string{"b", "c"}},
				or(49, 52): {e: []string{"c", "g", "x", "y"}},
				or1(53):    {f: []string{"b", "c"}, e: []string{"g", "x", "y"}},
				or1(55):    {f: []string{"d", "e", "g", "h", "x", "y"}},
				or1(56):    {f: []string{"d", "e", "g", "h", "x", "y"}, e: []string{"g", "x", "y"}},
				or(57, 59): {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(59, 62): {e: []string{"d", "g", "x", "y"}},
				or1(65):    {f: []string{"d", "e", "g", "h", "x", "y"}, e: []string{"g", "x", "y"}},
				or(66, 68): {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(68, 71): {e: []string{"e", "g", "x", "y"}},
				or1(72):    {f: []string{"d", "e", "g", "h", "x", "y"}},
				or1(73):    {f: []string{"d", "e", "g", "h", "x", "y"}, e: []string{"g", "x", "y"}},
				or(74, 76): {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(76, 79): {e: []string{"g", "x", "y"}},
				or1(82):    {f: []string{"d", "e", "g", "h", "x", "y"}, e: []string{"g", "x", "y"}},
				or(83, 85): {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(85, 88): {e: []string{"g", "h", "x", "y"}},
				or(89, 91): {f: []string{"d", "e", "g", "h", "x", "y"}},
				or(91, 94): {e: []string{"g", "x", "y"}},
			},
		},

		{
			name: "MultiFile_Package_Top_Single",
			archive: `-- a.cue --
package x

foo: true
-- b.cue --
package x

bar: foo
`,
			expectDefinitions: map[position][]position{
				fln("b.cue", 3, 1, "foo"): {fln("a.cue", 3, 1, "foo")},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "foo"): {self},
				fln("b.cue", 3, 1, "bar"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 15): {f: []string{"bar", "foo"}},
				orf("a.cue", 15, 16): {e: []string{"foo"}},
				orf("a.cue", 20, 21): {e: []string{"foo"}},

				orf("b.cue", 10, 15): {f: []string{"bar", "foo"}},
				orf("b.cue", 15, 20): {e: []string{"bar"}},
			},
		},

		{
			name: "MultiFile_Package_Top_Multiple",
			archive: `-- a.cue --
package x

foo: true
-- b.cue --
package x

foo: false
-- c.cue --
package x

bar: foo
foo: _
`,
			expectDefinitions: map[position][]position{
				fln("c.cue", 3, 1, "foo"): {fln("a.cue", 3, 1, "foo"), fln("b.cue", 3, 1, "foo"), fln("c.cue", 4, 1, "foo")},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},
				fln("c.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("b.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "foo"): {self, fln("b.cue", 3, 1, "foo"), fln("c.cue", 4, 1, "foo")},
				fln("b.cue", 3, 1, "foo"): {self, fln("a.cue", 3, 1, "foo"), fln("c.cue", 4, 1, "foo")},

				fln("c.cue", 3, 1, "bar"): {self},
				fln("c.cue", 4, 1, "foo"): {self, fln("a.cue", 3, 1, "foo"), fln("b.cue", 3, 1, "foo")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 15): {f: []string{"bar", "foo"}},
				orf("a.cue", 15, 16): {e: []string{"foo"}},
				orf("a.cue", 20, 21): {e: []string{"foo"}},

				orf("b.cue", 10, 15): {f: []string{"bar", "foo"}},
				orf("b.cue", 15, 16): {e: []string{"foo"}},
				orf("b.cue", 21, 22): {e: []string{"foo"}},

				orf("c.cue", 10, 15): {f: []string{"bar", "foo"}},
				orf("c.cue", 15, 20): {e: []string{"bar", "foo"}},
				orf("c.cue", 20, 24): {f: []string{"bar", "foo"}},
				orf("c.cue", 24, 27): {e: []string{"bar", "foo"}},
			},
		},

		{
			name: "MultiFile_NonTop",
			archive: `-- a.cue --
package x

foo: {bar: true, baz: bar}
-- b.cue --
package x

foo: {qux: bar}
`,
			expectDefinitions: map[position][]position{
				fln("a.cue", 3, 2, "bar"): {fln("a.cue", 3, 1, "bar")},
				fln("b.cue", 3, 1, "bar"): {},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "foo"): {self, fln("b.cue", 3, 1, "foo")},
				fln("a.cue", 3, 1, "bar"): {self},
				fln("a.cue", 3, 1, "baz"): {self},

				fln("b.cue", 3, 1, "foo"): {self, fln("a.cue", 3, 1, "foo")},
				fln("b.cue", 3, 1, "qux"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 15): {f: []string{"foo"}},
				orf("a.cue", 15, 17): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("a.cue", 17, 21): {f: []string{"bar", "baz", "qux"}},
				orf("a.cue", 21, 22): {e: []string{"bar", "baz", "foo"}},
				orf("a.cue", 26, 27): {e: []string{"bar", "baz", "foo"}},
				orf("a.cue", 27, 28): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("a.cue", 28, 32): {f: []string{"bar", "baz", "qux"}},
				orf("a.cue", 32, 37): {e: []string{"bar", "baz", "foo"}},

				orf("b.cue", 10, 15): {f: []string{"foo"}},
				orf("b.cue", 15, 17): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("b.cue", 17, 21): {f: []string{"bar", "baz", "qux"}},
				orf("b.cue", 21, 26): {e: []string{"foo", "qux"}},
			},
		},

		{
			name: "MultiFile_NonTop_Implicit",
			archive: `-- a.cue --
package x

foo: bar: true
foo: baz: bar
-- b.cue --
package x

foo: qux: bar
-- c.cue --
package x

foo: qux: foo.bar
`,
			expectDefinitions: map[position][]position{
				fln("a.cue", 4, 1, "bar"): {},
				fln("b.cue", 3, 1, "bar"): {},
				fln("c.cue", 3, 2, "foo"): {fln("a.cue", 3, 1, "foo"), fln("a.cue", 4, 1, "foo"), fln("b.cue", 3, 1, "foo"), fln("c.cue", 3, 1, "foo")},
				fln("c.cue", 3, 1, "bar"): {fln("a.cue", 3, 1, "bar")},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},
				fln("c.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("b.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "foo"): {self, fln("a.cue", 4, 1, "foo"), fln("b.cue", 3, 1, "foo"), fln("c.cue", 3, 1, "foo")},
				fln("a.cue", 3, 1, "bar"): {self},
				fln("a.cue", 4, 1, "foo"): {self, fln("a.cue", 3, 1, "foo"), fln("b.cue", 3, 1, "foo"), fln("c.cue", 3, 1, "foo")},
				fln("a.cue", 4, 1, "baz"): {self},

				fln("b.cue", 3, 1, "foo"): {self, fln("a.cue", 3, 1, "foo"), fln("a.cue", 4, 1, "foo"), fln("c.cue", 3, 1, "foo")},
				fln("b.cue", 3, 1, "qux"): {self, fln("c.cue", 3, 1, "qux")},

				fln("c.cue", 3, 1, "foo"): {self, fln("a.cue", 3, 1, "foo"), fln("a.cue", 4, 1, "foo"), fln("b.cue", 3, 1, "foo")},
				fln("c.cue", 3, 1, "qux"): {self, fln("b.cue", 3, 1, "qux")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 15): {f: []string{"foo"}},
				orf("a.cue", 15, 16): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("a.cue", 16, 20): {f: []string{"bar", "baz", "qux"}},
				orf("a.cue", 20, 21): {e: []string{"bar", "foo"}},
				orf("a.cue", 25, 26): {e: []string{"bar", "foo"}},
				orf("a.cue", 26, 30): {f: []string{"foo"}},
				orf("a.cue", 30, 31): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("a.cue", 31, 35): {f: []string{"bar", "baz", "qux"}},
				orf("a.cue", 35, 40): {e: []string{"baz", "foo"}},

				orf("b.cue", 10, 15): {f: []string{"foo"}},
				orf("b.cue", 15, 16): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("b.cue", 16, 20): {f: []string{"bar", "baz", "qux"}},
				orf("b.cue", 20, 25): {e: []string{"foo", "qux"}},

				orf("c.cue", 10, 15): {f: []string{"foo"}},
				orf("c.cue", 15, 16): {f: []string{"bar", "baz", "qux"}, e: []string{"foo"}},
				orf("c.cue", 16, 20): {f: []string{"bar", "baz", "qux"}},
				orf("c.cue", 20, 25): {e: []string{"foo", "qux"}},
				orf("c.cue", 25, 29): {e: []string{"bar", "baz", "qux"}},
			},
		},

		{
			name: "MultiFile_Package_Top_Let",
			archive: `-- a.cue --
package x

let a = 5
q: a
-- b.cue --
package x

r: a
-- c.cue --
package x

let a = true
s: a
`,
			expectDefinitions: map[position][]position{
				fln("a.cue", 4, 1, "a"): {fln("a.cue", 3, 1, "a")},
				fln("b.cue", 3, 1, "a"): {},
				fln("c.cue", 4, 1, "a"): {fln("c.cue", 3, 1, "a")},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},
				fln("c.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("b.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "a"): {self},
				fln("a.cue", 4, 1, "q"): {self},
				fln("b.cue", 3, 1, "r"): {self},
				fln("c.cue", 3, 1, "a"): {self},
				fln("c.cue", 4, 1, "s"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 19): {f: []string{"q", "r", "s"}},
				orf("a.cue", 20, 21): {e: []string{"a", "q"}},
				orf("a.cue", 21, 23): {f: []string{"q", "r", "s"}},
				orf("a.cue", 23, 26): {e: []string{"a", "q"}},

				orf("b.cue", 10, 13): {f: []string{"q", "r", "s"}},
				orf("b.cue", 13, 16): {e: []string{"r"}},

				orf("c.cue", 10, 19): {f: []string{"q", "r", "s"}},
				orf("c.cue", 23, 24): {e: []string{"a", "s"}},
				orf("c.cue", 24, 26): {f: []string{"q", "r", "s"}},
				orf("c.cue", 26, 29): {e: []string{"a", "s"}},
			},
		},

		{
			name: "MultiFile_Selector",
			archive: `-- a.cue --
package x

w: {
	x: y: a.b
	a: b: 5
}
-- b.cue --
package x

w: a: b: 6
`,
			expectDefinitions: map[position][]position{
				fln("a.cue", 4, 1, "a"): {fln("a.cue", 5, 1, "a"), fln("b.cue", 3, 1, "a")},
				fln("a.cue", 4, 1, "b"): {fln("a.cue", 5, 1, "b"), fln("b.cue", 3, 1, "b")},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "w"): {self, fln("b.cue", 3, 1, "w")},
				fln("a.cue", 4, 1, "x"): {self},
				fln("a.cue", 4, 1, "y"): {self},
				fln("a.cue", 5, 1, "a"): {self, fln("b.cue", 3, 1, "a")},
				fln("a.cue", 5, 1, "b"): {self, fln("b.cue", 3, 1, "b")},

				fln("b.cue", 3, 1, "w"): {self, fln("a.cue", 3, 1, "w")},
				fln("b.cue", 3, 1, "a"): {self, fln("a.cue", 5, 1, "a")},
				fln("b.cue", 3, 1, "b"): {self, fln("a.cue", 5, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 13): {f: []string{"w"}},
				orf("a.cue", 13, 17): {f: []string{"a", "x"}, e: []string{"w"}},
				orf("a.cue", 17, 19): {f: []string{"a", "x"}},
				orf("a.cue", 19, 20): {f: []string{"y"}, e: []string{"a", "w", "x"}},
				orf("a.cue", 20, 22): {f: []string{"y"}},
				orf("a.cue", 22, 25): {e: []string{"a", "w", "x", "y"}},
				orf("a.cue", 25, 27): {e: []string{"b"}},
				orf("a.cue", 27, 28): {f: []string{"a", "x"}, e: []string{"w"}},
				orf("a.cue", 28, 30): {f: []string{"a", "x"}},
				orf("a.cue", 30, 31): {f: []string{"b"}, e: []string{"a", "w", "x"}},
				orf("a.cue", 31, 33): {f: []string{"b"}},
				orf("a.cue", 33, 34): {e: []string{"a", "b", "w", "x"}},
				orf("a.cue", 35, 36): {e: []string{"a", "b", "w", "x"}},
				orf("a.cue", 36, 37): {f: []string{"a", "x"}, e: []string{"w"}},

				orf("b.cue", 10, 13): {f: []string{"w"}},
				orf("b.cue", 13, 14): {f: []string{"a", "x"}, e: []string{"w"}},
				orf("b.cue", 14, 16): {f: []string{"a", "x"}},
				orf("b.cue", 16, 17): {f: []string{"b"}, e: []string{"a", "w"}},
				orf("b.cue", 17, 19): {f: []string{"b"}},
				orf("b.cue", 19, 20): {e: []string{"a", "b", "w"}},
				orf("b.cue", 21, 22): {e: []string{"a", "b", "w"}},
			},
		},

		{
			name:        "MultiFile_Aliases",
			langVersion: oldAliasVersion,
			archive: `-- a.cue --
package x

a: {
	X=b: {c: true}
	d: X.c
}
-- b.cue --
package x

a: {
	b: {c: false}
}
-- c.cue --
package x

a: {
	e: X.c
}
-- d.cue --
package x

a: {
	X=f: {c: 5}
	g: X
}
`,
			expectDefinitions: map[position][]position{
				fln("a.cue", 5, 1, "X"): {fln("a.cue", 4, 1, "b"), fln("b.cue", 4, 1, "b")},
				fln("a.cue", 5, 1, "c"): {fln("a.cue", 4, 1, "c"), fln("b.cue", 4, 1, "c")},
				fln("c.cue", 4, 1, "X"): {},
				fln("c.cue", 4, 1, "c"): {},
				fln("d.cue", 5, 1, "X"): {fln("d.cue", 4, 1, "f")},

				fln("a.cue", 1, 1, "x"): {self, fln("b.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x"), fln("d.cue", 1, 1, "x")},
				fln("b.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x"), fln("d.cue", 1, 1, "x")},
				fln("c.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("b.cue", 1, 1, "x"), fln("d.cue", 1, 1, "x")},
				fln("d.cue", 1, 1, "x"): {self, fln("a.cue", 1, 1, "x"), fln("b.cue", 1, 1, "x"), fln("c.cue", 1, 1, "x")},

				fln("a.cue", 3, 1, "a"): {self, fln("b.cue", 3, 1, "a"), fln("c.cue", 3, 1, "a"), fln("d.cue", 3, 1, "a")},
				fln("a.cue", 4, 1, "X"): {fln("a.cue", 4, 1, "b"), fln("b.cue", 4, 1, "b")},
				fln("a.cue", 4, 1, "b"): {self, fln("b.cue", 4, 1, "b")},
				fln("a.cue", 4, 1, "c"): {self, fln("b.cue", 4, 1, "c")},
				fln("a.cue", 5, 1, "d"): {self},

				fln("b.cue", 3, 1, "a"): {self, fln("a.cue", 3, 1, "a"), fln("c.cue", 3, 1, "a"), fln("d.cue", 3, 1, "a")},
				fln("b.cue", 4, 1, "b"): {self, fln("a.cue", 4, 1, "b")},
				fln("b.cue", 4, 1, "c"): {self, fln("a.cue", 4, 1, "c")},

				fln("c.cue", 3, 1, "a"): {self, fln("a.cue", 3, 1, "a"), fln("b.cue", 3, 1, "a"), fln("d.cue", 3, 1, "a")},
				fln("c.cue", 4, 1, "e"): {self},

				fln("d.cue", 3, 1, "a"): {self, fln("a.cue", 3, 1, "a"), fln("b.cue", 3, 1, "a"), fln("c.cue", 3, 1, "a")},
				fln("d.cue", 4, 1, "X"): {fln("d.cue", 4, 1, "f")},
				fln("d.cue", 4, 1, "f"): {self},
				fln("d.cue", 4, 1, "c"): {self},
				fln("d.cue", 5, 1, "g"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 13): {f: []string{"a"}},
				orf("a.cue", 13, 17): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
				orf("a.cue", 17, 18): {f: []string{"b", "d", "e", "f", "g"}},
				orf("a.cue", 18, 19): {e: []string{"b", "d", "e", "f", "g"}},
				orf("a.cue", 19, 21): {f: []string{"b", "d", "e", "f", "g"}},
				orf("a.cue", 21, 23): {f: []string{"c"}, e: []string{"X", "a", "b", "d"}},
				orf("a.cue", 23, 25): {f: []string{"c"}},
				orf("a.cue", 25, 26): {e: []string{"X", "a", "b", "c", "d"}},
				orf("a.cue", 30, 31): {e: []string{"X", "a", "b", "c", "d"}},
				orf("a.cue", 32, 33): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
				orf("a.cue", 33, 35): {f: []string{"b", "d", "e", "f", "g"}},
				orf("a.cue", 35, 38): {e: []string{"X", "a", "b", "d"}},
				orf("a.cue", 38, 40): {e: []string{"c"}},
				orf("a.cue", 40, 41): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},

				orf("b.cue", 10, 13): {f: []string{"a"}},
				orf("b.cue", 13, 17): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
				orf("b.cue", 17, 19): {f: []string{"b", "d", "e", "f", "g"}},
				orf("b.cue", 19, 21): {f: []string{"c"}, e: []string{"a", "b"}},
				orf("b.cue", 21, 23): {f: []string{"c"}},
				orf("b.cue", 23, 24): {e: []string{"a", "b", "c"}},
				orf("b.cue", 29, 30): {e: []string{"a", "b", "c"}},
				orf("b.cue", 31, 32): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},

				orf("c.cue", 10, 13): {f: []string{"a"}},
				orf("c.cue", 13, 17): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
				orf("c.cue", 17, 19): {f: []string{"b", "d", "e", "f", "g"}},
				orf("c.cue", 19, 22): {e: []string{"a", "e"}},
				orf("c.cue", 24, 25): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},

				orf("d.cue", 10, 13): {f: []string{"a"}},
				orf("d.cue", 13, 17): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
				orf("d.cue", 17, 18): {f: []string{"b", "d", "e", "f", "g"}},
				orf("d.cue", 18, 19): {e: []string{"b", "d", "e", "f", "g"}},
				orf("d.cue", 19, 21): {f: []string{"b", "d", "e", "f", "g"}},
				orf("d.cue", 21, 23): {f: []string{"c"}, e: []string{"X", "a", "f", "g"}},
				orf("d.cue", 23, 25): {f: []string{"c"}},
				orf("d.cue", 25, 26): {e: []string{"X", "a", "c", "f", "g"}},
				orf("d.cue", 27, 28): {e: []string{"X", "a", "c", "f", "g"}},
				orf("d.cue", 29, 30): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
				orf("d.cue", 30, 32): {f: []string{"b", "d", "e", "f", "g"}},
				orf("d.cue", 32, 35): {f: []string{"c"}, e: []string{"X", "a", "f", "g"}},
				orf("d.cue", 35, 36): {f: []string{"b", "d", "e", "f", "g"}, e: []string{"a"}},
			},
		},

		{
			name: "Resolve_Import",
			archive: `-- a.cue --
package a

x: 12
-- b.cue --
package b

import "a"

y: a
z: y.x
-- c.cue --
package a
`,
			expectDefinitions: map[position][]position{
				fln("b.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a"), fln("c.cue", 1, 3, "a")},
				fln("b.cue", 5, 1, "a"):   {fln("b.cue", 3, 1, `"a"`)},
				fln("b.cue", 6, 1, "y"):   {fln("b.cue", 5, 1, "y")},
				fln("b.cue", 6, 1, "x"):   {fln("a.cue", 3, 1, "x")},

				fln("a.cue", 1, 3, "a"): {self, fln("c.cue", 1, 3, "a")},
				fln("b.cue", 1, 1, "b"): {self},
				fln("c.cue", 1, 3, "a"): {self, fln("a.cue", 1, 3, "a")},

				fln("a.cue", 3, 1, "x"): {self},

				fln("b.cue", 5, 1, "y"): {self},
				fln("b.cue", 6, 1, "z"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 13): {f: []string{"x"}},
				orf("a.cue", 13, 14): {e: []string{"x"}},
				orf("a.cue", 16, 17): {e: []string{"x"}},

				orf("b.cue", 10, 18): {f: []string{"y", "z"}},
				orf("b.cue", 22, 25): {f: []string{"y", "z"}},
				orf("b.cue", 25, 28): {f: []string{"x"}, e: []string{"a", "y", "z"}},
				orf("b.cue", 28, 30): {f: []string{"y", "z"}},
				orf("b.cue", 30, 33): {e: []string{"a", "y", "z"}},
				orf("b.cue", 33, 35): {e: []string{"x"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("b.cue", 3, 1, `"a"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"a": {"b"},
			},
		},

		{
			name: "Resolve_Import_Unused",
			archive: `-- a.cue --
package a
-- b.cue --
package b

import "a"
`,
			expectDefinitions: map[position][]position{
				fln("b.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a")},

				fln("a.cue", 1, 3, "a"): {self},
				fln("b.cue", 1, 1, "b"): {self},
			},
			importedBy: map[string][]string{
				"a": {"b"},
			},
		},

		{
			name: "Resolve_Import_Embed",
			archive: `-- a.cue --
package a
-- b.cue --
package b

import "a"

y: z(a)
-- c.cue --
package a
-- d.cue --
package d

import x "a"
import "a"

y: a / true
`,
			expectDefinitions: map[position][]position{
				fln("b.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a"), fln("c.cue", 1, 3, "a")},
				fln("b.cue", 5, 1, "a"):   {fln("b.cue", 3, 1, `"a"`)},

				fln("d.cue", 3, 1, "x"):   {fln("a.cue", 1, 3, "a"), fln("c.cue", 1, 3, "a")},
				fln("d.cue", 4, 1, `"a"`): {fln("a.cue", 1, 3, "a"), fln("c.cue", 1, 3, "a")},
				fln("d.cue", 6, 1, "a"):   {fln("d.cue", 3, 1, "x"), fln("d.cue", 4, 1, `"a"`)},

				fln("a.cue", 1, 3, "a"): {self, fln("c.cue", 1, 3, "a")},
				fln("b.cue", 1, 1, "b"): {self},
				fln("c.cue", 1, 3, "a"): {self, fln("a.cue", 1, 3, "a")},
				fln("d.cue", 1, 1, "d"): {self},

				fln("b.cue", 5, 1, "y"): {self},
				fln("d.cue", 6, 1, "y"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("b.cue", 10, 18): {f: []string{"y"}},
				orf("b.cue", 22, 25): {f: []string{"y"}},
				orf("b.cue", 25, 31): {e: []string{"a", "y"}},

				orf("d.cue", 10, 18): {f: []string{"y"}},
				orf("d.cue", 24, 31): {f: []string{"y"}},
				orf("d.cue", 35, 38): {f: []string{"y"}},
				orf("d.cue", 38, 43): {e: []string{"a", "x", "y"}},
				orf("d.cue", 47, 48): {e: []string{"a", "x", "y"}},
			},

			expectUsagesExtra: map[position]map[bool][]position{
				fln("b.cue", 3, 1, `"a"`): {true: []position{self}},
				fln("d.cue", 3, 1, "x"):   {true: []position{self, fln("d.cue", 4, 1, `"a"`)}},
				fln("d.cue", 4, 1, `"a"`): {true: []position{self, fln("d.cue", 3, 1, "x")}},
			},
			importedBy: map[string][]string{
				"a": {"b", "d"},
			},
		},

		{
			name: "Resolve_Import_Repeated",
			archive: `-- a.cue --
package a

x: 12
-- b.cue --
package b

import "a"

y: a
-- c.cue --
package b

import "a"

z: a.x & y.x
`,
			expectDefinitions: map[position][]position{
				fln("b.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a")},
				fln("b.cue", 5, 1, "a"):   {fln("b.cue", 3, 1, `"a"`)},

				fln("c.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a")},

				fln("c.cue", 5, 1, "a"): {fln("c.cue", 3, 1, `"a"`)},
				fln("c.cue", 5, 1, "x"): {fln("a.cue", 3, 1, "x")},
				fln("c.cue", 5, 1, "y"): {fln("b.cue", 5, 1, "y")},
				fln("c.cue", 5, 2, "x"): {fln("a.cue", 3, 1, "x")},

				fln("a.cue", 1, 3, "a"): {self},
				fln("b.cue", 1, 1, "b"): {self, fln("c.cue", 1, 1, "b")},
				fln("c.cue", 1, 1, "b"): {self, fln("b.cue", 1, 1, "b")},

				fln("a.cue", 3, 1, "x"): {self},

				fln("b.cue", 5, 1, "y"): {self},
				fln("c.cue", 5, 1, "z"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 13): {f: []string{"x"}},
				orf("a.cue", 13, 14): {e: []string{"x"}},
				orf("a.cue", 16, 17): {e: []string{"x"}},

				orf("b.cue", 10, 18): {f: []string{"y", "z"}},
				orf("b.cue", 22, 25): {f: []string{"y", "z"}},
				orf("b.cue", 25, 28): {f: []string{"x"}, e: []string{"a", "y"}},

				orf("c.cue", 10, 18): {f: []string{"y", "z"}},
				orf("c.cue", 22, 25): {f: []string{"y", "z"}},
				orf("c.cue", 25, 28): {e: []string{"a", "z"}},
				orf("c.cue", 28, 30): {e: []string{"x"}},
				orf("c.cue", 30, 34): {e: []string{"a", "z"}},
				orf("c.cue", 34, 36): {e: []string{"x"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("b.cue", 3, 1, `"a"`): {true: []position{self}},
				fln("c.cue", 3, 1, `"a"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"a": {"b"},
			},
		},

		{
			name: "Resolve_Import_Chain",
			archive: `-- a.cue --
package a

o: x: y: z: 12
-- b.cue --
package b

import "a"

o: a.o.x
-- c.cue --
package c

import "b"

o: b.o.y
-- d.cue --
package d

import "c"

o: c.o.z
`,
			expectDefinitions: map[position][]position{
				fln("b.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a")},
				fln("b.cue", 5, 1, "a"):   {fln("b.cue", 3, 1, `"a"`)},
				fln("b.cue", 5, 2, "o"):   {fln("a.cue", 3, 1, "o")},
				fln("b.cue", 5, 1, "x"):   {fln("a.cue", 3, 1, "x")},

				fln("c.cue", 3, 1, `"b"`): {fln("b.cue", 1, 1, "b")},
				fln("c.cue", 5, 1, "b"):   {fln("c.cue", 3, 1, `"b"`)},
				fln("c.cue", 5, 2, "o"):   {fln("b.cue", 5, 1, "o")},
				fln("c.cue", 5, 1, "y"):   {fln("a.cue", 3, 1, "y")},

				fln("d.cue", 3, 1, `"c"`): {fln("c.cue", 1, 2, "c")},
				fln("d.cue", 5, 1, "c"):   {fln("d.cue", 3, 1, `"c"`)},
				fln("d.cue", 5, 2, "o"):   {fln("c.cue", 5, 1, "o")},
				fln("d.cue", 5, 1, "z"):   {fln("a.cue", 3, 1, "z")},

				fln("a.cue", 1, 3, "a"): {self},
				fln("a.cue", 3, 1, "o"): {self},
				fln("a.cue", 3, 1, "x"): {self},
				fln("a.cue", 3, 1, "y"): {self},
				fln("a.cue", 3, 1, "z"): {self},

				fln("b.cue", 1, 1, "b"): {self},
				fln("b.cue", 5, 1, "o"): {self},

				fln("c.cue", 1, 2, "c"): {self},
				fln("c.cue", 5, 1, "o"): {self},

				fln("d.cue", 1, 1, "d"): {self},
				fln("d.cue", 5, 1, "o"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 13): {f: []string{"o"}},
				orf("a.cue", 13, 14): {f: []string{"x"}, e: []string{"o"}},
				orf("a.cue", 14, 16): {f: []string{"x"}},
				orf("a.cue", 16, 17): {f: []string{"y"}, e: []string{"o", "x"}},
				orf("a.cue", 17, 19): {f: []string{"y"}},
				orf("a.cue", 19, 20): {f: []string{"z"}, e: []string{"o", "x", "y"}},
				orf("a.cue", 20, 22): {f: []string{"z"}},
				orf("a.cue", 22, 23): {e: []string{"o", "x", "y", "z"}},
				orf("a.cue", 25, 26): {e: []string{"o", "x", "y", "z"}},

				orf("b.cue", 10, 18): {f: []string{"o"}},
				orf("b.cue", 22, 25): {f: []string{"o"}},
				orf("b.cue", 25, 26): {f: []string{"y"}, e: []string{"a", "o"}},
				orf("b.cue", 26, 28): {e: []string{"a", "o"}},
				orf("b.cue", 28, 30): {e: []string{"o"}},
				orf("b.cue", 30, 32): {e: []string{"x"}},

				orf("c.cue", 10, 18): {f: []string{"o"}},
				orf("c.cue", 22, 25): {f: []string{"o"}},
				orf("c.cue", 25, 26): {f: []string{"z"}, e: []string{"b", "o"}},
				orf("c.cue", 26, 28): {e: []string{"b", "o"}},
				orf("c.cue", 28, 30): {e: []string{"o"}},
				orf("c.cue", 30, 32): {e: []string{"y"}},

				orf("d.cue", 10, 18): {f: []string{"o"}},
				orf("d.cue", 22, 25): {f: []string{"o"}},
				orf("d.cue", 25, 28): {e: []string{"c", "o"}},
				orf("d.cue", 28, 30): {e: []string{"o"}},
				orf("d.cue", 30, 32): {e: []string{"z"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("b.cue", 3, 1, `"a"`): {true: []position{self}},
				fln("c.cue", 3, 1, `"b"`): {true: []position{self}},
				fln("d.cue", 3, 1, `"c"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"a": {"b"},
				"b": {"c"},
				"c": {"d"},
			},
		},
	}.run(t)
}

func TestEvalFields(t *testing.T) {
	testCases{
		{
			name: "Fields",
			archive: `-- a.cue --
x: x: x: 3
x: x: x: 4
x: y
y: x: z
z: x: 5
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "y"): {ln(4, 1, "y")},
				ln(4, 1, "z"): {ln(5, 1, "z")},

				ln(1, 1, "x"): {self, ln(2, 1, "x"), ln(3, 1, "x")},
				ln(2, 1, "x"): {self, ln(1, 1, "x"), ln(3, 1, "x")},
				ln(3, 1, "x"): {self, ln(1, 1, "x"), ln(2, 1, "x")},

				ln(1, 2, "x"): {self, ln(2, 2, "x"), ln(4, 1, "x")},
				ln(2, 2, "x"): {self, ln(1, 2, "x"), ln(4, 1, "x")},
				ln(4, 1, "x"): {self}, // note non-symmetric!

				ln(1, 3, "x"): {self, ln(2, 3, "x"), ln(5, 1, "x")},
				ln(2, 3, "x"): {self, ln(1, 3, "x"), ln(5, 1, "x")},
				ln(5, 1, "x"): {self}, // note non-symmetric!

				ln(4, 1, "y"): {self},
				ln(5, 1, "z"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"x", "y", "z"}},
				or1(2):     {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(3, 5):   {f: []string{"x"}},
				or1(5):     {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(6, 8):   {f: []string{"x"}},
				or1(8):     {e: []string{"x", "y", "z"}},
				or1(10):    {e: []string{"x", "y", "z"}},
				or(11, 13): {f: []string{"x", "y", "z"}},
				or1(13):    {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(14, 16): {f: []string{"x"}},
				or1(16):    {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(17, 19): {f: []string{"x"}},
				or1(19):    {e: []string{"x", "y", "z"}},
				or1(21):    {e: []string{"x", "y", "z"}},
				or(22, 24): {f: []string{"x", "y", "z"}},
				or(24, 27): {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(27, 29): {f: []string{"x", "y", "z"}},
				or1(29):    {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(30, 32): {f: []string{"x"}},
				or(32, 35): {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(35, 37): {f: []string{"x", "y", "z"}},
				or1(37):    {f: []string{"x"}, e: []string{"x", "y", "z"}},
				or(38, 40): {f: []string{"x"}},
				or1(40):    {e: []string{"x", "y", "z"}},
				or1(42):    {e: []string{"x", "y", "z"}},
			},
		},

		{
			name: "Completions_Schema",
			archive: `-- a.cue --
#Schema: {
	foo!: int
}
x: #Schema & {
	f
}
furble: 4
`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "#Schema"): {ln(1, 1, "#Schema")},

				ln(1, 1, "#Schema"): {self},
				ln(2, 1, "foo"):     {self},
				ln(4, 1, "x"):       {self},
				ln(7, 1, "furble"):  {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 8):   {f: []string{"#Schema", "furble", "x"}},
				or(8, 12):  {f: []string{"foo"}, e: []string{"#Schema", "furble", "x"}},
				or(12, 16): {f: []string{"foo"}},
				or(17, 22): {e: []string{"#Schema", "foo", "furble", "x"}},
				or1(22):    {f: []string{"foo"}, e: []string{"#Schema", "furble", "x"}},
				or(24, 26): {f: []string{"#Schema", "furble", "x"}},
				or(26, 35): {f: []string{"foo"}, e: []string{"#Schema", "furble", "x"}},
				or(35, 37): {e: []string{"#Schema", "furble", "x"}},
				or(37, 43): {f: []string{"foo"}, e: []string{"#Schema", "furble", "x"}},
				or(44, 51): {f: []string{"#Schema", "furble", "x"}},
				or1(51):    {e: []string{"#Schema", "furble", "x"}},
				or1(53):    {e: []string{"#Schema", "furble", "x"}},
			},
		},

		{
			name: "Completions_SchemaInner",
			archive: `-- a.cue --
#Schema: {
	foo?: #Foo
}

#Foo: {
	bar?: int
}

something: #Schema
something: {
	foo: {
		b
	}
}`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#Foo"):    {ln(5, 1, "#Foo")},
				ln(9, 1, "#Schema"): {ln(1, 1, "#Schema")},

				ln(1, 1, "#Schema"):    {self},
				ln(2, 1, "foo"):        {self},
				ln(5, 1, "#Foo"):       {self},
				ln(6, 1, "bar"):        {self},
				ln(9, 1, "something"):  {self, ln(10, 1, "something")},
				ln(10, 1, "something"): {self, ln(9, 1, "something")},
				ln(11, 1, "foo"):       {self, ln(2, 1, "foo")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 8):   {f: []string{"#Foo", "#Schema", "something"}},
				or(8, 12):  {f: []string{"foo"}, e: []string{"#Foo", "#Schema", "something"}},
				or(12, 16): {f: []string{"foo"}},
				or(17, 23): {f: []string{"bar"}, e: []string{"#Foo", "#Schema", "foo", "something"}},
				or1(23):    {f: []string{"foo"}, e: []string{"#Foo", "#Schema", "something"}},
				or(25, 31): {f: []string{"#Foo", "#Schema", "something"}},
				or(31, 35): {f: []string{"bar"}, e: []string{"#Foo", "#Schema", "something"}},
				or(35, 39): {f: []string{"bar"}},
				or(40, 45): {e: []string{"#Foo", "#Schema", "bar", "something"}},
				or1(45):    {f: []string{"bar"}, e: []string{"#Foo", "#Schema", "something"}},
				or(47, 58): {f: []string{"#Foo", "#Schema", "something"}},
				or(58, 67): {f: []string{"foo"}, e: []string{"#Foo", "#Schema", "something"}},
				or(67, 77): {f: []string{"#Foo", "#Schema", "something"}},
				or(77, 81): {f: []string{"foo"}, e: []string{"#Foo", "#Schema", "something"}},
				or(81, 85): {f: []string{"foo"}},
				or(85, 94): {f: []string{"bar"}, e: []string{"#Foo", "#Schema", "foo", "something"}},
				or1(95):    {f: []string{"foo"}, e: []string{"#Foo", "#Schema", "something"}},
			},
		},

		{
			// self within an operand of an expression, and within a
			// comprehension's clauses and body, refers to the innermost
			// enclosing struct literal, exactly as a bare self does.
			name: "Self_Expression",
			archive: `-- a.cue --
@experiment(aliasv2)
x: {
	a: 1
	b: self.a + 1
}
c: self.x.a + 1
y: {
	items: {k: 1}
	for k, v in self.items {
		("n" + k): v + len(self.items)
	}
}
`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "self"): {ln(2, 1, "x")},
				ln(4, 1, "a"):    {ln(3, 1, "a")},

				ln(6, 1, "self"): {},
				ln(6, 1, "x"):    {ln(2, 1, "x")},
				ln(6, 1, "a"):    {ln(3, 1, "a")},

				ln(9, 1, "self"):  {ln(7, 1, "y")},
				ln(9, 1, "items"): {ln(8, 1, "items")},

				ln(10, 1, "k"):     {ln(9, 1, "k")},
				ln(10, 1, "v"):     {ln(9, 1, "v")},
				ln(10, 1, "self"):  {ln(7, 1, "y")},
				ln(10, 1, "items"): {ln(8, 1, "items")},

				ln(2, 1, "x"):     {self},
				ln(3, 1, "a"):     {self},
				ln(4, 1, "b"):     {self},
				ln(6, 1, "c"):     {self},
				ln(7, 1, "y"):     {self},
				ln(8, 1, "items"): {self},
				ln(8, 1, "k"):     {self},
				ln(9, 1, "k"):     {self},
				ln(9, 1, "v"):     {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 23):   {f: []string{"c", "x", "y"}},
				or(23, 27):   {f: []string{"a", "b"}, e: []string{"c", "x", "y"}},
				or(27, 29):   {f: []string{"a", "b"}},
				or1(29):      {e: []string{"a", "b", "c", "x", "y"}},
				or1(31):      {e: []string{"a", "b", "c", "x", "y"}},
				or1(32):      {f: []string{"a", "b"}, e: []string{"c", "x", "y"}},
				or(33, 35):   {f: []string{"a", "b"}},
				or(35, 41):   {e: []string{"a", "b", "c", "x", "y"}},
				or(41, 43):   {e: []string{"a", "b"}},
				or(43, 45):   {e: []string{"a", "b", "c", "x", "y"}},
				or1(46):      {e: []string{"a", "b", "c", "x", "y"}},
				or1(47):      {f: []string{"a", "b"}, e: []string{"c", "x", "y"}},
				or(49, 51):   {f: []string{"c", "x", "y"}},
				or(51, 59):   {e: []string{"c", "x", "y"}},
				or(59, 61):   {e: []string{"a", "b"}},
				or(61, 63):   {e: []string{"c", "x", "y"}},
				or1(64):      {e: []string{"c", "x", "y"}},
				or(65, 67):   {f: []string{"c", "x", "y"}},
				or(67, 71):   {f: []string{"items"}, e: []string{"c", "x", "y"}},
				or(71, 77):   {f: []string{"items"}},
				or(77, 79):   {f: []string{"k"}, e: []string{"c", "items", "x", "y"}},
				or(79, 81):   {f: []string{"k"}},
				or1(81):      {e: []string{"c", "items", "k", "x", "y"}},
				or1(83):      {e: []string{"c", "items", "k", "x", "y"}},
				or(85, 90):   {f: []string{"items"}, e: []string{"c", "x", "y"}},
				or1(92):      {e: []string{"c", "items", "x", "y"}},
				or(95, 98):   {e: []string{"c", "items", "k", "x", "y"}},
				or(98, 103):  {e: []string{"c", "items", "x", "y"}},
				or(103, 109): {e: []string{"items"}},
				or(109, 113): {f: []string{"items"}, e: []string{"c", "items", "k", "v", "x", "y"}},
				or1(113):     {f: []string{"items"}},
				or1(117):     {e: []string{"c", "items", "k", "v", "x", "y"}},
				or(120, 122): {e: []string{"c", "items", "k", "v", "x", "y"}},
				or(123, 137): {e: []string{"c", "items", "k", "v", "x", "y"}},
				or(137, 143): {e: []string{"items"}},
				or1(143):     {e: []string{"c", "items", "k", "v", "x", "y"}},
				or(144, 146): {f: []string{"items"}, e: []string{"c", "items", "k", "v", "x", "y"}},
				or1(147):     {f: []string{"items"}, e: []string{"c", "x", "y"}},
			},
		},

		{
			// The blank identifier binds nothing: neither part of a
			// postfix alias nor a comprehension's key, so a _ elsewhere
			// keeps meaning top rather than resolving to them.
			name: "AliasV2_Blank",
			archive: `-- a.cue --
@experiment(aliasv2)
a: [_]~(_, V): {
	x: V.y
	y: 5
}
a: b: _
c: {for _, v in [1] {d: _}}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "_"): {},
				ln(2, 2, "_"): {},
				ln(3, 1, "V"): {ln(2, 1, "V")},
				ln(3, 1, "y"): {ln(4, 1, "y")},
				ln(6, 1, "_"): {},
				ln(7, 1, "_"): {},
				ln(7, 2, "_"): {},

				ln(2, 1, "a"): {self, ln(6, 1, "a")},
				ln(2, 1, "V"): {self},
				ln(3, 1, "x"): {self},
				ln(4, 1, "y"): {self},
				ln(6, 1, "a"): {self, ln(2, 1, "a")},
				ln(6, 1, "b"): {self},
				ln(7, 1, "c"): {self},
				ln(7, 1, "v"): {self},
				ln(7, 1, "d"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 23): {f: []string{"a", "c"}},
				or1(23):    {f: []string{"b"}, e: []string{"a", "c"}},
				or1(24):    {f: []string{"b"}},
				or(25, 27): {e: []string{"V", "a", "c"}},
				or(32, 34): {e: []string{"V", "a", "c"}},
				or(35, 39): {f: []string{"x", "y"}, e: []string{"V", "a", "c"}},
				or(39, 41): {f: []string{"x", "y"}},
				or(41, 44): {e: []string{"V", "a", "c", "x", "y"}},
				or(44, 46): {e: []string{"x", "y"}},
				or1(46):    {f: []string{"x", "y"}, e: []string{"V", "a", "c"}},
				or(47, 49): {f: []string{"x", "y"}},
				or1(49):    {e: []string{"V", "a", "c", "x", "y"}},
				or1(51):    {e: []string{"V", "a", "c", "x", "y"}},
				or1(52):    {f: []string{"x", "y"}, e: []string{"V", "a", "c"}},
				or(54, 56): {f: []string{"a", "c"}},
				or1(56):    {f: []string{"b"}, e: []string{"a", "c"}},
				or(57, 59): {f: []string{"b"}},
				or(59, 62): {e: []string{"a", "b", "c"}},
				or(62, 64): {f: []string{"a", "c"}},
				or(64, 73): {f: []string{"d"}, e: []string{"a", "c"}},
				or(75, 79): {e: []string{"a", "c"}},
				or(80, 82): {e: []string{"a", "c"}},
				or1(82):    {f: []string{"d"}, e: []string{"a", "c", "v"}},
				or(83, 85): {f: []string{"d"}},
				or(85, 88): {e: []string{"a", "c", "d", "v"}},
			},
		},

		{
			name: "Self_Simple",
			archive: `-- a.cue --
@experiment(aliasv2)
x: y: 3
x: z: self.y

a: {
    b: {
        c: self.d
        d: 1
    }
    d: self
}
e: self
`,
			expectDefinitions: map[position][]position{
				ln(3, 1, "self"): {ln(2, 1, "x"), ln(3, 1, "x")},
				ln(3, 1, "y"):    {ln(2, 1, "y")},

				ln(7, 1, "self"): {ln(6, 1, "b")},
				ln(7, 1, "d"):    {ln(8, 1, "d")},

				ln(10, 1, "self"): {ln(5, 1, "a")},
				ln(12, 1, "self"): {},

				ln(2, 1, "x"):  {self, ln(3, 1, "x")},
				ln(2, 1, "y"):  {self},
				ln(3, 1, "x"):  {self, ln(2, 1, "x")},
				ln(3, 1, "z"):  {self},
				ln(5, 1, "a"):  {self},
				ln(6, 1, "b"):  {self},
				ln(7, 1, "c"):  {self},
				ln(8, 1, "d"):  {self},
				ln(10, 1, "d"): {self},
				ln(12, 1, "e"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 23):   {f: []string{"a", "e", "x"}},
				or1(23):      {f: []string{"y", "z"}, e: []string{"a", "e", "x"}},
				or(24, 26):   {f: []string{"y", "z"}},
				or1(26):      {e: []string{"a", "e", "x", "y"}},
				or1(28):      {e: []string{"a", "e", "x", "y"}},
				or(29, 31):   {f: []string{"a", "e", "x"}},
				or1(31):      {f: []string{"y", "z"}, e: []string{"a", "e", "x"}},
				or(32, 34):   {f: []string{"y", "z"}},
				or(34, 40):   {e: []string{"a", "e", "x", "z"}},
				or(40, 42):   {e: []string{"y", "z"}},
				or(42, 45):   {f: []string{"a", "e", "x"}},
				or(45, 52):   {f: []string{"b", "d"}, e: []string{"a", "e", "x"}},
				or(52, 54):   {f: []string{"b", "d"}},
				or(54, 65):   {f: []string{"c", "d"}, e: []string{"a", "b", "d", "e", "x"}},
				or(65, 67):   {f: []string{"c", "d"}},
				or(67, 73):   {e: []string{"a", "b", "c", "d", "e", "x"}},
				or(73, 75):   {e: []string{"c", "d"}},
				or(75, 83):   {f: []string{"c", "d"}, e: []string{"a", "b", "d", "e", "x"}},
				or(83, 85):   {f: []string{"c", "d"}},
				or1(85):      {e: []string{"a", "b", "c", "d", "e", "x"}},
				or1(87):      {e: []string{"a", "b", "c", "d", "e", "x"}},
				or(88, 93):   {f: []string{"c", "d"}, e: []string{"a", "b", "d", "e", "x"}},
				or(94, 98):   {f: []string{"b", "d"}, e: []string{"a", "e", "x"}},
				or(98, 100):  {f: []string{"b", "d"}},
				or(100, 106): {f: []string{"b", "d"}, e: []string{"a", "b", "d", "e", "x"}},
				or1(106):     {f: []string{"b", "d"}, e: []string{"a", "e", "x"}},
				or(108, 110): {f: []string{"a", "e", "x"}},
				or(110, 116): {f: []string{"a", "e", "x"}, e: []string{"a", "e", "x"}},
			},
		},

		{
			name: "Self_List",
			archive: `-- a.cue --
@experiment(aliasv2)
f: [ 1, 2, self[0] ]
let X = self
g: h: X.f[0]
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "self"): {ln(2, 1, "f")},
				ln(2, 1, "0]"):   {ln(2, 1, "1")},
				ln(4, 1, "X"):    {ln(3, 1, "X")},
				ln(4, 1, "f"):    {ln(2, 1, "f")},
				ln(4, 1, "0]"):   {ln(2, 1, "1")},

				ln(2, 1, "f"): {self},
				ln(3, 1, "X"): {self},
				ln(4, 1, "g"): {self},
				ln(4, 1, "h"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 23): {f: []string{"f", "g"}},
				or(23, 26): {e: []string{"X", "f", "g"}},
				or(27, 29): {e: []string{"X", "f", "g"}},
				or(30, 37): {e: []string{"X", "f", "g"}},
				or(40, 42): {e: []string{"X", "f", "g"}},
				or(42, 50): {f: []string{"f", "g"}},
				or(50, 55): {f: []string{"f", "g"}, e: []string{"X", "f", "g"}},
				or(55, 57): {f: []string{"f", "g"}},
				or1(57):    {f: []string{"h"}, e: []string{"X", "f", "g"}},
				or(58, 60): {f: []string{"h"}},
				or(60, 63): {e: []string{"X", "f", "g", "h"}},
				or(63, 65): {e: []string{"f", "g"}},
			},
		},

		{
			name: "Self_Self",
			archive: `-- a.cue --
@experiment(aliasv2)
i: self: x: y: z: self
`,
			expectDefinitions: map[position][]position{
				ln(2, 2, "self"): {ln(2, 1, "self")},

				ln(2, 1, "i"):    {self},
				ln(2, 1, "self"): {self},
				ln(2, 1, "x"):    {self},
				ln(2, 1, "y"):    {self},
				ln(2, 1, "z"):    {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(20, 23): {f: []string{"i"}},
				or1(23):    {f: []string{"self"}, e: []string{"i"}},
				or(24, 29): {f: []string{"self"}},
				or1(29):    {f: []string{"x"}, e: []string{"i", "self"}},
				or(30, 32): {f: []string{"x"}},
				or1(32):    {f: []string{"y"}, e: []string{"i", "self", "x"}},
				or(33, 35): {f: []string{"y"}},
				or1(35):    {f: []string{"z"}, e: []string{"i", "self", "x", "y"}},
				or(36, 38): {f: []string{"z"}},
				or(38, 44): {f: []string{"x"}, e: []string{"i", "self", "x", "y", "z"}},
			},
		},

		{
			name: "Deep",
			archive: `-- a.cue --
a: b: c: d: e: f: f
a: b: c: d: e: f: f
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "f"): {ln(1, 1, "f"), ln(2, 1, "f")},
				ln(2, 2, "f"): {ln(2, 1, "f"), ln(1, 1, "f")},

				ln(1, 1, "a"): {self, ln(2, 1, "a")},
				ln(2, 1, "a"): {self, ln(1, 1, "a")},

				ln(1, 1, "b"): {self, ln(2, 1, "b")},
				ln(2, 1, "b"): {self, ln(1, 1, "b")},

				ln(1, 1, "c"): {self, ln(2, 1, "c")},
				ln(2, 1, "c"): {self, ln(1, 1, "c")},

				ln(1, 1, "d"): {self, ln(2, 1, "d")},
				ln(2, 1, "d"): {self, ln(1, 1, "d")},

				ln(1, 1, "e"): {self, ln(2, 1, "e")},
				ln(2, 1, "e"): {self, ln(1, 1, "e")},

				ln(1, 1, "f"): {self, ln(2, 1, "f")},
				ln(2, 1, "f"): {self, ln(1, 1, "f")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"a"}},
				or1(2):     {f: []string{"b"}, e: []string{"a"}},
				or(3, 5):   {f: []string{"b"}},
				or1(5):     {f: []string{"c"}, e: []string{"a", "b"}},
				or(6, 8):   {f: []string{"c"}},
				or1(8):     {f: []string{"d"}, e: []string{"a", "b", "c"}},
				or(9, 11):  {f: []string{"d"}},
				or1(11):    {f: []string{"e"}, e: []string{"a", "b", "c", "d"}},
				or(12, 14): {f: []string{"e"}},
				or1(14):    {f: []string{"f"}, e: []string{"a", "b", "c", "d", "e"}},
				or(15, 17): {f: []string{"f"}},
				or(17, 20): {e: []string{"a", "b", "c", "d", "e", "f"}},
				or(20, 22): {f: []string{"a"}},
				or1(22):    {f: []string{"b"}, e: []string{"a"}},
				or(23, 25): {f: []string{"b"}},
				or1(25):    {f: []string{"c"}, e: []string{"a", "b"}},
				or(26, 28): {f: []string{"c"}},
				or1(28):    {f: []string{"d"}, e: []string{"a", "b", "c"}},
				or(29, 31): {f: []string{"d"}},
				or1(31):    {f: []string{"e"}, e: []string{"a", "b", "c", "d"}},
				or(32, 34): {f: []string{"e"}},
				or1(34):    {f: []string{"f"}, e: []string{"a", "b", "c", "d", "e"}},
				or(35, 37): {f: []string{"f"}},
				or(37, 40): {e: []string{"a", "b", "c", "d", "e", "f"}},
			},
		},
	}.run(t)
}

func TestEvalTryElse(t *testing.T) {
	testCases{
		{
			name: "Comprehension_Try_Struct",
			archive: `-- a.cue --
@experiment(try)
a: b: 5
c: {
	try {
		d: a?
		e: a.b?
		f: a?.b
		g: a?.b?
		h: b?
	}
}
`,
			expectDefinitions: map[position][]position{
				ln(5, 1, "a"): {ln(2, 1, "a")},

				ln(6, 1, "a"): {ln(2, 1, "a")},
				ln(6, 1, "b"): {ln(2, 1, "b")},

				ln(7, 1, "a"): {ln(2, 1, "a")},
				ln(7, 1, "b"): {ln(2, 1, "b")},

				ln(8, 1, "a"): {ln(2, 1, "a")},
				ln(8, 1, "b"): {ln(2, 1, "b")},

				ln(2, 1, "a"): {self},
				ln(2, 1, "b"): {self},
				ln(3, 1, "c"): {self},
				ln(5, 1, "d"): {self},
				ln(6, 1, "e"): {self},
				ln(7, 1, "f"): {self},
				ln(8, 1, "g"): {self},
				ln(9, 1, "h"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(16, 19): {f: []string{"a", "c"}},
				or1(19):    {f: []string{"b"}, e: []string{"a", "c"}},
				or(20, 22): {f: []string{"b"}},
				or1(22):    {e: []string{"a", "b", "c"}},
				or1(24):    {e: []string{"a", "b", "c"}},
				or(25, 27): {f: []string{"a", "c"}},
				or(27, 39): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(39, 41): {f: []string{"d", "e", "f", "g", "h"}},
				or(41, 44): {f: []string{"b"}, e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or1(44):    {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(45, 47): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(47, 49): {f: []string{"d", "e", "f", "g", "h"}},
				or(49, 52): {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(52, 54): {e: []string{"b"}},
				or1(54):    {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(55, 57): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(57, 59): {f: []string{"d", "e", "f", "g", "h"}},
				or(59, 63): {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(63, 65): {e: []string{"b"}},
				or(65, 67): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(67, 69): {f: []string{"d", "e", "f", "g", "h"}},
				or(69, 73): {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(73, 75): {e: []string{"b"}},
				or1(75):    {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(76, 78): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(78, 80): {f: []string{"d", "e", "f", "g", "h"}},
				or(80, 84): {e: []string{"a", "c", "d", "e", "f", "g", "h"}},
				or(84, 86): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or1(87):    {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
			},
		},

		{
			name: "Comprehension_Try_Assignment",
			archive: `-- a.cue --
@experiment(try)
a: b: 5
c: {
	try x = a? {
		d: x
	}
	try x = a.b? {
		e: x
	}
	try x = a?.b {
		f: x
	}
	try x = a?.b? {
		g: x
	}
	try x = b? {
		h: x
	}
}
`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "a"): {ln(2, 1, "a")},
				ln(5, 1, "x"): {ln(4, 1, "x")},

				ln(7, 1, "a"): {ln(2, 1, "a")},
				ln(7, 1, "b"): {ln(2, 1, "b")},
				ln(8, 1, "x"): {ln(7, 1, "x")},

				ln(10, 1, "a"): {ln(2, 1, "a")},
				ln(10, 1, "b"): {ln(2, 1, "b")},
				ln(11, 1, "x"): {ln(10, 1, "x")},

				ln(13, 1, "a"): {ln(2, 1, "a")},
				ln(13, 1, "b"): {ln(2, 1, "b")},
				ln(14, 1, "x"): {ln(13, 1, "x")},

				ln(17, 1, "x"): {ln(16, 1, "x")},

				ln(2, 1, "a"):  {self},
				ln(2, 1, "b"):  {self},
				ln(3, 1, "c"):  {self},
				ln(4, 1, "x"):  {self},
				ln(5, 1, "d"):  {self},
				ln(7, 1, "x"):  {self},
				ln(8, 1, "e"):  {self},
				ln(10, 1, "x"): {self},
				ln(11, 1, "f"): {self},
				ln(13, 1, "x"): {self},
				ln(14, 1, "g"): {self},
				ln(16, 1, "x"): {self},
				ln(17, 1, "h"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(16, 19):   {f: []string{"a", "c"}},
				or1(19):      {f: []string{"b"}, e: []string{"a", "c"}},
				or(20, 22):   {f: []string{"b"}},
				or1(22):      {e: []string{"a", "b", "c"}},
				or1(24):      {e: []string{"a", "b", "c"}},
				or(25, 27):   {f: []string{"a", "c"}},
				or(27, 35):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(37, 39):   {e: []string{"a", "c"}},
				or(39, 41):   {f: []string{"b"}, e: []string{"a", "c"}},
				or1(41):      {e: []string{"a", "c"}},
				or(42, 46):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(46, 48):   {f: []string{"d", "e", "f", "g", "h"}},
				or(48, 51):   {e: []string{"a", "c", "d", "x"}},
				or(51, 53):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(54, 59):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(61, 65):   {e: []string{"a", "c"}},
				or(65, 67):   {e: []string{"b"}},
				or1(67):      {e: []string{"a", "c"}},
				or(68, 72):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(72, 74):   {f: []string{"d", "e", "f", "g", "h"}},
				or(74, 77):   {e: []string{"a", "c", "e", "x"}},
				or(77, 79):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(80, 85):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(87, 92):   {e: []string{"a", "c"}},
				or(92, 94):   {e: []string{"b"}},
				or(94, 98):   {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(98, 100):  {f: []string{"d", "e", "f", "g", "h"}},
				or(100, 103): {e: []string{"a", "c", "f", "x"}},
				or(103, 105): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(106, 111): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(113, 118): {e: []string{"a", "c"}},
				or(118, 120): {e: []string{"b"}},
				or1(120):     {e: []string{"a", "c"}},
				or(121, 125): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(125, 127): {f: []string{"d", "e", "f", "g", "h"}},
				or(127, 130): {e: []string{"a", "c", "g", "x"}},
				or(130, 132): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(133, 138): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
				or(140, 145): {e: []string{"a", "c"}},
				or(145, 149): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or(149, 151): {f: []string{"d", "e", "f", "g", "h"}},
				or(151, 154): {e: []string{"a", "c", "h", "x"}},
				or(154, 156): {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c", "x"}},
				or1(157):     {f: []string{"d", "e", "f", "g", "h"}, e: []string{"a", "c"}},
			},
		},

		{
			// - `else` is used only with single `if` or single `try` clause
			// - `fallback` is used for everything else (multiple clauses, for clauses, combinations)
			name: "Comprehension_Else",
			archive: `-- a.cue --
@experiment(try)
let x = _
if true {
	z: _
} else {
	a: z
	b: x
}

for k, v in s {
	z: _
} fallback {
	a: k & v
	b: x
}

try k = true
let v = true {
	z: _
} fallback {
	a: k & v
	b: x
}
`,
			expectDefinitions: map[position][]position{
				ln(7, 1, "x"):  {ln(2, 1, "x")},
				ln(14, 1, "x"): {ln(2, 1, "x")},
				ln(22, 1, "x"): {ln(2, 1, "x")},

				ln(2, 1, "x"): {self},
				ln(4, 1, "z"): {self, ln(11, 1, "z"), ln(19, 1, "z")},
				ln(6, 1, "a"): {self, ln(13, 1, "a"), ln(21, 1, "a")},
				ln(7, 1, "b"): {self, ln(14, 1, "b"), ln(22, 1, "b")},

				ln(10, 1, "k"): {self},
				ln(10, 1, "v"): {self},
				ln(11, 1, "z"): {self, ln(4, 1, "z"), ln(19, 1, "z")},
				ln(13, 1, "a"): {self, ln(6, 1, "a"), ln(21, 1, "a")},
				ln(14, 1, "b"): {self, ln(7, 1, "b"), ln(22, 1, "b")},

				ln(17, 1, "k"): {self},
				ln(18, 1, "v"): {self},
				ln(19, 1, "z"): {self, ln(4, 1, "z"), ln(11, 1, "z")},
				ln(21, 1, "a"): {self, ln(6, 1, "a"), ln(13, 1, "a")},
				ln(22, 1, "b"): {self, ln(7, 1, "b"), ln(14, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(16, 25):   {f: []string{"a", "b", "z"}},
				or(25, 27):   {e: []string{"x"}},
				or(27, 30):   {f: []string{"a", "b", "z"}},
				or1(34):      {e: []string{"x"}},
				or(35, 38):   {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(38, 40):   {f: []string{"a", "b", "z"}},
				or(40, 43):   {e: []string{"x", "z"}},
				or1(43):      {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(45, 50):   {f: []string{"a", "b", "z"}},
				or(50, 53):   {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(53, 55):   {f: []string{"a", "b", "z"}},
				or(55, 58):   {e: []string{"a", "b", "x"}},
				or1(58):      {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(59, 61):   {f: []string{"a", "b", "z"}},
				or(61, 64):   {e: []string{"a", "b", "x"}},
				or1(64):      {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(66, 71):   {f: []string{"a", "b", "z"}},
				or1(73):      {e: []string{"x"}},
				or(76, 79):   {e: []string{"k", "x"}},
				or(79, 81):   {e: []string{"x"}},
				or(81, 84):   {f: []string{"a", "b", "z"}, e: []string{"k", "v", "x"}},
				or(84, 86):   {f: []string{"a", "b", "z"}},
				or(86, 89):   {e: []string{"k", "v", "x", "z"}},
				or1(89):      {f: []string{"a", "b", "z"}, e: []string{"k", "v", "x"}},
				or(91, 100):  {f: []string{"a", "b", "z"}},
				or(100, 103): {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(103, 105): {f: []string{"a", "b", "z"}},
				or(105, 112): {e: []string{"a", "b", "x"}},
				or1(112):     {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(113, 115): {f: []string{"a", "b", "z"}},
				or(115, 118): {e: []string{"a", "b", "x"}},
				or1(118):     {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(120, 125): {f: []string{"a", "b", "z"}},
				or(127, 129): {e: []string{"x"}},
				or1(133):     {e: []string{"x"}},
				or(134, 138): {e: []string{"k", "x"}},
				or(140, 142): {e: []string{"k", "x"}},
				or1(146):     {e: []string{"k", "x"}},
				or(147, 150): {f: []string{"a", "b", "z"}, e: []string{"k", "v", "x"}},
				or(150, 152): {f: []string{"a", "b", "z"}},
				or(152, 155): {e: []string{"k", "v", "x", "z"}},
				or1(155):     {f: []string{"a", "b", "z"}, e: []string{"k", "v", "x"}},
				or(157, 166): {f: []string{"a", "b", "z"}},
				or(166, 169): {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(169, 171): {f: []string{"a", "b", "z"}},
				or(171, 178): {e: []string{"a", "b", "x"}},
				or1(178):     {f: []string{"a", "b", "z"}, e: []string{"x"}},
				or(179, 181): {f: []string{"a", "b", "z"}},
				or(181, 184): {e: []string{"a", "b", "x"}},
				or1(184):     {f: []string{"a", "b", "z"}, e: []string{"x"}},
			},
		},

		{
			name: "Comprehension_Else_Scopes",
			archive: `-- a.cue --
@experiment(try)
out: {
	if true {
		x: a
		y: b
		c: _
		d: _
	} else {
		x: c
		y: d
		a: _
		b: _
	}
	b: _
	d: _
}
`,
			expectDefinitions: map[position][]position{
				ln(4, 1, "a"): {},
				ln(5, 1, "b"): {ln(12, 1, "b"), ln(14, 1, "b")},

				ln(9, 1, "c"):  {},
				ln(10, 1, "d"): {ln(7, 1, "d"), ln(15, 1, "d")},

				ln(2, 1, "out"): {self},

				ln(4, 1, "x"): {self, ln(9, 1, "x")},
				ln(5, 1, "y"): {self, ln(10, 1, "y")},
				ln(6, 1, "c"): {self},
				ln(7, 1, "d"): {self, ln(15, 1, "d")},

				ln(9, 1, "x"):  {self, ln(4, 1, "x")},
				ln(10, 1, "y"): {self, ln(5, 1, "y")},
				ln(11, 1, "a"): {self},
				ln(12, 1, "b"): {self, ln(14, 1, "b")},

				ln(14, 1, "b"): {self, ln(12, 1, "b")},
				ln(15, 1, "d"): {self, ln(7, 1, "d")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(16, 21):   {f: []string{"out"}},
				or(21, 28):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"out"}},
				or1(32):      {e: []string{"b", "d", "out"}},
				or(33, 37):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(37, 39):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(39, 42):   {e: []string{"b", "c", "d", "out", "x", "y"}},
				or(42, 44):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(44, 46):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(46, 49):   {e: []string{"b", "c", "d", "out", "x", "y"}},
				or(49, 51):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(51, 53):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(53, 56):   {e: []string{"b", "c", "d", "out", "x", "y"}},
				or(56, 58):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(58, 60):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(60, 63):   {e: []string{"b", "c", "d", "out", "x", "y"}},
				or(63, 65):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(66, 71):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"out"}},
				or(71, 75):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(75, 77):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(77, 80):   {e: []string{"a", "b", "d", "out", "x", "y"}},
				or(80, 82):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(82, 84):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(84, 87):   {e: []string{"a", "b", "d", "out", "x", "y"}},
				or(87, 89):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(89, 91):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(91, 94):   {e: []string{"a", "b", "d", "out", "x", "y"}},
				or(94, 96):   {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or(96, 98):   {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(98, 101):  {e: []string{"a", "b", "d", "out", "x", "y"}},
				or(101, 103): {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"b", "d", "out"}},
				or1(104):     {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"out"}},
				or(105, 107): {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(107, 110): {e: []string{"b", "d", "out"}},
				or1(110):     {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"out"}},
				or(111, 113): {f: []string{"a", "b", "c", "d", "x", "y"}},
				or(113, 116): {e: []string{"b", "d", "out"}},
				or1(116):     {f: []string{"a", "b", "c", "d", "x", "y"}, e: []string{"out"}},
			},
		},
	}.run(t)
}

func TestEvalFunctions(t *testing.T) {
	testCases{
		{
			name: "Func_AliasInBody",
			archive: `-- a.cue --
@experiment(functions)
a: 1
f: func(a~x: int) -> int: x + a
r: f(a: 10)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {self},
				ln(3, 1, "f"): {self},
				ln(3, 1, "a"): {self},
				ln(3, 1, "x"): {ln(3, 1, "a")},
				ln(3, 2, "x"): {ln(3, 1, "a")},
				ln(3, 2, "a"): {ln(2, 1, "a")},
				ln(4, 1, "r"): {self},
				ln(4, 1, "f"): {ln(3, 1, "f")},
				ln(4, 1, "a"): {ln(3, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"a", "f", "r"}},
				or1(25):    {e: []string{"a", "f", "r"}},
				or1(27):    {e: []string{"a", "f", "r"}},
				or(28, 30): {f: []string{"a", "f", "r"}},
				or1(30):    {e: []string{"a", "f", "r"}},
				or(40, 45): {e: []string{"a", "f", "r", "x"}},
				or(48, 60): {e: []string{"a", "f", "r", "x"}},
				or(60, 62): {f: []string{"a", "f", "r"}},
				or(62, 65): {e: []string{"a", "f", "r"}},
				or(65, 67): {e: []string{"a"}},
				or1(67):    {e: []string{"a", "f", "r"}},
				or(70, 72): {e: []string{"a", "f", "r"}},
			},
		},

		{
			name: "Func_DefaultFromEnclosingScope",
			archive: `-- a.cue --
@experiment(functions)
k: 1
f: func(a: int = k) -> int: a
r: f()
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "k"): {self},
				ln(3, 1, "f"): {self},
				ln(3, 1, "a"): {self},
				ln(3, 1, "k"): {ln(2, 1, "k")},
				ln(3, 2, "a"): {ln(3, 1, "a")},
				ln(4, 1, "r"): {self},
				ln(4, 1, "f"): {ln(3, 1, "f")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "k", "r"}},
				or1(25):    {e: []string{"f", "k", "r"}},
				or1(27):    {e: []string{"f", "k", "r"}},
				or(28, 30): {f: []string{"f", "k", "r"}},
				or1(30):    {e: []string{"f", "k", "r"}},
				or(38, 43): {e: []string{"a", "f", "k", "r"}},
				or(44, 47): {e: []string{"a", "f", "k", "r"}},
				or(50, 58): {e: []string{"a", "f", "k", "r"}},
				or(58, 60): {f: []string{"f", "k", "r"}},
				or(60, 65): {e: []string{"f", "k", "r"}},
			},
		},

		{
			// Referring to a parameter in a signature is an error, by
			// design; the reference still resolves to the parameter,
			// not to the outer field of the same name.
			name:       "Func_SiblingInConstraint",
			parseError: `cannot refer to parameter "a" in a parameter constraint or return type`,
			archive: `-- a.cue --
@experiment(functions)
a: "outer"
g: func(a: int, b: a) -> int: b
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "a"): {self},
				ln(3, 1, "g"): {self},
				ln(3, 1, "a"): {self},
				ln(3, 1, "b"): {self},
				ln(3, 2, "a"): {ln(3, 1, "a")},
				ln(3, 2, "b"): {ln(3, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"a", "g"}},
				or1(25):    {e: []string{"a", "g"}},
				or1(33):    {e: []string{"a", "g"}},
				or(34, 36): {f: []string{"a", "g"}},
				or1(36):    {e: []string{"a", "g"}},
				or(44, 49): {e: []string{"a", "b", "g"}},
				or(52, 55): {e: []string{"a", "b", "g"}},
				or(58, 66): {e: []string{"a", "b", "g"}},
			},
		},

		{
			name: "Func_BodyNotValue",
			archive: `-- a.cue --
@experiment(functions)
x: func(a: int) -> _: {b: a}
y: x.b
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "x"): {self},
				ln(2, 1, "a"): {self},
				ln(2, 1, "b"): {self},
				ln(2, 2, "a"): {ln(2, 1, "a")},
				ln(3, 1, "y"): {self},
				ln(3, 1, "x"): {ln(2, 1, "x")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"x", "y"}},
				or1(25):    {e: []string{"x", "y"}},
				or(33, 38): {e: []string{"a", "x", "y"}},
				or(41, 44): {e: []string{"a", "x", "y"}},
				or1(45):    {e: []string{"a", "x", "y"}},
				or(46, 48): {f: []string{"b"}},
				or(48, 51): {e: []string{"a", "b", "x", "y"}},
				or(52, 54): {f: []string{"x", "y"}},
				or(54, 57): {e: []string{"x", "y"}},
			},
		},

		{
			name: "Func_NestedShadowing",
			archive: `-- a.cue --
@experiment(functions)
h: func(a: int) -> _: func(a: string) -> string: a
r: h(1)("s")
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "h"): {self},
				ln(2, 1, "a"): {self},
				ln(2, 2, "a"): {self},
				ln(2, 3, "a"): {ln(2, 2, "a")},
				ln(3, 1, "r"): {self},
				ln(3, 1, "h"): {ln(2, 1, "h")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"h", "r"}},
				or1(25):    {e: []string{"h", "r"}},
				or(33, 38): {e: []string{"a", "h", "r"}},
				or(41, 45): {e: []string{"a", "h", "r"}},
				or(52, 60): {e: []string{"a", "h", "r"}},
				or(63, 74): {e: []string{"a", "h", "r"}},
				or(74, 76): {f: []string{"h", "r"}},
				or(76, 79): {e: []string{"h", "r"}},
				or(80, 82): {e: []string{"h", "r"}},
				or(85, 87): {e: []string{"h", "r"}},
			},
		},

		{
			name: "Func_CompletionPositions",
			archive: `-- a.cue --
@experiment(functions)
k: 1
f: func(a: int, b: int = k) -> int: a + b
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "k"): {self},
				ln(3, 1, "f"): {self},
				ln(3, 1, "a"): {self},
				ln(3, 1, "b"): {self},
				ln(3, 1, "k"): {ln(2, 1, "k")},
				ln(3, 2, "a"): {ln(3, 1, "a")},
				ln(3, 2, "b"): {ln(3, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "k"}},
				or1(25):    {e: []string{"f", "k"}},
				or1(27):    {e: []string{"f", "k"}},
				or(28, 30): {f: []string{"f", "k"}},
				or1(30):    {e: []string{"f", "k"}},
				or(38, 43): {e: []string{"a", "b", "f", "k"}},
				or(46, 51): {e: []string{"a", "b", "f", "k"}},
				or(52, 55): {e: []string{"a", "b", "f", "k"}},
				or(58, 70): {e: []string{"a", "b", "f", "k"}},
			},
		},

		{
			name: "Func_UnifiedLiterals",
			archive: `-- a.cue --
@experiment(functions)
#F: func(a: int) -> int
f: #F & func(a: int) -> int: a + 1
r: f(a: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#F"): {self},
				ln(2, 1, "a"):  {self},
				ln(3, 1, "f"):  {self},
				ln(3, 1, "#F"): {ln(2, 1, "#F")},
				ln(3, 1, "a"):  {self, ln(2, 1, "a")},
				ln(3, 2, "a"):  {ln(2, 1, "a"), ln(3, 1, "a")},
				ln(4, 1, "r"):  {self},
				ln(4, 1, "f"):  {ln(3, 1, "f")},
				ln(4, 1, "a"):  {ln(2, 1, "a"), ln(3, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 26): {f: []string{"#F", "f", "r"}},
				or1(26):    {e: []string{"#F", "f", "r"}},
				or(34, 39): {e: []string{"#F", "a", "f", "r"}},
				or(42, 47): {e: []string{"#F", "a", "f", "r"}},
				or(47, 49): {f: []string{"#F", "f", "r"}},
				or(49, 55): {e: []string{"#F", "f", "r"}},
				or(62, 67): {e: []string{"#F", "a", "f", "r"}},
				or(70, 80): {e: []string{"#F", "a", "f", "r"}},
				or1(81):    {e: []string{"#F", "a", "f", "r"}},
				or(82, 84): {f: []string{"#F", "f", "r"}},
				or(84, 87): {e: []string{"#F", "f", "r"}},
				or(87, 89): {e: []string{"a"}},
				or1(89):    {e: []string{"#F", "f", "r"}},
				or(91, 93): {e: []string{"#F", "f", "r"}},
			},
		},

		{
			name: "Func_AliasedLabel",
			archive: `-- a.cue --
@experiment(functions)
by: 0
scale: func(x: int, by~b: int = 2) -> int: x * b
y: scale(x: 3, by: 4)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "by"):    {self},
				ln(3, 1, "scale"): {self},
				ln(3, 1, "x"):     {self},
				ln(3, 1, "by"):    {self},
				ln(3, 2, "b"):     {ln(3, 1, "by")},
				ln(3, 2, "x"):     {ln(3, 1, "x")},
				ln(3, 3, "b"):     {ln(3, 1, "by")},
				ln(4, 1, "y"):     {self},
				ln(4, 1, "scale"): {ln(3, 1, "scale")},
				ln(4, 1, "x"):     {ln(3, 1, "x")},
				ln(4, 1, "by"):    {ln(3, 1, "by")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 26):  {f: []string{"by", "scale", "y"}},
				or1(26):     {e: []string{"by", "scale", "y"}},
				or1(28):     {e: []string{"by", "scale", "y"}},
				or(29, 35):  {f: []string{"by", "scale", "y"}},
				or1(35):     {e: []string{"by", "scale", "y"}},
				or(43, 48):  {e: []string{"b", "by", "scale", "x", "y"}},
				or(54, 59):  {e: []string{"b", "by", "scale", "x", "y"}},
				or1(60):     {e: []string{"b", "by", "scale", "x", "y"}},
				or1(62):     {e: []string{"b", "by", "scale", "x", "y"}},
				or(66, 78):  {e: []string{"b", "by", "scale", "x", "y"}},
				or(78, 80):  {f: []string{"by", "scale", "y"}},
				or(80, 87):  {e: []string{"by", "scale", "y"}},
				or(87, 89):  {e: []string{"by", "x"}},
				or1(89):     {e: []string{"by", "scale", "y"}},
				or(91, 93):  {e: []string{"by", "scale", "y"}},
				or(93, 96):  {e: []string{"by", "x"}},
				or1(96):     {e: []string{"by", "scale", "y"}},
				or(98, 100): {e: []string{"by", "scale", "y"}},
			},
		},

		{
			name: "Func_PositionalOnly",
			archive: `-- a.cue --
@experiment(functions)
f: func(_~v: int) -> int: v
r: f(v: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "f"): {self},
				ln(2, 1, "v"): {self},
				ln(2, 2, "v"): {ln(2, 1, "v")},
				ln(3, 1, "r"): {self},
				ln(3, 1, "f"): {ln(2, 1, "f")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "r"}},
				or1(25):    {e: []string{"f", "r"}},
				or(35, 40): {e: []string{"f", "r", "v"}},
				or(43, 51): {e: []string{"f", "r", "v"}},
				or(51, 53): {f: []string{"f", "r"}},
				or(53, 56): {e: []string{"f", "r"}},
				or1(58):    {e: []string{"f", "r"}},
				or(60, 62): {e: []string{"f", "r"}},
			},
		},

		{
			name: "Func_CallThroughReference",
			archive: `-- a.cue --
@experiment(functions)
g: scale
scale: func(x: int, by: int = 2) -> int: x * by
y: g(x: 3)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "g"):     {self},
				ln(2, 1, "scale"): {ln(3, 1, "scale")},
				ln(3, 1, "scale"): {self},
				ln(3, 1, "x"):     {self},
				ln(3, 1, "by"):    {self},
				ln(3, 2, "x"):     {ln(3, 1, "x")},
				ln(3, 2, "by"):    {ln(3, 1, "by")},
				ln(4, 1, "y"):     {self},
				ln(4, 1, "g"):     {ln(2, 1, "g")},
				ln(4, 1, "x"):     {ln(3, 1, "x")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"g", "scale", "y"}},
				or(25, 32): {e: []string{"g", "scale", "y"}},
				or(32, 38): {f: []string{"g", "scale", "y"}},
				or1(38):    {e: []string{"g", "scale", "y"}},
				or(46, 51): {e: []string{"by", "g", "scale", "x", "y"}},
				or(55, 60): {e: []string{"by", "g", "scale", "x", "y"}},
				or1(61):    {e: []string{"by", "g", "scale", "x", "y"}},
				or1(63):    {e: []string{"by", "g", "scale", "x", "y"}},
				or(67, 80): {e: []string{"by", "g", "scale", "x", "y"}},
				or(80, 82): {f: []string{"g", "scale", "y"}},
				or(82, 85): {e: []string{"g", "scale", "y"}},
				or(85, 87): {e: []string{"by", "x"}},
				or1(87):    {e: []string{"g", "scale", "y"}},
				or(89, 91): {e: []string{"g", "scale", "y"}},
			},
		},

		{
			name: "Func_PartialApplication",
			archive: `-- a.cue --
@experiment(functions)
scale: func(x: int, by: int = 2) -> int: x * by
p: scale(by: 3, ...)
q: p(x: 2)
q2: p(x: 2, by: 4)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "scale"): {self},
				ln(2, 1, "x"):     {self},
				ln(2, 1, "by"):    {self},
				ln(2, 2, "x"):     {ln(2, 1, "x")},
				ln(2, 2, "by"):    {ln(2, 1, "by")},
				ln(3, 1, "p"):     {self},
				ln(3, 1, "scale"): {ln(2, 1, "scale")},
				ln(3, 1, "by"):    {ln(2, 1, "by")},
				ln(4, 1, "q"):     {self},
				ln(4, 1, "p"):     {ln(3, 1, "p")},
				ln(4, 1, "x"):     {ln(2, 1, "x")},
				ln(5, 1, "q2"):    {self},
				ln(5, 1, "p"):     {ln(3, 1, "p")},
				ln(5, 1, "x"):     {ln(2, 1, "x")},
				ln(5, 1, "by"):    {ln(2, 1, "by")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 29):   {f: []string{"p", "q", "q2", "scale"}},
				or1(29):      {e: []string{"p", "q", "q2", "scale"}},
				or(37, 42):   {e: []string{"by", "p", "q", "q2", "scale", "x"}},
				or(46, 51):   {e: []string{"by", "p", "q", "q2", "scale", "x"}},
				or1(52):      {e: []string{"by", "p", "q", "q2", "scale", "x"}},
				or1(54):      {e: []string{"by", "p", "q", "q2", "scale", "x"}},
				or(58, 71):   {e: []string{"by", "p", "q", "q2", "scale", "x"}},
				or(71, 73):   {f: []string{"p", "q", "q2", "scale"}},
				or(73, 80):   {e: []string{"p", "q", "q2", "scale"}},
				or(80, 83):   {e: []string{"by", "x"}},
				or1(83):      {e: []string{"p", "q", "q2", "scale"}},
				or(85, 92):   {e: []string{"p", "q", "q2", "scale"}},
				or(92, 94):   {f: []string{"p", "q", "q2", "scale"}},
				or(94, 97):   {e: []string{"p", "q", "q2", "scale"}},
				or(97, 99):   {e: []string{"by", "x"}},
				or1(99):      {e: []string{"p", "q", "q2", "scale"}},
				or(101, 103): {e: []string{"p", "q", "q2", "scale"}},
				or(103, 106): {f: []string{"p", "q", "q2", "scale"}},
				or(106, 109): {e: []string{"p", "q", "q2", "scale"}},
				or(109, 111): {e: []string{"by", "x"}},
				or1(111):     {e: []string{"p", "q", "q2", "scale"}},
				or(113, 115): {e: []string{"p", "q", "q2", "scale"}},
				or(115, 118): {e: []string{"by", "x"}},
				or1(118):     {e: []string{"p", "q", "q2", "scale"}},
				or(120, 122): {e: []string{"p", "q", "q2", "scale"}},
			},
		},

		{
			name: "Func_PartialApplicationChain",
			archive: `-- a.cue --
@experiment(functions)
add3: func(a: int, b: int, c: int) -> int: a + b + c
p1: add3(a: 1, ...)
p2: p1(b: 2, ...)
r: p2(c: 3)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "add3"): {self},
				ln(2, 2, "a"):    {self},
				ln(2, 1, "b"):    {self},
				ln(2, 2, "c"):    {self},
				ln(2, 3, "a"):    {ln(2, 2, "a")},
				ln(2, 2, "b"):    {ln(2, 1, "b")},
				ln(2, 3, "c"):    {ln(2, 2, "c")},
				ln(3, 1, "p1"):   {self},
				ln(3, 1, "add3"): {ln(2, 1, "add3")},
				ln(3, 2, "a"):    {ln(2, 2, "a")},
				ln(4, 1, "p2"):   {self},
				ln(4, 1, "p1"):   {ln(3, 1, "p1")},
				ln(4, 1, "b"):    {ln(2, 1, "b")},
				ln(5, 1, "r"):    {self},
				ln(5, 1, "p2"):   {ln(4, 1, "p2")},
				ln(5, 1, "c"):    {ln(2, 2, "c")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 28):   {f: []string{"add3", "p1", "p2", "r"}},
				or1(28):      {e: []string{"add3", "p1", "p2", "r"}},
				or(36, 41):   {e: []string{"a", "add3", "b", "c", "p1", "p2", "r"}},
				or(44, 49):   {e: []string{"a", "add3", "b", "c", "p1", "p2", "r"}},
				or(52, 57):   {e: []string{"a", "add3", "b", "c", "p1", "p2", "r"}},
				or(60, 76):   {e: []string{"a", "add3", "b", "c", "p1", "p2", "r"}},
				or(76, 79):   {f: []string{"add3", "p1", "p2", "r"}},
				or(79, 85):   {e: []string{"add3", "p1", "p2", "r"}},
				or(85, 87):   {e: []string{"a", "b", "c"}},
				or1(87):      {e: []string{"add3", "p1", "p2", "r"}},
				or(89, 96):   {e: []string{"add3", "p1", "p2", "r"}},
				or(96, 99):   {f: []string{"add3", "p1", "p2", "r"}},
				or(99, 103):  {e: []string{"add3", "p1", "p2", "r"}},
				or(103, 105): {e: []string{"a", "b", "c"}},
				or1(105):     {e: []string{"add3", "p1", "p2", "r"}},
				or(107, 114): {e: []string{"add3", "p1", "p2", "r"}},
				or(114, 116): {f: []string{"add3", "p1", "p2", "r"}},
				or(116, 120): {e: []string{"add3", "p1", "p2", "r"}},
				or(120, 122): {e: []string{"a", "b", "c"}},
				or1(122):     {e: []string{"add3", "p1", "p2", "r"}},
				or(124, 126): {e: []string{"add3", "p1", "p2", "r"}},
			},
		},

		{
			name: "Func_PartialApplicationInline",
			archive: `-- a.cue --
@experiment(functions)
add3: func(a: int, b: int, c: int) -> int: a + b + c
y: add3(a: 1, ...)(b: 2, c: 3)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "add3"): {self},
				ln(2, 2, "a"):    {self},
				ln(2, 1, "b"):    {self},
				ln(2, 2, "c"):    {self},
				ln(2, 3, "a"):    {ln(2, 2, "a")},
				ln(2, 2, "b"):    {ln(2, 1, "b")},
				ln(2, 3, "c"):    {ln(2, 2, "c")},
				ln(3, 1, "y"):    {self},
				ln(3, 1, "add3"): {ln(2, 1, "add3")},
				ln(3, 2, "a"):    {ln(2, 2, "a")},
				ln(3, 1, "b"):    {ln(2, 1, "b")},
				ln(3, 1, "c"):    {ln(2, 2, "c")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 28):   {f: []string{"add3", "y"}},
				or1(28):      {e: []string{"add3", "y"}},
				or(36, 41):   {e: []string{"a", "add3", "b", "c", "y"}},
				or(44, 49):   {e: []string{"a", "add3", "b", "c", "y"}},
				or(52, 57):   {e: []string{"a", "add3", "b", "c", "y"}},
				or(60, 76):   {e: []string{"a", "add3", "b", "c", "y"}},
				or(76, 78):   {f: []string{"add3", "y"}},
				or(78, 84):   {e: []string{"add3", "y"}},
				or(84, 86):   {e: []string{"a", "b", "c"}},
				or1(86):      {e: []string{"add3", "y"}},
				or(88, 95):   {e: []string{"add3", "y"}},
				or(95, 97):   {e: []string{"a", "b", "c"}},
				or1(97):      {e: []string{"add3", "y"}},
				or(99, 101):  {e: []string{"add3", "y"}},
				or(101, 103): {e: []string{"a", "b", "c"}},
				or1(103):     {e: []string{"add3", "y"}},
				or(105, 107): {e: []string{"add3", "y"}},
			},
		},

		{
			name: "Func_ParenthesizedLiteralCall",
			archive: `-- a.cue --
@experiment(functions)
y: (func(a: int) -> int: a)(a: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "y"): {self},
				ln(2, 1, "a"): {self},
				ln(2, 2, "a"): {ln(2, 1, "a")},
				ln(2, 3, "a"): {ln(2, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"y"}},
				or(25, 27): {e: []string{"y"}},
				or(34, 39): {e: []string{"a", "y"}},
				or(42, 50): {e: []string{"a", "y"}},
				or1(50):    {e: []string{"y"}},
				or(51, 53): {e: []string{"a"}},
				or1(53):    {e: []string{"y"}},
				or(55, 57): {e: []string{"y"}},
			},
		},

		{
			name: "Func_DefaultReference",
			archive: `-- a.cue --
@experiment(functions)
factor: 2
scale: func(x: int, by: int = factor) -> int: x * by
y: scale(x: 3)
z: scale(x: 3, by: 5)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "factor"): {self},
				ln(3, 1, "scale"):  {self},
				ln(3, 1, "x"):      {self},
				ln(3, 1, "by"):     {self},
				ln(3, 1, "factor"): {ln(2, 1, "factor")},
				ln(3, 2, "x"):      {ln(3, 1, "x")},
				ln(3, 2, "by"):     {ln(3, 1, "by")},
				ln(4, 1, "y"):      {self},
				ln(4, 1, "scale"):  {ln(3, 1, "scale")},
				ln(4, 1, "x"):      {ln(3, 1, "x")},
				ln(5, 1, "z"):      {self},
				ln(5, 1, "scale"):  {ln(3, 1, "scale")},
				ln(5, 1, "x"):      {ln(3, 1, "x")},
				ln(5, 1, "by"):     {ln(3, 1, "by")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 30):   {f: []string{"factor", "scale", "y", "z"}},
				or1(30):      {e: []string{"factor", "scale", "y", "z"}},
				or1(32):      {e: []string{"factor", "scale", "y", "z"}},
				or(33, 39):   {f: []string{"factor", "scale", "y", "z"}},
				or1(39):      {e: []string{"factor", "scale", "y", "z"}},
				or(47, 52):   {e: []string{"by", "factor", "scale", "x", "y", "z"}},
				or(56, 61):   {e: []string{"by", "factor", "scale", "x", "y", "z"}},
				or(62, 70):   {e: []string{"by", "factor", "scale", "x", "y", "z"}},
				or(73, 86):   {e: []string{"by", "factor", "scale", "x", "y", "z"}},
				or(86, 88):   {f: []string{"factor", "scale", "y", "z"}},
				or(88, 95):   {e: []string{"factor", "scale", "y", "z"}},
				or(95, 97):   {e: []string{"by", "x"}},
				or1(97):      {e: []string{"factor", "scale", "y", "z"}},
				or(99, 101):  {e: []string{"factor", "scale", "y", "z"}},
				or(101, 103): {f: []string{"factor", "scale", "y", "z"}},
				or(103, 110): {e: []string{"factor", "scale", "y", "z"}},
				or(110, 112): {e: []string{"by", "x"}},
				or1(112):     {e: []string{"factor", "scale", "y", "z"}},
				or(114, 116): {e: []string{"factor", "scale", "y", "z"}},
				or(116, 119): {e: []string{"by", "x"}},
				or1(119):     {e: []string{"factor", "scale", "y", "z"}},
				or(121, 123): {e: []string{"factor", "scale", "y", "z"}},
			},
		},

		{
			name: "Func_DefaultNotTheValue",
			archive: `-- a.cue --
@experiment(functions)
cfg: func(c: {port: int} = {port: 80, host: "local"}) -> _: c.host
r1: cfg()
r2: cfg(c: {port: 8080})
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "cfg"):  {self},
				ln(2, 3, "c"):    {self},
				ln(2, 1, "port"): {self},
				ln(2, 2, "port"): {self},
				ln(2, 1, "host"): {self},
				ln(2, 5, "c"):    {ln(2, 3, "c")},
				ln(3, 1, "r1"):   {self},
				ln(3, 1, "cfg"):  {ln(2, 1, "cfg")},
				ln(4, 1, "r2"):   {self},
				ln(4, 1, "cfg"):  {ln(2, 1, "cfg")},
				ln(4, 2, "c"):    {ln(2, 3, "c")},
				ln(4, 1, "port"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 27):   {f: []string{"cfg", "r1", "r2"}},
				or1(27):      {e: []string{"cfg", "r1", "r2"}},
				or(35, 37):   {e: []string{"c", "cfg", "r1", "r2"}},
				or(37, 42):   {f: []string{"port"}},
				or(42, 47):   {e: []string{"c", "cfg", "port", "r1", "r2"}},
				or1(50):      {e: []string{"c", "cfg", "r1", "r2"}},
				or(51, 56):   {f: []string{"host", "port"}},
				or1(56):      {e: []string{"c", "cfg", "host", "port", "r1", "r2"}},
				or1(59):      {e: []string{"c", "cfg", "host", "port", "r1", "r2"}},
				or1(60):      {f: []string{"host", "port"}, e: []string{"c", "cfg", "r1", "r2"}},
				or(61, 66):   {f: []string{"host", "port"}},
				or1(66):      {e: []string{"c", "cfg", "host", "port", "r1", "r2"}},
				or1(74):      {e: []string{"c", "cfg", "host", "port", "r1", "r2"}},
				or(79, 85):   {e: []string{"c", "cfg", "r1", "r2"}},
				or(85, 90):   {e: []string{"port"}},
				or(90, 93):   {f: []string{"cfg", "r1", "r2"}},
				or(93, 100):  {e: []string{"cfg", "r1", "r2"}},
				or(100, 103): {f: []string{"cfg", "r1", "r2"}},
				or(103, 108): {e: []string{"cfg", "r1", "r2"}},
				or(108, 110): {e: []string{"c"}},
				or1(110):     {e: []string{"cfg", "r1", "r2"}},
				or1(111):     {f: []string{"port"}, e: []string{"cfg", "r1", "r2"}},
				or(112, 117): {f: []string{"port"}},
				or1(117):     {e: []string{"cfg", "port", "r1", "r2"}},
				or1(122):     {e: []string{"cfg", "port", "r1", "r2"}},
				or1(124):     {e: []string{"cfg", "r1", "r2"}},
			},
		},

		{
			name: "Func_ResultTypeReference",
			archive: `-- a.cue --
@experiment(functions)
#T: int
f: func(a: int) -> #T: a
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#T"): {self},
				ln(3, 1, "f"):  {self},
				ln(3, 1, "a"):  {self},
				ln(3, 1, "#T"): {ln(2, 1, "#T")},
				ln(3, 2, "a"):  {ln(3, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 26): {f: []string{"#T", "f"}},
				or(26, 31): {e: []string{"#T", "f"}},
				or(31, 33): {f: []string{"#T", "f"}},
				or1(33):    {e: []string{"#T", "f"}},
				or(41, 46): {e: []string{"#T", "a", "f"}},
				or(49, 56): {e: []string{"#T", "a", "f"}},
			},
		},

		{
			name: "Func_AnonymousParameter",
			archive: `-- a.cue --
@experiment(functions)
f: func(int) -> int: 1
r: f(a: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "f"): {self},
				ln(3, 1, "r"): {self},
				ln(3, 1, "f"): {ln(2, 1, "f")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "r"}},
				or1(25):    {e: []string{"f", "r"}},
				or(31, 35): {e: []string{"f", "r"}},
				or(38, 44): {e: []string{"f", "r"}},
				or1(45):    {e: []string{"f", "r"}},
				or(46, 48): {f: []string{"f", "r"}},
				or(48, 51): {e: []string{"f", "r"}},
				or1(53):    {e: []string{"f", "r"}},
				or(55, 57): {e: []string{"f", "r"}},
			},
		},

		{
			name:       "Func_IncompleteParameterList",
			parseError: `expected '\)', found 'EOF'`,
			archive: `-- a.cue --
@experiment(functions)
f: func(a: int,
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "f"): {self},
				ln(2, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f"}},
				or1(25):    {e: []string{"f"}},
				or(33, 38): {e: []string{"a", "f"}},
				or1(38):    {f: []string{"f"}},
			},
		},

		{
			name:       "Func_IncompleteConstraint",
			parseError: `expected operand, found '\)'`,
			archive: `-- a.cue --
@experiment(functions)
f: func(a: ) -> int: 1
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "f"): {self},
				ln(2, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f"}},
				or1(25):    {e: []string{"f"}},
				or1(33):    {e: []string{"a", "f"}},
			},
		},

		{
			name:       "Func_WithoutExperiment",
			parseError: `function syntax requires @experiment\(functions\)`,
			archive: `-- a.cue --
f: func(a: int) -> int: a
`,
			expectDefinitions: map[position][]position{
				ln(1, 1, "f"): {self},
				ln(1, 1, "a"): {self},
				ln(1, 2, "a"): {ln(1, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(0, 2):   {f: []string{"f"}},
				or1(2):     {e: []string{"f"}},
				or(10, 15): {e: []string{"a", "f"}},
				or(18, 26): {e: []string{"a", "f"}},
			},
		},

		{
			// A field form is offered only where the code unifies the
			// value with the struct holding the field: never at the
			// start of a parameter's constraint or default, the result
			// type or the body, but inside a struct literal in the body
			// as in any struct.
			name: "Func_FieldFormOnlyInStructs",
			archive: `-- a.cue --
@experiment(functions)
#Config: {port: int}
f: func(c: #Config = #Config) -> #Config: #Config
g: func(c: #Config) -> #Config: {c, port: 1}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#Config"): {self},
				ln(2, 1, "port"):    {self},
				ln(3, 1, "f"):       {self},
				ln(3, 2, "c"):       {self},
				ln(3, 1, "#Config"): {ln(2, 1, "#Config")},
				ln(3, 2, "#Config"): {ln(2, 1, "#Config")},
				ln(3, 3, "#Config"): {ln(2, 1, "#Config")},
				ln(3, 4, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 1, "g"):       {self},
				ln(4, 2, "c"):       {self},
				ln(4, 1, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 2, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 3, "c"):       {ln(4, 2, "c")},
				ln(4, 1, "port"):    {self, ln(2, 1, "port")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 31):   {f: []string{"#Config", "f", "g"}},
				or(31, 33):   {f: []string{"port"}, e: []string{"#Config", "f", "g"}},
				or(33, 38):   {f: []string{"port"}},
				or(38, 43):   {e: []string{"#Config", "f", "g", "port"}},
				or(44, 46):   {f: []string{"#Config", "f", "g"}},
				or1(46):      {e: []string{"#Config", "f", "g"}},
				or(54, 63):   {e: []string{"#Config", "c", "f", "g"}},
				or(64, 73):   {e: []string{"#Config", "c", "f", "g"}},
				or(76, 94):   {e: []string{"#Config", "c", "f", "g"}},
				or(94, 96):   {f: []string{"#Config", "f", "g"}},
				or1(96):      {e: []string{"#Config", "f", "g"}},
				or(104, 113): {e: []string{"#Config", "c", "f", "g"}},
				or(116, 125): {e: []string{"#Config", "c", "f", "g"}},
				or1(126):     {e: []string{"#Config", "c", "f", "g"}},
				or(127, 129): {f: []string{"port"}, e: []string{"#Config", "c", "f", "g", "port"}},
				or1(129):     {f: []string{"port"}, e: []string{"#Config", "c", "f", "g"}},
				or(130, 135): {f: []string{"port"}},
				or1(135):     {e: []string{"#Config", "c", "f", "g", "port"}},
				or1(137):     {e: []string{"#Config", "c", "f", "g", "port"}},
			},
		},

		{
			// An operand of a conjunction or disjunction in a literal's
			// part cannot start a field either, nor can the struct
			// literal operand at its "{"; a path embedded in that
			// struct literal can be replaced by one.
			name: "Func_FieldFormNotAtOperands",
			archive: `-- a.cue --
@experiment(functions)
#Config: {port: int}
d: {port: 2}
a: func(c: #Config & {port: 1} = #Config | null) -> #Config | null: #Config & {d}
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#Config"): {self},
				ln(2, 1, "port"):    {self},
				ln(3, 1, "d"):       {self},
				ln(3, 1, "port"):    {self},
				ln(4, 1, "a"):       {self},
				ln(4, 2, "c"):       {self},
				ln(4, 1, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 1, "port"):    {self, ln(2, 1, "port")},
				ln(4, 2, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 3, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 4, "#Config"): {ln(2, 1, "#Config")},
				ln(4, 1, "d"):       {ln(3, 1, "d")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 31):   {f: []string{"#Config", "a", "d"}},
				or(31, 33):   {f: []string{"port"}, e: []string{"#Config", "a", "d"}},
				or(33, 38):   {f: []string{"port"}},
				or(38, 43):   {e: []string{"#Config", "a", "d", "port"}},
				or(44, 46):   {f: []string{"#Config", "a", "d"}},
				or(46, 48):   {f: []string{"port"}, e: []string{"#Config", "a", "d"}},
				or(48, 53):   {f: []string{"port"}},
				or1(53):      {e: []string{"#Config", "a", "d", "port"}},
				or1(55):      {e: []string{"#Config", "a", "d", "port"}},
				or(57, 59):   {f: []string{"#Config", "a", "d"}},
				or1(59):      {e: []string{"#Config", "a", "d"}},
				or(67, 79):   {e: []string{"#Config", "a", "c", "d"}},
				or(79, 84):   {f: []string{"port"}},
				or1(84):      {e: []string{"#Config", "a", "c", "d", "port"}},
				or1(86):      {e: []string{"#Config", "a", "c", "d", "port"}},
				or(89, 100):  {e: []string{"#Config", "a", "c", "d"}},
				or1(104):     {e: []string{"#Config", "a", "c", "d"}},
				or(108, 119): {e: []string{"#Config", "a", "c", "d"}},
				or(123, 136): {e: []string{"#Config", "a", "c", "d"}},
				or(136, 138): {f: []string{"port"}, e: []string{"#Config", "a", "c", "d"}},
			},
		},

		{
			// A parameter's constraint cannot hold a field: no field
			// completions are offered there.
			name: "Func_ConstraintCompletions",
			archive: `-- a.cue --
@experiment(functions)
#Config: {port: int}
f: func(c: #Config) -> int: 1
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#Config"): {self},
				ln(2, 1, "port"):    {self},
				ln(3, 1, "f"):       {self},
				ln(3, 2, "c"):       {self},
				ln(3, 1, "#Config"): {ln(2, 1, "#Config")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 31): {f: []string{"#Config", "f"}},
				or(31, 33): {f: []string{"port"}, e: []string{"#Config", "f"}},
				or(33, 38): {f: []string{"port"}},
				or(38, 43): {e: []string{"#Config", "f", "port"}},
				or(44, 46): {f: []string{"#Config", "f"}},
				or1(46):    {e: []string{"#Config", "f"}},
				or(54, 63): {e: []string{"#Config", "c", "f"}},
				or(66, 72): {e: []string{"#Config", "c", "f"}},
				or1(73):    {e: []string{"#Config", "c", "f"}},
			},
		},

		{
			// The offset just after the ")" of a literal with neither
			// result type nor body ends the field's value, and offers
			// the names in scope there.
			name: "Func_BodylessCompletions",
			archive: `-- a.cue --
@experiment(functions)
k: 1
f: func(a: int)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "k"): {self},
				ln(3, 1, "f"): {self},
				ln(3, 1, "a"): {self},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "k"}},
				or1(25):    {e: []string{"f", "k"}},
				or1(27):    {e: []string{"f", "k"}},
				or(28, 30): {f: []string{"f", "k"}},
				or1(30):    {e: []string{"f", "k"}},
				or(38, 43): {e: []string{"a", "f", "k"}},
				or1(43):    {e: []string{"f", "k"}},
			},
		},

		{
			// A parameter, its body references and the call labels
			// binding it are never uses of a like-named import.
			name: "Func_ParameterNamedLikeImport",
			archive: `-- a.cue --
package a
x: 1
-- b.cue --
@experiment(functions)
package b
import "a"
f: func(a: int) -> int: a
n: a.x
y: f(a: 1)
`,
			expectDefinitions: map[position][]position{
				fln("a.cue", 1, 3, "a"): {self},
				fln("a.cue", 2, 1, "x"): {self},

				fln("b.cue", 2, 1, "b"):   {self},
				fln("b.cue", 3, 1, `"a"`): {fln("a.cue", 1, 3, "a")},
				fln("b.cue", 4, 1, "f"):   {self},
				fln("b.cue", 4, 1, "a"):   {self},
				fln("b.cue", 4, 2, "a"):   {fln("b.cue", 4, 1, "a")},
				fln("b.cue", 5, 1, "n"):   {self},
				fln("b.cue", 5, 1, "a"):   {fln("b.cue", 3, 1, `"a"`)},
				fln("b.cue", 5, 1, "x"):   {fln("a.cue", 2, 1, "x")},
				fln("b.cue", 6, 1, "y"):   {self},
				fln("b.cue", 6, 1, "f"):   {fln("b.cue", 4, 1, "f")},
				fln("b.cue", 6, 1, "a"):   {fln("b.cue", 4, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("a.cue", 10, 12): {f: []string{"x"}},
				orf("a.cue", 12, 13): {e: []string{"x"}},
				orf("a.cue", 14, 15): {e: []string{"x"}},

				orf("b.cue", 22, 23): {f: []string{"f", "n", "y"}},
				orf("b.cue", 33, 40): {f: []string{"f", "n", "y"}},
				orf("b.cue", 44, 46): {f: []string{"f", "n", "y"}},
				orf("b.cue", 46, 47): {e: []string{"a", "f", "n", "y"}},
				orf("b.cue", 54, 59): {e: []string{"a", "f", "n", "y"}},
				orf("b.cue", 62, 70): {e: []string{"a", "f", "n", "y"}},
				orf("b.cue", 70, 72): {f: []string{"f", "n", "y"}},
				orf("b.cue", 72, 75): {e: []string{"a", "f", "n", "y"}},
				orf("b.cue", 75, 77): {e: []string{"x"}},
				orf("b.cue", 77, 79): {f: []string{"f", "n", "y"}},
				orf("b.cue", 79, 82): {e: []string{"a", "f", "n", "y"}},
				orf("b.cue", 82, 84): {e: []string{"a"}},
				orf("b.cue", 84, 85): {e: []string{"a", "f", "n", "y"}},
				orf("b.cue", 86, 88): {e: []string{"a", "f", "n", "y"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("b.cue", 3, 1, `"a"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"a": {"b"},
			},
		},

		{
			// Literals unified only through a third field do not reach
			// each other; a call of that field reaches both.
			name: "Func_UnifiedThroughThirdField",
			archive: `-- a.cue --
@experiment(functions)
f: func(a: int) -> int: a
k: func(a: int) -> int
m: f & k
w: m(a: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "f"): {self},
				ln(2, 1, "a"): {self},
				ln(2, 2, "a"): {ln(2, 1, "a")},
				ln(3, 1, "k"): {self},
				ln(3, 1, "a"): {self},
				ln(4, 1, "m"): {self},
				ln(4, 1, "f"): {ln(2, 1, "f")},
				ln(4, 1, "k"): {ln(3, 1, "k")},
				ln(5, 1, "w"): {self},
				ln(5, 1, "m"): {ln(4, 1, "m")},
				ln(5, 1, "a"): {ln(2, 1, "a"), ln(3, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "k", "m", "w"}},
				or1(25):    {e: []string{"f", "k", "m", "w"}},
				or(33, 38): {e: []string{"a", "f", "k", "m", "w"}},
				or(41, 49): {e: []string{"a", "f", "k", "m", "w"}},
				or(49, 51): {f: []string{"f", "k", "m", "w"}},
				or1(51):    {e: []string{"f", "k", "m", "w"}},
				or(59, 64): {e: []string{"a", "f", "k", "m", "w"}},
				or(67, 72): {e: []string{"a", "f", "k", "m", "w"}},
				or(72, 74): {f: []string{"f", "k", "m", "w"}},
				or(74, 81): {e: []string{"f", "k", "m", "w"}},
				or(81, 83): {f: []string{"f", "k", "m", "w"}},
				or(83, 86): {e: []string{"f", "k", "m", "w"}},
				or(86, 88): {e: []string{"a"}},
				or1(88):    {e: []string{"f", "k", "m", "w"}},
				or(90, 92): {e: []string{"f", "k", "m", "w"}},
			},
		},

		{
			// An alias names the parameter by its label, so it reaches
			// the like-named parameters of unified literals too.
			name: "Func_UnifiedAlias",
			archive: `-- a.cue --
@experiment(functions)
#S: func(x: int, by~b: int) -> int
scale: #S & func(x: int, by~b: int) -> int: x * b
y: scale(x: 3, by: 4)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "#S"):    {self},
				ln(2, 1, "x"):     {self},
				ln(2, 1, "by"):    {self},
				ln(2, 2, "b"):     {ln(2, 1, "by")},
				ln(3, 1, "scale"): {self},
				ln(3, 1, "#S"):    {ln(2, 1, "#S")},
				ln(3, 1, "x"):     {self, ln(2, 1, "x")},
				ln(3, 1, "by"):    {self, ln(2, 1, "by")},
				ln(3, 2, "b"):     {ln(2, 1, "by"), ln(3, 1, "by")},
				ln(3, 2, "x"):     {ln(2, 1, "x"), ln(3, 1, "x")},
				ln(3, 3, "b"):     {ln(2, 1, "by"), ln(3, 1, "by")},
				ln(4, 1, "y"):     {self},
				ln(4, 1, "scale"): {ln(3, 1, "scale")},
				ln(4, 1, "x"):     {ln(2, 1, "x"), ln(3, 1, "x")},
				ln(4, 1, "by"):    {ln(2, 1, "by"), ln(3, 1, "by")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 26):   {f: []string{"#S", "scale", "y"}},
				or1(26):      {e: []string{"#S", "scale", "y"}},
				or(34, 39):   {e: []string{"#S", "b", "scale", "x", "y"}},
				or(45, 50):   {e: []string{"#S", "b", "scale", "x", "y"}},
				or(53, 58):   {e: []string{"#S", "b", "scale", "x", "y"}},
				or(58, 64):   {f: []string{"#S", "scale", "y"}},
				or(64, 70):   {e: []string{"#S", "scale", "y"}},
				or(77, 82):   {e: []string{"#S", "b", "scale", "x", "y"}},
				or(88, 93):   {e: []string{"#S", "b", "scale", "x", "y"}},
				or(96, 108):  {e: []string{"#S", "b", "scale", "x", "y"}},
				or(108, 110): {f: []string{"#S", "scale", "y"}},
				or(110, 117): {e: []string{"#S", "scale", "y"}},
				or(117, 119): {e: []string{"by", "x"}},
				or1(119):     {e: []string{"#S", "scale", "y"}},
				or(121, 123): {e: []string{"#S", "scale", "y"}},
				or(123, 126): {e: []string{"by", "x"}},
				or1(126):     {e: []string{"#S", "scale", "y"}},
				or(128, 130): {e: []string{"#S", "scale", "y"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				// scale's label by reaches #S's parameter too, whose
				// alias is a use of it alone.
				ln(3, 1, "by"): {false: []position{ln(2, 2, "b")}},
			},
		},

		{
			// A call's labels reach parameters across packages, and the
			// references at a parameter find the labels that bind it in
			// the packages importing its own.
			name: "Func_LabelsAcrossPackages",
			archive: `-- q.cue --
@experiment(functions)
package q
Scale: func(x: int, by: int) -> int: x * by
-- p.cue --
@experiment(functions)
package p
import "q"
s: q.Scale
y: s(x: 3, by: 4)
area: func(w: int, h: int) -> int: {
	let side = w * h
	side
}
z: area(w: 2, h: 5)
`,
			expectDefinitions: map[position][]position{
				fln("q.cue", 2, 1, "q"):     {self},
				fln("q.cue", 3, 1, "Scale"): {self},
				fln("q.cue", 3, 1, "x"):     {self},
				fln("q.cue", 3, 1, "by"):    {self},
				fln("q.cue", 3, 2, "x"):     {fln("q.cue", 3, 1, "x")},
				fln("q.cue", 3, 2, "by"):    {fln("q.cue", 3, 1, "by")},

				fln("p.cue", 2, 2, "p"):     {self},
				fln("p.cue", 3, 1, `"q"`):   {fln("q.cue", 2, 1, "q")},
				fln("p.cue", 4, 1, "s"):     {self},
				fln("p.cue", 4, 1, "q"):     {fln("p.cue", 3, 1, `"q"`)},
				fln("p.cue", 4, 1, "Scale"): {fln("q.cue", 3, 1, "Scale")},
				fln("p.cue", 5, 1, "y"):     {self},
				fln("p.cue", 5, 1, "s"):     {fln("p.cue", 4, 1, "s")},
				fln("p.cue", 5, 1, "x"):     {fln("q.cue", 3, 1, "x")},
				fln("p.cue", 5, 1, "by"):    {fln("q.cue", 3, 1, "by")},
				fln("p.cue", 6, 1, "area"):  {self},
				fln("p.cue", 6, 1, "w"):     {self},
				fln("p.cue", 6, 1, "h"):     {self},
				fln("p.cue", 7, 1, "side"):  {self},
				fln("p.cue", 7, 1, "w"):     {fln("p.cue", 6, 1, "w")},
				fln("p.cue", 7, 1, "h"):     {fln("p.cue", 6, 1, "h")},
				fln("p.cue", 8, 1, "side"):  {fln("p.cue", 7, 1, "side")},
				fln("p.cue", 10, 1, "z"):    {self},
				fln("p.cue", 10, 1, "area"): {fln("p.cue", 6, 1, "area")},
				fln("p.cue", 10, 1, "w"):    {fln("p.cue", 6, 1, "w")},
				fln("p.cue", 10, 1, "h"):    {fln("p.cue", 6, 1, "h")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("q.cue", 22, 23): {f: []string{"Scale"}},
				orf("q.cue", 33, 39): {f: []string{"Scale"}},
				orf("q.cue", 39, 40): {e: []string{"Scale"}},
				orf("q.cue", 47, 52): {e: []string{"Scale", "by", "x"}},
				orf("q.cue", 56, 61): {e: []string{"Scale", "by", "x"}},
				orf("q.cue", 64, 77): {e: []string{"Scale", "by", "x"}},

				orf("p.cue", 22, 23):   {f: []string{"area", "s", "y", "z"}},
				orf("p.cue", 33, 40):   {f: []string{"area", "s", "y", "z"}},
				orf("p.cue", 44, 46):   {f: []string{"area", "s", "y", "z"}},
				orf("p.cue", 46, 49):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 49, 55):   {e: []string{"Scale"}},
				orf("p.cue", 55, 57):   {f: []string{"area", "s", "y", "z"}},
				orf("p.cue", 57, 60):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 60, 62):   {e: []string{"by", "x"}},
				orf("p.cue", 62, 63):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 64, 66):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 66, 69):   {e: []string{"by", "x"}},
				orf("p.cue", 69, 70):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 71, 73):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 73, 78):   {f: []string{"area", "s", "y", "z"}},
				orf("p.cue", 78, 79):   {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 86, 91):   {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 94, 99):   {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 102, 107): {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 108, 115): {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 120, 122): {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 122, 128): {e: []string{"area", "h", "q", "s", "side", "w", "y", "z"}},
				orf("p.cue", 128, 129): {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 129, 134): {e: []string{"area", "h", "q", "s", "side", "w", "y", "z"}},
				orf("p.cue", 134, 135): {e: []string{"area", "h", "q", "s", "w", "y", "z"}},
				orf("p.cue", 136, 138): {f: []string{"area", "s", "y", "z"}},
				orf("p.cue", 138, 144): {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 144, 146): {e: []string{"h", "w"}},
				orf("p.cue", 146, 147): {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 148, 150): {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 150, 152): {e: []string{"h", "w"}},
				orf("p.cue", 152, 153): {e: []string{"area", "q", "s", "y", "z"}},
				orf("p.cue", 154, 156): {e: []string{"area", "q", "s", "y", "z"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("p.cue", 3, 1, `"q"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"q": {"p"},
			},
		},

		{
			// A label in a package importing a re-export of a function
			// binds the function's parameter, two packages away.
			name: "Func_LabelsAcrossReexport",
			archive: `-- p.cue --
@experiment(functions)
package p
scale: func(x: int, by: int) -> int: x * by
-- q.cue --
@experiment(functions)
package q
import "p"
g: p.scale
-- r.cue --
@experiment(functions)
package r
import "q"
y: q.g(x: 1, by: 2)
`,
			expectDefinitions: map[position][]position{
				fln("p.cue", 2, 2, "p"):     {self},
				fln("p.cue", 3, 1, "scale"): {self},
				fln("p.cue", 3, 1, "x"):     {self},
				fln("p.cue", 3, 1, "by"):    {self},
				fln("p.cue", 3, 2, "x"):     {fln("p.cue", 3, 1, "x")},
				fln("p.cue", 3, 2, "by"):    {fln("p.cue", 3, 1, "by")},

				fln("q.cue", 2, 1, "q"):     {self},
				fln("q.cue", 3, 1, `"p"`):   {fln("p.cue", 2, 2, "p")},
				fln("q.cue", 4, 1, "g"):     {self},
				fln("q.cue", 4, 1, "p"):     {fln("q.cue", 3, 1, `"p"`)},
				fln("q.cue", 4, 1, "scale"): {fln("p.cue", 3, 1, "scale")},

				fln("r.cue", 2, 1, "r"):   {self},
				fln("r.cue", 3, 1, `"q"`): {fln("q.cue", 2, 1, "q")},
				fln("r.cue", 4, 1, "y"):   {self},
				fln("r.cue", 4, 1, "q"):   {fln("r.cue", 3, 1, `"q"`)},
				fln("r.cue", 4, 1, "g"):   {fln("q.cue", 4, 1, "g")},
				fln("r.cue", 4, 1, "x"):   {fln("p.cue", 3, 1, "x")},
				fln("r.cue", 4, 1, "by"):  {fln("p.cue", 3, 1, "by")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("p.cue", 22, 23): {f: []string{"scale"}},
				orf("p.cue", 33, 39): {f: []string{"scale"}},
				orf("p.cue", 39, 40): {e: []string{"scale"}},
				orf("p.cue", 47, 52): {e: []string{"by", "scale", "x"}},
				orf("p.cue", 56, 61): {e: []string{"by", "scale", "x"}},
				orf("p.cue", 64, 77): {e: []string{"by", "scale", "x"}},

				orf("q.cue", 22, 23): {f: []string{"g"}},
				orf("q.cue", 33, 40): {f: []string{"g"}},
				orf("q.cue", 44, 46): {f: []string{"g"}},
				orf("q.cue", 46, 49): {e: []string{"g", "p"}},
				orf("q.cue", 49, 55): {e: []string{"scale"}},

				orf("r.cue", 22, 23): {f: []string{"y"}},
				orf("r.cue", 33, 40): {f: []string{"y"}},
				orf("r.cue", 44, 46): {f: []string{"y"}},
				orf("r.cue", 46, 49): {e: []string{"q", "y"}},
				orf("r.cue", 49, 51): {e: []string{"g"}},
				orf("r.cue", 51, 53): {e: []string{"by", "x"}},
				orf("r.cue", 53, 54): {e: []string{"q", "y"}},
				orf("r.cue", 55, 57): {e: []string{"q", "y"}},
				orf("r.cue", 57, 60): {e: []string{"by", "x"}},
				orf("r.cue", 60, 61): {e: []string{"q", "y"}},
				orf("r.cue", 62, 64): {e: []string{"q", "y"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("q.cue", 3, 1, `"p"`): {true: []position{self}},
				fln("r.cue", 3, 1, `"q"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"p": {"q"},
				"q": {"r"},
			},
		},

		{
			// An inline literal exported through a partial application
			// held by a field, at the top level and one level down: the
			// references at its parameter find the labels binding it in
			// an importing package.
			name: "Func_LabelsAcrossPackagesInlineLiteral",
			archive: `-- p.cue --
@experiment(functions)
package p
fn: (func(a: int, b: int) -> int: a + b)(a: 1, ...)
x: fn: (func(a: int, b: int) -> int: a + b)(a: 1, ...)
-- q.cue --
@experiment(functions)
package q
import "p"
y: p.fn(b: 2)
z: p.x.fn(b: 2)
`,
			expectDefinitions: map[position][]position{
				fln("p.cue", 2, 2, "p"):  {self},
				fln("p.cue", 3, 1, "fn"): {self},
				fln("p.cue", 3, 1, "a"):  {self},
				fln("p.cue", 3, 1, "b"):  {self},
				fln("p.cue", 3, 2, "a"):  {fln("p.cue", 3, 1, "a")},
				fln("p.cue", 3, 2, "b"):  {fln("p.cue", 3, 1, "b")},
				fln("p.cue", 3, 3, "a"):  {fln("p.cue", 3, 1, "a")},
				fln("p.cue", 4, 1, "x"):  {self},
				fln("p.cue", 4, 1, "fn"): {self},
				fln("p.cue", 4, 1, "a"):  {self},
				fln("p.cue", 4, 1, "b"):  {self},
				fln("p.cue", 4, 2, "a"):  {fln("p.cue", 4, 1, "a")},
				fln("p.cue", 4, 2, "b"):  {fln("p.cue", 4, 1, "b")},
				fln("p.cue", 4, 3, "a"):  {fln("p.cue", 4, 1, "a")},

				fln("q.cue", 2, 1, "q"):   {self},
				fln("q.cue", 3, 1, `"p"`): {fln("p.cue", 2, 2, "p")},
				fln("q.cue", 4, 1, "y"):   {self},
				fln("q.cue", 4, 1, "p"):   {fln("q.cue", 3, 1, `"p"`)},
				fln("q.cue", 4, 1, "fn"):  {fln("p.cue", 3, 1, "fn")},
				fln("q.cue", 4, 1, "b"):   {fln("p.cue", 3, 1, "b")},
				fln("q.cue", 5, 1, "z"):   {self},
				fln("q.cue", 5, 1, "p"):   {fln("q.cue", 3, 1, `"p"`)},
				fln("q.cue", 5, 1, "x"):   {fln("p.cue", 4, 1, "x")},
				fln("q.cue", 5, 1, "fn"):  {fln("p.cue", 4, 1, "fn")},
				fln("q.cue", 5, 1, "b"):   {fln("p.cue", 4, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("p.cue", 22, 23):   {f: []string{"fn", "x"}},
				orf("p.cue", 33, 36):   {f: []string{"fn", "x"}},
				orf("p.cue", 36, 38):   {e: []string{"fn", "x"}},
				orf("p.cue", 45, 50):   {e: []string{"a", "b", "fn", "x"}},
				orf("p.cue", 53, 58):   {e: []string{"a", "b", "fn", "x"}},
				orf("p.cue", 61, 73):   {e: []string{"a", "b", "fn", "x"}},
				orf("p.cue", 73, 74):   {e: []string{"fn", "x"}},
				orf("p.cue", 74, 76):   {e: []string{"a", "b"}},
				orf("p.cue", 76, 77):   {e: []string{"fn", "x"}},
				orf("p.cue", 78, 85):   {e: []string{"fn", "x"}},
				orf("p.cue", 85, 87):   {f: []string{"fn", "x"}},
				orf("p.cue", 87, 88):   {f: []string{"fn"}, e: []string{"fn", "x"}},
				orf("p.cue", 88, 91):   {f: []string{"fn"}},
				orf("p.cue", 91, 93):   {e: []string{"fn", "x"}},
				orf("p.cue", 100, 105): {e: []string{"a", "b", "fn", "x"}},
				orf("p.cue", 108, 113): {e: []string{"a", "b", "fn", "x"}},
				orf("p.cue", 116, 128): {e: []string{"a", "b", "fn", "x"}},
				orf("p.cue", 128, 129): {e: []string{"fn", "x"}},
				orf("p.cue", 129, 131): {e: []string{"a", "b"}},
				orf("p.cue", 131, 132): {e: []string{"fn", "x"}},
				orf("p.cue", 133, 140): {e: []string{"fn", "x"}},

				orf("q.cue", 22, 23): {f: []string{"y", "z"}},
				orf("q.cue", 33, 40): {f: []string{"y", "z"}},
				orf("q.cue", 44, 46): {f: []string{"y", "z"}},
				orf("q.cue", 46, 49): {e: []string{"p", "y", "z"}},
				orf("q.cue", 49, 52): {e: []string{"fn", "x"}},
				orf("q.cue", 52, 54): {e: []string{"a", "b"}},
				orf("q.cue", 54, 55): {e: []string{"p", "y", "z"}},
				orf("q.cue", 56, 58): {e: []string{"p", "y", "z"}},
				orf("q.cue", 58, 60): {f: []string{"y", "z"}},
				orf("q.cue", 60, 63): {e: []string{"p", "y", "z"}},
				orf("q.cue", 63, 65): {e: []string{"fn", "x"}},
				orf("q.cue", 65, 68): {e: []string{"fn"}},
				orf("q.cue", 68, 70): {e: []string{"a", "b"}},
				orf("q.cue", 70, 71): {e: []string{"p", "y", "z"}},
				orf("q.cue", 72, 74): {e: []string{"p", "y", "z"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("q.cue", 3, 1, `"p"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"p": {"q"},
			},
		},

		{
			// A function held by a field that escapes its inline struct
			// through a selector: the references at the function's
			// parameter find the label binding it in an importing
			// package, as the references at a struct's field in the same
			// position find the field's use there.
			name: "Func_LabelsAcrossPackagesEscapedField",
			archive: `-- p.cue --
@experiment(functions)
package p
y: {h: {b: int}}.h
g: {h: func(b: int) -> int: b}.h
-- q.cue --
@experiment(functions)
package q
import "p"
z: p.y.b
w: p.g(b: 4)
`,
			expectDefinitions: map[position][]position{
				fln("p.cue", 2, 2, "p"): {self},
				fln("p.cue", 3, 1, "y"): {self},
				fln("p.cue", 3, 1, "h"): {self},
				fln("p.cue", 3, 1, "b"): {self},
				fln("p.cue", 3, 2, "h"): {fln("p.cue", 3, 1, "h")},
				fln("p.cue", 4, 1, "g"): {self},
				fln("p.cue", 4, 1, "h"): {self},
				fln("p.cue", 4, 1, "b"): {self},
				fln("p.cue", 4, 2, "b"): {fln("p.cue", 4, 1, "b")},
				fln("p.cue", 4, 2, "h"): {fln("p.cue", 4, 1, "h")},

				fln("q.cue", 2, 1, "q"):   {self},
				fln("q.cue", 3, 1, `"p"`): {fln("p.cue", 2, 2, "p")},
				fln("q.cue", 4, 1, "z"):   {self},
				fln("q.cue", 4, 1, "p"):   {fln("q.cue", 3, 1, `"p"`)},
				fln("q.cue", 4, 1, "y"):   {fln("p.cue", 3, 1, "y")},
				fln("q.cue", 4, 1, "b"):   {fln("p.cue", 3, 1, "b")},
				fln("q.cue", 5, 1, "w"):   {self},
				fln("q.cue", 5, 1, "p"):   {fln("q.cue", 3, 1, `"p"`)},
				fln("q.cue", 5, 1, "g"):   {fln("p.cue", 4, 1, "g")},
				fln("q.cue", 5, 1, "b"):   {fln("p.cue", 4, 1, "b")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				orf("p.cue", 22, 23): {f: []string{"g", "y"}},
				orf("p.cue", 33, 35): {f: []string{"g", "y"}},
				orf("p.cue", 35, 36): {f: []string{"b"}, e: []string{"g", "y"}},
				orf("p.cue", 36, 37): {f: []string{"h"}, e: []string{"g", "y"}},
				orf("p.cue", 37, 39): {f: []string{"h"}},
				orf("p.cue", 39, 41): {f: []string{"b"}, e: []string{"g", "h", "y"}},
				orf("p.cue", 41, 43): {f: []string{"b"}},
				orf("p.cue", 43, 48): {e: []string{"b", "g", "h", "y"}},
				orf("p.cue", 50, 52): {e: []string{"h"}},
				orf("p.cue", 52, 54): {f: []string{"g", "y"}},
				orf("p.cue", 54, 55): {e: []string{"g", "y"}},
				orf("p.cue", 55, 56): {f: []string{"h"}, e: []string{"g", "y"}},
				orf("p.cue", 56, 58): {f: []string{"h"}},
				orf("p.cue", 58, 59): {e: []string{"g", "h", "y"}},
				orf("p.cue", 66, 71): {e: []string{"b", "g", "h", "y"}},
				orf("p.cue", 74, 82): {e: []string{"b", "g", "h", "y"}},
				orf("p.cue", 83, 85): {e: []string{"h"}},

				orf("q.cue", 22, 23): {f: []string{"w", "z"}},
				orf("q.cue", 33, 40): {f: []string{"w", "z"}},
				orf("q.cue", 44, 46): {f: []string{"w", "z"}},
				orf("q.cue", 46, 49): {e: []string{"p", "w", "z"}},
				orf("q.cue", 49, 51): {e: []string{"g", "y"}},
				orf("q.cue", 51, 53): {e: []string{"b"}},
				orf("q.cue", 53, 55): {f: []string{"w", "z"}},
				orf("q.cue", 55, 58): {e: []string{"p", "w", "z"}},
				orf("q.cue", 58, 60): {e: []string{"g", "y"}},
				orf("q.cue", 60, 62): {e: []string{"b"}},
				orf("q.cue", 62, 63): {e: []string{"p", "w", "z"}},
				orf("q.cue", 64, 66): {e: []string{"p", "w", "z"}},
			},
			expectUsagesExtra: map[position]map[bool][]position{
				fln("q.cue", 3, 1, `"p"`): {true: []position{self}},
			},
			importedBy: map[string][]string{
				"p": {"q"},
			},
		},

		{
			// A labeled partial application embedded in a struct whose
			// field the callee names: the callee's receiver re-enters
			// its own resolution.
			name: "Func_PartialApplicationInStruct",
			archive: `-- a.cue --
@experiment(functions)
s: {
	g(a: 1, ...)
	g: t
}
t: g: func(a: int) -> int: a
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "s"): {self},
				ln(3, 1, "g"): {ln(4, 1, "g"), ln(6, 1, "g")},
				ln(3, 1, "a"): {ln(6, 1, "a")},
				ln(4, 1, "g"): {self, ln(6, 1, "g")},
				ln(4, 1, "t"): {ln(6, 1, "t")},
				ln(6, 1, "t"): {self},
				ln(6, 1, "g"): {self},
				ln(6, 1, "a"): {self},
				ln(6, 2, "a"): {ln(6, 1, "a")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"s", "t"}},
				or(25, 29): {f: []string{"g"}, e: []string{"s", "t"}},
				or(29, 31): {f: []string{"g"}, e: []string{"g", "s", "t"}},
				or(31, 33): {e: []string{"a"}},
				or1(33):    {e: []string{"g", "s", "t"}},
				or(35, 42): {e: []string{"g", "s", "t"}},
				or1(42):    {f: []string{"g"}, e: []string{"s", "t"}},
				or(43, 45): {f: []string{"g"}},
				or(45, 48): {f: []string{"g"}, e: []string{"g", "s", "t"}},
				or1(48):    {f: []string{"g"}, e: []string{"s", "t"}},
				or(50, 52): {f: []string{"s", "t"}},
				or1(52):    {f: []string{"g"}, e: []string{"s", "t"}},
				or(53, 55): {f: []string{"g"}},
				or1(55):    {e: []string{"g", "s", "t"}},
				or(63, 68): {e: []string{"a", "g", "s", "t"}},
				or(71, 79): {e: []string{"a", "g", "s", "t"}},
			},
		},

		{
			// A labeled call of close embedded in a struct whose field
			// the callee names, in a file without the experiment: the
			// callee's receiver makes the struct denote the argument,
			// which re-enters the callee's resolution.
			name:       "Func_CloseInStruct",
			parseError: `labeled arguments require @experiment\(functions\)`,
			archive: `-- a.cue --
package p

s: {
	g(x: {g: 1})
	g: close
}
`,
			expectDefinitions: map[position][]position{
				ln(1, 2, "p"): {self},
				ln(3, 1, "s"): {self},
				ln(4, 1, "g"): {ln(4, 2, "g"), ln(5, 1, "g")},
				ln(4, 2, "g"): {self},
				ln(5, 1, "g"): {self, ln(4, 2, "g")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(10, 13): {f: []string{"s"}},
				or(13, 17): {f: []string{"g"}, e: []string{"s"}},
				or(17, 19): {f: []string{"g"}, e: []string{"g", "s"}},
				or1(21):    {e: []string{"g", "s"}},
				or1(22):    {f: []string{"g"}, e: []string{"g", "s"}},
				or(23, 25): {f: []string{"g"}},
				or1(25):    {e: []string{"g", "s"}},
				or1(27):    {e: []string{"g", "s"}},
				or1(29):    {e: []string{"g", "s"}},
				or1(30):    {f: []string{"g"}, e: []string{"s"}},
				or(31, 33): {f: []string{"g"}},
				or(33, 40): {e: []string{"g", "s"}},
				or1(40):    {f: []string{"g"}, e: []string{"s"}},
			},
		},

		{
			// A labeled partial application of a field's own field: the
			// callee's resolution grows while its labels are being
			// rooted at it.
			name: "Func_PartialApplicationOfOwnField",
			archive: `-- a.cue --
@experiment(functions)

package p

x: g: g: 1
x: x.g(a: 1, ...)
`,
			expectDefinitions: map[position][]position{
				ln(3, 2, "p"): {self},
				ln(5, 1, "x"): {self, ln(6, 1, "x")},
				ln(5, 1, "g"): {self, ln(5, 2, "g")},
				ln(5, 2, "g"): {self},
				ln(6, 1, "x"): {self, ln(5, 1, "x")},
				ln(6, 2, "x"): {ln(5, 1, "x"), ln(6, 1, "x")},
				ln(6, 1, "g"): {ln(5, 1, "g"), ln(5, 2, "g")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 24): {f: []string{"x"}},
				or(34, 37): {f: []string{"x"}},
				or1(37):    {f: []string{"g"}, e: []string{"x"}},
				or(38, 40): {f: []string{"g"}},
				or1(40):    {f: []string{"g"}, e: []string{"g", "x"}},
				or(41, 43): {f: []string{"g"}},
				or1(43):    {e: []string{"g", "x"}},
				or1(45):    {e: []string{"g", "x"}},
				or(46, 48): {f: []string{"x"}},
				or1(48):    {f: []string{"g"}, e: []string{"x"}},
				or(49, 51): {e: []string{"x"}},
				or(51, 53): {e: []string{"g"}},
				or1(55):    {e: []string{"x"}},
				or(57, 64): {e: []string{"x"}},
			},
		},

		{
			// A labeled partial application embedded at file level,
			// whose callee is a field of the file.
			name: "Func_PartialApplicationAtFileLevel",
			archive: `-- a.cue --
@experiment(functions)

package p

f: {f: 1}
f(a: 1, ...)
`,
			expectDefinitions: map[position][]position{
				ln(3, 2, "p"): {self},
				ln(5, 1, "f"): {self, ln(5, 2, "f")},
				ln(5, 2, "f"): {self},
				ln(6, 1, "f"): {ln(5, 1, "f"), ln(5, 2, "f")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 24): {f: []string{"f"}},
				or(34, 37): {f: []string{"f"}},
				or(37, 39): {f: []string{"f"}, e: []string{"f"}},
				or(39, 41): {f: []string{"f"}},
				or1(41):    {e: []string{"f"}},
				or1(43):    {e: []string{"f"}},
				or(45, 47): {f: []string{"f"}, e: []string{"f"}},
				or1(49):    {e: []string{"f"}},
				or(51, 58): {e: []string{"f"}},
			},
		},

		{
			// The result of a partial application denotes its callee as
			// an embedding of it does: the callee's fields show through
			// it, and a label in a later call reaches its parameters.
			name: "Func_PartialApplicationEmbedsCallee",
			archive: `-- a.cue --
@experiment(functions)
g: func(x: int, n: int) -> int: x * n
f: g | {legacy: true}
p: f(x: 1, ...)
q: {f, y: 1}
r: p.legacy
s: q.legacy
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "g"):      {self},
				ln(2, 1, "x"):      {self},
				ln(2, 3, "n"):      {self},
				ln(2, 2, "x"):      {ln(2, 1, "x")},
				ln(2, 6, "n"):      {ln(2, 3, "n")},
				ln(3, 1, "f"):      {self},
				ln(3, 1, "g"):      {ln(2, 1, "g")},
				ln(3, 1, "legacy"): {self},
				ln(4, 1, "p"):      {self},
				ln(4, 1, "f"):      {ln(3, 1, "f")},
				ln(4, 1, "x"):      {ln(2, 1, "x")},
				ln(5, 1, "q"):      {self},
				ln(5, 1, "f"):      {ln(3, 1, "f")},
				ln(5, 1, "y"):      {self},
				ln(6, 1, "r"):      {self},
				ln(6, 1, "p"):      {ln(4, 1, "p")},
				ln(6, 1, "legacy"): {ln(3, 1, "legacy")},
				ln(7, 1, "s"):      {self},
				ln(7, 1, "q"):      {ln(5, 1, "q")},
				ln(7, 1, "legacy"): {ln(3, 1, "legacy")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25):   {f: []string{"f", "g", "p", "q", "r", "s"}},
				or1(25):      {e: []string{"f", "g", "p", "q", "r", "s"}},
				or(33, 38):   {e: []string{"f", "g", "n", "p", "q", "r", "s", "x"}},
				or(41, 46):   {e: []string{"f", "g", "n", "p", "q", "r", "s", "x"}},
				or(49, 61):   {e: []string{"f", "g", "n", "p", "q", "r", "s", "x"}},
				or(61, 63):   {f: []string{"f", "g", "p", "q", "r", "s"}},
				or(63, 66):   {f: []string{"legacy"}, e: []string{"f", "g", "p", "q", "r", "s"}},
				or(66, 68):   {e: []string{"f", "g", "p", "q", "r", "s"}},
				or1(68):      {f: []string{"legacy"}, e: []string{"f", "g", "p", "q", "r", "s"}},
				or(69, 76):   {f: []string{"legacy"}},
				or1(76):      {e: []string{"f", "g", "legacy", "p", "q", "r", "s"}},
				or1(81):      {e: []string{"f", "g", "legacy", "p", "q", "r", "s"}},
				or(83, 85):   {f: []string{"f", "g", "p", "q", "r", "s"}},
				or(85, 88):   {f: []string{"legacy"}, e: []string{"f", "g", "p", "q", "r", "s"}},
				or(88, 90):   {e: []string{"n", "x"}},
				or1(90):      {e: []string{"f", "g", "p", "q", "r", "s"}},
				or(92, 99):   {e: []string{"f", "g", "p", "q", "r", "s"}},
				or(99, 101):  {f: []string{"f", "g", "p", "q", "r", "s"}},
				or(101, 103): {f: []string{"legacy", "y"}, e: []string{"f", "g", "p", "q", "r", "s"}},
				or(103, 105): {f: []string{"legacy", "y"}, e: []string{"f", "g", "p", "q", "r", "s", "y"}},
				or1(105):     {f: []string{"legacy", "y"}, e: []string{"f", "g", "p", "q", "r", "s"}},
				or(106, 108): {f: []string{"legacy", "y"}},
				or1(108):     {e: []string{"f", "g", "p", "q", "r", "s", "y"}},
				or1(110):     {e: []string{"f", "g", "p", "q", "r", "s", "y"}},
				or(112, 114): {f: []string{"f", "g", "p", "q", "r", "s"}},
				or(114, 117): {e: []string{"f", "g", "p", "q", "r", "s"}},
				or(117, 124): {e: []string{"legacy"}},
				or(124, 126): {f: []string{"f", "g", "p", "q", "r", "s"}},
				or(126, 129): {e: []string{"f", "g", "p", "q", "r", "s"}},
				or(129, 136): {e: []string{"legacy", "y"}},
			},
		},

		{
			// A label of a call whose callee resolves to no function
			// resolves to nothing and offers no completions.
			name: "Func_UnresolvedCallee",
			archive: `-- a.cue --
@experiment(functions)
scale: func(x: int, by: int) -> int: x * by
y: scael(x: 3, by: 4)
n: 3
w: n(x: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "scale"): {self},
				ln(2, 1, "x"):     {self},
				ln(2, 1, "by"):    {self},
				ln(2, 2, "x"):     {ln(2, 1, "x")},
				ln(2, 2, "by"):    {ln(2, 1, "by")},
				ln(3, 1, "y"):     {self},
				ln(4, 1, "n"):     {self},
				ln(5, 1, "w"):     {self},
				ln(5, 1, "n"):     {ln(4, 1, "n")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 29):   {f: []string{"n", "scale", "w", "y"}},
				or1(29):      {e: []string{"n", "scale", "w", "y"}},
				or(37, 42):   {e: []string{"by", "n", "scale", "w", "x", "y"}},
				or(46, 51):   {e: []string{"by", "n", "scale", "w", "x", "y"}},
				or(54, 67):   {e: []string{"by", "n", "scale", "w", "x", "y"}},
				or(67, 69):   {f: []string{"n", "scale", "w", "y"}},
				or(69, 76):   {e: []string{"n", "scale", "w", "y"}},
				or1(78):      {e: []string{"n", "scale", "w", "y"}},
				or(80, 82):   {e: []string{"n", "scale", "w", "y"}},
				or1(85):      {e: []string{"n", "scale", "w", "y"}},
				or(87, 89):   {e: []string{"n", "scale", "w", "y"}},
				or(89, 91):   {f: []string{"n", "scale", "w", "y"}},
				or1(91):      {e: []string{"n", "scale", "w", "y"}},
				or1(93):      {e: []string{"n", "scale", "w", "y"}},
				or(94, 96):   {f: []string{"n", "scale", "w", "y"}},
				or(96, 99):   {e: []string{"n", "scale", "w", "y"}},
				or1(101):     {e: []string{"n", "scale", "w", "y"}},
				or(103, 105): {e: []string{"n", "scale", "w", "y"}},
			},
		},

		{
			// A list's ellipsis stands in for its elements, not for the
			// parameters a call label looks up.
			name: "Func_ListIsNotCallable",
			archive: `-- a.cue --
@experiment(functions)
f: [...{b: int}]
y: f(b: 1)
`,
			expectDefinitions: map[position][]position{
				ln(2, 1, "f"): {self},
				ln(2, 1, "b"): {self},
				ln(3, 1, "y"): {self},
				ln(3, 1, "f"): {ln(2, 1, "f")},
			},
			expectCompletions: map[offsetRange]fieldEmbedCompletions{
				or(22, 25): {f: []string{"f", "y"}},
				or(25, 27): {e: []string{"f", "y"}},
				or(27, 31): {f: []string{"b"}, e: []string{"f", "y"}},
				or(31, 33): {f: []string{"b"}},
				or(33, 38): {e: []string{"b", "f", "y"}},
				or1(39):    {e: []string{"f", "y"}},
				or(40, 42): {f: []string{"f", "y"}},
				or(42, 45): {e: []string{"f", "y"}},
				or1(47):    {e: []string{"f", "y"}},
				or(49, 51): {e: []string{"f", "y"}},
			},
		},
	}.run(t)
}

// TestCompletionRanges checks the range of text that the completions
// offered within a path element replace: the element itself, in its
// entirety, whatever precedes or follows it.
func TestCompletionRanges(t *testing.T) {
	src := `
@experiment(functions)
a: b: c: 1
x: a.b.c
y: a
z: a . b
g: scale
scale: func(x: int, by: int = 2) -> int: x * by
r: g(x: 3)
`[1:]

	testCases := []struct {
		name string
		// want is the element the completions must replace; the
		// cursor is at its start, shifted by delta.
		want  position
		delta int
	}{
		{name: "ident starting a dotted path", want: ln(3, 1, "a")},
		{name: "ident before a period, cursor at the period", want: ln(3, 1, "a"), delta: 1},
		{name: "selector within a dotted path", want: ln(3, 1, "b")},
		{name: "selector ending a dotted path, cursor after it", want: ln(3, 1, "c"), delta: 1},
		{name: "lone ident, cursor after it", want: ln(4, 1, "a"), delta: 1},
		{name: "selector after a spaced period", want: ln(5, 1, "b")},
		{name: "call label", want: ln(8, 1, "x")},
		{name: "call label, cursor after it", want: ln(8, 1, "x"), delta: 1},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fileAst, err := parser.ParseFile("a.cue", src, parser.ParseComments)
			qt.Assert(t, qt.IsNil(err))
			fileAst.Pos().File().SetContent([]byte(src))
			ev := eval.New(eval.Config{IP: ast.ImportPath{Path: "p"}.Canonical()}, fileAst)
			fe := ev.ForFile("a.cue")

			want := tc.want
			want.determineOffset(map[string]*ast.File{"a.cue": fileAst})
			wantStart, wantEnd := want.offset, want.offset+len(want.str)

			completions := fe.CompletionsForOffset(want.offset + tc.delta)
			qt.Assert(t, qt.Not(qt.HasLen(completions, 0)))
			for completion := range completions {
				qt.Check(t, qt.Equals(completion.Start, wantStart), qt.Commentf("%#v", completion))
				qt.Check(t, qt.Equals(completion.End, wantEnd), qt.Commentf("%#v", completion))
			}
		})
	}
}

// TestCompletionRangesWithNoElement checks the range of the
// completions offered where the path at the cursor has no element the
// cursor is in: after a "." ending a line, whose selector the parser
// synthesizes on the next line, and just after an embed attribute,
// which only leads to what it embeds.
func TestCompletionRangesWithNoElement(t *testing.T) {
	src := `
a: b: 1
x: a.
y: 1
z: _ @embed(file=z.json)
`[1:]
	afterPeriod := strings.Index(src, "a.") + len("a.")
	afterAttr := strings.Index(src, "@embed") + len("@embed(file=z.json)")

	testCases := []struct {
		name   string
		cursor int
		// want is a name the completions must include.
		want string
		// wantStart and wantEnd bound the text the completions replace.
		wantStart, wantEnd int
	}{
		{name: "after a period ending a line", cursor: afterPeriod, want: "b", wantStart: afterPeriod, wantEnd: afterPeriod},
		{name: "after an embed attribute", cursor: afterAttr, want: "a", wantStart: afterAttr, wantEnd: afterAttr},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fileAst, _ := parser.ParseFile("a.cue", src, parser.ParseComments)
			qt.Assert(t, qt.IsNotNil(fileAst))
			fileAst.Pos().File().SetContent([]byte(src))
			ev := eval.New(eval.Config{
				IP: ast.ImportPath{Path: "p"}.Canonical(),
				ForEmbedAttribute: func(token.Pos) (*embed.Embed, []*eval.Evaluator) {
					return &embed.Embed{}, []*eval.Evaluator{eval.New(eval.Config{PackageIsEmbedded: true})}
				},
			}, fileAst)
			fe := ev.ForFile("a.cue")

			completions := fe.CompletionsForOffset(tc.cursor)
			qt.Assert(t, qt.Not(qt.HasLen(completions, 0)))
			found := false
			for completion, names := range completions {
				qt.Check(t, qt.Equals(completion.Start, tc.wantStart), qt.Commentf("%#v", completion))
				qt.Check(t, qt.Equals(completion.End, tc.wantEnd), qt.Commentf("%#v", completion))
				if _, ok := names[tc.want]; ok {
					found = true
				}
			}
			qt.Assert(t, qt.IsTrue(found))
		})
	}
}

// TestCompletionsRepeatable checks the completions which fresh
// evaluators of the same source offer for the same cursor, including
// the nodes of the names.
func TestCompletionsRepeatable(t *testing.T) {
	testCases := []struct {
		name string
		// src holds the cursor as a "^".
		src string
		// want lists the distinct results. Each has a line per
		// completion: its kind, its range relative to the cursor, and
		// the field paths of the nodes of each name, or just the name if
		// they have none.
		want []string
	}{
		{
			name: "start of first operand",
			src:  "a: 1\nb: {c: 2, x: ^a | c}\n",
			want: []string{"variable 0 1: a b b.c b.x"},
		},
		{
			name: "within source of for clause",
			src:  "abc: 1\nb: {for k, v in a^bc {c: k}}\n",
			want: []string{"variable -1 2: abc b"},
		},
		{
			name: "within later element of source of for clause",
			src:  "abc: {def: 1}\nb: {for k, v in abc.d^ef {c: k}}\n",
			want: []string{"variable -1 2: abc.def"},
		},
		{
			name: "condition without space before struct",
			src:  "a: true\nb: {if a^{c: 2}}\n",
			want: []string{"field 0 0: b.c\nvariable -1 0: a b"},
		},
		{
			name: "field with the name of a for clause's variable",
			src:  "b: {k: 1, for k, v in ^[1] {}}\n",
			want: []string{"variable 0 0: b b.k"},
		},
		{
			name: "outer field with the name of a for clause's variable",
			src:  "a: {k: 1, b: {for k, v in ^[1] {}}}\n",
			want: []string{"variable 0 0: a a.b a.k"},
		},
		{
			name: "field shadowed in the source of a for clause",
			src:  "b: {k: 1, for i, v in {k:^ int} {}}\n",
			want: []string{"variable 0 0: b i k"},
		},
		{
			name: "field declared in an operand",
			src:  "T: {n: int}\nt: T^ & {n: 1}\n",
			want: []string{"field -1 0: T.n|t.n\nvariable -1 0: T t"},
		},
		{
			name: "field of two structs, one including the other",
			src:  "T: {n: int}\nU: {T, n: 1}\nt: T & U\nx: t.^n\n",
			want: []string{"variable 0 1: T.n|U.n"},
		},
		{
			name: "field of two unrelated structs",
			src:  "T: {n: int}\nU: {n: 1}\nt: T & U\nx: t.^n\n",
			want: []string{"variable 0 1: T.n|U.n"},
		},
		{
			name: "field of structs in a reference cycle",
			src:  "T: {n: int}\nX: U.w.v\nU: {n: 1, X, w: v: T}\nt: X & U\nx: t.^n\n",
			want: []string{"variable 0 1: T.n|U.n U.w"},
		},
		{
			name: "field of two operands",
			src:  "b: ^{k: 1}.k & {k: 2}\n",
			want: []string{"field 0 0: b.k\nvariable 0 0: b"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			before, after, found := strings.Cut(tc.src, "^")
			qt.Assert(t, qt.IsTrue(found))
			fileAst, err := parser.ParseFile("a.cue", before+after)
			qt.Assert(t, qt.IsNil(err))

			got := make(map[string]struct{})
			// Two outcomes decided by the iteration order of a small map
			// can be as uneven as 7 to 1, so 200 attempts miss the rarer
			// one less than once in a billion runs.
			for range 200 {
				fe := eval.New(eval.Config{}, fileAst).ForFile("a.cue")
				var lines []string
				for completion, names := range fe.CompletionsForOffset(len(before)) {
					kind := "field"
					if completion.Kind == eval.VariableCompletion {
						kind = "variable"
					}
					line := fmt.Sprintf("%s %d %d:", kind, completion.Start-len(before), completion.End-len(before))
					for _, name := range slices.Sorted(maps.Keys(names)) {
						var paths []string
						for _, node := range names[name] {
							if path, ok := node.FieldPath(); ok {
								paths = append(paths, strings.Join(path, "."))
							}
						}
						if len(paths) == 0 {
							paths = []string{name}
						}
						slices.Sort(paths)
						line += " " + strings.Join(paths, "|")
					}
					lines = append(lines, line)
				}
				slices.Sort(lines)
				got[strings.Join(lines, "\n")] = struct{}{}
			}
			qt.Assert(t, qt.DeepEquals(slices.Sorted(maps.Keys(got)), tc.want))
		})
	}
}

// TestUsagesFindUnevaluatedLabels checks that the references at a
// parameter include the call labels binding it in fields that nothing
// has evaluated: the first query of a fresh evaluator finds the label
// in q, and so does the first one after a reset.
func TestUsagesFindUnevaluatedLabels(t *testing.T) {
	src := `
@experiment(functions)
p: (func(a: int, b: int) -> int: a + b)(a: 1, ...)
q: p(b: 2)
`[1:]
	fileAst, err := parser.ParseFile("a.cue", src, parser.ParseComments)
	qt.Assert(t, qt.IsNil(err))
	fileAst.Pos().File().SetContent([]byte(src))
	ev := eval.New(eval.Config{IP: ast.ImportPath{Path: "p"}.Canonical()}, fileAst)

	for range 2 {
		fe := ev.ForFile("a.cue")
		var got []string
		for _, node := range fe.UsagesForOffset(strings.Index(src, "b: int"), true) {
			pos := node.Pos().Position()
			got = append(got, fmt.Sprintf("%d:%d", pos.Line, pos.Column))
		}
		slices.Sort(got)
		qt.Assert(t, qt.DeepEquals(got, []string{"2:18", "2:38", "3:6"}))
		ev.Reset()
	}
}

// definitionKeysForOffset reports the source-level keys of the
// declarations of the definitions that the given offset resolves to.
func definitionKeysForOffset(fe *eval.FileEvaluator, offset int) []ast.Node {
	var keys []ast.Node
	for _, node := range fe.DefinitionNodesForOffset(offset) {
		for decl := range node.Decls() {
			if key := decl.Key(); key != nil {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// oldAliasVersion is the last language version accepting the prefix alias
// syntax, which is rejected from v0.18.0 on where @experiment(aliasv2) is
// stable.
const oldAliasVersion = "v0.17.0"

type testCase struct {
	name    string
	archive string
	// langVersion pins the language version used to parse the archive.
	langVersion string
	// parseError, if set, is a regular expression matching the error
	// every file fails to parse with; the test then runs on the syntax
	// tree the parser recovers.
	parseError        string
	expectDefinitions map[position][]position
	expectCompletions map[offsetRange]fieldEmbedCompletions
	expectUsagesExtra map[position]map[bool][]position
	importedBy        map[string][]string
}

type fieldEmbedCompletions struct {
	// field completions
	f []string
	// embed completions
	e []string
}

type testCases []testCase

func (tcs testCases) run(t *testing.T) {
	for _, tc := range tcs {
		t.Run(tc.name, func(t *testing.T) {
			var files []*ast.File
			filesByName := make(map[string]*ast.File)
			filesByPkg := make(map[string][]*ast.File)

			ar := txtar.Parse([]byte(tc.archive))
			qt.Assert(t, qt.IsTrue(len(ar.Files) > 0))

			for _, fh := range ar.Files {
				fileAst, err := parser.ParseFile(fh.Name, fh.Data,
					parser.ParseComments, parser.Version(tc.langVersion))
				if tc.parseError == "" {
					qt.Assert(t, qt.IsNil(err))
				} else {
					qt.Assert(t, qt.ErrorMatches(err, tc.parseError))
				}
				qt.Assert(t, qt.IsNotNil(fileAst))
				fileAst.Pos().File().SetContent(fh.Data)
				files = append(files, fileAst)
				filesByName[fh.Name] = fileAst
				pkgName := fileAst.PackageName()
				filesByPkg[pkgName] = append(filesByPkg[pkgName], fileAst)
			}

			// Determining offsets. For all of these, we mutate the map
			// keys, and they are not pointers. This means we need to
			// delete the entry from the map, then do the mutation, then
			// re-add to the map.
			expectDefinitions := tc.expectDefinitions
			for from, tos := range expectDefinitions {
				delete(expectDefinitions, from)
				from.determineOffset(filesByName)
				for i := range tos {
					to := &tos[i]
					to.determineOffset(filesByName)
				}
				expectDefinitions[from] = tos
			}
			expectCompletions := tc.expectCompletions
			for from, completions := range expectCompletions {
				delete(expectCompletions, from)
				from.setFilename(filesByName)
				expectCompletions[from] = completions
			}

			expectUsagesExtra := tc.expectUsagesExtra
			for from, usagesM := range expectUsagesExtra {
				delete(expectUsagesExtra, from)
				from.determineOffset(filesByName)
				for _, usages := range usagesM {
					for i := range usages {
						use := &usages[i]
						use.determineOffset(filesByName)
					}
				}
				expectUsagesExtra[from] = usagesM
			}

			analyse := func() testCaseAnalysis {
				evalByFilename := make(map[string]*eval.Evaluator)
				evalByPkgName := make(map[string]*eval.Evaluator)
				forPackage := func(importPath ast.ImportPath) *eval.Evaluator {
					return evalByPkgName[importPath.String()]
				}
				importCanonicalisation := make(map[string]ast.ImportPath)
				analysis := testCaseAnalysis{
					evalByFilename: evalByFilename,
				}

				for pkgName, files := range filesByPkg {
					ip := ast.ImportPath{Path: pkgName}.Canonical()
					importCanonicalisation[pkgName] = ip
					pkgImporters := func() []*eval.Evaluator {
						pkgNames := tc.importedBy[pkgName]
						eval := make([]*eval.Evaluator, len(pkgNames))
						for i, pkgName := range pkgNames {
							eval[i] = evalByPkgName[pkgName]
						}
						return eval
					}
					config := eval.Config{
						IP:                     ip,
						ImportCanonicalisation: importCanonicalisation,
						ForPackage:             forPackage,
						PkgImporters:           pkgImporters,
					}
					eval := eval.New(config, files...)
					evalByPkgName[pkgName] = eval
					for _, fileAst := range files {
						evalByFilename[fileAst.Filename] = eval
					}
				}
				return analysis
			}

			// The subtests need fresh [*eval.FileEvaluator]
			// because each subtest causes mutations.
			tc.testDefinitions(t, files, analyse())
			tc.testCompletions(t, files, analyse())
			tc.testUsages(t, files, analyse())
		})
	}
}

type testCaseAnalysis struct {
	evalByFilename map[string]*eval.Evaluator
}

func (tc *testCase) testDefinitions(t *testing.T, files []*ast.File, analysis testCaseAnalysis) {
	evalByFilename := analysis.evalByFilename
	t.Run("definitions", func(t *testing.T) {
		ranges := rangeset.NewFilenameRangeSet()

		for posFrom, positionsWant := range tc.expectDefinitions {
			filename := posFrom.filename
			fileEval := forFile(t, evalByFilename, filename)

			offset := posFrom.offset
			ranges.Add(filename, offset, offset+len(posFrom.str)+1)

			for i := range len(posFrom.str) + 1 {
				// Test every offset within the "from" token
				offset := offset + i
				nodesGot := definitionKeysForOffset(fileEval, offset)
				fileOffsetsGot := make([]fileOffset, len(nodesGot))
				for j, node := range nodesGot {
					fileOffsetsGot[j] = fileOffsetForTokenPos(node.Pos().Position())
				}
				fileOffsetsWant := make([]fileOffset, len(positionsWant))
				for j, posWant := range positionsWant {
					if posWant == self {
						fileOffsetsWant[j] = posFrom.fileOffset()
					} else {
						fileOffsetsWant[j] = posWant.fileOffset()
					}
				}
				slices.SortFunc(fileOffsetsGot, cmpFileOffsets)
				slices.SortFunc(fileOffsetsWant, cmpFileOffsets)
				qt.Check(t, qt.DeepEquals(fileOffsetsGot, fileOffsetsWant), qt.Commentf("from %#v(+%d)", posFrom, i))
			}
		}

		// Test that all offsets not explicitly mentioned in
		// expectations, resolve to nothing.
		for _, fileAst := range files {
			filename := fileAst.Filename
			fileEval := forFile(t, evalByFilename, filename)
			for i := range fileAst.Pos().File().Content() {
				if ranges.Contains(filename, i) {
					continue
				}
				nodesGot := definitionKeysForOffset(fileEval, i)
				fileOffsetsGot := make([]fileOffset, len(nodesGot))
				for j, node := range nodesGot {
					fileOffsetsGot[j] = fileOffsetForTokenPos(node.Pos().Position())
				}
				qt.Check(t, qt.DeepEquals(fileOffsetsGot, []fileOffset{}), qt.Commentf("file: %q, offset: %d", filename, i))
			}
		}
	})
}

func connectedComponents(edges map[position][]position) [][]position {
	// Build undirected adjacency
	adj := maps.Clone(edges)
	for posUse, posDfns := range edges {
		for _, posDfn := range posDfns {
			adj[posDfn] = append(adj[posDfn], posUse)
		}
	}

	visited := make(map[position]struct{})
	var components [][]position

	var dfs func(position, *[]position)
	dfs = func(p position, component *[]position) {
		visited[p] = struct{}{}
		*component = append(*component, p)
		for _, neighbour := range adj[p] {
			if _, found := visited[neighbour]; !found {
				dfs(neighbour, component)
			}
		}
	}

	for pos := range adj {
		if _, found := visited[pos]; !found {
			component := []position{}
			dfs(pos, &component)
			components = append(components, component)
		}
	}

	return components
}

func (tc *testCase) testUsages(t *testing.T, files []*ast.File, analysis testCaseAnalysis) {
	t.Run("usages", func(t *testing.T) {
		// UsagesForOffset has two modes: whether or not to include
		// field declarations in the results. We wish to test both
		// modes.
		//
		// When *excluding* declarations, we can form the expected
		// usages by simply inverting the expected definitions. There
		// are two wrinkles:
		//
		// 1. When examining the expected definitions, we must exclude
		// those where the key is a field declation itself. These can be
		// detected by the fact the value will contain self - i.e. the
		// field declaration resolves to itself.
		//
		// 2. We need to detect dynamic indexing specially. See comments
		// below.
		expectUsagesExcluding := make(map[position][]position)
		for posUse, posDfns := range tc.expectDefinitions {
			if slices.Contains(posDfns, self) {
				continue
			} else if strings.HasSuffix(posUse.str, `"]`) {
				// If posUse ends with "] then we assume it's a const
				// string dynamic index into a struct. These can be
				// inverted. E.g.
				//
				//	{"g": 13}["g"]
				//
				// works correctly in both directions.
			} else if strings.HasSuffix(posUse.str, `]`) {
				// Otherwise, it's either a const number dynamic index, or
				// some reference. These can't be inverted so we have to
				// skip. The const number can't be inverted because in the
				// list, there's no key element to query for usages
				// (i.e. we don't support [0: a, 1: b, 2: c][1]); and
				// references in dynamic indexes are not evaluated by our
				// evaluator.
				continue
			}
			for _, use := range posDfns {
				expectUsagesExcluding[use] = append(expectUsagesExcluding[use], posUse)
			}
		}

		// When *including* declarations, things get a bit more
		// complex. Consider:
		//
		//	d: x: 17         // let's call this x1
		//	r: d & {x: int}  // let's call this x2
		//
		// Here, the x on line 1 resolves only to itself, whilst the x
		// on line 2 resolves to both. I.e. we would have in
		// expectDefinitions:
		//
		//	use       -> definitions
		//	ln(1,1,x) -> {self}              (i.e. x1 -> {x1})
		//	ln(2,1,x) -> {self, ln(1,1,"x"}} (i.e. x2 -> {x1, x2})
		//
		// If we simply invert this we get
		//
		//	def -> uses
		//	x1  -> {x1, x2} // this is fine
		//	x2  -> {x2}     // this is wrong
		//
		// This entry for x2 is wrong. UsagesForOffset starts by
		// resolving the token at the offset and then establishing uses
		// of whatever it has resolved to. So x2 would be resolved to
		// {x1,x2} and then we'd search for uses of both of these.
		//
		// This problem only occurs for keys of expectDefinitions which
		// are themselves field declaration. In the above example, d.x
		// is distinct from r.x and so it is correct that x1 does *not*
		// resolve to x2. Again, we detect these scenarios because an
		// entry in expectDefinitions for a field declaration will
		// always contain self in its value (i.e. the field declaration
		// resolves to itself).
		//
		// So we find these field declarations only within
		// expectDefinitions. We treat these definitions as an
		// *undirected* graph and establish the connected components. In
		// the above example, that'll group x1 and x2 together into a
		// component. Then we invert the expectDefinitions, but, we add
		// in the full component for each definition. So, in the above
		// example, rather than simply inverting
		//
		//	use -> def
		//	x1 -> {x1}
		//
		// we would find the rhs element belongs to the component
		// {x1,x2}, and so we would actually be inverting
		//
		//	use -> def
		//	x1 -> {x1, x2}
		//
		// This then ensures the expectUsagesIncluding contains
		//
		//	def -> uses
		//	x1  -> {x1, x2}
		//	x2  -> {x1, x2}

		declarations := make(map[position][]position)
		for posUse, posDfns := range tc.expectDefinitions {
			posDfns := slices.Clone(posDfns)
			for i, posDfn := range posDfns {
				if posDfn == self { // this must be a field declaration
					posDfns[i] = posUse
					declarations[posUse] = posDfns
				}
			}
		}

		// componentsByMembers maps from any component member to its
		// full component.
		componentsByMembers := make(map[position][]position)
		for _, component := range connectedComponents(declarations) {
			for _, pos := range component {
				componentsByMembers[pos] = component
			}
		}

		expectUsagesIncluding := make(map[position][]position)
		for posUse, posDfns := range tc.expectDefinitions {
			if strings.HasSuffix(posUse.str, `"]`) {
				// Same logic as when calculating expectUsagesExcluding.
			} else if strings.HasSuffix(posUse.str, `]`) {
				// Same logic as when calculating expectUsagesExcluding.
				continue
			}

			// Expand each definition via its component.
			expandedDfns := make(map[position]struct{})
			worklist := posDfns
			for len(worklist) > 0 {
				posDfn := worklist[0]
				worklist = worklist[1:]
				if posDfn == self {
					// Unlike expectUsagesExcluding, we allow self here.
					posDfn = posUse
				}
				if _, seen := expandedDfns[posDfn]; seen {
					continue
				}
				expandedDfns[posDfn] = struct{}{}
				worklist = append(worklist, componentsByMembers[posDfn]...)
			}

			for posDfn := range expandedDfns {
				expectUsagesIncluding[posDfn] = append(expectUsagesIncluding[posDfn], posUse)
			}
		}

		for _, includeDefinitions := range []bool{false, true} {
			var expectUsages map[position][]position
			if includeDefinitions {
				expectUsages = expectUsagesIncluding
			} else {
				expectUsages = expectUsagesExcluding
			}

			for posUse, posDfnsM := range tc.expectUsagesExtra {
				posDfns := expectUsages[posUse]
				for _, posDfn := range posDfnsM[includeDefinitions] {
					if posDfn == self {
						posDfn = posUse
					}
					posDfns = append(posDfns, posDfn)
				}
				expectUsages[posUse] = posDfns
			}

			for posUse, positionsWant := range expectUsages {
				filename := posUse.filename
				fe := forFile(t, analysis.evalByFilename, filename)

				fileOffsetsWant := make([]fileOffset, len(positionsWant))
				for j, p := range positionsWant {
					fileOffsetsWant[j] = p.fileOffset()
				}

				offset := posUse.offset
				for i := range len(posUse.str) {
					// Test every offset within the "use" token
					offset := offset + i
					nodesGot := fe.UsagesForOffset(offset, includeDefinitions)
					fileOffsetsGot := make([]fileOffset, len(nodesGot))
					for j, node := range nodesGot {
						fileOffsetsGot[j] = fileOffsetForTokenPos(node.Pos().Position())
					}
					slices.SortFunc(fileOffsetsGot, cmpFileOffsets)
					slices.SortFunc(fileOffsetsWant, cmpFileOffsets)
					qt.Check(t, qt.DeepEquals(fileOffsetsGot, fileOffsetsWant), qt.Commentf("from %#v(+%d) includeDefinitions? %v", posUse, i, includeDefinitions))
				}
			}
		}
	})
}

func (tc *testCase) testCompletions(t *testing.T, files []*ast.File, analysis testCaseAnalysis) {
	evalByFilename := analysis.evalByFilename
	t.Run("completions", func(t *testing.T) {
		defer func() {
			if t.Failed() {
				tc.dumpCompletions(t, files, evalByFilename)
			}
		}()

		ranges := rangeset.NewFilenameRangeSet()

		for curRange, completionWant := range tc.expectCompletions {
			fieldCompletionWant := completionWant.f
			embedCompletionWant := completionWant.e
			slices.Sort(fieldCompletionWant)
			slices.Sort(embedCompletionWant)
			filename := curRange.filename
			fe := forFile(t, evalByFilename, filename)

			ranges.Add(filename, curRange.from, curRange.to)

			for i := curRange.from; i < curRange.to; i++ {
				fieldCompletionGot := make(map[string]eval.NodeSet)
				embedCompletionGot := make(map[string]eval.NodeSet)
				for completions, names := range fe.CompletionsForOffset(i) {
					if completions.Kind == eval.FieldCompletion {
						maps.Copy(fieldCompletionGot, names)
					}
					if completions.Kind == eval.VariableCompletion {
						maps.Copy(embedCompletionGot, names)
					}
				}
				fieldCompletionGotSlice := slices.Collect(maps.Keys(fieldCompletionGot))
				slices.Sort(fieldCompletionGotSlice)
				embedCompletionGotSlice := slices.Collect(maps.Keys(embedCompletionGot))
				slices.Sort(embedCompletionGotSlice)
				qt.Check(t, qt.DeepEquals(fieldCompletionGotSlice, fieldCompletionWant), qt.Commentf("from %#v[%d]", curRange, i))
				qt.Check(t, qt.DeepEquals(embedCompletionGotSlice, embedCompletionWant), qt.Commentf("from %#v[%d]", curRange, i))
			}
		}

		// Test that all offsets not explicitly mentioned in
		// expectations, complete to nothing.
		for _, fileAst := range files {
			filename := fileAst.Filename
			fe := forFile(t, evalByFilename, filename)

			for i := range fileAst.Pos().File().Content() {
				if ranges.Contains(filename, i) {
					continue
				}
				completions := fe.CompletionsForOffset(i)
				qt.Check(t, qt.DeepEquals(completions, nil), qt.Commentf("file: %q, offset: %d, got %d completions", filename, i, len(completions)))
			}
		}
	})
}

// forFile returns the evaluator of the named file, failing the test if
// there is none.
func forFile(t *testing.T, evalByFilename map[string]*eval.Evaluator, filename string) *eval.FileEvaluator {
	t.Helper()
	e := evalByFilename[filename]
	qt.Assert(t, qt.IsNotNil(e), qt.Commentf("file: %q", filename))
	fe := e.ForFile(filename)
	qt.Assert(t, qt.IsNotNil(fe), qt.Commentf("file: %q", filename))
	return fe
}

func (tc *testCase) dumpCompletions(t *testing.T, files []*ast.File, evalByFilename map[string]*eval.Evaluator) {
	for _, fileAst := range files {
		filename := fileAst.Filename
		fe := forFile(t, evalByFilename, filename)
		content := fileAst.Pos().File().Content()

		var strs []string
		var curRange *offsetRange
		var prevFields, prevEmbeds []string
		for i := range content {
			fieldCompletionGot := make(map[string]eval.NodeSet)
			embedCompletionGot := make(map[string]eval.NodeSet)
			for completions, names := range fe.CompletionsForOffset(i) {
				if completions.Kind == eval.FieldCompletion {
					maps.Copy(fieldCompletionGot, names)
				}
				if completions.Kind == eval.VariableCompletion {
					maps.Copy(embedCompletionGot, names)
				}
			}
			fieldCompletionGotSlice := slices.Collect(maps.Keys(fieldCompletionGot))
			slices.Sort(fieldCompletionGotSlice)
			embedCompletionGotSlice := slices.Collect(maps.Keys(embedCompletionGot))
			slices.Sort(embedCompletionGotSlice)
			if curRange != nil {
				if slices.Equal(prevFields, fieldCompletionGotSlice) && slices.Equal(prevEmbeds, embedCompletionGotSlice) {
					curRange.to = i + 1
					continue
				}
				strs = completionString(files, curRange, prevFields, prevEmbeds, strs)
			}
			curRange = &offsetRange{
				filename: filename,
				from:     i,
				to:       i + 1,
			}
			prevFields = fieldCompletionGotSlice
			prevEmbeds = embedCompletionGotSlice
		}
		strs = completionString(files, curRange, prevFields, prevEmbeds, strs)

		if len(strs) > 0 {
			t.Log("Suggested expectCompletions: map[offsetRange]fieldEmbedCompletions{\n" + strings.Join(strs, "\n") + "\n},\n")
		}
	}
}

func completionString(files []*ast.File, curRange *offsetRange, fieldCompletionsGot, embedCompletionsGot, acc []string) []string {
	if curRange == nil || len(fieldCompletionsGot) == 0 && len(embedCompletionsGot) == 0 {
		return acc
	}
	msg := ""
	if len(files) == 1 {
		if curRange.from+1 == curRange.to {
			msg = fmt.Sprintf("\tor1(%d): ", curRange.from)
		} else {
			msg = fmt.Sprintf("\tor(%d, %d): ", curRange.from, curRange.to)
		}
	} else {
		msg = fmt.Sprintf("\torf(%q, %d, %d): ", curRange.filename, curRange.from, curRange.to)
	}

	var strs []string
	fields := strings.Join(fieldCompletionsGot, `", "`)
	if fields != "" {
		fields = `f: []string{"` + fields + `"}`
		strs = append(strs, fields)
	}
	embeds := strings.Join(embedCompletionsGot, `", "`)
	if embeds != "" {
		embeds = `e: []string{"` + embeds + `"}`
		strs = append(strs, embeds)
	}

	msg += "{" + strings.Join(strs, `, `) + "},"
	return append(acc, msg)
}

type fileOffset struct {
	Filename string
	Offset   int
}

func cmpFileOffsets(a, b fileOffset) int {
	return cmp.Or(
		cmp.Compare(a.Filename, b.Filename),
		cmp.Compare(a.Offset, b.Offset),
	)
}

func fileOffsetForTokenPos(p token.Position) fileOffset {
	return fileOffset{p.Filename, p.Offset}
}

type position struct {
	filename string
	line     int
	n        int
	str      string
	offset   int
	content  string
}

func (p *position) String() string {
	return fmt.Sprintf(`fln(%q, %d, %d, %q)`, p.filename, p.line, p.n, p.str)
}

func (p position) fileOffset() fileOffset {
	return fileOffset{p.filename, p.offset}
}

// Convenience constructor to make a new [position] with the given
// line number (1-based), for the n-th (1-based) occurrence of str.
func ln(i, n int, str string) position {
	return position{
		line: i,
		n:    n,
		str:  str,
	}
}

// Convenience constructor to make a new [position] with the given
// line number (1-based), for the n-th (1-based) occurrence of str
// within the given file.
func fln(filename string, i, n int, str string) position {
	return position{
		filename: filename,
		line:     i,
		n:        n,
		str:      str,
	}
}

func (p *position) determineOffset(filesByName map[string]*ast.File) {
	if *p == self || p.offset != 0 {
		return
	}
	if p.filename == "" {
		if len(filesByName) == 1 {
			for name := range filesByName {
				p.filename = name
			}
		} else {
			panic("no filename set and more than one file available")
		}
	}

	file := filesByName[p.filename].Pos().File()

	// lines is the (cumulative) byte-offset of the start of each line
	lines := file.Lines()
	startOffset := lines[p.line-1]
	endOffset := file.Size()
	if len(lines) > p.line {
		endOffset = lines[p.line]
	}
	content := string(file.Content())
	p.content = content
	line := content[startOffset:endOffset]
	n := p.n
	for i := range line {
		if strings.HasPrefix(line[i:], p.str) {
			n--
			if n == 0 {
				p.offset = startOffset + i
				return
			}
		}
	}
	panic("Failed to determine offset")
}

type offsetRange struct {
	filename string
	// from is the start of the range; it is inclusive.
	from int
	// to is the end of the range; it is exclusive.
	to int
}

// Convenience constructor to make a new [offsetRange] with the
// 0-based byte offset range.
func or(from, to int) offsetRange {
	return offsetRange{
		from: from,
		to:   to,
	}
}

// Convenience constructor to make a new [offsetRange] starting at
// from, and finishing 1 byte later.
func or1(from int) offsetRange {
	return offsetRange{
		from: from,
		to:   from + 1,
	}
}

// Convenience constructor to make a new [offsetRange] with the
// 0-based byte offset range within the given file.
func orf(filename string, from, to int) offsetRange {
	return offsetRange{
		filename: filename,
		from:     from,
		to:       to,
	}
}

func (or *offsetRange) setFilename(filesByName map[string]*ast.File) {
	if or.filename == "" {
		if len(filesByName) == 1 {
			for name := range filesByName {
				or.filename = name
			}
		} else {
			panic("no filename set and more than one file available")
		}
	}
}

// self is a convenience singleton which can be freely used in
// expectation values to refer to that expectation's key. Typically
// used to indicate a field's key should resolve to itself.
var self = position{offset: math.MinInt}
