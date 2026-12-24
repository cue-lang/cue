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
	"sync"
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
// A test can run on a file several times, such as once per configuration. All
// runs must have the same output, so only the first one updates the file.
//
// Lines in the archive's comment can configure a test; see [Txtar.HasTag] and
// [Txtar.Value]. An archive with the line "#skip" is skipped.
type Txtar struct {
	*testing.T

	Archive *txtar.Archive
	Dir     string // absolute path of the directory holding the file
	Path    string // absolute path of the file

	prefix     string       // "out/" and the test's name
	input      []txtar.File // the files as read, to tell which ones the test changed
	others     []string     // see [TxtarTest.Others]
	out        []*section
	incomplete bool // a subtest did not run to completion
}

type section struct {
	name string
	doc  bool
	bytes.Buffer
}

// TxtarTest describes a test to run on each .txtar file below a directory.
type TxtarTest struct {
	Root string // the directory
	Name string // names the golden sections; see [Txtar]

	// Others names the other sections which the archives may have, such as those
	// of tests which share the directory. As with Name, "bar" stands for the
	// section "out/bar" and those below "out/bar/". Any others below "out/" are
	// an error, as they may be left over from a renamed test.
	Others []string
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
			archiveMu.Lock()
			ar, err := txtar.ParseFile(file)
			archiveMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			a := &Txtar{
				T:       t,
				Archive: ar,
				Dir:     filepath.Dir(file),
				Path:    file,
				prefix:  path.Join("out", x.Name),
				input:   slices.Clone(ar.Files),
				others:  x.Others,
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
	return a.section(path.Join(a.prefix, name), false)
}

// WriterDoc returns a writer for the section "out/name", which documents the
// input rather than belonging to one test. Only a CUE_UPDATE run checks it.
func (a *Txtar) WriterDoc(name string) io.Writer {
	return a.section(path.Join("out", name), true)
}

// Write writes to the section "out/foo", where foo is the name of the test.
func (a *Txtar) Write(b []byte) (int, error) {
	return a.Writer("").Write(b)
}

// Golden returns the current contents of a section written via [Txtar.Writer].
func (a *Txtar) Golden(name string) (data []byte, ok bool) {
	i := indexFile(a.Archive.Files, path.Join(a.prefix, name))
	if i < 0 {
		return nil, false
	}
	return a.Archive.Files[i].Data, true
}

func (a *Txtar) section(name string, doc bool) *section {
	for _, s := range a.out {
		if s.name == name {
			return s
		}
	}
	s := &section{name: name, doc: doc}
	a.out = append(a.out, s)
	return s
}

// finish compares the output to the golden sections, or updates them. It also
// writes any changes which the test made to the files of the archive.
func (a *Txtar) finish() {
	a.Helper()
	for i, f := range a.Archive.Files {
		if indexFile(a.Archive.Files, f.Name) != i {
			a.Fatalf("duplicated txtar file entry %s", f.Name)
		}
	}
	// Start from the file as it is now, as parallel tests can share one, and
	// apply any changes which this test made to its input.
	archiveMu.Lock()
	defer archiveMu.Unlock()
	disk, err := txtar.ParseFile(a.Path)
	if err != nil {
		a.Fatal(err)
	}
	complete := !a.incomplete && !a.Failed()
	files := slices.Clone(disk.Files)
	run := archiveTest{a.Path, a.prefix}
	update, remove := UpdateGolden, RemoveGolden
	if matched[run] {
		// The file holds the output of the first run, so updating it cannot help.
		update = func(t testing.TB, name string, old, new []byte) bool {
			if !bytes.Equal(old, new) {
				t.Errorf("%s differs from the first run of this test, such as for another configuration: (-first +this)\n%s", name, diff(old, new))
			}
			return false
		}
		remove = func(t testing.TB, name string) bool {
			t.Errorf("%s is missing, unlike in the first run of this test, such as for another configuration", name)
			return false
		}
	}
	for _, f := range a.input {
		i, j := indexFile(files, f.Name), indexFile(a.Archive.Files, f.Name)
		if i >= 0 && j >= 0 && !strings.HasPrefix(f.Name, "out/") && !bytes.Equal(a.Archive.Files[j].Data, f.Data) &&
			update(a, f.Name, files[i].Data, a.Archive.Files[j].Data) {
			files[i].Data = a.Archive.Files[j].Data
		}
	}
	written := map[string]bool{}
	for _, s := range a.out {
		got := s.Bytes()
		if s.doc && !UpdateOrDiffGoldenFiles() {
			written[s.name] = true // not checked, so not stale either
			continue
		}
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
		if !update(a, s.name, old, got) {
			continue
		}
		if i < 0 {
			i = len(files)
			for s.doc && i > 0 && strings.HasPrefix(files[i-1].Name, "out/") {
				i-- // goes right after the input
			}
			files = slices.Insert(files, i, txtar.File{Name: s.name})
		}
		files[i].Data = got
	}
	// Remove the sections without output, unless they may just be missing it.
	if complete {
		files = slices.DeleteFunc(files, func(f txtar.File) bool {
			return a.owns(f.Name) && !written[f.Name] && remove(a, f.Name)
		})
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, "out/") && !a.owns(f.Name) &&
			!slices.ContainsFunc(a.others, func(name string) bool { return isOrBelow(f.Name, path.Join("out", name)) }) {
			a.Errorf("%s belongs to no known test; remove it, or add it to TxtarTest.Others", f.Name)
		}
	}
	a.Archive.Files = files
	if !slices.EqualFunc(files, disk.Files, func(x, y txtar.File) bool {
		return x.Name == y.Name && bytes.Equal(x.Data, y.Data)
	}) {
		WriteGoldenFile(a, a.Path, txtar.Format(a.Archive))
	}
	matched[run] = updateGoldenFiles() || !a.Failed()
}

// owns reports whether the section called name belongs to this test.
func (a *Txtar) owns(name string) bool {
	return isOrBelow(name, a.prefix) ||
		slices.ContainsFunc(a.out, func(s *section) bool { return s.name == name })
}

func isOrBelow(name, dir string) bool {
	return name == dir || strings.HasPrefix(name, dir+"/")
}

// archiveMu is held to read or write an archive, as parallel tests can share one.
var archiveMu sync.Mutex

// matched holds the tests whose last run matched an archive, or brought it up to
// date, guarded by archiveMu.
var matched = map[archiveTest]bool{}

type archiveTest struct{ path, prefix string }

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
