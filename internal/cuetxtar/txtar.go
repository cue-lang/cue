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

package cuetxtar

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	"github.com/go-quicktest/qt"
	"github.com/rogpeppe/go-internal/diff"
	"golang.org/x/tools/txtar"
)

// A TxTarTest represents a test run that processes all CUE tests in the txtar
// format rooted in a given directory. See the [Test] documentation for
// more details.
type TxTarTest struct {
	// Run TxTarTest on this directory.
	Root string

	// Name is a unique name for this test. The golden file for this test is
	// derived from the out/<name> file in the .txtar file.
	//
	// TODO: by default derive from the current base directory name.
	Name string

	// Fallback allows the golden tests named by Fallback to pass tests in
	// case the golden file corresponding to Name does not exist.
	// The feature can be used to have two implementations of the same
	// functionality share the same test sets.
	Fallback string

	// ToDo is a map of tests that should be skipped now, but should be fixed.
	ToDo map[string]string

	// LoadConfig is passed to load.Instances when loading instances.
	// It's copied before doing that and the Dir, Overlay, and ModuleRoot fields
	// are overwritten.
	LoadConfig load.Config

	// If Matrix is non-nil, the tests are run for each configuration in the
	// matrix.
	Matrix cuetdtest.Matrix

	// DebugArchive, if set, is loaded instead of the on-disk archive. This allows
	// a test to be used for debugging.
	DebugArchive string

	// Inline, if true, enables inline-assertion mode: archives containing
	// @test(...) attributes are dispatched to the inline runner instead of
	// golden-file comparison. Tests that should not be affected by @test
	// attributes (e.g. TestCompile) must leave this false.
	Inline bool

	// RecordStats, if true, indicates that evaluation statistics should be
	// captured and recorded in the golden files (e.g., out/eval/stats) as part
	// of the test run.
	RecordStats bool
}

// A Test represents a single test based on a .txtar file.
//
// A Test embeds [*testing.T] and should be used to report errors.
//
// Entries within the txtar file define CUE files (available via the
// Instances and RawInstances methods) and expected output
// (or "golden") files (names starting with "out/\(testname)"). The "main" golden
// file is "out/\(testname)" itself, used when [Test] is used directly as an [io.Writer]
// and with [Test.WriteFile].
//
// When the test function has returned, output written with [Test.Write], [Test.Writer]
// and friends is checked against the expected output files.
//
// A txtar file can define test-specific tags and values in the comment section.
// These are available via the [Test.HasTag] and [Test.Value] methods.
// The #skip tag causes a [Test] to be skipped.
// When running via [cuetdtest.Matrix], #skip-[cuetdtest.M.Name] tags can also be used.
// The #noformat tag causes the $CUE_FORMAT_TXTAR value
// to be ignored.
//
// If the output differs and $CUE_UPDATE is 1, the txtar file will be
// updated and written to disk with the actual output data replacing the
// out files; see [cuetest] for the other values.
//
// If $CUE_FORMAT_TXTAR is non-empty, any CUE files in the txtar
// file will be updated to be properly formatted, unless the #noformat
// tag is present.
type Test struct {
	// Allow Test to be used as a T.
	*testing.T
	*cuetdtest.M

	prefix   string
	fallback string
	buf      *bytes.Buffer // the default buffer
	outFiles []file

	Archive    *txtar.Archive
	LoadConfig load.Config

	// The absolute path of the current test directory.
	Dir string

	// The absolute path of the archive file.
	Path string
}

// Ensure that Test always implements testing.TB.
// Note that testing.TB may gain new methods in future Go releases.
var _ testing.TB = (*Test)(nil)

// Write implements [io.Writer] by writing to the output for the test,
// which will be tested against the main golden file.
func (t *Test) Write(b []byte) (n int, err error) {
	if t.buf == nil {
		t.buf = &bytes.Buffer{}
		t.outFiles = append(t.outFiles, file{t.prefix, t.fallback, t.buf, false, false})
	}
	return t.buf.Write(b)
}

type file struct {
	name     string
	fallback string
	buf      *bytes.Buffer
	diff     bool // true if this contains a diff between fallback and main
	doc      bool // true if this is a documentary section (never fails, only updated if already present)
}

// bytes returns the bytes in the file's buffer, and ensures that the
// slice finishes with a newline (\n). txtar archives cannot contain
// files without a final newline. Consequently, when comparing
// proposed/generated file content with content from an archive's
// file, we must ensure that the proposed content also finishes with a
// newline.
func (f *file) bytes() []byte {
	bs := f.buf.Bytes()
	if l := len(bs); l > 0 && bs[l-1] != '\n' {
		bs = append(bs, '\n')
	}
	return bs
}

// HasTag reports whether the tag with the given key is defined
// for the current test. A tag x is defined by a line in the comment
// section of the txtar file like:
//
//	#x
func (t *Test) HasTag(key string) bool {
	prefix := []byte("#" + key)
	s := bufio.NewScanner(bytes.NewReader(t.Archive.Comment))
	for s.Scan() {
		b := s.Bytes()
		if bytes.Equal(bytes.TrimSpace(b), prefix) {
			return true
		}
	}
	return false
}

// Value returns the value for the given key for this test and
// reports whether it was defined.
//
// A value is defined by a line in the comment section of the txtar
// file like:
//
//	#key: value
//
// White space is trimmed from the value before returning.
func (t *Test) Value(key string) (value string, ok bool) {
	prefix := []byte("#" + key + ":")
	s := bufio.NewScanner(bytes.NewReader(t.Archive.Comment))
	for s.Scan() {
		b := s.Bytes()
		if rest, ok := bytes.CutPrefix(b, prefix); ok {
			return string(bytes.TrimSpace(rest)), true
		}
	}
	return "", false
}

// Bool searches for a line starting with #key: value in the comment and
// reports whether the key exists and its value is true.
func (t *Test) Bool(key string) bool {
	s, ok := t.Value(key)
	return ok && s == "true"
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
	// TODO: use FileWriter instead in separate CL.
	fmt.Fprintln(t, "==", filepath.Base(f.Filename))
	_, _ = t.Write(formatNode(t.T, f))
}

// Writer returns a Writer with the given name. Data written will
// be checked against the file with name "out/\(testName)/\(name)"
// in the txtar file. If name is empty, data will be written to the test
// output and checked against "out/\(testName)".
func (t *Test) Writer(name string) io.Writer {
	var fallback string
	switch name {
	case "":
		name = t.prefix
		fallback = t.fallback
	default:
		fallback = path.Join(t.fallback, name)
		name = path.Join(t.prefix, name)
	}

	for _, f := range t.outFiles {
		if f.name == name {
			return f.buf
		}
	}

	w := &bytes.Buffer{}
	t.outFiles = append(t.outFiles, file{name, fallback, w, false, false})

	if name == t.prefix {
		t.buf = w
	}

	return w
}

// WriterFallback returns a Writer that writes to the fallback section name
// for the given sub-section (e.g., "out/eval/stats" rather than
// "out/evalalpha/stats"). Because name equals fallback, no diff section is
// generated. This is useful when the test output has been promoted and should
// replace the fallback directly.
func (t *Test) WriterFallback(name string) io.Writer {
	name = path.Join(t.fallback, name)
	for _, f := range t.outFiles {
		if f.name == name {
			return f.buf
		}
	}
	w := &bytes.Buffer{}
	t.outFiles = append(t.outFiles, file{name, name, w, false, false})
	return w
}

// WriterDoc returns a Writer with the given name that is marked as a
// documentary section. Documentary sections are never automatically created
// and never cause test failures. They are updated by CUE_UPDATE=1 only if
// the section already exists in the txtar archive. With CUE_UPDATE=diff,
// they are treated like normal golden sections and will fail if stale.
func (t *Test) WriterDoc(name string) io.Writer {
	name = path.Join(t.prefix, name)

	for _, f := range t.outFiles {
		if f.name == name {
			return f.buf
		}
	}

	w := &bytes.Buffer{}
	t.outFiles = append(t.outFiles, file{name, "", w, false, true})
	return w
}

func formatNode(t *testing.T, n ast.Node) []byte {
	t.Helper()

	b, err := format.Node(n)
	if err != nil {
		t.Fatal(err)
	}
	return b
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
	return loadWithConfig(t.Archive, t.Dir, t.LoadConfig, args...)
}

// Load loads the instances of a txtar file. By default, it only loads
// files in the root directory. Relative files in the archive are given an
// absolute location by prefixing it with dir.
func Load(a *txtar.Archive, dir string, args ...string) []*build.Instance {
	// Don't let Env be nil, as the tests shouldn't depend on os.Environ.
	return loadWithConfig(a, dir, load.Config{Env: []string{}}, args...)
}

func loadWithConfig(a *txtar.Archive, dir string, cfg load.Config, args ...string) []*build.Instance {
	auto := len(args) == 0
	overlay := map[string]load.Source{}
	for _, f := range a.Files {
		if auto && !strings.Contains(f.Name, "/") {
			args = append(args, f.Name)
		}
		overlay[filepath.Join(dir, f.Name)] = load.FromBytes(f.Data)
	}

	// Don't walk the chain of parent directories; this busts Go's test cache,
	// and also leads to loading the root module "cuelang.org/go" repeatedly for no reason.
	cfg.ModuleRoot = "."
	cfg.Dir = dir
	cfg.Overlay = overlay

	return load.Instances(args, &cfg)
}

// Run runs tests defined in txtar files in x.Root or its subdirectories.
//
// The function f is called for each such txtar file. See the [Test] documentation
// for more details.
func (x *TxTarTest) Run(t *testing.T, f func(tc *Test)) {
	if x.Matrix == nil {
		x.run(t, nil, f)
		return
	}
	x.Matrix.Do(t, func(t *testing.T, m *cuetdtest.M) {
		test := *x
		if s := m.Fallback(); s != "" {
			test.Fallback = test.Name
			if s != "v2" {
				test.Fallback += "-" + s
			}
		}
		if s := m.Name(); s != "v2" {
			test.Name += "-" + s
		}
		test.run(t, m, func(tc *Test) {
			f(tc)
		})
	})
}

// Runtime returns a new runtime based on the configuration of the test.
func (t *Test) Runtime() *runtime.Runtime {
	return (*runtime.Runtime)(t.CueContext())
}

// CueContext returns a new [cue.Context] based on the configuration of the test.
func (t *Test) CueContext() *cue.Context {
	if t.M != nil {
		return t.M.CueContext()
	}
	return cuecontext.New()
}

func (x *TxTarTest) run(t *testing.T, m *cuetdtest.M, f func(tc *Test)) {
	t.Helper()

	if x.DebugArchive != "" {
		archive := txtar.Parse([]byte(x.DebugArchive))

		t.Run("", func(t *testing.T) {
			if len(archive.Files) == 0 {
				t.Fatal("DebugArchive contained no files")
			}
			tc := &Test{
				T:       t,
				M:       m,
				Archive: archive,
				Dir:     "/tmp",

				prefix:     path.Join("out", x.Name),
				LoadConfig: x.LoadConfig,
			}
			// Don't let Env be nil, as the tests shouldn't depend on os.Environ.
			if tc.LoadConfig.Env == nil {
				tc.LoadConfig.Env = []string{}
			}

			f(tc)

			// Unconditionally log the output and fail.
			t.Log(tc.buf.String())
			t.Error("DebugArchive tests always fail")
		})
		return
	}

	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	root := x.Root

	err = filepath.WalkDir(root, func(fullpath string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || filepath.Ext(fullpath) != ".txtar" {
			return nil
		}

		str := filepath.ToSlash(fullpath)
		p := strings.Index(str, "/testdata/")
		var testName string
		// Do not include the name of the test if the Matrix feature is not used
		// to ensure that the todo lists of existing tests do not break.
		if x.Matrix != nil && x.Name != "" {
			testName = x.Name + "/"
		}
		testName += str[p+len("/testdata/") : len(str)-len(".txtar")]

		t.Run(testName, func(t *testing.T) {
			a, err := txtar.ParseFile(fullpath)
			if err != nil {
				t.Fatalf("error parsing txtar file: %v", err)
			}

			abs := filepath.Join(dir, fullpath)

			// Archives with @test attributes use inline assertions instead of
			// golden-file comparison.  The inline runner is self-contained and
			// does not write to the Test output files, so we return immediately
			// after it finishes.
			//
			// TODO: support a `#inline` header directive for archives that
			// should always use inline mode (e.g. for future full-file tests
			// that express golden-file expectations in CUE form rather than as
			// raw text sections).
			if x.Inline && isInlineMode(a) {
				// The inline runner compares no golden output sections.
				for _, f := range a.Files {
					if f.Name == "out/"+x.Name || (x.Fallback != "" && f.Name == "out/"+x.Fallback) ||
						strings.HasPrefix(f.Name, "diff/") {
						t.Errorf("inline archive has golden section %q, which is never compared; remove it", f.Name)
					}
				}
				// Each archive records stats from its own OpContext,
				// so archives can run in parallel.
				t.Parallel()
				runner := &inlineRunner{
					t:            t,
					m:            m,
					archive:      a,
					dir:          filepath.Dir(abs),
					filePath:     abs,
					recordErrors: true,
					recordStats:  x.RecordStats,
				}
				runner.runArchive()
				return
			}

			// When inline mode is enabled, every archive that lacks @test
			// directives must carry a #inlinetest:exclude comment explaining
			// why it is excluded. This prevents new unconverted files from
			// being added silently.
			if x.Inline && !hasInlinetestExclude(a) {
				t.Errorf("archive has no @test directives and no #inlinetest:exclude comment;\n" +
					"\tadd @test directives or add '#inlinetest:exclude <reason>' to the archive comment")
			}

			tc := &Test{
				T:       t,
				M:       m,
				Archive: a,
				Dir:     filepath.Dir(abs),
				Path:    abs,

				prefix:     path.Join("out", x.Name),
				LoadConfig: x.LoadConfig,
			}
			// Don't let Env be nil, as the tests shouldn't depend on os.Environ.
			if tc.LoadConfig.Env == nil {
				tc.LoadConfig.Env = []string{}
			}
			if x.Fallback != "" {
				tc.fallback = path.Join("out", x.Fallback)
			} else {
				tc.fallback = tc.prefix
			}

			if tc.HasTag("skip") {
				t.Skip()
			}
			if tc.M != nil {
				// When running via [cuetdtest.Matrix], support e.g. #skip-v3-noshare.
				if tc.HasTag("skip-" + tc.Name()) {
					t.Skip()
				}
			}
			if msg, ok := x.ToDo[testName]; ok {
				t.Skip(msg)
			}

			// Format CUE files as required, whatever CUE_UPDATE is.
			if os.Getenv("CUE_FORMAT_TXTAR") != "" && !tc.HasTag("noformat") {
				formatted := false
				for i, f := range a.Files {
					if !strings.HasSuffix(f.Name, ".cue") {
						continue
					}
					if ff, err := format.Source(f.Data); err == nil && !bytes.Equal(f.Data, ff) {
						formatted = true
						a.Files[i].Data = ff
					}
				}
				if formatted {
					if err := os.WriteFile(fullpath, txtar.Format(a), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			}
			f(tc)

			update := false

			// Track the position of the fallback files.
			index := make(map[string]int, len(a.Files))
			for i, f := range a.Files {
				if _, ok := index[f.Name]; ok {
					t.Errorf("duplicated txtar file entry %s", f.Name)
				}
				index[f.Name] = i
			}

			// Record ordering of files in the archive to preserve that ordering
			// later.
			ordering := maps.Clone(index)

			usedFiles := make(map[string]bool)
			// Add diff files between fallback and main file. These are added
			// as regular output files so that they can be updated as well.
			for _, sub := range tc.outFiles {
				if sub.fallback == sub.name {
					continue
				}
				if j, ok := index[sub.fallback]; ok {
					if _, ok := ordering[sub.name]; !ok {
						ordering[sub.name] = j
					}
					fallback := a.Files[j].Data
					// The fallback file is "used" even though it's not actually
					// an output file.
					usedFiles[a.Files[j].Name] = true

					result := sub.bytes()
					if len(result) == 0 || len(fallback) == 0 {
						continue
					}
					diffName := "diff/-" + sub.name + "<==>+" + sub.fallback
					if _, ok := ordering[diffName]; !ok {
						ordering[diffName] = j
					}
					switch diff := diff.Diff("old", fallback, "new", result); {
					case len(diff) > 0:
						tc.outFiles = append(tc.outFiles, file{
							name: diffName,
							buf:  bytes.NewBuffer(diff),
							diff: true,
						})

					default:
						// The result equals the fallback, so neither the
						// result's own file nor an empty diff should exist.
						for _, name := range []string{sub.name, diffName} {
							if _, ok := index[name]; ok {
								delete(index, name)
								if cuetest.RemoveGolden(t, name) {
									update = true
								}
							}
						}
					}
				}
			}

			files := make([]txtar.File, 0, len(a.Files))
			for _, sub := range tc.outFiles {
				result := sub.bytes()

				// Documentary sections are only included if they already exist
				// in the archive; they are never auto-created.
				_, inArchive := index[sub.name]
				if sub.doc && !inArchive {
					continue
				}

				files = append(files, txtar.File{Name: sub.name})
				gold := &files[len(files)-1]

				if i, ok := index[sub.name]; ok {
					gold.Data = a.Files[i].Data
					delete(index, sub.name)
					usedFiles[sub.name] = true

					if bytes.Equal(gold.Data, result) {
						continue
					}
				} else if i, ok := index[sub.fallback]; ok {
					gold.Data = a.Files[i].Data

					// Use the golden file of the fallback set if it matches.
					if bytes.Equal(gold.Data, result) {
						gold.Name = sub.fallback
						usedFiles[gold.Name] = true
						delete(index, sub.fallback)
						continue
					}
				}

				// Neither diff nor doc sections fail a plain run.
				// TODO: also fail on diffs once they are fully in use.
				if (sub.diff || sub.doc) && !cuetest.UpdateOrDiffGoldenFiles() {
					continue
				}
				if cuetest.UpdateGolden(t, sub.name, gold.Data, result) {
					update = true
					gold.Data = result
				}
			}

			// Add remaining unrelated files, ignoring files that were already
			// added.
			for _, f := range a.Files {
				if _, ok := index[f.Name]; !ok {
					continue
				}
				files = append(files, f)
			}
			//			log.Printf("usedFiles %v", slices.Sorted(maps.Keys(usedFiles)))
			//			for _, f := range a.Files {
			//				log.Printf("- %q", f.Name)
			//			}
			if uri := os.Getenv("CUETXTAR_GC_URI"); uri != "" {
				var retain []string
				for _, f := range a.Files {
					if isOutputFile(f.Name) && usedFiles[f.Name] {
						retain = append(retain, f.Name)
					}
				}
				absPath, err := filepath.Abs(fullpath)
				qt.Assert(t, qt.IsNil(err))
				body, err := json.Marshal(struct {
					TxtarFile   string   `json:"txtarfile"`
					RetainFiles []string `json:"retainFiles"`
				}{absPath, retain})
				qt.Assert(t, qt.IsNil(err))
				req, err := http.NewRequest("PUT", uri, bytes.NewReader(body))
				qt.Assert(t, qt.IsNil(err))
				resp, err := http.DefaultClient.Do(req)
				qt.Assert(t, qt.IsNil(err))
				respBody, err := io.ReadAll(resp.Body)
				resp.Body.Close()
				qt.Assert(t, qt.IsNil(err))
				qt.Assert(t, qt.Equals(resp.StatusCode, http.StatusOK), qt.Commentf("%s", respBody))
			}
			a.Files = files

			if update {
				slices.SortStableFunc(a.Files, func(i, j txtar.File) int {
					p, ok := ordering[i.Name]
					if !ok {
						p = len(a.Files)
					}
					q, ok := ordering[j.Name]
					if !ok {
						q = len(a.Files)
					}
					return p - q
				})

				cuetest.WriteGoldenFile(t, fullpath, txtar.Format(a))
			}
		})

		return nil
	})

	if err != nil {
		t.Fatal(err)
	}
}

func isOutputFile(name string) bool {
	return strings.HasPrefix(name, "out/") || strings.HasPrefix(name, "diff/")
}
