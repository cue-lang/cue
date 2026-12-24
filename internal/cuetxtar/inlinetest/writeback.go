// Copyright 2026 CUE Authors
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

package inlinetest

// This file implements CUE_UPDATE write-backs for the inline test runner.
//
// The inline fill write-back rewrites @test attributes in-place using byte
// offsets, handling fill, force-overwrite, and todo-promotion.

import (
	"bytes"
	"slices"

	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/cuetest"
)

// ── inline fill write-back ─────────────────────────────────────────────────────

// inlineFillWrite records a byte-level replacement of a @test attribute, or a
// part of one, in a .cue archive file.  Used for these operations:
//   - fill: @test() → @test(eq, <value>) or @test(err, ...)
//   - force: @test(eq, old) → @test(eq, <actual>)  [CUE_UPDATE=force only]
//   - promote: @test(eq:todo, ...) → @test(eq, ...)
//   - positions: @test(err, pos=[]) → @test(err, pos=[...])
type inlineFillWrite struct {
	fileName   string // archive .cue file name, e.g. "in.cue"
	start, end int    // byte offsets in the original file data

	// newText returns the replacement text. It is only called once all writes
	// are known, as they may move the positions within the text.
	newText func() string

	// text is the latest result of newText. See [InlineRunner.finalPos].
	text string

	// gatePath, when non-empty, names the @test(eq:todo) being promoted:
	// dropGatedTodoPromotes removes this write if that todo failed under some
	// @test(permute) ordering, so an order-dependent todo keeps its :todo.
	gatePath cue.Path
}

// dropGatedTodoPromotes removes pending @test(eq:todo) promotions whose todo
// failed under some @test(permute) ordering. Such a todo is order-dependent — it
// matches in source order but not in others — so promoting it would turn the
// silent per-ordering todo failures into hard @test(eq) failures, breaking the
// permute on re-run.
func (r *InlineRunner) dropGatedTodoPromotes() {
	if len(r.todoFailedUnderPermute) == 0 {
		return
	}
	r.pendingWrites = slices.DeleteFunc(r.pendingWrites,
		func(ifw inlineFillWrite) bool {
			return len(ifw.gatePath.Selectors()) > 0 &&
				r.todoFailedUnderPermute[ifw.gatePath.String()]
		})
}

// applyInlineFillWritebacks applies all pending byte-level @test attribute
// rewrites to the archive.
//
// Under CUE_UPDATE=diff the archive is left alone and each file that would
// be rewritten is reported as a failure instead.
func (r *InlineRunner) applyInlineFillWritebacks() {
	// Drop eq:todo promotions for structs whose @test(permute) failed.
	r.dropGatedTodoPromotes()

	if len(r.pendingWrites) == 0 {
		return
	}
	r.finalWrites = slices.SortedFunc(slices.Values(r.pendingWrites), func(a, b inlineFillWrite) int {
		return a.start - b.start
	})
	// The texts hold positions which the length of other texts moves, so repeat
	// until they settle. That takes a few rounds, as only the number of digits in
	// a position can still change after the first; the limit is a safety net.
	for range 10 {
		changed := false
		for i := range r.finalWrites {
			w := &r.finalWrites[i]
			if text := w.newText(); text != w.text {
				w.text = text
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	for i, f := range r.archive.Files {
		data := r.updatedPrefix(f, len(f.Data))
		if cuetest.UpdateGolden(r.sinkOrT(), f.Name, f.Data, data) {
			r.archive.Files[i].Data = data
			r.updated = true
		}
	}
}

// updatedPrefix returns the first n bytes of f with finalWrites applied.
func (r *InlineRunner) updatedPrefix(f txtar.File, n int) []byte {
	var data []byte
	last := 0
	for _, w := range r.finalWrites {
		if w.fileName == f.Name && w.end <= n {
			data = append(data, f.Data[last:w.start]...)
			data = append(data, w.text...)
			last = w.end
		}
	}
	return append(data, f.Data[last:n]...)
}

// finalPos returns the line and column which p has with finalWrites applied.
func (r *InlineRunner) finalPos(p token.Pos) (line, col int) {
	if len(r.finalWrites) > 0 && p.Filename() != "" {
		fileName := r.relFilename(p.Filename())
		for _, f := range r.archive.Files {
			if f.Name == fileName {
				data := r.updatedPrefix(f, p.Offset())
				return 1 + bytes.Count(data, []byte("\n")), len(data) - bytes.LastIndexByte(data, '\n')
			}
		}
	}
	return p.Line(), p.Column()
}
