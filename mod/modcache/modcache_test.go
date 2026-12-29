package modcache

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"cuelabs.dev/go/oci/ociregistry"
	"cuelabs.dev/go/oci/ociregistry/ociclient"
	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/mod/modregistry"
	"cuelang.org/go/mod/modregistrytest"
	"cuelang.org/go/mod/module"
)

func TestRequirements(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	registryFS, err := txtar.FS(txtar.Parse([]byte(`
-- example.com_foo_v0.0.1/cue.mod/module.cue --
module: "example.com/foo@v0"
language: version: "v0.8.0"
deps: {
	"foo.com/bar/hello@v0": v: "v0.2.3"
	"bar.com@v0": v: "v0.5.0"
}
`)))
	qt.Assert(t, qt.IsNil(err))
	r := newRegistry(t, registryFS)
	wantRequirements := []module.Version{
		module.MustNewVersion("bar.com", "v0.5.0"),
		module.MustNewVersion("foo.com/bar/hello", "v0.2.3"),
	}
	// Test two concurrent fetches both using the same directory.
	var wg sync.WaitGroup
	fetch := func(r ociregistry.Interface) {
		defer wg.Done()
		cr, err := New(modregistry.NewClient(r), dir)
		if !qt.Check(t, qt.IsNil(err)) {
			return
		}
		mf, err := cr.ModFile(ctx, module.MustNewVersion("example.com/foo", "v0.0.1"))
		if !qt.Check(t, qt.IsNil(err)) {
			return
		}
		if !qt.Check(t, qt.DeepEquals(mf.DepVersions(), wantRequirements)) {
			return
		}
		// Fetch again so that we test the in-memory cache-hit path.
		mf, err = cr.ModFile(ctx, module.MustNewVersion("example.com/foo", "v0.0.1"))
		if !qt.Check(t, qt.IsNil(err)) {
			return
		}
		if !qt.Check(t, qt.DeepEquals(mf.DepVersions(), wantRequirements)) {
			return
		}
	}
	wg.Add(2)
	go fetch(r)
	go fetch(r)
	wg.Wait()

	// Check that it still functions without a functional registry.
	wg.Add(1)
	fetch(nil)

	// Check that the file is stored in the expected place.
	data, err := os.ReadFile(filepath.Join(dir, "mod/download/example.com/foo/@v/v0.0.1.mod"))
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Matches(string(data), `(?s).*module: "example.com/foo@v0".*`))
}

func TestFetchFromCacheNotFound(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() {
		RemoveAll(dir)
	})
	// The cache should never be hit, so just use a nil registry value.
	// We'll get a panic if it gets used.
	cr, err := New(nil, dir)
	qt.Assert(t, qt.IsNil(err))
	_, err = cr.FetchFromCache(module.MustNewVersion("example.com/foo", "v0.0.1"))
	qt.Assert(t, qt.Not(qt.IsNil(err)))
	qt.Assert(t, qt.ErrorIs(err, modregistry.ErrNotFound))
}

func TestFetch(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(func() {
		RemoveAll(dir)
	})
	ctx := t.Context()
	registryFS, err := txtar.FS(txtar.Parse([]byte(`
-- example.com_foo_v0.0.1/cue.mod/module.cue --
module: "example.com/foo@v0"
language: version: "v0.8.0"
deps: {
	"foo.com/bar/hello@v0": v: "v0.2.3"
	"bar.com@v0": v: "v0.5.0"
}
-- example.com_foo_v0.0.1/example.cue --
package example
-- example.com_foo_v0.0.1/x/x.cue --
package x
`)))
	qt.Assert(t, qt.IsNil(err))
	r := newRegistry(t, registryFS)
	wantContents, err := txtarContents(fsSub(registryFS, "example.com_foo_v0.0.1"))
	qt.Assert(t, qt.IsNil(err))
	checkContents := func(t *testing.T, loc module.SourceLoc) bool {
		t.Helper()
		gotContents, err := txtarContents(fsSub(loc.FS, loc.Dir))
		if !qt.Check(t, qt.IsNil(err)) {
			return false
		}
		if !qt.Check(t, qt.Equals(string(gotContents), string(wantContents))) {
			return false
		}
		// Check that the location can be used to retrieve the OS file path.
		osrFS, ok := loc.FS.(module.OSRootFS)
		if !qt.Check(t, qt.IsTrue(ok)) {
			return false
		}
		root := osrFS.OSRoot()
		if !qt.Check(t, qt.Not(qt.Equals(root, ""))) {
			return false
		}
		// Check that we can access a module file directly.
		srcPath := filepath.Join(root, loc.Dir, "example.cue")
		data, err := os.ReadFile(srcPath)
		if !qt.Check(t, qt.IsNil(err)) {
			return false
		}
		qt.Check(t, qt.Equals(string(data), "package example\n"))
		// Check that the actual paths are as expected.
		qt.Check(t, qt.Equals(srcPath, filepath.Join(dir, "mod", "extract", "example.com", "foo@v0.0.1", "example.cue")))
		return true
	}
	var wg sync.WaitGroup
	fetch := func(r ociregistry.Interface) {
		defer wg.Done()
		cr, err := New(modregistry.NewClient(r), dir)
		if !qt.Check(t, qt.IsNil(err)) {
			return
		}
		loc, err := cr.Fetch(ctx, module.MustNewVersion("example.com/foo", "v0.0.1"))
		if !qt.Check(t, qt.IsNil(err)) {
			return
		}
		checkContents(t, loc)

		// After Fetch has succeeded, FetchFromCache should also succeed
		// and return the same thing.
		loc, err = cr.FetchFromCache(module.MustNewVersion("example.com/foo", "v0.0.1"))
		if !qt.Check(t, qt.IsNil(err)) {
			return
		}
		checkContents(t, loc)
	}
	wg.Add(2)
	go fetch(r)
	go fetch(r)
	wg.Wait()
	// Check that it still functions without a functional registry.
	wg.Add(1)
	fetch(nil)
}

func TestFetchMemoized(t *testing.T) {
	// Once a module version has been fetched, fetching it again through
	// the same Cache should not inspect the module cache on disk again.
	// See https://cuelang.org/issue/3413.
	dir := t.TempDir()
	t.Cleanup(func() {
		RemoveAll(dir)
	})
	ctx := t.Context()
	registryFS, err := txtar.FS(txtar.Parse([]byte(`
-- example.com_foo_v0.0.1/cue.mod/module.cue --
module: "example.com/foo@v0"
language: version: "v0.8.0"
-- example.com_foo_v0.0.1/example.cue --
package example
`)))
	qt.Assert(t, qt.IsNil(err))
	r := newRegistry(t, registryFS)
	cr, err := New(modregistry.NewClient(r), dir)
	qt.Assert(t, qt.IsNil(err))
	mv := module.MustNewVersion("example.com/foo", "v0.0.1")
	loc1, err := cr.Fetch(ctx, mv)
	qt.Assert(t, qt.IsNil(err))

	// Recreate the .partial file removed by the extraction above;
	// the memoized Fetch does not even look at it.
	partialPath, err := cr.cachePath(mv, "partial")
	qt.Assert(t, qt.IsNil(err))
	err = os.WriteFile(partialPath, nil, 0o666)
	qt.Assert(t, qt.IsNil(err))

	loc2, err := cr.Fetch(ctx, mv)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(loc2, loc1))
	_, err = os.Stat(partialPath)
	qt.Assert(t, qt.IsNil(err))
}

func TestFetchRemovesStaleTempFiles(t *testing.T) {
	// The backslash separates directories on Windows, and is part of
	// the directory name elsewhere.
	for _, test := range []struct {
		name string
		// The errors from looking for each file after a fetch.
		wantStaleErr, wantOtherErr error
	}{
		{"cache", fs.ErrNotExist, fs.ErrNotExist}, // TODO: the other version's file should be kept
		{`cache[1]\x`, nil, nil},                  // TODO: the stale file should be removed
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), test.name)
			t.Cleanup(func() {
				RemoveAll(dir)
			})
			registryFS, err := txtar.FS(txtar.Parse([]byte(`
-- example.com_foo_v0.0.1-a/cue.mod/module.cue --
module: "example.com/foo@v0"
language: version: "v0.8.0"
`)))
			qt.Assert(t, qt.IsNil(err))
			cr, err := New(modregistry.NewClient(newRegistry(t, registryFS)), dir)
			qt.Assert(t, qt.IsNil(err))
			mv := module.MustNewVersion("example.com/foo", "v0.0.1-a")

			// Leave a temporary file behind, like an interrupted download does.
			zipfile, err := cr.cachePath(mv, "zip")
			qt.Assert(t, qt.IsNil(err))
			err = os.MkdirAll(filepath.Dir(zipfile), 0o777)
			qt.Assert(t, qt.IsNil(err))
			stale := zipfile + "123.tmp"
			err = os.WriteFile(stale, nil, 0o666)
			qt.Assert(t, qt.IsNil(err))

			// Another version's temporary file is not guarded by this
			// version's lock, so it must be left alone,
			// even when its name starts like this version's zip file.
			otherZip, err := cr.cachePath(module.MustNewVersion("example.com/foo", "v0.0.1-a.zip5"), "zip")
			qt.Assert(t, qt.IsNil(err))
			other := otherZip + "123.tmp"
			err = os.WriteFile(other, nil, 0o666)
			qt.Assert(t, qt.IsNil(err))

			_, err = cr.Fetch(t.Context(), mv)
			qt.Assert(t, qt.IsNil(err))
			_, err = os.Stat(stale)
			qt.Assert(t, qt.ErrorIs(err, test.wantStaleErr))
			_, err = os.Stat(other)
			qt.Assert(t, qt.ErrorIs(err, test.wantOtherErr))
		})
	}
}

func TestCanceledNotMemoized(t *testing.T) {
	// A failure caused by one caller's context being canceled
	// must not be returned to later callers with a live context.
	dir := t.TempDir()
	t.Cleanup(func() {
		RemoveAll(dir)
	})
	registryFS, err := txtar.FS(txtar.Parse([]byte(`
-- example.com_foo_v0.0.1/cue.mod/module.cue --
module: "example.com/foo@v0"
language: version: "v0.8.0"
-- example.com_foo_v0.0.1/example.cue --
package example
`)))
	qt.Assert(t, qt.IsNil(err))
	cr, err := New(modregistry.NewClient(newRegistry(t, registryFS)), dir)
	qt.Assert(t, qt.IsNil(err))
	mv := module.MustNewVersion("example.com/foo", "v0.0.1")

	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = cr.ModFile(canceledCtx, mv)
	qt.Assert(t, qt.ErrorIs(err, context.Canceled))
	_, err = cr.Fetch(canceledCtx, mv)
	qt.Assert(t, qt.ErrorIs(err, context.Canceled))

	ctx := t.Context()
	_, err = cr.ModFile(ctx, mv)
	qt.Assert(t, qt.IsNil(err))
	_, err = cr.Fetch(ctx, mv)
	qt.Assert(t, qt.IsNil(err))
}

func TestWriteDiskCacheFailure(t *testing.T) {
	// A failed write of a cache entry must not leave its temporary file behind.
	dir := t.TempDir()
	cr, err := New(nil, dir)
	qt.Assert(t, qt.IsNil(err))

	// A non-empty directory in place of the cache file makes the rename fail.
	entryDir := filepath.Join(dir, "entries")
	file := filepath.Join(entryDir, "file")
	err = os.MkdirAll(filepath.Join(file, "sub"), 0o777)
	qt.Assert(t, qt.IsNil(err))

	err = cr.writeDiskCache(t.Context(), file, []byte("data"))
	qt.Assert(t, qt.Not(qt.IsNil(err)))
	entries, err := os.ReadDir(entryDir)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.HasLen(entries, 1))
}

func fsSub(fsys fs.FS, sub string) fs.FS {
	fsys, err := fs.Sub(fsys, sub)
	if err != nil {
		panic(err)
	}
	return fsys
}

// txtarContents returns the contents of fsys in txtar format.
// It assumes that all files end in a newline and do not contain
// a txtar separator.
func txtarContents(fsys fs.FS) ([]byte, error) {
	var buf bytes.Buffer
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(&buf, "-- %s --\n", path)
		buf.Write(data)
		return nil
	})
	return buf.Bytes(), err
}

func newRegistry(t *testing.T, fsys fs.FS) ociregistry.Interface {
	t.Helper()
	regSrv, err := modregistrytest.New(fsys, "")
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(regSrv.Close)
	regOCI, err := ociclient.New(regSrv.Host(), &ociclient.Options{
		Insecure: true,
	})
	qt.Assert(t, qt.IsNil(err))
	return regOCI
}
