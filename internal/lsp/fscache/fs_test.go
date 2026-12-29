package fscache_test

import (
	"fmt"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/internal/lsp/fscache"
	"github.com/go-quicktest/qt"
)

const fileContentGood = "package foo\n\nx: true"
const fileContentBad = "'"

func TestCUECacheFSURI(t *testing.T) {
	_, _, onDiskFilesAbs := setup(t)

	fs := fscache.NewCUECachedFS()
	for _, f := range onDiskFilesAbs {
		uri := protocol.URIFromPath(f)
		fh, err := fs.ReadFile(uri)
		qt.Assert(t, qt.IsNil(err))
		ast, bf, err := fh.ReadCUE(parser.NewConfig())

		if strings.HasSuffix(f, "bad.cue") {
			qt.Assert(t, qt.IsNil(ast))
			qt.Assert(t, qt.DeepEquals(fh.Content(), []byte(fileContentBad)))
			qt.Assert(t, qt.IsNotNil(err))

			// check that if we attempt to read it again, we still get
			// the same error back
			_, _, errAgain := fh.ReadCUE(parser.NewConfig())
			qt.Assert(t, qt.ErrorMatches(errAgain, regexp.QuoteMeta(err.Error())))

		} else {
			qt.Assert(t, qt.IsNotNil(ast))
			qt.Assert(t, qt.DeepEquals(fh.Content(), []byte(fileContentGood)))
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(bf.Encoding, build.CUE))
			// 2 decls: 1 for the package one for x, because the
			// requested mode is always modified to
			// [parser.ParseComments].
			qt.Assert(t, qt.Equals(len(ast.Decls), 2))
			qt.Assert(t, qt.DeepEquals(ast.Pos().File().Content(), []byte(fileContentGood)))
		}
	}
}

func TestCUECacheFS(t *testing.T) {
	dir, onDiskFiles, _ := setup(t)

	fs := fscache.NewCUECachedFS().IoFS(dir)
	err := fstest.TestFS(fs, onDiskFiles...)
	qt.Assert(t, qt.IsNil(err))
}

// TestCUECacheFSInvalidName checks that the errors for a name which the host
// cannot represent, such as one with a NUL byte, hold the name.
func TestCUECacheFSInvalidName(t *testing.T) {
	const name = "foo\x00bar.cue"
	fs := fscache.NewCUECachedFS().IoFS(t.TempDir())

	_, readFileErr := fs.ReadFile(name)
	_, readCUEFileErr := fs.ReadCUEFile(name, parser.NewConfig())
	_, isDirErr := fs.IsDirWithCUEFiles(name)
	for _, err := range []error{readFileErr, readCUEFileErr, isDirErr} {
		var pathErr *iofs.PathError
		qt.Assert(t, qt.ErrorAs(err, &pathErr))
		// TODO: the name is missing.
		qt.Assert(t, qt.Equals(pathErr.Path, ""))
	}
}

func TestOverlayFSURI(t *testing.T) {
	_, _, onDiskFilesAbs := setup(t)

	content := []byte("hello world")
	now := time.Now()
	pathModifiedAbs := onDiskFilesAbs[0]

	fs := fscache.NewOverlayFS(fscache.NewCUECachedFS())
	err := fs.Update(func(txn *fscache.UpdateTxn) error {
		uri := protocol.URIFromPath(pathModifiedAbs)
		_, err := txn.Get(uri)
		qt.Assert(t, qt.ErrorIs(err, iofs.ErrNotExist))

		_, err = txn.Set(uri, content, now, 7)
		qt.Assert(t, qt.IsNil(err))
		return nil
	})
	qt.Assert(t, qt.IsNil(err))

	err = fs.View(func(txn *fscache.ViewTxn) error {
		uri := protocol.URIFromPath(pathModifiedAbs)
		fh, err := txn.Get(uri)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.DeepEquals(fh.Content(), content))

		uri = protocol.URIFromPath(onDiskFilesAbs[1])
		_, err = txn.Get(uri)
		qt.Assert(t, qt.ErrorIs(err, iofs.ErrNotExist))
		return nil
	})
	qt.Assert(t, qt.IsNil(err))

	for _, f := range onDiskFilesAbs {
		uri := protocol.URIFromPath(f)
		fh, err := fs.ReadFile(uri)
		qt.Assert(t, qt.IsNil(err))

		if f == pathModifiedAbs {
			qt.Assert(t, qt.DeepEquals(fh.Content(), content))
			ast, bf, err := fh.ReadCUE(parser.NewConfig())
			qt.Assert(t, qt.IsNotNil(err))
			qt.Assert(t, qt.Equals(bf.Encoding, build.CUE))
			// The three decls are:
			// 1. The fake injected package declaration
			// 2. A bad decl ("hello")
			// 3. An embed decl ("world")
			qt.Assert(t, qt.Equals(len(ast.Decls), 3))

		} else if strings.HasSuffix(f, "bad.cue") {
			qt.Assert(t, qt.DeepEquals(fh.Content(), []byte(fileContentBad)))
			_, _, err := fh.ReadCUE(parser.NewConfig())
			qt.Assert(t, qt.IsNotNil(err))

		} else {
			qt.Assert(t, qt.DeepEquals(fh.Content(), []byte(fileContentGood)))
			ast, bf, err := fh.ReadCUE(parser.NewConfig())
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(bf.Encoding, build.CUE))
			// 2 decls: 1 for the package one for x, because the
			// requested mode is always modified to
			// [parser.ParseComments].
			qt.Assert(t, qt.Equals(len(ast.Decls), 2))
			qt.Assert(t, qt.DeepEquals(ast.Pos().File().Content(), []byte(fileContentGood)))
		}
	}
}

func TestOverlayFS(t *testing.T) {
	dir, onDiskFiles, onDiskFilesAbs := setup(t)

	overlayfs := fscache.NewOverlayFS(fscache.NewCUECachedFS())
	fs := overlayfs.IoFS(dir)
	err := fstest.TestFS(fs, onDiskFiles...)
	qt.Assert(t, qt.IsNil(err))

	content := []byte("hello world")
	now := time.Now()

	extraFiles := []string{
		"foo/bar/c.cue",
		"foo/baz.cue/d.cue",     // note the conversion of file to dir
		"foo/baz.cue/sub/e.cue", // a dir below an on-disk file
		"foo/baz.cue/deep/sub/g.cue",
		"qux/f.cue", // a dir which does not exist on disk
	}
	extraFilesAbs := make([]string, len(extraFiles))
	for i, f := range extraFiles {
		extraFilesAbs[i] = filepath.Join(dir, filepath.FromSlash(f))
	}

	err = overlayfs.Update(func(txn *fscache.UpdateTxn) error {
		uri := protocol.URIFromPath(onDiskFilesAbs[0])
		_, err := txn.Set(uri, content, now, 7)
		qt.Assert(t, qt.IsNil(err))

		for _, f := range extraFilesAbs {
			uri := protocol.URIFromPath(f)
			_, err := txn.Set(uri, content, now, 7)
			qt.Assert(t, qt.IsNil(err))
		}

		return nil
	})
	qt.Assert(t, qt.IsNil(err))

	// remove foo/baz.cue file from onDiskFiles
	onDiskFiles = append(slices.Delete(onDiskFiles, 2, 3), extraFiles...)
	err = fstest.TestFS(fs, onDiskFiles...)
	qt.Assert(t, qt.IsNil(err))

	// Paths which are not dirs, or are dirs without CUE files, are
	// reported without an error.
	isDirWithCUEFiles := func(path string) error {
		ok, err := fs.IsDirWithCUEFiles(path)
		qt.Assert(t, qt.IsFalse(ok), qt.Commentf("%s", path))
		return err
	}
	qt.Assert(t, qt.IsNil(isDirWithCUEFiles("missing")))
	qt.Assert(t, qt.IsNil(isDirWithCUEFiles("arble.cue")))         // an on-disk file
	qt.Assert(t, qt.IsNil(isDirWithCUEFiles("foo/bar/c.cue")))     // an overlay file
	qt.Assert(t, qt.IsNil(isDirWithCUEFiles("foo/bar/c.cue/sub"))) // below an overlay file
	qt.Assert(t, qt.IsNil(isDirWithCUEFiles("arble.cue/sub")))     // below an on-disk file
	// An overlay dir below an on-disk file, holding only a dir.
	qt.Assert(t, qt.IsNil(isDirWithCUEFiles("foo/baz.cue/deep")))
}

// TestOverlayFSConcurrentUpdate checks that a directory
// can be listed while files are being added to it.
func TestOverlayFSConcurrentUpdate(t *testing.T) {
	dir := t.TempDir()
	overlayfs := fscache.NewOverlayFS(fscache.NewCUECachedFS())
	addFile := func(i int) error {
		return overlayfs.Update(func(txn *fscache.UpdateTxn) error {
			// Not CUE files, so that IsDirWithCUEFiles looks at them all.
			uri := protocol.URIFromPath(filepath.Join(dir, "sub", fmt.Sprintf("%d.txt", i)))
			_, err := txn.Set(uri, nil, time.Now(), 0)
			return err
		})
	}
	const files = 100
	qt.Assert(t, qt.IsNil(addFile(0)))

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range files {
			qt.Check(t, qt.IsNil(addFile(i)))
		}
	})
	fsys := overlayfs.IoFS(dir)
	for range files {
		_, err := iofs.ReadDir(fsys, "sub")
		qt.Check(t, qt.IsNil(err))
		_, err = fsys.IsDirWithCUEFiles("sub")
		qt.Check(t, qt.IsNil(err))
	}
	wg.Wait()

	entries, err := iofs.ReadDir(fsys, "sub")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.HasLen(entries, files))
}

func TestReadCUEPartialYAML(t *testing.T) {
	dir := t.TempDir()
	// A YAML file that is invalid mid-edit: a new key is being typed on
	// line 3. Reading it as CUE yields the file with the key embedded
	// as an identifier, alongside the error.
	absPath := filepath.Join(dir, "a.yaml")
	writeFile(t, absPath, "x: 1\ny: 2\nnewkey")

	fs := fscache.NewCUECachedFS()
	fh, err := fs.ReadFile(protocol.URIFromPath(absPath))
	qt.Assert(t, qt.IsNil(err))

	syntax, _, err := fh.ReadCUE(parser.NewConfig())
	qt.Assert(t, qt.IsNotNil(err))
	details := errors.Details(err, &errors.Config{Cwd: dir, ToSlash: true})
	qt.Assert(t, qt.Equals(details, "non-map value is specified:\n    ./a.yaml:3:1\n"))
	qt.Assert(t, qt.IsNotNil(syntax))
	// The AST holds the two fields, the key being typed,
	// and the injected phantom package declaration.
	qt.Assert(t, qt.Equals(len(syntax.Decls), 4))
}

func TestConvertToCueFS(t *testing.T) {
	now := time.Now()
	dir := t.TempDir()
	onDiskFiles := map[string]string{
		"foo/bar/a.json": `{"field": true}`,
		"foo/bar/b.yaml": `field: false`,
		"foo/c.txt":      `no chance`,
	}
	for f, content := range onDiskFiles {
		absPath := filepath.Join(dir, filepath.FromSlash(f))
		writeFile(t, absPath, content)
	}

	fs := fscache.NewOverlayFS(fscache.NewCUECachedFS())
	iofs := fs.IoFS(dir)

	for f, content := range onDiskFiles {
		dir := path.Dir(f)
		isCueable, err := iofs.IsDirWithCUEFiles(dir)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(isCueable, path.Base(dir) == "bar"))

		syntax, err := iofs.ReadCUEFile(f, parser.NewConfig())
		qt.Assert(t, qt.IsNil(err))

		qt.Assert(t, qt.Equals(syntax != nil, isCueable))
		if syntax != nil {
			tokFile := syntax.Pos().File()
			qt.Assert(t, qt.IsNotNil(tokFile))
			qt.Assert(t, qt.DeepEquals(tokFile.Content(), []byte(content)))
		}
	}

	// create extra file in the overlay only, that adds at .cue file to
	// the foo directory.
	extraPath := "foo/d.cue"
	extraPathUri := protocol.URIFromPath(path.Join(dir, extraPath))
	err := fs.Update(func(txn *fscache.UpdateTxn) error {
		_, err := txn.Set(extraPathUri, []byte(`field: yes`), now, 0)
		return err
	})
	qt.Assert(t, qt.IsNil(err))

	dir = path.Dir(extraPath)
	isCueable, err := iofs.IsDirWithCUEFiles(dir)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(isCueable))
	syntax, err := iofs.ReadCUEFile(extraPath, parser.NewConfig())
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsNotNil(syntax))

	// delete that extra file
	err = fs.Update(func(txn *fscache.UpdateTxn) error {
		return txn.Delete(extraPathUri)
	})
	qt.Assert(t, qt.IsNil(err))
	dir = path.Dir(extraPath)
	isCueable, err = iofs.IsDirWithCUEFiles(dir)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsFalse(isCueable))
}

// TestReadCUENonCUE tests that the parse of a JSON or YAML file is
// cached just like a CUE file's: repeated reads return the same AST.
// Its parse does not depend on the config, so one serves every config.
func TestReadCUENonCUE(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.json"), `{"x": true}`)
	writeFile(t, filepath.Join(dir, "a.yaml"), "x: true\n")
	forceMFTUpdateOnWindows(t, dir)

	fs := fscache.NewCUECachedFS()
	for _, name := range []string{"a.json", "a.yaml"} {
		uri := protocol.URIFromPath(filepath.Join(dir, name))
		fh, err := fs.ReadFile(uri)
		qt.Assert(t, qt.IsNil(err))

		ast1, bf, err := fh.ReadCUE(parser.NewConfig())
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.IsNotNil(ast1))
		qt.Assert(t, qt.Not(qt.Equals(bf.Encoding, build.CUE)))

		ast2, _, err := fh.ReadCUE(parser.NewConfig())
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(ast1, ast2), qt.Commentf("%s: repeated reads must return the same AST", name))

		ast3, _, err := fh.ReadCUE(parser.NewConfig(parser.ImportsOnly))
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(ast1, ast3), qt.Commentf("%s: reads with another config must return the same AST", name))
	}
}

// TestReadCUEConfigChange tests that the cached AST is keyed by the
// parser config: reading with a different config re-parses, so an
// imports-only AST is never returned to a caller requesting a full
// parse. A clean full parse serves a partial request, as it has the
// same package clause and imports.
func TestReadCUEConfigChange(t *testing.T) {
	const content = `package foo

import "strings"

x: strings.ToUpper("hi")
`
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.cue"), content)
	forceMFTUpdateOnWindows(t, dir)

	fs := fscache.NewCUECachedFS()
	fh, err := fs.ReadFile(protocol.URIFromPath(filepath.Join(dir, "a.cue")))
	qt.Assert(t, qt.IsNil(err))

	importsOnly, _, err := fh.ReadCUE(parser.NewConfig(parser.ImportsOnly))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsNotNil(importsOnly))
	// 2 decls: the package clause and the import decl; parsing
	// stopped before x.
	qt.Assert(t, qt.Equals(len(importsOnly.Decls), 2))

	full, _, err := fh.ReadCUE(parser.NewConfig(parser.ParseComments))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsNotNil(full))
	qt.Assert(t, qt.Not(qt.Equals(full, importsOnly)))
	// 3 decls: the package clause, the import decl, and x.
	qt.Assert(t, qt.Equals(len(full.Decls), 3))

	// Re-reading with an equal config is a cache hit.
	fullAgain, _, err := fh.ReadCUE(parser.NewConfig(parser.ParseComments))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(fullAgain, full))

	// A clean full parse serves any partial request.
	for _, mode := range []parser.Mode{parser.ImportsOnly, parser.PackageClauseOnly} {
		partial, _, err := fh.ReadCUE(parser.NewConfig(mode))
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(partial, full))
	}

	// A full parse with another config still replaces the cached one.
	plain, _, err := fh.ReadCUE(parser.NewConfig())
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Not(qt.Equals(plain, full)))
	plainAgain, _, err := fh.ReadCUE(parser.NewConfig())
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(plainAgain, plain))
}

// TestReadCUEConfigChangeSyntaxError tests that a full parse with a
// syntax error after the imports does not serve a partial request, and
// that alternating between the two parses keeps hitting the cache.
func TestReadCUEConfigChangeSyntaxError(t *testing.T) {
	const content = `package foo

import "strings"

x: strings.ToUpper("hi"
`
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.cue"), content)
	forceMFTUpdateOnWindows(t, dir)

	fs := fscache.NewCUECachedFS()
	fh, err := fs.ReadFile(protocol.URIFromPath(filepath.Join(dir, "a.cue")))
	qt.Assert(t, qt.IsNil(err))

	importsOnly, _, err := fh.ReadCUE(parser.NewConfig(parser.ImportsOnly))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(importsOnly.Decls), 2))
	full, _, err := fh.ReadCUE(parser.NewConfig(parser.ParseComments))
	qt.Assert(t, qt.IsNotNil(err))

	for range 2 {
		importsOnlyAgain, _, err := fh.ReadCUE(parser.NewConfig(parser.ImportsOnly))
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(importsOnlyAgain, importsOnly))
		fullAgain, _, err := fh.ReadCUE(parser.NewConfig(parser.ParseComments))
		qt.Assert(t, qt.IsNotNil(err))
		qt.Assert(t, qt.Equals(fullAgain, full))
	}

	// Any other partial parse replaces the imports-only one, not the full one.
	clauseOnly, _, err := fh.ReadCUE(parser.NewConfig(parser.PackageClauseOnly))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(len(clauseOnly.Decls), 1))
	fullAgain, _, err := fh.ReadCUE(parser.NewConfig(parser.ParseComments))
	qt.Assert(t, qt.IsNotNil(err))
	qt.Assert(t, qt.Equals(fullAgain, full))
}

// TestReadCUENoDecls tests that a CUE file with no declarations
// (empty, or containing only comments) has a single stable token.File
// which carries the file's content.
func TestReadCUENoDecls(t *testing.T) {
	contents := map[string]string{
		"empty.cue":    "",
		"comments.cue": "// just a comment\n\n// another\n",
	}
	dir := t.TempDir()
	for name, content := range contents {
		writeFile(t, filepath.Join(dir, name), content)
	}
	forceMFTUpdateOnWindows(t, dir)

	fs := fscache.NewCUECachedFS()
	for name, content := range contents {
		uri := protocol.URIFromPath(filepath.Join(dir, name))
		fh, err := fs.ReadFile(uri)
		qt.Assert(t, qt.IsNil(err))

		syntax, _, err := fh.ReadCUE(parser.NewConfig())
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.IsNotNil(syntax))

		tokFile := syntax.Pos().File()
		qt.Assert(t, qt.IsNotNil(tokFile))
		// The tokFile must carry the file's content,
		qt.Assert(t, qt.DeepEquals(tokFile.Content(), []byte(content)), qt.Commentf("%s", name))
		// and be correctly sized.
		qt.Assert(t, qt.Equals(tokFile.Size(), len(content)), qt.Commentf("%s", name))

		// Comments are in the same token file.
		syntax, _, err = fh.ReadCUE(parser.NewConfig(parser.ParseComments))
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.HasLen(ast.Comments(syntax), strings.Count(content, "//")), qt.Commentf("%s", name))
		for _, cg := range ast.Comments(syntax) {
			qt.Assert(t, qt.IsTrue(cg.Pos().File() == syntax.Pos().File()), qt.Commentf("%s", name))
		}
	}
}

// TestReadCUEDataNoDecls tests that a JSON or YAML file without declarations,
// such as one which fails to decode, has a single stable token.File which
// carries the file's content.
func TestReadCUEDataNoDecls(t *testing.T) {
	contents := map[string]string{
		"deep.json":  strings.Repeat("[", 10001) + "\n\n",
		"alias.yaml": "# c\na: *foo\nb: 2\n",
	}
	dir := t.TempDir()
	for name, content := range contents {
		writeFile(t, filepath.Join(dir, name), content)
	}
	forceMFTUpdateOnWindows(t, dir)

	fs := fscache.NewCUECachedFS()
	for name, content := range contents {
		fh, err := fs.ReadFile(protocol.URIFromPath(filepath.Join(dir, name)))
		qt.Assert(t, qt.IsNil(err))

		syntax, _, err := fh.ReadCUE(parser.NewConfig())
		qt.Assert(t, qt.IsNotNil(err), qt.Commentf("%s", name))
		qt.Assert(t, qt.IsNotNil(syntax), qt.Commentf("%s", name))

		tokFile := syntax.Pos().File()
		qt.Assert(t, qt.DeepEquals(tokFile.Content(), []byte(content)), qt.Commentf("%s", name))
		qt.Assert(t, qt.Equals(tokFile.Size(), len(content)), qt.Commentf("%s", name))
		qt.Assert(t, qt.Equals(tokFile.LineCount(), strings.Count(content, "\n")), qt.Commentf("%s", name))
	}
}

// TestOverlayFSRootedAtRoot tests that an overlay FS rooted at the
// file system root copes with the "." name.
func TestOverlayFSRootedAtRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("there is no meaningful bare root path on windows")
	}

	fs := fscache.NewOverlayFS(fscache.NewCUECachedFS()).IoFS("/")

	fi, err := iofs.Stat(fs, ".")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(fi.IsDir()))

	_, err = iofs.ReadDir(fs, ".")
	qt.Assert(t, qt.IsNil(err))
}

// TestReadFileNonCUE tests that a file which can never be parsed as
// CUE (e.g. a markdown file) still has its content read: consumers
// such as the external validator snapshot rely on Content.
func TestReadFileNonCUE(t *testing.T) {
	const content = "# a readme\n"
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "README.md"), content)
	forceMFTUpdateOnWindows(t, dir)

	fs := fscache.NewCUECachedFS()
	fh, err := fs.ReadFile(protocol.URIFromPath(filepath.Join(dir, "README.md")))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.DeepEquals(fh.Content(), []byte(content)))

	// But it must not parse as CUE.
	syntax, _, err := fh.ReadCUE(parser.NewConfig())
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsNil(syntax))
}

func setup(t *testing.T) (dir string, onDiskFiles, onDiskFilesAbs []string) {
	t.Helper()
	dir = t.TempDir()
	onDiskFiles = []string{
		"foo/bar/a.cue",
		"foo/bar/b.cue",
		"foo/baz.cue",
		"arble.cue",
		"bad.cue",
	}
	onDiskFilesAbs = make([]string, len(onDiskFiles))
	for i, f := range onDiskFiles {
		onDiskFilesAbs[i] = filepath.Join(dir, filepath.FromSlash(f))
	}
	for _, f := range onDiskFilesAbs {
		if strings.HasSuffix(f, "bad.cue") {
			writeFile(t, f, fileContentBad)
		} else {
			writeFile(t, f, fileContentGood)
		}
	}
	forceMFTUpdateOnWindows(t, dir)
	return dir, onDiskFiles, onDiskFilesAbs
}

func writeFile(t *testing.T, fpath string, content string) {
	t.Helper()
	err := os.MkdirAll(filepath.Dir(fpath), 0o777)
	qt.Assert(t, qt.IsNil(err))
	err = os.WriteFile(fpath, []byte(content), 0o666)
	qt.Assert(t, qt.IsNil(err))
}

// This code comes from Go's os/os_test.go file.
func forceMFTUpdateOnWindows(t *testing.T, path string) {
	t.Helper()

	if runtime.GOOS != "windows" {
		return
	}

	// On Windows, we force the MFT to update by reading the actual metadata from GetFileInformationByHandle and then
	// explicitly setting that. Otherwise it might get out of sync with FindFirstFile. See golang.org/issues/42637.
	if err := filepath.WalkDir(path, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			t.Fatal(err)
		}
		info, err := d.Info()
		if err != nil {
			t.Fatal(err)
		}
		stat, err := os.Stat(path) // This uses GetFileInformationByHandle internally.
		if err != nil {
			t.Fatal(err)
		}
		if stat.ModTime() == info.ModTime() {
			return nil
		}
		if err := os.Chtimes(path, stat.ModTime(), stat.ModTime()); err != nil {
			t.Log(err) // We only log, not die, in case the test directory is not writable.
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
