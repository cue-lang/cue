package load

import (
	"cmp"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"weak"

	"github.com/go-quicktest/qt"
	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/inject/embed"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/mod/module"
)

func TestIOFS(t *testing.T) {
	dir := t.TempDir()
	onDiskFiles := []string{
		"foo/bar/a",
		"foo/bar/b",
		"foo/baz",
		"arble",
	}
	for _, f := range onDiskFiles {
		writeFile(t, filepath.Join(dir, f), f)
	}
	overlayFiles := []string{
		"foo/bar/a",
		"foo/bar/c",
		"other/x",
	}
	overlay := map[string]Source{}
	for _, f := range overlayFiles {
		overlay[filepath.Join(dir, f)] = FromString(f + " overlay")
	}
	cfg, err := (&Config{
		Dir:     filepath.Join(dir, "foo"),
		Overlay: overlay,
	}).complete()
	qt.Assert(t, qt.IsNil(err))

	fsys, err := newOverlayFS(cfg)
	qt.Assert(t, qt.IsNil(err))
	ffsys := fsys.ioFS(dir, "v0.12.0")
	err = fstest.TestFS(ffsys, append(slices.Clip(onDiskFiles), overlayFiles...)...)
	qt.Assert(t, qt.IsNil(err))
	checked := make(map[string]bool)
	for _, f := range overlayFiles {
		data, err := fs.ReadFile(ffsys, f)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(string(data), f+" overlay"))
		checked[f] = true
	}
	for _, f := range onDiskFiles {
		if checked[f] {
			continue
		}
		data, err := fs.ReadFile(ffsys, f)
		qt.Assert(t, qt.IsNil(err))
		qt.Assert(t, qt.Equals(string(data), f))
	}
}

func TestLoadFromFS(t *testing.T) {
	mapFS := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{
			Data: []byte(`module: "example.com/test@v0"
language: version: "v0.12.0"
`),
		},
		"x.cue": &fstest.MapFile{
			Data: []byte(`package test

a: 1
`),
		},
	}
	cfg := &Config{
		FS: mapFS,
	}
	insts := Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))
	qt.Assert(t, qt.Equals(insts[0].PkgName, "test"))
}

func TestLoadFromFSSubdir(t *testing.T) {
	mapFS := fstest.MapFS{
		"mymod/cue.mod/module.cue": &fstest.MapFile{
			Data: []byte(`module: "example.com/test@v0"
language: version: "v0.12.0"
`),
		},
		"mymod/x.cue": &fstest.MapFile{
			Data: []byte(`package test

a: 1
`),
		},
	}
	cfg := &Config{
		FS:  mapFS,
		Dir: "/mymod",
	}
	insts := Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))
	qt.Assert(t, qt.Equals(insts[0].PkgName, "test"))
}

func TestLoadFromFSAndOverlayMutualExclusion(t *testing.T) {
	cfg := &Config{
		FS:      fstest.MapFS{},
		Overlay: map[string]Source{"/foo": FromString("bar")},
	}
	insts := Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.ErrorMatches(insts[0].Err, `.*cannot set both Config.FS and Config.Overlay.*`))
}

func TestLoadFromFSFromFSPath(t *testing.T) {
	mapFS := fstest.MapFS{
		"cue.mod/module.cue": &fstest.MapFile{
			Data: []byte(`module: "example.com/test@v0"
language: version: "v0.12.0"
`),
		},
		"x.cue": &fstest.MapFile{
			Data: []byte(`package test

a: 1
`),
		},
	}
	cfg := &Config{
		FS: mapFS,
		FromFSPath: func(p string) string {
			return "/real/source" + p
		},
	}
	insts := Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))
	// Check that file positions use the mapped path.
	qt.Assert(t, qt.HasLen(insts[0].BuildFiles, 1))
	qt.Assert(t, qt.Equals(insts[0].BuildFiles[0].Filename, "/real/source/x.cue"))
	// Check that Dir and Root use the mapped display paths.
	qt.Assert(t, qt.Equals(insts[0].Dir, "/real/source/"))
	qt.Assert(t, qt.Equals(insts[0].Root, "/real/source/"))
}

func TestFSLocPopulatedInOSCase(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cue.mod", "module.cue"), `module: "example.com/test@v0"
language: version: "v0.12.0"
`)
	writeFile(t, filepath.Join(dir, "x.cue"), `package test
a: 1
`)
	cfg := &Config{
		Dir: dir,
	}
	insts := Instances([]string{"."}, cfg)
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))
	// FSLoc fields should be populated even without Config.FS.
	qt.Assert(t, qt.IsFalse(insts[0].DirLoc.IsZero()))
	qt.Assert(t, qt.IsFalse(insts[0].RootLoc.IsZero()))
	qt.Assert(t, qt.Equals(insts[0].DirLoc.String(), insts[0].Dir))
	qt.Assert(t, qt.Equals(insts[0].RootLoc.String(), insts[0].Root))
	qt.Assert(t, qt.IsNotNil(insts[0].DirLoc.FS))
	// BuildFile FilenameLoc should also be populated.
	qt.Assert(t, qt.HasLen(insts[0].BuildFiles, 1))
	qt.Assert(t, qt.IsFalse(insts[0].BuildFiles[0].FilenameLoc.IsZero()))
	qt.Assert(t, qt.Equals(insts[0].BuildFiles[0].FilenameLoc.String(), insts[0].BuildFiles[0].Filename))
}

// TestPosRetention checks that a position in one loaded package does not keep
// alive the syntax of another package from the same [Instances] call.
func TestPosRetention(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cue.mod", "module.cue"), `module: "example.com/m@v0"
language: version: "v0.14.0"
`)
	writeFile(t, filepath.Join(dir, "m.cue"), "package m\n\nx: 1\n")
	writeFile(t, filepath.Join(dir, "p0", "p0.cue"), "package p0\n\ny: 2\n")

	for _, test := range []struct {
		name string
		cfg  *Config
	}{
		{"Disk", &Config{Dir: dir}},
		{"Overlay", &Config{Dir: dir, Overlay: map[string]Source{
			filepath.Join(dir, "p0", "p0.cue"): FromString("package p0\n\ny: 3\n"),
		}}},
		{"FS", &Config{FS: os.DirFS(dir)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var pos token.Pos
			var p0 weak.Pointer[ast.File]
			func() {
				insts := Instances([]string{"./..."}, test.cfg)
				qt.Assert(t, qt.HasLen(insts, 2))
				for _, inst := range insts {
					qt.Assert(t, qt.IsNil(inst.Err))
					switch inst.PkgName {
					case "m":
						pos = inst.Files[0].Decls[1].Pos()
					case "p0":
						p0 = weak.Make(inst.Files[0])
					}
				}
			}()
			runtime.GC()
			qt.Check(t, qt.Equals(p0.Value() == nil, true))
			qt.Check(t, qt.Equals(pos.Line(), 3))
		})
	}
}

func TestLoadFromFSWithDirectoryReplace(t *testing.T) {
	// A directory replacement value may be relative (starting with "./" or
	// "../") or absolute (starting with "/"). Relative paths are resolved
	// against the module root; absolute paths are absolute within the
	// [io/fs.FS] namespace, whose root is "/".
	tests := []struct {
		testName string
		dir      string
		files    string
		wantRoot string // root of the replacement module's instance
	}{{
		// Relative replacement, module at the FS root.
		testName: "RelativeAtRoot",
		wantRoot: "/local_dep",
		files: `
-- cue.mod/module.cue --
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v: "v0.1.0"
}
-- cue.mod/local-module.cue --
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "./local_dep"
}
-- main.cue --
package main

import "example.com/dep@v0:lib"

output: lib.value
-- local_dep/cue.mod/module.cue --
module: "example.com/dep@v0"
language: version: "v0.9.0"
-- local_dep/lib.cue --
package lib

value: "from local directory"
-- local_dep/leaf/leaf.cue --
package lib

leaf: value
`,
	}, {
		// Absolute replacement (absolute within the FS namespace), module
		// at the FS root.
		testName: "AbsoluteAtRoot",
		wantRoot: "/local_dep",
		files: `
-- cue.mod/module.cue --
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v: "v0.1.0"
}
-- cue.mod/local-module.cue --
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "/local_dep"
}
-- main.cue --
package main

import "example.com/dep@v0:lib"

output: lib.value
-- local_dep/cue.mod/module.cue --
module: "example.com/dep@v0"
language: version: "v0.9.0"
-- local_dep/lib.cue --
package lib

value: "from local directory"
-- local_dep/leaf/leaf.cue --
package lib

leaf: value
`,
	}, {
		// Module root is a subdirectory of the FS and the relative
		// replacement points inside the module root.
		testName: "RelativeInModuleRoot",
		dir:      "/mymod",
		wantRoot: "/mymod/local_dep",
		files: `
-- mymod/cue.mod/module.cue --
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v: "v0.1.0"
}
-- mymod/cue.mod/local-module.cue --
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "./local_dep"
}
-- mymod/main.cue --
package main

import "example.com/dep@v0:lib"

output: lib.value
-- mymod/local_dep/cue.mod/module.cue --
module: "example.com/dep@v0"
language: version: "v0.9.0"
-- mymod/local_dep/lib.cue --
package lib

value: "from local directory"
-- mymod/local_dep/leaf/leaf.cue --
package lib

leaf: value
`,
	}, {
		// Module root is a subdirectory of the FS and the relative
		// replacement points outside the module root ("../local_dep"),
		// resolving to "/local_dep" within the FS namespace.
		testName: "RelativeOutsideModuleRoot",
		dir:      "/mymod",
		wantRoot: "/local_dep",
		files: `
-- mymod/cue.mod/module.cue --
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v: "v0.1.0"
}
-- mymod/cue.mod/local-module.cue --
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "../local_dep"
}
-- mymod/main.cue --
package main

import "example.com/dep@v0:lib"

output: lib.value
-- local_dep/cue.mod/module.cue --
module: "example.com/dep@v0"
language: version: "v0.9.0"
-- local_dep/lib.cue --
package lib

value: "from local directory"
-- local_dep/leaf/leaf.cue --
package lib

leaf: value
`,
	}, {
		// The main module's root path is longer than the replacement
		// directory's path.
		testName: "AbsoluteOutsideLongModuleRoot",
		dir:      "/main-module-with-a-long-root-path",
		wantRoot: "/local_dep",
		files: `
-- main-module-with-a-long-root-path/cue.mod/module.cue --
module: "example.com/main@v0"
language: version: "v0.17.0"
deps: "example.com/dep@v0": {
	v: "v0.1.0"
}
-- main-module-with-a-long-root-path/cue.mod/local-module.cue --
deps: "example.com/dep@v0": {
	v: "v0.1.0"
	replaceWith: "/local_dep"
}
-- main-module-with-a-long-root-path/main.cue --
package main

import "example.com/dep@v0:lib"

output: lib.value
-- local_dep/cue.mod/module.cue --
module: "example.com/dep@v0"
language: version: "v0.9.0"
-- local_dep/lib.cue --
package lib

value: "from local directory"
-- local_dep/leaf/leaf.cue --
package lib

leaf: value
`,
	}}
	for _, test := range tests {
		t.Run(test.testName, func(t *testing.T) {
			fsys, err := txtar.FS(txtar.Parse([]byte(test.files)))
			qt.Assert(t, qt.IsNil(err))
			cfg := &Config{
				FS:  fsys,
				Dir: test.dir,
			}
			insts := Instances([]string{"."}, cfg)
			qt.Assert(t, qt.HasLen(insts, 1))
			qt.Assert(t, qt.IsNil(insts[0].Err))
			qt.Assert(t, qt.Equals(insts[0].PkgName, "main"))
			qt.Assert(t, qt.HasLen(insts[0].Imports, 1))
			qt.Assert(t, qt.Equals(insts[0].Imports[0].Root, test.wantRoot))
			qt.Assert(t, qt.Equals(insts[0].Imports[0].Dir, test.wantRoot))

			// The files of a package in the replacement directory's
			// ancestor directories are part of its instance.
			insts = Instances([]string{"example.com/dep/leaf@v0:lib"}, cfg)
			qt.Assert(t, qt.HasLen(insts, 1))
			qt.Assert(t, qt.Equals(insts[0].Root, test.wantRoot))
			qt.Assert(t, qt.Equals(insts[0].Dir, path.Join(test.wantRoot, "leaf")))
			v := cuecontext.New().BuildInstance(insts[0])
			qt.Assert(t, qt.IsNil(v.Err()))
			leaf, err := v.LookupPath(cue.ParsePath("leaf")).String()
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(leaf, "from local directory"))
		})
	}
}

func writeFile(t *testing.T, fpath string, content string) {
	t.Helper()
	err := os.MkdirAll(filepath.Dir(fpath), 0o777)
	qt.Assert(t, qt.IsNil(err))
	err = os.WriteFile(fpath, []byte(content), 0o666)
	qt.Assert(t, qt.IsNil(err))
}

func TestLoadFromFSWildcard(t *testing.T) {
	// Issue https://cuelang.org/issue/4480: the "..." wildcard walks
	// the [fs.FS] with fs.WalkDir, whose paths must be mapped back to
	// the loader's absolute path scheme before matching.
	// The files under cue.mod and the nested module must be skipped.
	fsys, err := txtar.FS(txtar.Parse([]byte(`
-- cue.mod/module.cue --
module: "example.com/test@v0"
language: version: "v0.12.0"
-- x.cue --
package test
-- pkg/sub/x.cue --
package sub
-- cue.mod/pkg/other.org/y.cue --
package y
-- nested/cue.mod/module.cue --
module: "example.com/nested@v0"
language: version: "v0.12.0"
-- nested/z.cue --
package z
`)))
	qt.Assert(t, qt.IsNil(err))
	for _, tc := range []struct {
		dir  string
		want []string
	}{
		{"", []string{"example.com/test@v0", "example.com/test/pkg/sub@v0"}},
		{"/", []string{"example.com/test@v0", "example.com/test/pkg/sub@v0"}},
		{"/pkg", []string{"example.com/test/pkg/sub@v0"}},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			insts := Instances([]string{"./..."}, &Config{FS: fsys, Dir: tc.dir})
			var got []string
			for _, inst := range insts {
				qt.Assert(t, qt.IsNil(inst.Err))
				got = append(got, inst.ImportPath)
			}
			qt.Assert(t, qt.DeepEquals(got, tc.want))
		})
	}
}

func TestLoadFromFSLocalPackages(t *testing.T) {
	// Packages in the main module's cue.mod/{gen,usr,pkg} directories
	// belong to the "local" pseudo-module, and their instance root is the
	// main module root within the [io/fs.FS] namespace.
	ar := txtar.Parse([]byte(`
-- cue.mod/module.cue --
module: "example.com/main@v0"
language: version: "v0.14.0"
-- main.cue --
package main

import (
	"example.com/fromgen"
	"example.com/frompkg"
	"example.com/fromusr"
)

out: [fromgen.x, frompkg.x, fromusr.x]
-- cue.mod/gen/example.com/fromgen/x.cue --
package fromgen

x: "gen"
-- cue.mod/pkg/example.com/frompkg/x.cue --
package frompkg

x: "pkg"
-- cue.mod/usr/example.com/fromusr/x.cue --
package fromusr

x: "usr"
`))
	for _, dir := range []string{"", "/mymod"} {
		t.Run(dir, func(t *testing.T) {
			files := slices.Clone(ar.Files)
			for i := range files {
				files[i].Name = path.Join(strings.TrimPrefix(dir, "/"), files[i].Name)
			}
			fsys, err := txtar.FS(&txtar.Archive{Files: files})
			qt.Assert(t, qt.IsNil(err))
			insts := Instances([]string{"."}, &Config{FS: fsys, Dir: dir})
			qt.Assert(t, qt.HasLen(insts, 1))
			qt.Assert(t, qt.IsNil(insts[0].Err))
			qt.Assert(t, qt.HasLen(insts[0].Imports, 3))
			for _, imp := range insts[0].Imports {
				qt.Assert(t, qt.IsNil(imp.Err))
				qt.Assert(t, qt.Equals(imp.Root, cmp.Or(dir, "/")))
			}
			v := cuecontext.New().BuildInstance(insts[0])
			qt.Assert(t, qt.Equals(fmt.Sprint(v.LookupPath(cue.ParsePath("out"))), `["gen", "pkg", "usr"]`))
		})
	}
}

// TestReadCUEFileCache checks that a second ReadCUEFile of the same file
// is served from the cache, without reading the file again.
func TestReadCUEFileCache(t *testing.T) {
	const src = "package x\n\nimport \"strings\"\n"
	tests := []struct {
		name string
		// fsys returns the module-root FS to read a.cue from,
		// and a function which removes a.cue from it.
		fsys func(t *testing.T) (fs.FS, func())
	}{{
		name: "Overlay",
		fsys: func(t *testing.T) (fs.FS, func()) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "a.cue"), src)
			cfg, err := (&Config{Dir: dir}).complete()
			qt.Assert(t, qt.IsNil(err))
			ofs, err := newOverlayFS(cfg)
			qt.Assert(t, qt.IsNil(err))
			return ofs.ioFS(dir, "v0.14.0"), func() {
				qt.Assert(t, qt.IsNil(os.Remove(filepath.Join(dir, "a.cue"))))
			}
		},
	}, {
		name: "IOFS",
		fsys: func(t *testing.T) (fs.FS, func()) {
			mapFS := fstest.MapFS{"a.cue": {Data: []byte(src)}}
			cfg, err := (&Config{FS: mapFS, Dir: "/"}).complete()
			qt.Assert(t, qt.IsNil(err))
			ifs, err := newIOFSFileSystem(cfg)
			qt.Assert(t, qt.IsNil(err))
			return ifs.ioFS("/", "v0.14.0"), func() { delete(mapFS, "a.cue") }
		},
	}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fsys, remove := test.fsys(t)
			cueFS := fsys.(module.ReadCUEFS)
			pcfg := parser.NewConfig(parser.ImportsOnly)
			f1, err := cueFS.ReadCUEFile("a.cue", pcfg)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.IsNotNil(f1))

			remove()
			f2, err := cueFS.ReadCUEFile("a.cue", pcfg)
			qt.Assert(t, qt.IsNil(err))
			qt.Assert(t, qt.Equals(f2, f1))
		})
	}
}

// TestLoadNamesSpecialElsewhere checks that the host file system may hold
// names which are only special on other systems, such as a colon on Unix.
func TestLoadNamesSpecialElsewhere(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("colons and backslashes are not allowed in Windows file names")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "cue.mod/module.cue"), `
module: "test.example/m"
language: version: "v0.12.0"
`)
	writeFile(t, filepath.Join(dir, "x.cue"), "package x\na: 1\n")
	writeFile(t, filepath.Join(dir, "b:c.cue"), "package x\nb: 2\n")
	writeFile(t, filepath.Join(dir, `d\e.cue`), "@extern(embed)\npackage x\nc: _ @embed(file=\"data.json\")\n")
	writeFile(t, filepath.Join(dir, "data.json"), "3\n")
	writeFile(t, filepath.Join(dir, "notes:old/readme.txt"), "no CUE here\n")
	writeFile(t, filepath.Join(dir, `back\slash/readme.txt`), "no CUE here\n")

	insts := Instances([]string{"./..."}, &Config{Dir: dir})
	qt.Assert(t, qt.HasLen(insts, 1))
	qt.Assert(t, qt.IsNil(insts[0].Err))
	v := cuecontext.New(cuecontext.WithInjection(embed.New())).BuildInstance(insts[0])
	qt.Assert(t, qt.IsNil(v.Err()))
	qt.Assert(t, qt.Equals(fmt.Sprint(v), "{\n\ta: 1\n\tb: 2\n\tc: 3\n}"))
}

// TestLoadDirWithColon checks that a colon in a directory name is not taken for
// the start of a package qualifier. As with any other directory which is not
// a valid import path, only loading a package from it with imports is an error.
func TestLoadDirWithColon(t *testing.T) {
	mapFS := fstest.MapFS{
		"cue.mod/module.cue": {Data: []byte(`
module: "test.example/m@v0"
language: version: "v0.12.0"
`)},
		"x.cue":     {Data: []byte("package x\na: 1\n")},
		"a:b/y.cue": {Data: []byte("package b\ny: 2\n")},
		"d:e/z.cue": {Data: []byte("z: 3\n")},
	}
	tests := []struct {
		name    string
		cfg     Config
		pattern string
		want    []string // the error or else the import path of each instance
	}{{
		name:    "Pattern",
		pattern: "./...",
		want:    []string{"test.example/m@v0:x", `malformed import path "test.example/m/a:b@v0:": invalid char ':'` + "\n"},
	}, {
		name:    "ConfigPackage",
		cfg:     Config{Dir: "/a:b", Package: "b"},
		pattern: ".",
		want:    []string{`malformed import path "test.example/m/a:b@v0:b": invalid char ':'` + "\n"},
	}, {
		name:    "SkipImports",
		cfg:     Config{SkipImports: true},
		pattern: "./...",
		want:    []string{"test.example/m@v0:x", "test.example/m/a:b@v0:b"},
	}, {
		name:    "AllPackages",
		cfg:     Config{SkipImports: true, Package: "*"},
		pattern: "./...",
		want:    []string{"test.example/m@v0:x", "test.example/m/a:b@v0:b", "test.example/m/d:e@v0:_"},
	}}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.cfg.FS = mapFS
			var got []string
			for _, inst := range Instances([]string{test.pattern}, &test.cfg) {
				got = append(got, cmp.Or(errors.Details(inst.Err, nil), inst.ImportPath))
			}
			qt.Assert(t, qt.DeepEquals(got, test.want))
		})
	}
}
