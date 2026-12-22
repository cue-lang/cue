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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/internal/cuetest"
)

// childEnv is non-empty for [TestTxtar] to run the archives below its current
// directory as a child process, as its parent expects some of them to fail.
const childEnv = "CUETEST_TXTAR_CHILD"

var txtarTests = []struct {
	name string
	in   string // the archive; see runTxtar
	want string // the archive after an update, if that changes it

	fails bool // the test itself fails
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
	name: "empty",
	in:   "-- a --\n-- out/foo/a --\n",
	want: "-- a --\n",
}, {
	name: "emptied",
	in:   "-- a --\n-- out/foo/a --\nx\n",
	want: "-- a --\n",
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
}}

// runTxtar writes each input section to the output section of the same name,
// except that some names stand for another action.
func runTxtar(t *cuetest.Txtar) {
	for _, f := range t.Archive.Files {
		switch {
		case strings.HasPrefix(f.Name, "out/"):
		case f.Name == "main":
			t.Write(f.Data)
		case f.Name == "fail":
			t.Errorf("failed")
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
		test := cuetest.TxtarTest{Root: "testdata", Name: "foo"}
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

	// run reports which archives fail for a value of CUE_UPDATE.
	run := func(update string) (failed map[string]bool) {
		cmd := exec.Command(exe, "-test.v", "-test.run=^TestTxtar$/^[^/]*$/^(ran|parallel)$")
		cmd.Env = append(os.Environ(), childEnv+"=1", "CUE_UPDATE="+update)
		cmd.Dir = dir
		out, _ := cmd.CombinedOutput() // an error if any archive fails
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
		qt.Check(t, qt.Equals(plain[test.name], changes || test.fails), qt.Commentf("%s", test.name))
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
