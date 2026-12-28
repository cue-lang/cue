package modregistrytest_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"cuelabs.dev/go/oci/ociregistry"
	"cuelabs.dev/go/oci/ociregistry/ociclient"
	"cuelabs.dev/go/oci/ociregistry/ocifilter"
	"cuelabs.dev/go/oci/ociregistry/ocimem"
	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/mod/modregistry"
	"cuelang.org/go/mod/modregistrytest"
	"cuelang.org/go/mod/module"
)

func TestRegistry(t *testing.T) {
	const testDir = "testdata"
	files, err := os.ReadDir(testDir)
	qt.Assert(t, qt.IsNil(err))

	for _, fi := range files {
		name := fi.Name()
		if fi.IsDir() || filepath.Ext(name) != ".txtar" {
			continue
		}
		ar, err := txtar.ParseFile(filepath.Join(testDir, fi.Name()))
		qt.Assert(t, qt.IsNil(err))
		t.Run(strings.TrimSuffix(name, ".txtar"), func(t *testing.T) {
			tfs, err := txtar.FS(ar)
			qt.Assert(t, qt.IsNil(err))
			r, err := modregistrytest.New(tfs, "someprefix/other")
			qt.Assert(t, qt.IsNil(err))
			defer r.Close()
			client, err := ociclient.New(r.Host(), &ociclient.Options{
				Insecure: true,
			})
			qt.Assert(t, qt.IsNil(err))
			runTest(t, ocifilter.Sub(client, "someprefix/other"), string(ar.Comment), ar)
		})
	}
}

// TestSymlinks checks that a module holds the file which a symbolic link
// points to, and that a link to anything else is an error, as the files
// below a linked directory are not found.
func TestSymlinks(t *testing.T) {
	fsys := fstest.MapFS{
		"example.com_v0.0.1/cue.mod/module.cue": {Data: []byte("module: \"example.com@v0\"\nlanguage: version: \"v0.8.0\"\n")},
		"example.com_v0.0.1/pkg/x.cue":          {Data: []byte("package x\n")},
		"example.com_v0.0.1/link.cue":           {Data: []byte("pkg/x.cue"), Mode: fs.ModeSymlink},
	}

	ctx := t.Context()
	r := ocimem.New()
	qt.Assert(t, qt.IsNil(modregistrytest.Upload(ctx, r, fsys)))
	m, err := modregistry.NewClient(r).GetModule(ctx, module.MustNewVersion("example.com@v0", "v0.0.1"))
	qt.Assert(t, qt.IsNil(err))
	rc, err := m.GetZip(ctx)
	qt.Assert(t, qt.IsNil(err))
	defer rc.Close()
	data, err := io.ReadAll(rc)
	qt.Assert(t, qt.IsNil(err))
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	qt.Assert(t, qt.IsNil(err))
	got, err := fs.ReadFile(zr, "link.cue")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(string(got), "package x\n"))

	fsys["example.com_v0.0.1/linkdir"] = &fstest.MapFile{Data: []byte("pkg"), Mode: fs.ModeSymlink}
	err = modregistrytest.Upload(ctx, ocimem.New(), fsys)
	qt.Assert(t, qt.ErrorMatches(err, `.*"example.com_v0.0.1/linkdir" is not a regular file`))
}

func runTest(t *testing.T, registry ociregistry.Interface, script string, ar *txtar.Archive) {
	ctx := t.Context()
	client := modregistry.NewClient(registry)
	for line := range strings.SplitSeq(script, "\n") {
		if line == "" || line[0] == '#' {
			continue
		}
		args := strings.Fields(line)
		if len(args) == 0 || args[0] == "" {
			t.Fatalf("invalid line %q", line)
		}
		switch args[0] {
		case "modfile":
			if len(args) != 3 {
				t.Fatalf("usage: getmod $version $wantFile")
			}
			mv, err := module.ParseVersion(args[1])
			if err != nil {
				t.Fatalf("invalid version %q in getmod", args[1])
			}
			m, err := client.GetModule(ctx, mv)
			if err != nil {
				t.Fatal(err)
			}
			gotData, err := m.ModuleFile(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantData, err := getFile(ar, args[2])
			if err != nil {
				t.Fatalf("cannot open file for body comparison: %v", err)
			}
			if string(gotData) != string(wantData) {
				t.Errorf("unexpected GET response\ngot %q\nwant %q", gotData, wantData)
			}
		case "metadata":
			if len(args) < 3 {
				t.Fatalf("usage: metadata $version key=value...")
			}
			mv, err := module.ParseVersion(args[1])
			if err != nil {
				t.Fatalf("invalid version %q in metadata", args[1])
			}
			m, err := client.GetModule(ctx, mv)
			if err != nil {
				t.Fatal(err)
			}
			meta, err := m.Metadata()
			if err != nil {
				t.Fatal(err)
			}
			gotData, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}
			var gotMap map[string]string
			if err := json.Unmarshal(gotData, &gotMap); err != nil {
				t.Fatal(err)
			}
			for _, kv := range args[2:] {
				k, v, ok := strings.Cut(kv, "=")
				if !ok {
					t.Fatalf("invalid key=value %q", kv)
				}
				if got := gotMap[k]; got != v {
					t.Errorf("metadata %q: got %q, want %q", k, got, v)
				}
			}
		default:
			t.Fatalf("unknown command %q", line)
		}
	}
}

func getFile(ar *txtar.Archive, name string) ([]byte, error) {
	name = path.Clean(name)
	for _, f := range ar.Files {
		if path.Clean(f.Name) == name {
			return f.Data, nil
		}
	}
	return nil, fmt.Errorf("file %q not found in txtar archive", name)
}
