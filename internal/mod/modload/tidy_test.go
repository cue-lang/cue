package modload_test

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"cuelabs.dev/go/oci/ociregistry/ociclient"
	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/internal/mod/modload"
	"cuelang.org/go/mod/modcache"
	"cuelang.org/go/mod/modfile"
	"cuelang.org/go/mod/modregistry"
	"cuelang.org/go/mod/modregistrytest"
)

func TestTidy(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("testdata/tidy/*.txtar")
	qt.Assert(t, qt.IsNil(err))
	for _, f := range files {
		t.Run(f, func(t *testing.T) {
			t.Parallel()
			ar, err := txtar.ParseFile(f)
			qt.Assert(t, qt.IsNil(err))
			tfs, err := txtar.FS(ar)
			qt.Assert(t, qt.IsNil(err))
			reg, _ := newRegistry(t, tfs)

			want, err := fs.ReadFile(tfs, "want")
			qt.Assert(t, qt.IsNil(err))

			err = modload.CheckTidy(t.Context(), tfs, ".", reg, nil)
			wantCheckTidyError := stringFromFile(tfs, "tidy-check-error")
			if wantCheckTidyError == "" {
				qt.Check(t, qt.IsNil(err))
			} else {
				qt.Check(t, qt.ErrorMatches(err, wantCheckTidyError))
			}

			var out strings.Builder
			var tidyFile []byte
			creg := &countingRegistry{Registry: reg, counts: make(map[string]int)}
			res, err := modload.Tidy(t.Context(), tfs, ".", creg, nil)
			for mpath, n := range creg.counts {
				qt.Check(t, qt.Equals(n, 1), qt.Commentf("number of queries for the versions of %s", mpath))
			}
			if err != nil {
				fmt.Fprintf(&out, "error: %v\n", err)
			} else {
				tidyFile, err = modfile.Format(res.Module)
				qt.Assert(t, qt.IsNil(err))
				out.Write(tidyFile)
			}
			qt.Assert(t, qt.Equals(out.String(), string(want)))

			// Ensure that CheckTidy does not error after a successful Tidy.
			// We make a new txtar FS given that an FS is read-only.
			if len(tidyFile) > 0 {
				for i := range ar.Files {
					file := &ar.Files[i]
					if file.Name == "cue.mod/module.cue" {
						file.Data = []byte(out.String())
					}
				}
				tfs, err := txtar.FS(ar)
				qt.Assert(t, qt.IsNil(err))
				err = modload.CheckTidy(t.Context(), tfs, ".", reg, nil)
				qt.Check(t, qt.IsNil(err), qt.Commentf("CheckTidy after a successful Tidy should not fail"))
			}
		})
	}
}

// countingRegistry counts the queries for the versions of each module.
type countingRegistry struct {
	modload.Registry

	mu     sync.Mutex
	counts map[string]int
}

func (r *countingRegistry) ModuleVersions(ctx context.Context, mpath string) ([]string, error) {
	func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.counts[mpath]++
	}()
	return r.Registry.ModuleVersions(ctx, mpath)
}

func stringFromFile(fsys fs.FS, file string) string {
	data, _ := fs.ReadFile(fsys, file)
	return strings.TrimSpace(string(data))
}

func newRegistry(t *testing.T, fsys fs.FS) (modload.Registry, string) {
	t.Helper()
	fsys, err := fs.Sub(fsys, "_registry")
	qt.Assert(t, qt.IsNil(err))
	regSrv, err := modregistrytest.New(fsys, "")
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(regSrv.Close)
	regOCI, err := ociclient.New(regSrv.Host(), &ociclient.Options{
		Insecure: true,
	})
	qt.Assert(t, qt.IsNil(err))
	cacheDir := t.TempDir()
	reg, err := modcache.New(modregistry.NewClient(regOCI), cacheDir)
	qt.Assert(t, qt.IsNil(err))
	t.Cleanup(func() {
		modcache.RemoveAll(cacheDir)
	})
	return reg, cacheDir
}
