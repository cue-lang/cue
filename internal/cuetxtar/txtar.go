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

// Package cuetxtar runs tests whose input is CUE and whose expected output is
// held by the same .txtar file. It adds loading the CUE files of an archive and
// running with several evaluator configurations to [cuetest.TxtarTest], which
// suits tests that need neither, as this package links the evaluator.
package cuetxtar

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/internal/core/runtime"
	"cuelang.org/go/internal/cuetdtest"
	"cuelang.org/go/internal/cuetest"
)

// A TxTarTest describes a test to run on each .txtar file below a directory.
type TxTarTest struct {
	Root string // the directory
	Name string // names the golden sections; see [cuetest.Txtar]

	Others []string // other sections; see [cuetest.TxtarTest.Others]

	// If Matrix is non-nil, the test runs for each of its configurations, which
	// must all have the same output.
	Matrix cuetdtest.Matrix
}

// A Test is a [cuetest.Txtar] with CUE files for input.
//
// An archive with a line such as "#skip-v3" in its comment is skipped for that
// configuration of the matrix.
type Test struct {
	*cuetest.Txtar
	m *cuetdtest.M // nil without a matrix
}

// Run runs f in a subtest for each archive.
func (x *TxTarTest) Run(t *testing.T, f func(*Test)) {
	t.Helper()
	run := func(t *testing.T, m *cuetdtest.M) {
		test := cuetest.TxtarTest{Root: x.Root, Name: x.Name, Others: x.Others}
		test.Run(t, func(tc *cuetest.Txtar) {
			if m != nil && tc.HasTag("skip-"+m.Name()) {
				tc.Skip()
			}
			formatInput(tc)
			f(&Test{tc, m})
		})
	}
	if x.Matrix == nil {
		run(t, nil)
		return
	}
	x.Matrix.Do(t, run)
}

// formatInput formats the input CUE files of an archive if $CUE_FORMAT_TXTAR is
// set and the archive is not tagged #noformat. Like any change which a test makes
// to its input, CUE_UPDATE=1 writes it to disk. Archives with inline assertions
// are left alone, as those may expect source positions.
func formatInput(t *cuetest.Txtar) {
	if os.Getenv("CUE_FORMAT_TXTAR") == "" || t.HasTag("noformat") || HasTestAttrs(t.Archive) {
		return
	}
	for i, f := range t.Archive.Files {
		if !strings.HasSuffix(f.Name, ".cue") || strings.HasPrefix(f.Name, "out/") {
			continue
		}
		if ff, err := format.Source(f.Data); err == nil {
			t.Archive.Files[i].Data = ff
		}
	}
}

// Rel converts filename to a normalized form so that it will give the same
// output across different runs and OSes.
func (t *Test) Rel(filename string) string {
	rel, err := filepath.Rel(t.Dir, filename)
	if err != nil {
		return filepath.Base(filename)
	}
	return filepath.ToSlash(rel)
}

// WriteErrors writes the full list of errors in err to the test output.
func (t *Test) WriteErrors(err errors.Error) {
	if err != nil {
		errors.Print(t, err, &errors.Config{
			Cwd:     t.Dir,
			ToSlash: true,
		})
	}
}

// WriteFile formats f and writes it to the main output,
// prefixed by a line of the form:
//
//	== name
//
// where name is the base name of f.Filename.
func (t *Test) WriteFile(f *ast.File) {
	// TODO: write each file to a section of its own with Writer.
	fmt.Fprintln(t, "==", filepath.Base(f.Filename))
	b, err := format.Node(f)
	if err != nil {
		t.Fatal(err)
	}
	t.Write(b)
}

// Instance returns the single instance representing the
// root directory in the txtar file.
func (t *Test) Instance() *build.Instance {
	t.Helper()
	return t.Instances()[0]
}

// Instances returns the valid instances for this .txtar file or fails the
// test if there is an error loading the instances.
func (t *Test) Instances(args ...string) []*build.Instance {
	t.Helper()

	a := t.RawInstances(args...)
	for _, i := range a {
		if i.Err != nil {
			t.Fatal("Parse error: ", errors.Details(i.Err, nil))
		}
	}
	return a
}

// RawInstances returns the instances represented by this .txtar file. The
// returned instances are not checked for errors.
func (t *Test) RawInstances(args ...string) []*build.Instance {
	return Load(t.Archive, t.Dir, args...)
}

// Runtime returns a new runtime based on the configuration of the test.
func (t *Test) Runtime() *runtime.Runtime {
	return (*runtime.Runtime)(t.CueContext())
}

// CueContext returns a new [cue.Context] based on the configuration of the test.
func (t *Test) CueContext() *cue.Context {
	if t.m != nil {
		return t.m.CueContext()
	}
	return cuecontext.New()
}

// Load loads the instances of a txtar file. By default, it only loads
// files in the root directory. Relative files in the archive are given an
// absolute location by prefixing it with dir.
func Load(a *txtar.Archive, dir string, args ...string) []*build.Instance {
	auto := len(args) == 0
	overlay := map[string]load.Source{}
	for _, f := range a.Files {
		if auto && !strings.Contains(f.Name, "/") {
			args = append(args, f.Name)
		}
		overlay[filepath.Join(dir, f.Name)] = load.FromBytes(f.Data)
	}

	return load.Instances(args, &load.Config{
		// Don't walk the chain of parent directories; this busts Go's test cache,
		// and also leads to loading the root module "cuelang.org/go" repeatedly for no reason.
		ModuleRoot: ".",
		Dir:        dir,
		Overlay:    overlay,
		// Don't let Env be nil, as the tests shouldn't depend on os.Environ.
		Env: []string{},
	})
}
