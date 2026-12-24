// Copyright 2026 The CUE Authors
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

package cuetxtar_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/internal/cuetdtest"
	"cuelang.org/go/internal/cuetxtar"
)

// writeArchive writes an archive named "a" below a new directory, which it
// returns with a function to read the archive back.
func writeArchive(t *testing.T, data string) (dir string, read func() string) {
	dir = filepath.Join(t.TempDir(), "testdata")
	qt.Assert(t, qt.IsNil(os.Mkdir(dir, 0o777)))
	file := filepath.Join(dir, "a.txtar")
	qt.Assert(t, qt.IsNil(os.WriteFile(file, []byte(data), 0o666)))
	return dir, func() string {
		data, err := os.ReadFile(file)
		qt.Assert(t, qt.IsNil(err))
		return string(data)
	}
}

// TestMatrixDefaultSkipped checks that an archive which the default
// configuration skips can still be updated.
func TestMatrixDefaultSkipped(t *testing.T) {
	t.Setenv("CUE_UPDATE", "1")
	dir, read := writeArchive(t, "#skip-v3\n-- in.cue --\n-- out/foo --\nold\n-- out/foo/stale --\nx\n")
	test := cuetxtar.TxTarTest{
		Root:   dir,
		Name:   "foo",
		Matrix: cuetdtest.FullMatrix,
	}
	test.Run(t, func(t *cuetxtar.Test) {
		t.Write([]byte("new\n"))
	})
	qt.Assert(t, qt.Equals(read(), "#skip-v3\n-- in.cue --\n-- out/foo --\nnew\n"))
}

func TestFormatInput(t *testing.T) {
	t.Setenv("CUE_FORMAT_TXTAR", "1")
	t.Setenv("CUE_UPDATE", "1")
	tests := []struct{ name, in, want string }{
		{"golden", "-- in.cue --\na:   1\n", "-- in.cue --\na: 1\n"},
		{"output", "-- in.cue --\na:   1\n-- out/other/a.cue --\na:   1\n", "-- in.cue --\na: 1\n-- out/other/a.cue --\na:   1\n"},
		{"tagged", "#noformat\n-- in.cue --\na:   1\n", "#noformat\n-- in.cue --\na:   1\n"},
		{"inline", "-- in.cue --\na:   1 @test(eq, 1)\n", "-- in.cue --\na:   1 @test(eq, 1)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, read := writeArchive(t, tt.in)
			test := cuetxtar.TxTarTest{Root: dir, Name: "foo", Others: []string{"other"}}
			test.Run(t, func(t *cuetxtar.Test) {})
			qt.Assert(t, qt.Equals(read(), tt.want))
		})
	}
}
