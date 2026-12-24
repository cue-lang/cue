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

package cuetest_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/internal/cuetest"
)

// childEnv is non-empty for [TestTxtar] to run the archives below its current
// directory as a child process, as its parent expects some of them to fail.
const childEnv = "CUETEST_TXTAR_CHILD"

var txtarTests = []struct {
	name string
	in   string // the archive; see runTxtar
	want string // the archive after an update, if that changes it

	plainOK bool // only a CUE_UPDATE=diff run notices the change
	fails   bool // the test itself fails
}{{
	name: "unchanged",
	in:   "-- main --\nx\n-- sub/a --\ny\n-- out/foo --\nx\n-- out/foo/sub/a --\ny\n",
}, {
	name: "changed",
	in:   "-- sub/a --\ny\n-- out/foo/sub/a --\nz\n-- out/other --\nz\n",
	want: "-- sub/a --\ny\n-- out/foo/sub/a --\ny\n-- out/other --\nz\n",
}, {
	name: "missing",
	in:   "-- main --\nx\n",
	want: "-- main --\nx\n-- out/foo --\nx\n",
}, {
	name: "stale",
	in:   "-- main --\nx\n-- out/foo --\nx\n-- out/foo/a --\ny\n-- out/foobar --\nz\n",
	want: "-- main --\nx\n-- out/foo --\nx\n-- out/foobar --\nz\n",
}, {
	name:  "unknown",
	in:    "-- main --\nx\n-- out/foo --\nx\n-- out/foo-old --\nz\n",
	fails: true,
}, {
	name: "empty",
	in:   "-- a --\n-- out/foo/a --\n",
	want: "-- a --\n",
}, {
	name: "emptied",
	in:   "-- a --\n-- out/foo/a --\nx\n",
	want: "-- a --\n",
}, {
	name: "doc missing",
	in:   "-- doc --\nx\n-- out/other --\nz\n",
	want: "-- doc --\nx\n-- out/doc --\nx\n-- out/other --\nz\n",

	plainOK: true,
}, {
	name: "doc empty",
	in:   "-- doc --\n-- out/doc --\nx\n",
	want: "-- doc --\n",

	plainOK: true,
}, {
	name: "doc changed",
	in:   "-- doc --\nx\n-- out/doc --\ny\n-- out/other --\nz\n",
	want: "-- doc --\nx\n-- out/doc --\nx\n-- out/other --\nz\n",

	plainOK: true,
}, {
	// A documentation section may also be below the test's own name.
	name: "doc own",
	in:   "-- foo/doc --\nx\n-- out/foo/doc --\ny\n",
	want: "-- foo/doc --\nx\n-- out/foo/doc --\nx\n",

	plainOK: true,
}, {
	name: "doc own empty",
	in:   "-- foo/doc --\n-- out/foo/doc --\ny\n",
	want: "-- foo/doc --\n",

	plainOK: true,
}, {
	// The test may also change its input.
	name: "modified",
	in:   "-- modify --\nx\n",
	want: "-- modify --\nmodified\n",
}, {
	name: "skipped",
	in:   "#skip\n-- main --\nx\n",
}, {
	// The section of the subtest may not be stale, as -run filters it out.
	name: "filtered",
	in:   "-- subtest --\nx\n-- out/foo/subtest --\ny\n",
}, {
	name: "filtered writer",
	in:   "-- subtest writer --\nx\n-- out/foo/subtest writer --\ny\n",
}, {
	name: "ran",
	in:   "-- ran --\nx\n-- out/foo/a --\ny\n",
	want: "-- ran --\nx\n-- out/foo/ran --\nx\n",
}, {
	name:  "parallel",
	in:    "-- parallel --\nx\n-- out/foo/parallel --\ny\n",
	fails: true,
}, {
	name:  "failed",
	in:    "-- fail --\n-- out/foo/a --\nx\n",
	fails: true,
}, {
	name:  "duplicated",
	in:    "-- a --\n-- a --\n-- out/foo/b --\nx\n",
	fails: true,
}, {
	// The second run has a different output, and must not update the file.
	name:  "differs",
	in:    "-- count --\n-- out/foo --\n1\n",
	fails: true,
}}

// runs counts the runs of the archive named "differs".
var runs int

// runTxtar writes each input section to the output section of the same name,
// except that some names stand for another action.
func runTxtar(t *cuetest.Txtar) {
	for i, f := range t.Archive.Files {
		switch {
		case strings.HasPrefix(f.Name, "out/"):
		case f.Name == "main":
			t.Write(f.Data)
		case f.Name == "count":
			runs++
			fmt.Fprintln(t, runs)
		case f.Name == "modify":
			t.Archive.Files[i].Data = []byte("modified\n")
		case f.Name == "fail":
			t.Errorf("failed")
		case f.Name == "doc", f.Name == "foo/doc":
			t.WriterDoc(f.Name).Write(f.Data)
		case f.Name == "subtest writer":
			w := t.Writer(f.Name)
			t.Run(f.Name, func(*testing.T) { w.Write(f.Data) })
		case f.Name == "subtest", f.Name == "ran":
			t.Run(f.Name, func(*testing.T) { t.Writer(f.Name).Write(f.Data) })
		case f.Name == "parallel":
			t.Run(f.Name, func(sub *testing.T) {
				sub.Parallel()
				t.Writer(f.Name).Write(f.Data)
			})
		default:
			t.Writer(f.Name).Write(f.Data)
		}
	}
}

func TestTxtar(t *testing.T) {
	if os.Getenv(childEnv) != "" {
		test := cuetest.TxtarTest{Root: "testdata", Name: "foo", Others: []string{"foobar", "other"}}
		test.Run(t, runTxtar)
		return
	}
	exe, err := os.Executable()
	qt.Assert(t, qt.IsNil(err))
	// The outer testdata directory must not appear in the names of subtests.
	dir := filepath.Join(t.TempDir(), "testdata", "repo")
	qt.Assert(t, qt.IsNil(os.MkdirAll(filepath.Join(dir, "testdata"), 0o777)))
	file := func(name string) string { return filepath.Join(dir, "testdata", name+".txtar") }
	for _, test := range txtarTests {
		qt.Assert(t, qt.IsNil(os.WriteFile(file(test.name), []byte(test.in), 0o666)))
	}

	// run reports which archives fail for a value of CUE_UPDATE. Each archive
	// runs twice, which must not make a difference if the output is the same.
	run := func(update string) (failed map[string]bool) {
		cmd := exec.Command(exe, "-test.v", "-test.count=2", "-test.run=^TestTxtar$/^[^/]*$/^(ran|parallel)$")
		cmd.Env = append(os.Environ(), childEnv+"=1", "CUE_UPDATE="+update)
		cmd.Dir = dir
		out, _ := cmd.CombinedOutput() // an error if any archive fails
		// The second run of "differs" must not suggest an update, which cannot help.
		qt.Check(t, qt.StringContains(string(out), "out/foo differs from the first run"))
		failed = map[string]bool{}
		for _, test := range txtarTests {
			line := ": TestTxtar/" + strings.ReplaceAll(test.name, " ", "_") + " ("
			qt.Assert(t, qt.StringContains(string(out), line))
			failed[test.name] = strings.Contains(string(out), "--- FAIL"+line)
		}
		return failed
	}
	check := func(name, want string) {
		t.Helper()
		got, err := os.ReadFile(file(name))
		qt.Assert(t, qt.IsNil(err))
		qt.Check(t, qt.Equals(string(got), want), qt.Commentf("%s", name))
	}

	plain, diff := run(""), run("diff")
	for _, test := range txtarTests {
		changes := test.want != ""
		qt.Check(t, qt.Equals(diff[test.name], changes || test.fails), qt.Commentf("%s", test.name))
		qt.Check(t, qt.Equals(plain[test.name], (changes && !test.plainOK) || test.fails), qt.Commentf("%s", test.name))
		check(test.name, test.in)
	}

	updated, again := run("1"), run("diff")
	for _, test := range txtarTests {
		qt.Check(t, qt.Equals(updated[test.name], test.fails), qt.Commentf("%s", test.name))
		qt.Check(t, qt.Equals(again[test.name], test.fails), qt.Commentf("%s", test.name))
		if test.want == "" {
			test.want = test.in
		}
		check(test.name, test.want)
	}
}

// TestTxtarShared updates an archive from two tests at once, as parallel tests
// of a package may do. The second one starts and ends within the first.
func TestTxtarShared(t *testing.T) {
	t.Setenv("CUE_UPDATE", "1")
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txtar")
	in := "-- in --\nx\n-- out/bar/changed --\nold\n-- out/bar/stale --\nold\n-- out/foo --\nold\n-- out/other --\nz\n"
	qt.Assert(t, qt.IsNil(os.WriteFile(file, []byte(in), 0o666)))

	foo := cuetest.TxtarTest{Root: dir, Name: "foo", Others: []string{"bar", "other"}}
	foo.Run(t, func(a *cuetest.Txtar) {
		bar := cuetest.TxtarTest{Root: dir, Name: "bar", Others: []string{"foo", "other"}}
		bar.Run(a.T, func(a *cuetest.Txtar) {
			a.Archive.Files[0].Data = []byte("bar\n")
			a.Writer("changed").Write([]byte("bar\n"))
			a.Writer("missing").Write([]byte("bar\n"))
		})
		a.Write([]byte("foo\n"))
	})

	got, err := os.ReadFile(file)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(got), "-- in --\nbar\n-- out/bar/changed --\nbar\n-- out/foo --\nfoo\n-- out/other --\nz\n-- out/bar/missing --\nbar\n"))
}

// TestTxtarConcurrent updates an archive from many tests which run at the same
// time, each of which must see a whole archive and keep the others' sections.
func TestTxtarConcurrent(t *testing.T) {
	t.Setenv("CUE_UPDATE", "1") // rules out testing.T.Parallel
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txtar")
	in := "-- in --\nx\n"
	qt.Assert(t, qt.IsNil(os.WriteFile(file, []byte(in), 0o666)))

	const n = 50
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			test := cuetest.TxtarTest{Root: dir, Name: fmt.Sprintf("all/%d", i), Others: []string{"all"}}
			test.Run(t, func(a *cuetest.Txtar) {
				qt.Assert(a, qt.Not(qt.HasLen(a.Archive.Files, 0)))
				a.Write(a.Archive.Files[0].Data)
			})
		})
	}
	wg.Wait()

	got, err := txtar.ParseFile(file)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.HasLen(got.Files, 1+n))
	for _, f := range got.Files {
		qt.Check(t, qt.Equals(string(f.Data), "x\n"), qt.Commentf("%s", f.Name))
	}
}
