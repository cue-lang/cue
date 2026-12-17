package load_test

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/internal/cuetxtar"
	"cuelang.org/go/mod/modcache"
	"cuelang.org/go/mod/modconfig"
	"cuelang.org/go/mod/modregistry"
	"cuelang.org/go/mod/modregistrytest"
	"cuelang.org/go/mod/module"
)

func TestModuleLoadWithInvalidRegistryConfig(t *testing.T) {
	// When there's an invalid registry configuration,
	// we shouldn't get an error unless the module actually tries to use a registry.
	t.Setenv("CUE_REGISTRY", "invalid}host:")
	cacheDir := t.TempDir()
	t.Setenv("CUE_CACHE_DIR", cacheDir)

	insts := load.Instances([]string{"./imports"}, &load.Config{
		Dir: filepath.Join("testdata", "testmod"),
	})
	qt.Assert(t, qt.IsNil(insts[0].Err))

	// Check that nothing has been created in the cache directory (no
	// side-effects).
	entries, err := os.ReadDir(cacheDir)
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.HasLen(entries, 0))

	// Now check that we do get an error when we try to use a module
	// that requires module resolution.
	testData, err := os.ReadFile(filepath.Join("testdata", "testfetch", "simple.txtar"))
	qt.Assert(t, qt.IsNil(err))

	cfg := &load.Config{
		Dir:     t.TempDir(),
		Overlay: map[string]load.Source{},
	}
	a := txtar.Parse(testData)
	for _, f := range a.Files {
		if !strings.HasPrefix(f.Name, "_registry/") {
			cfg.Overlay[filepath.Join(cfg.Dir, f.Name)] = load.FromBytes(f.Data)
		}
	}
	insts = load.Instances([]string{"."}, cfg)
	qt.Assert(t, qt.ErrorMatches(insts[0].Err, `import failed: .*main.cue:2:8: cannot find package "example.com@v0": cannot fetch example.com@v0.0.1: bad value for registry: invalid registry "invalid}host:": invalid host name "invalid}host:" in registry`))

	// Try again with environment variables passed in Env.
	// This is really just a smoke test to make sure that Env is
	// passed through to the underlying modconfig call.
	cfg.Env = []string{
		"CUE_REGISTRY=invalid}host2:",
		"CUE_CACHE_DIR=" + cacheDir,
	}
	insts = load.Instances([]string{"."}, cfg)
	qt.Assert(t, qt.ErrorMatches(insts[0].Err, `import failed: .*main.cue:2:8: cannot find package "example.com@v0": cannot fetch example.com@v0.0.1: bad value for registry: invalid registry "invalid}host2:": invalid host name "invalid}host2:" in registry`))

	// A relative cache directory is an error too, as it would name one
	// directory to download modules to and another, below Config.Dir,
	// to load them from. Use a registry which serves the module and a
	// current directory other than Config.Dir to tell the two apart.
	tfs, err := txtar.FS(a)
	qt.Assert(t, qt.IsNil(err))
	rfs, err := fs.Sub(tfs, "_registry")
	qt.Assert(t, qt.IsNil(err))
	r, err := modregistrytest.New(rfs, "")
	qt.Assert(t, qt.IsNil(err))
	defer r.Close()
	t.Chdir(t.TempDir())
	cfg.Env = []string{
		"CUE_REGISTRY=" + r.Host() + "+insecure",
		"CUE_CACHE_DIR=cache",
	}
	insts = load.Instances([]string{"."}, cfg)
	qt.Assert(t, qt.ErrorMatches(insts[0].Err, `import failed: .*main.cue:2:8: cannot find package "example.com@v0": cannot fetch example.com@v0.0.1: \$CUE_CACHE_DIR must be an absolute path, not "cache"`))

	// A registry may still keep its cache at a relative path,
	// which is relative to the current directory.
	resolver, err := modconfig.NewResolver(&modconfig.Config{Env: cfg.Env})
	qt.Assert(t, qt.IsNil(err))
	cfg.Registry, err = modcache.New(modregistry.NewClientWithResolver(resolver), "cache")
	qt.Assert(t, qt.IsNil(err))
	// The fetched files are read-only.
	defer modcache.RemoveAll("cache")
	insts = load.Instances([]string{"."}, cfg)
	qt.Assert(t, qt.IsNil(insts[0].Err))
	cwd, err := os.Getwd()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(insts[0].Imports[0].Root, filepath.Join(cwd, "cache", "mod", "extract", "example.com@v0.0.1")))
}

func TestModuleFetch(t *testing.T) {
	test := cuetxtar.TxTarTest{
		Root: "./testdata/testfetch",
		Name: "modfetch",
	}
	test.Run(t, func(t *cuetxtar.Test) {
		tfs, err := txtar.FS(t.Archive)
		qt.Assert(t, qt.IsNil(err))
		rfs, err := fs.Sub(tfs, "_registry")
		qt.Assert(t, qt.IsNil(err))
		r, err := modregistrytest.New(rfs, "")
		qt.Assert(t, qt.IsNil(err))
		defer r.Close()

		tmpDir := t.TempDir()
		t.LoadConfig.Env = []string{
			"CUE_CACHE_DIR=" + filepath.Join(tmpDir, "cache"),
			"CUE_REGISTRY=" + r.Host() + "+insecure",
			"CUE_CONFIG_DIR=" + filepath.Join(tmpDir, "config"),
		}
		// The fetched files are read-only, so testing fails when trying
		// to remove them.
		defer modcache.RemoveAll(tmpDir)
		ctx := cuecontext.New()
		// Note: avoid calling RawInstances with no arguments, because
		// that loads the top level CUE files directly rather than just
		// loading the package which is what we want.
		insts := t.RawInstances(".")
		if len(insts) != 1 {
			t.Fatalf("wrong instance count; got %d want 1", len(insts))
		}
		inst := insts[0]
		if inst.Err != nil {
			errors.Print(t.Writer("error"), inst.Err, &errors.Config{
				ToSlash: true,
				Cwd:     t.Dir,
			})
			return
		}
		qt.Assert(t, qt.Not(qt.IsNil(inst.ModuleFile)))
		qt.Assert(t, qt.Equals(inst.ModuleFile.QualifiedModule(), inst.Module))
		qt.Assert(t, qt.Equals(inst.ModuleFile.Language.Version, "v0.9.0-main"))
		writeInstanceInfo(t.T, t.Writer("instance-info"), inst, inst.ModuleFile.Language.Version, 0)
		writeDuplicateInstances(t, inst)
		v := ctx.BuildInstance(inst)
		if err := v.Validate(); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(t.Writer("result"), "%v\n", v)
	})
}

func writeInstanceInfo(t *testing.T, w io.Writer, inst *build.Instance, mainVersion string, depth int) {
	t.Helper()
	m := inst.Module
	versionStr := ""
	if m == "" {
		m = "<none>"
		qt.Assert(t, qt.IsNil(inst.ModuleFile))
	} else {
		qt.Assert(t, qt.Not(qt.IsNil(inst.ModuleFile)))
		// Packages in cue.mod belong to the "local" pseudo-module,
		// but have the main module's file.
		if m != "local" {
			qt.Assert(t, qt.Equals(inst.ModuleFile.QualifiedModule(), inst.Module))
		}
		versionStr = fmt.Sprintf(" version=%v", inst.ModuleFile.Language.Version)
	}
	errStr := ""
	if inst.Err != nil {
		errStr = fmt.Sprintf(" err=%v", inst.Err)
	}
	fmt.Fprintf(w, "%s%s module=%s%s%s\n", strings.Repeat("\t", depth), inst.ImportPath, m, versionStr, errStr)
	for _, inst := range inst.Imports {
		writeInstanceInfo(t, w, inst, mainVersion, depth+1)
	}

	// Check that the source files have actually been parsed with the
	// version of their module, or with that of the main module for a
	// package which belongs to none, as the loader does.
	want := mainVersion
	if inst.ModuleFile != nil {
		want = inst.ModuleFile.Language.Version
	}
	for _, f := range inst.Files {
		qt.Check(t, qt.Equals(f.Pos().LanguageVersion(), want), qt.Commentf("pkg %v", inst.ImportPath))
	}
}

// writeDuplicateInstances reports each package reachable from root that is
// loaded as more than one build instance, which happens when the instances
// importing it spell its import path differently. The section is only
// written when there is something to report, so it appears only in fixtures
// that exhibit the problem and fails any other fixture that starts to.
func writeDuplicateInstances(t *cuetxtar.Test, root *build.Instance) {
	type pkgKey struct {
		mod     module.Version
		dir     string
		pkgName string
	}
	seen := map[pkgKey]*build.Instance{}
	visited := map[*build.Instance]bool{}
	var walk func(*build.Instance)
	walk = func(inst *build.Instance) {
		if visited[inst] {
			return
		}
		visited[inst] = true
		key := pkgKey{inst.ModuleVersion, inst.Dir, inst.PkgName}
		if prev, ok := seen[key]; ok {
			fmt.Fprintf(t.Writer("duplicate-instances"), "package %s in %v loaded as two instances: %q and %q\n", inst.PkgName, inst.ModuleVersion, prev.ImportPath, inst.ImportPath)
		}
		seen[key] = inst
		for _, imp := range inst.Imports {
			walk(imp)
		}
	}
	walk(root)
}

func TestInstanceModuleVersion(t *testing.T) {
	a := txtar.Parse([]byte(`
-- cue.mod/module.cue --
module: "main.test"
language: version: "v0.9.0"
deps: "example.com@v0": v: "v0.0.1"
-- main.cue --
package main
import "example.com@v0:foo"
foo
-- _registry/example.com_v0.0.1/cue.mod/module.cue --
module: "example.com@v0"
language: version: "v0.9.0"
-- _registry/example.com_v0.0.1/foo.cue --
package foo
foo: "bar"
`))
	tfs, err := txtar.FS(a)
	qt.Assert(t, qt.IsNil(err))
	rfs, err := fs.Sub(tfs, "_registry")
	qt.Assert(t, qt.IsNil(err))
	r, err := modregistrytest.New(rfs, "")
	qt.Assert(t, qt.IsNil(err))
	defer r.Close()

	dir := t.TempDir()
	cfg := &load.Config{
		Dir:     dir,
		Overlay: map[string]load.Source{},
		Env: []string{
			"CUE_CACHE_DIR=" + filepath.Join(dir, "cache"),
			"CUE_REGISTRY=" + r.Host() + "+insecure",
		},
	}
	for _, f := range a.Files {
		if !strings.HasPrefix(f.Name, "_registry/") {
			cfg.Overlay[filepath.Join(dir, f.Name)] = load.FromBytes(f.Data)
		}
	}
	defer modcache.RemoveAll(filepath.Join(dir, "cache"))
	insts := load.Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))

	// Main module instance should have the module path but no version.
	qt.Assert(t, qt.Equals(insts[0].ModuleVersion, module.MustNewVersion("main.test@v0", "")))

	// External dependency should have the full resolved version.
	qt.Assert(t, qt.HasLen(insts[0].Imports, 1))
	qt.Assert(t, qt.Equals(insts[0].Imports[0].ModuleVersion, module.MustNewVersion("example.com@v0", "v0.0.1")))
}

// TestDependencyLanguageVersion checks that each module's files are parsed
// with that module's own declared language version, not the main module's.
// A dependency declaring an older version keeps the syntax of that version;
// here, prefix aliases, which the aliasv2 experiment forbids from v0.18.0.
func TestDependencyLanguageVersion(t *testing.T) {
	a := txtar.Parse([]byte(`
-- cue.mod/module.cue --
module: "main.test"
language: version: "v0.18.0"
deps: "example.com@v0": v: "v0.0.1"
-- main.cue --
package main
import "example.com@v0:foo"
foo
-- _registry/example.com_v0.0.1/cue.mod/module.cue --
module: "example.com@v0"
language: version: "v0.12.0"
-- _registry/example.com_v0.0.1/foo.cue --
package foo
foo: X={a: "bar", b: X.a}
`))
	tfs, err := txtar.FS(a)
	qt.Assert(t, qt.IsNil(err))
	rfs, err := fs.Sub(tfs, "_registry")
	qt.Assert(t, qt.IsNil(err))
	r, err := modregistrytest.New(rfs, "")
	qt.Assert(t, qt.IsNil(err))
	defer r.Close()

	dir := t.TempDir()
	cfg := &load.Config{
		Dir:     dir,
		Overlay: map[string]load.Source{},
		Env: []string{
			"CUE_CACHE_DIR=" + filepath.Join(dir, "cache"),
			"CUE_REGISTRY=" + r.Host() + "+insecure",
		},
	}
	for _, f := range a.Files {
		if !strings.HasPrefix(f.Name, "_registry/") {
			cfg.Overlay[filepath.Join(dir, f.Name)] = load.FromBytes(f.Data)
		}
	}
	defer modcache.RemoveAll(filepath.Join(dir, "cache"))
	insts := load.Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))

	qt.Assert(t, qt.HasLen(insts[0].Imports, 1))
	dep := insts[0].Imports[0]
	qt.Assert(t, qt.IsNil(dep.Err))
	qt.Assert(t, qt.HasLen(dep.Files, 1))
	qt.Assert(t, qt.Equals(dep.Files[0].Pos().LanguageVersion(), "v0.12.0"))
}

func TestExplicitCUEFilesGetModuleVersion(t *testing.T) {
	// When a file isn't part of a module, it will be parsed according
	// to the current module version if there is one.

	tfs, err := txtar.FS(txtar.Parse([]byte(`
-- something.cue --
package something
-- mod/cue.mod/module.cue --
module: "foo.test"
language: version: "v0.9.0-test"
-- mod/main.cue --
package main
`)))
	qt.Assert(t, qt.IsNil(err))
	dir := t.TempDir()
	err = os.CopyFS(dir, tfs)
	qt.Assert(t, qt.IsNil(err))
	insts := load.Instances([]string{"../something.cue"}, &load.Config{
		Dir: filepath.Join(dir, "mod"),
	})
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.HasLen(insts[0].Files, 1))
	qt.Assert(t, qt.Equals(insts[0].Files[0].Pos().LanguageVersion(), "v0.9.0-test"))
}
