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

package cuetest

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"
)

// A Txtar is a test which reads its input from a .txtar file and whose
// expected output, or golden sections, are held by the same file. A test named
// "foo" owns the section "out/foo" and those below "out/foo/".
//
// Once the test function returns, the output is compared to the sections, and
// a section which the test owns but wrote nothing to is an error. CUE_UPDATE=1
// updates the file instead; see the package documentation.
//
// Lines in the archive's comment can configure a test; see [Txtar.HasTag] and
// [Txtar.Value]. An archive with the line "#skip" is skipped.
type Txtar struct {
	*testing.T

	Archive *txtar.Archive
	Dir     string // absolute path of the directory holding the file
	Path    string // absolute path of the file

	prefix     string // "out/" and the test's name
	out        []*section
	incomplete bool // a subtest did not run to completion
}

type section struct {
	name string
	bytes.Buffer
}

// TxtarTest describes a test to run on each .txtar file below a directory.
type TxtarTest struct {
	Root string // the directory
	Name string // names the golden sections; see [Txtar]
}

// Run runs f in a subtest for each archive.
func (x TxtarTest) Run(t *testing.T, f func(*Txtar)) {
	t.Helper()
	err := filepath.WalkDir(x.Root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || filepath.Ext(file) != ".txtar" {
			return err
		}
		// Name the subtest by the path below the first testdata directory, if any.
		name := strings.TrimSuffix(filepath.ToSlash(file), ".txtar")
		if _, after, ok := strings.Cut("/"+name, "/testdata/"); ok {
			name = after
		}
		if file, err = filepath.Abs(file); err != nil {
			return err
		}
		t.Run(name, func(t *testing.T) {
			ar, err := txtar.ParseFile(file)
			if err != nil {
				t.Fatal(err)
			}
			a := &Txtar{
				T:       t,
				Archive: ar,
				Dir:     filepath.Dir(file),
				Path:    file,
				prefix:  path.Join("out", x.Name),
			}
			if a.HasTag("skip") {
				t.Skip()
			}
			f(a)
			a.finish()
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Run is like [testing.T.Run]. If f does not run to completion, such as because
// of the -run flag, sections which were not written are not an error.
//
// f must not call [testing.T.Parallel], as the output is compared before the
// rest of f would run.
func (a *Txtar) Run(name string, f func(t *testing.T)) bool {
	running, completed := false, false
	ok := a.T.Run(name, func(t *testing.T) {
		running = true
		defer func() { running = false }()
		f(t)
		completed = true
	})
	if running {
		a.Fatalf("subtest %q must not be parallel", name)
	}
	a.incomplete = a.incomplete || !completed
	return ok
}

// Writer returns a writer for the section "out/foo/name", or for "out/foo" if
// name is empty, where foo is the name of the test.
func (a *Txtar) Writer(name string) io.Writer {
	name = path.Join(a.prefix, name)
	for _, s := range a.out {
		if s.name == name {
			return s
		}
	}
	s := &section{name: name}
	a.out = append(a.out, s)
	return s
}

// Write writes to the section "out/foo", where foo is the name of the test.
func (a *Txtar) Write(b []byte) (int, error) {
	return a.Writer("").Write(b)
}

// finish compares the output to the golden sections, or updates them.
func (a *Txtar) finish() {
	a.Helper()
	files := a.Archive.Files
	for i, f := range files {
		if indexFile(files, f.Name) != i {
			a.Errorf("duplicated txtar file entry %s", f.Name)
		}
	}
	complete := !a.incomplete && !a.Failed()
	changed := false
	written := map[string]bool{}
	for _, s := range a.out {
		got := s.Bytes()
		if len(got) == 0 {
			continue
		}
		written[s.name] = true
		// A section of a txtar file always ends in a newline.
		if got[len(got)-1] != '\n' {
			got = append(got, '\n')
		}
		var old []byte
		i := indexFile(files, s.name)
		if i >= 0 {
			old = files[i].Data
		}
		if !UpdateGolden(a, s.name, old, got) {
			continue
		}
		changed = true
		if i < 0 {
			i = len(files)
			files = append(files, txtar.File{Name: s.name})
		}
		files[i].Data = got
	}
	// Remove the sections without output, unless they may just be missing it.
	if complete {
		files = slices.DeleteFunc(files, func(f txtar.File) bool {
			owned := f.Name == a.prefix || strings.HasPrefix(f.Name, a.prefix+"/")
			remove := owned && !written[f.Name] && RemoveGolden(a, f.Name)
			changed = changed || remove
			return remove
		})
	}
	a.Archive.Files = files
	if changed {
		WriteGoldenFile(a, a.Path, txtar.Format(a.Archive))
	}
}

func indexFile(files []txtar.File, name string) int {
	return slices.IndexFunc(files, func(f txtar.File) bool { return f.Name == name })
}

// HasTag reports whether the archive's comment has the line "#key".
func (a *Txtar) HasTag(key string) bool { return HasTag(a.Archive, key) }

// Value returns the value of the line "#key: value" in the archive's comment,
// without the space around it, and whether there is one.
func (a *Txtar) Value(key string) (value string, ok bool) { return TagValue(a.Archive, key) }

// HasTag is [Txtar.HasTag] for an archive which is not a test.
func HasTag(a *txtar.Archive, key string) bool {
	for line := range bytes.Lines(a.Comment) {
		if string(bytes.TrimSpace(line)) == "#"+key {
			return true
		}
	}
	return false
}

// TagValue is [Txtar.Value] for an archive which is not a test.
func TagValue(a *txtar.Archive, key string) (value string, ok bool) {
	for line := range bytes.Lines(a.Comment) {
		if rest, ok := bytes.CutPrefix(line, []byte("#"+key+":")); ok {
			return string(bytes.TrimSpace(rest)), true
		}
	}
	return "", false
}

// UpdateInputs is for tests which generate the input files of the golden
// archive at path, whose output sections are then filled in by the test
// itself. It carries the archive's current output sections over to the
// given inputs and hands the result to [WriteGoldenFile], so that
// the archive is rewritten or reported as stale only when the inputs differ.
// Callers must be gated on [UpdateOrDiffGoldenFiles].
func UpdateInputs(t testing.TB, path string, inputs []byte) {
	t.Helper()
	archive := txtar.Parse(inputs)
	if data, err := os.ReadFile(path); err == nil {
		for _, f := range txtar.Parse(data).Files {
			if strings.HasPrefix(f.Name, "out/") {
				archive.Files = append(archive.Files, f)
			}
		}
	}
	WriteGoldenFile(t, path, txtar.Format(archive))
}
