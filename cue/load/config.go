// Copyright 2018 The CUE Authors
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

package load

import (
	"cmp"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"runtime"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/mod/modpkgload"
	"cuelang.org/go/mod/modconfig"
	"cuelang.org/go/mod/modfile"
	"cuelang.org/go/mod/module"
	pkgpath "cuelang.org/go/pkg/path"
)

const (
	cueSuffix       = ".cue"
	modDir          = "cue.mod"
	moduleFile      = "module.cue"
	localModuleFile = "local-module.cue"
)

// FromArgsUsage is a partial usage message that applications calling
// [Instances] may wish to include in their -help output.
//
// Some of the aspects of this documentation, like flags and handling '--' need
// to be implemented by the tools.
const FromArgsUsage = `
<args> is a list of arguments denoting a set of instances of the form:

   <package>* <file_args>*

1. A list of source files

   CUE files are parsed, loaded and unified into a single instance. All files
   must have the same package name.

   Data files, like YAML or JSON, are handled in one of two ways:

   a. Explicitly mapped into a single CUE namespace, using the --path, --files
      and --list flags. In this case these are unified into a single instance
      along with any other CUE files.

   b. Treated as a stream of data elements that each is optionally unified with
      a single instance, which either consists of the other CUE files specified
       on the command line or a single package.

   By default, the format of files is derived from the file extension.
   This behavior may be modified with file arguments of the form <qualifiers>:
   For instance,

      cue eval foo.cue json: bar.data

   indicates that the bar.data file should be interpreted as a JSON file.
   A qualifier applies to all files following it until the next qualifier.

   The following qualifiers are available:

      encodings
      cue           CUE definitions and data
      json          JSON data, one value only
      jsonl         newline-separated JSON values
      yaml          a YAML file, may contain a stream
      proto         Protobuf definitions

      interpretations
      jsonschema   data encoding describes JSON Schema
      openapi      data encoding describes Open API

      formats
      data         output as -- or only accept -- data
      graph        data allowing references or anchors
      schema       output as schema; defaults JSON files to JSON Schema
      def          full definitions, including documentation

2. A list of relative directories to denote a package instance.

   Each directory matching the pattern is loaded as a separate instance.
   The instance contains all files in this directory and ancestor directories,
   up to the module root, with the same package name. The package name must
   be either uniquely determined by the files in the given directory, or
   explicitly defined using a package name qualifier. For instance, ./...:foo
   selects all packages named foo in any subdirectory of the current
   working directory.

3. An import path referring to a directory within the current module

   All CUE files in that directory, and all the ancestor directories up to the
   module root (if applicable), with a package name corresponding to the base
   name of the directory or the optional explicit package name are loaded into
   a single instance.

   Examples, assume a module name of acme.org/root:
      mod.test/foo   package in cue.mod
      ./foo             package corresponding to foo directory
      .:bar             package in current directory with package name bar
`

// GenPath reports the directory in which to store generated
// files.
func GenPath(root string) string {
	return internal.GenPath(root)
}

// A Config configures load behavior.
type Config struct {
	// TODO: allow passing a cuecontext to be able to lookup and verify builtin
	// packages at loading time.

	// Context specifies the context for the load operation.
	Context *build.Context

	// ModuleRoot is the directory that contains the cue.mod directory
	// as well as all the packages which form part of the module being loaded.
	//
	// If left as the empty string, a module root is found by walking parent directories
	// starting from [Config.Dir] until one is found containing a cue.mod directory.
	// If it is a relative path, it will be interpreted relative to [Config.Dir].
	ModuleRoot string

	// Module specifies the module prefix. If not empty, this value must match
	// the module field of an existing cue.mod file.
	Module string

	// AcceptLegacyModules causes the module resolution code
	// to accept module files that lack a language.version field.
	AcceptLegacyModules bool

	// LanguageVersion sets the fallback language version for input outside a
	// CUE module, such as standalone CUE files or standard input. For example,
	// "v0.17.0" selects that version. An empty value defaults to
	// [cuelang.org/go/cue.LanguageVersion].
	//
	// It is only a fallback: files of a module that declares a language
	// version keep the module's version, and it is not an error if the
	// fallback applies to no input at all, so that the same load can be
	// repeated while files move into modules or gain @version attributes.
	//
	// For a file outside a module, @version takes precedence for that file;
	// LanguageVersion still selects the export target, as reported by
	// [build.Instance.TargetLanguageVersion].
	//
	// AST overlays added with [FromFile] are used as given, so their
	// language version is the one they were parsed with.
	LanguageVersion string

	// fallbackVersion is [Config.LanguageVersion] for a load in which some
	// inputs belong to a module, so that the load is that of the module
	// holding [Config.Dir], and only the files belonging to no module fall
	// back to it. fallbackFiles records which files do, as decided when they
	// are first read.
	fallbackVersion string
	fallbackFiles   map[*build.File]bool

	// targetVersion is the target of a load which includes no module, as
	// set by [Config.completeFor].
	targetVersion string

	// modFile holds the contents of the module file, or nil
	// if no module file was present. If non-nil, then
	// after calling Config.complete, modFile.Module will be
	// equal to Module.
	modFile *modfile.File

	// baseModFile holds the contents of cue.mod/module.cue when a
	// cue.mod/local-module.cue file is present and hence modFile holds
	// the main-module view derived from both files. It is nil otherwise.
	baseModFile *modfile.File

	// replaceDirModFiles holds the module file of each directory
	// replacement, keyed by the directory as written.
	replaceDirModFiles map[string]modFileResult

	// parserConfig holds the configuration that will be passed
	// when parsing CUE files. It includes the version from
	// the module file.
	parserConfig parser.Config

	// Package defines the name of the package to be loaded. If this is not set,
	// the package must be uniquely defined from its context. Special values:
	//    _    load files without a package
	//    *    load all packages. Files without packages are loaded
	//         in the _ package.
	Package string

	// Dir is the base directory for import path resolution.
	// For example, it is used to determine the main module,
	// and rooted import paths starting with "./" are relative to it.
	// If Dir is empty, the current directory is used.
	//
	// When using an Overlay with file entries such as "/foo/bar/baz.cue",
	// you can use an absolute path that is a parent of one of the overlaid files,
	// such as in this case "/foo" or "/foo/bar", even if these directories
	// do not exist in the host filesystem.
	Dir string

	// Tags defines boolean tags or key-value pairs to select files to build
	// or be injected as values in fields.
	//
	// Each string is of the form
	//
	//     key [ "=" value ]
	//
	// where key is a valid CUE identifier and value valid CUE scalar.
	//
	// The Tags values are used to both select which files get included in a
	// build and to inject values into the AST.
	//
	//
	// File selection
	//
	// Files with an attribute of the form @if(expr) before a package clause
	// are conditionally included if expr resolves to true, where expr refers to
	// boolean values in Tags.
	//
	// It is an error for a file to have more than one @if attribute.
	//
	//
	// Value injection
	//
	// The Tags values are also used to inject values into fields with a
	// @tag attribute.
	//
	// For any field of the form
	//
	//    field: x @tag(key)
	//
	// and Tags value for which the name matches key, the field will be
	// modified to
	//
	//   field: x & "value"
	//
	// A required field (field!: x @tag(key)) becomes the same regular field
	// when a value is injected. Without injection it remains required.
	//
	// By default, the injected value is treated as a string. Alternatively, a
	// "type" option of the @tag attribute allows a value to be interpreted as
	// an int, number, or bool. For instance, for a field
	//
	//    field: x @tag(key,type=int)
	//
	// an entry "key=2" modifies the field to
	//
	//    field: x & 2
	//
	// Valid values for type are "int", "number", "bool", and "string".
	//
	// A @tag attribute can also define shorthand values, which can be injected
	// into the fields without having to specify the key. For instance, for
	//
	//    environment: string @tag(env,short=prod|staging)
	//
	// the Tags entry "prod" sets the environment field to the value "prod".
	// This is equivalent to a Tags entry of "env=prod".
	//
	// The use of @tag does not preclude using any of the usual CUE constraints
	// to limit the possible values of a field. For instance
	//
	//    environment: "prod" | "staging" @tag(env,short=prod|staging)
	//
	// ensures the user may only specify "prod" or "staging".
	Tags []string

	// TagVars defines a set of key value pair the values of which may be
	// referenced by tags.
	//
	// Use DefaultTagVars to get a pre-loaded map with supported values.
	TagVars map[string]TagVar

	// Include all files, regardless of tags.
	AllCUEFiles bool

	// If Tests is set, the loader includes not just the packages
	// matching a particular pattern but also any related test packages.
	Tests bool

	// If Tools is set, the loader includes tool files associated with
	// a package.
	Tools bool

	// SkipImports causes the loading to ignore all imports and dependencies.
	// The registry will never be consulted. Any external package paths
	// mentioned on the command line will result in an error.
	// The [build.Instance.Imports] field will be empty.
	SkipImports bool

	// If DataFiles is set, the loader includes entries for directories that
	// have no CUE files, but have recognized data files that could be converted
	// to CUE.
	DataFiles bool

	// ParseFile is called to read and parse each file when preparing a
	// package's syntax tree. It must be safe to call ParseFile simultaneously
	// from multiple goroutines. If ParseFile is nil, the loader will use
	// parser.ParseFile.
	//
	// ParseFile should parse the source from src and use filename only for
	// recording position information.
	//
	// An application may supply a custom implementation of ParseFile to change
	// the effective file contents or the behavior of the parser, or to modify
	// the syntax tree. The loader owns the returned file and may modify it,
	// such as when injecting tags, so ParseFile must not share it.
	ParseFile func(name string, src interface{}, cfg parser.Config) (*ast.File, error)

	// Overlay provides a mapping of absolute file paths to file contents,
	// which are overlaid on top of the host operating system when loading files.
	// It is mutually exclusive with [Config.FS]; it is an error to set both.
	//
	// If an overlaid file already exists in the host filesystem,
	// the overlaid file contents will be used in its place.
	// If an overlaid file does not exist in the host filesystem,
	// the loader behaves as if the overlaid file exists with its contents,
	// and that all of its parent directories exist too.
	Overlay map[string]Source

	// FS, if non-nil, provides the filesystem used by the loader
	// for discovering packages, resolving modules, and reading
	// files. It is mutually exclusive with [Config.Overlay]; it is
	// an error to set both.
	//
	// When FS is nil, the loader uses the host operating system
	// filesystem ([os.Stat], [os.ReadDir], [os.Open]), which is the
	// default and preserves the existing behavior.
	//
	// When FS is set, all paths — including [Config.Dir],
	// [Config.ModuleRoot], and the arguments to [Instances] — are
	// interpreted as forward-slash-separated paths within FS.
	// Absolute paths (those starting with "/") are permitted and
	// are interpreted relative to the root of FS. Dir defaults
	// to "/" when FS is set and Dir is empty.
	//
	// FS enables loading CUE packages and modules from virtual or
	// embedded filesystems (for example, embed.FS or
	// fstest.MapFS) without accessing the host filesystem.
	FS fs.FS

	// FromFSPath maps file names as they appear inside [Config.FS]
	// to file names as they should appear in error messages and
	// position information. It is ignored when FS is nil. When FS
	// is set and FromFSPath is nil, paths are left unchanged.
	FromFSPath func(path string) string

	// Stdin defines an alternative for os.Stdin for the file "-". When used,
	// the corresponding build.File will be associated with the full buffer.
	Stdin io.Reader

	// Registry is used to fetch CUE module dependencies.
	//
	// When nil, [modconfig.NewRegistry] will be used to create a
	// registry instance using the variables set in [Config.Env]
	// as documented in `[cue help registryconfig]`.
	//
	// THIS IS EXPERIMENTAL. API MIGHT CHANGE.
	//
	// [cue help registryconfig]: https://cuelang.org/docs/reference/command/cue-help-registryconfig/
	Registry modconfig.Registry

	// Env provides environment variables for use in the configuration.
	// Currently this is only used in the construction of the Registry
	// value (see above). If this is nil, the current process's environment
	// will be used.
	Env []string

	fileSystem fileSystem
	pathOS     pkgpath.OS

	replacements *modpkgload.Replacements
}

func (c *Config) stdin() io.Reader {
	if c.Stdin == nil {
		return os.Stdin
	}
	return c.Stdin
}

type importPath string

func addImportQualifier(pkg importPath, name string) (importPath, error) {
	if name == "" {
		return pkg, nil
	}
	ip := ast.ParseImportPath(string(pkg))
	if ip.Qualifier == "_" {
		return "", fmt.Errorf("invalid import qualifier _ in %q", pkg)
	}
	// An empty qualifier comes from a directory name with a colon.
	if ip.ExplicitQualifier && ip.Qualifier != "" && ip.Qualifier != name {
		return "", fmt.Errorf("non-matching package names (%s != %s)", ip.Qualifier, name)
	}
	ip.Qualifier = name
	return importPath(ip.String()), nil
}

// complete updates the configuration information. After calling complete,
// the following invariants hold:
//   - c.Dir is an absolute path.
//   - c.ModuleRoot is an absolute path
//   - c.Module is set to the module import prefix if there is a cue.mod file
//     with the module property.
//
// It does not initialize c.Context, because that requires the
// loader in order to use for build.Loader.
func (c Config) complete() (cfg *Config, err error) {
	if c.FS != nil && c.Overlay != nil {
		return nil, fmt.Errorf("cannot set both Config.FS and Config.Overlay")
	}

	if c.FS != nil {
		err = c.completeFS()
	} else {
		err = c.completeOS()
	}
	if err != nil {
		return nil, err
	}
	if insideCueMod(c.Dir, c.pathOS) {
		return nil, fmt.Errorf("cannot load packages inside the %s directory", modDir)
	}

	// Ensure [Config.ModuleRoot] is a clean and absolute path,
	// necessary for matching directory prefixes later.
	//
	// TODO: determine root on a package basis. Maybe we even need a
	// pkgname.cue.mod
	// Look to see if there is a cue.mod.
	//
	// TODO(mvdan): note that setting Config.ModuleRoot to a directory
	// without a cue.mod file does not result in any error, which is confusing
	// or can lead to not using the right CUE module silently.
	if c.LanguageVersion != "" {
		// No input belongs to a module, so none is loaded; see
		// [Config.completeFor].
		c.ModuleRoot = c.Dir
	} else if c.ModuleRoot == "" {
		// Only consider the current directory by default
		c.ModuleRoot = c.Dir
		if root := c.findModRoot(c.Dir); root != "" {
			c.ModuleRoot = root
		}
	} else if !pkgpath.IsAbs(c.ModuleRoot, c.pathOS) {
		c.ModuleRoot = pkgpath.Join([]string{c.Dir, c.ModuleRoot}, c.pathOS)
	} else {
		c.ModuleRoot = pkgpath.Clean(c.ModuleRoot, c.pathOS)
	}
	if c.SkipImports {
		// We should never use the registry in SkipImports mode
		// but make it always return an error just to be sure.
		c.Registry = &modconfig.LazyRegistry{New: func() (modconfig.CachedRegistry, error) {
			return nil, errors.New("unexpected use of registry in SkipImports mode")
		}}
	} else if c.Registry == nil {
		c.Registry = &modconfig.LazyRegistry{New: func() (modconfig.CachedRegistry, error) {
			return modconfig.NewRegistry(&modconfig.Config{
				Env: c.Env,
			})
		}}
	}
	c.parserConfig = parser.NewConfig(parser.ParseComments)
	if c.LanguageVersion != "" {
		c.parserConfig = c.parserConfig.Apply(parser.Version(c.LanguageVersion))
		return &c, nil
	}
	if err := c.loadModule(); err != nil {
		return nil, err
	}
	return &c, nil
}

// completeOS sets up the Config for loading from the OS filesystem,
// with an optional overlay. It sets pathOS, Dir, and fileSystem.
func (c *Config) completeOS() error {
	c.pathOS = pkgpath.OS(runtime.GOOS)

	// Ensure [Config.Dir] is a clean and absolute path,
	// necessary for matching directory prefixes later.
	var err error
	if c.Dir == "" {
		c.Dir, err = os.Getwd()
		if err != nil {
			return err
		}
	} else if !pkgpath.IsAbs(c.Dir, c.pathOS) {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		c.Dir = pkgpath.Resolve(cwd, c.Dir, c.pathOS)
	} else {
		c.Dir = pkgpath.Clean(c.Dir, c.pathOS)
	}

	// TODO: we could populate this already with absolute file paths,
	// but relative paths cannot be added. Consider what is reasonable.
	fsys, err := newOverlayFS(c)
	if err != nil {
		return err
	}
	c.fileSystem = fsys
	return nil
}

// completeFS sets up the Config for loading from an [io/fs.FS].
// It sets pathOS, Dir, and fileSystem.
func (c *Config) completeFS() error {
	c.pathOS = pkgpath.Unix

	// In FS mode, default Dir to "/" (root of the virtual filesystem).
	if c.Dir == "" {
		c.Dir = "/"
	}
	// Ensure Dir is clean and starts with "/".
	c.Dir = pkgpath.Clean(c.Dir, pkgpath.Unix)
	if !strings.HasPrefix(c.Dir, "/") {
		c.Dir = "/" + c.Dir
	}

	fsys, err := newIOFSFileSystem(c)
	if err != nil {
		return err
	}
	c.fileSystem = fsys
	return nil
}

// parserConfigFor returns the configuration to parse p's files with, at the
// language version of the module p belongs to. A package that declares none
// falls back to [Config.parserConfig], which holds the main module's version;
// passing an empty version to [parser.Version] would instead select the
// current one.
func (c *Config) parserConfigFor(p *build.Instance) parser.Config {
	if mf := p.ModuleFile; mf != nil && mf.Language != nil && mf.Language.Version != "" {
		return c.parserConfig.Apply(parser.Version(mf.Language.Version))
	}
	return c.parserConfig
}

// parserConfigForFile is [Config.parserConfigFor] for the file f of p, at
// path, which falls back to [Config.fallbackVersion] if it belongs to no
// module.
func (c *Config) parserConfigForFile(p *build.Instance, f *build.File, path string) parser.Config {
	cfg := c.parserConfigFor(p)
	if c.fallbackVersion == "" {
		return cfg
	}
	fallback, ok := c.fallbackFiles[f]
	if !ok {
		fallback = path == "-" || !c.inModule(pkgpath.Dir(path, c.pathOS))
		c.fallbackFiles[f] = fallback
	}
	if fallback {
		cfg = cfg.Apply(parser.Version(c.fallbackVersion))
	}
	return cfg
}

func (c *Config) languageVersion() string {
	if c.LanguageVersion != "" {
		return c.LanguageVersion
	}
	if c.modFile == nil || c.modFile.Language == nil {
		return ""
	}
	return c.modFile.Language.Version
}

// loadModule loads the module file, resolves and downloads module
// dependencies. It sets c.Module if it's empty or checks it for
// consistency with the module file otherwise.
//
// Note that this function is a no-op if a module file does not exist,
// as it is still possible to load CUE without a module.
func (c *Config) loadModule() error {
	// TODO: also make this work if run from outside the module?
	modDir := pkgpath.Join([]string{c.ModuleRoot, modDir}, c.pathOS)
	modFile := pkgpath.Join([]string{modDir, moduleFile}, c.pathOS)
	f, cerr := c.fileSystem.openFile(modFile)
	if cerr != nil {
		// No module file; this includes a legacy cue.mod file rather than a directory.
		return nil
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	parseModFile := modfile.ParseNonStrict
	if c.AcceptLegacyModules {
		// Note: technically this does not support all legacy module
		// files because some old module files might contain non-concrete
		// data, but that seems like an OK restriction for now at least,
		// given that no actual instances of non-concrete data in
		// module files have been discovered in the wild.
		parseModFile = modfile.FixLegacy
	}
	mf, err := parseModFile(data, modFile)
	if err != nil {
		return err
	}
	c.modFile = mf
	if mf.QualifiedModule() == "" {
		// Backward compatibility: allow empty module.cue file.
		// TODO maybe check that the rest of the fields are empty too?
		return nil
	}
	if c.Module != "" && c.Module != mf.Module {
		return errors.Newf(token.NoPos, "inconsistent modules: got %q, want %q", mf.Module, c.Module)
	}
	c.Module = mf.QualifiedModule()
	// Set the default version for CUE files without a module.
	c.parserConfig = c.parserConfig.Apply(parser.Version(c.modFile.Language.Version))

	// The replaceWith field belongs in cue.mod/local-module.cue, not in
	// module.cue, so that published modules never carry them.
	for mpath, dep := range mf.Deps {
		if dep.ReplaceWith != "" {
			return errors.Newf(token.NoPos, "module replace for %q is not allowed in module.cue; move it to cue.mod/%s", mpath, localModuleFile)
		}
	}

	// If a cue.mod/local-module.cue file is present, it holds the
	// main-module view of the dependencies (with module replaces
	// applied), taking precedence over module.cue's deps when loading.
	localFile := pkgpath.Join([]string{modDir, localModuleFile}, c.pathOS)
	if lf, cerr := c.fileSystem.openFile(localFile); cerr == nil {
		data, err := io.ReadAll(lf)
		lf.Close()
		if err != nil {
			return err
		}
		localMF, err := modfile.ParseLocal(data, localFile, mf)
		if err != nil {
			return err
		}
		c.baseModFile = mf
		c.modFile = localMF
	} else if !errors.Is(cerr, fs.ErrNotExist) && runtime.GOOS != "windows" {
		// On Windows we cannot reliably distinguish "does not exist" from
		// "is not a directory", so we treat any open failure there as an
		// absent (optional) file.
		return cerr
	}

	repls, err := modpkgload.NewReplacements(c.modFile)
	if err != nil {
		return err
	}
	if repls != nil {
		// A replacement directory is a module of its own, so its files must
		// be read at its own language version, not ours. Resolve those here,
		// where the replacements are walked anyway: the source location below
		// is built once per package resolved through a replacement, too often
		// to read and unify a module file each time.
		replVersions := make(map[string]string)
		c.replaceDirModFiles = make(map[string]modFileResult)
		for replaced, r := range repls.All() {
			if r.Dir == "" {
				continue
			}
			mf, err := c.replaceDirModFile(r.Dir)
			c.replaceDirModFiles[r.Dir] = modFileResult{mf, err}
			if mf == nil {
				// The registry reports any problem with the file.
				continue
			}
			if got := mf.QualifiedModule(); got != "" && got != replaced {
				return fmt.Errorf("replacement directory %s has module path %q, want %q", r.Dir, got, replaced)
			}
			if mf.Language != nil {
				replVersions[c.absReplaceDir(r.Dir)] = mf.Language.Version
			}
		}
		c.replacements = repls
		c.Registry = modpkgload.NewReplacingRegistry(c.Registry, repls, func(dir string) (module.SourceLoc, error) {
			dir = c.absReplaceDir(dir)
			return module.SourceLoc{
				FS:  c.fileSystem.ioFS(dir, cmp.Or(replVersions[dir], c.languageVersion())),
				Dir: ".",
			}, nil
		}, c.replaceDirModFile)
	}
	return nil
}

// absReplaceDir resolves a replacement directory against the main module root.
func (c *Config) absReplaceDir(dir string) string {
	if pkgpath.IsAbs(dir, c.pathOS) {
		return dir
	}
	return pkgpath.Join([]string{c.ModuleRoot, dir}, c.pathOS)
}

// modFileResult is a parsed module file, or the error parsing it.
type modFileResult struct {
	mf  *modfile.File
	err error
}

// replaceDirModFile returns the module file of the replacement directory
// dir as written, reading it if it is not cached. Errors name the file by
// dir as written, like the registry does.
func (c *Config) replaceDirModFile(dir string) (*modfile.File, error) {
	if rf, ok := c.replaceDirModFiles[dir]; ok {
		return rf.mf, rf.err
	}
	return c.readModFile(c.absReplaceDir(dir), path.Join(dir, "cue.mod/module.cue"))
}

// readModFile parses the module file of the module rooted at the absolute
// directory root, naming it filename in errors.
func (c *Config) readModFile(root, filename string) (*modfile.File, error) {
	data, err := fs.ReadFile(c.fileSystem.ioFS(root, ""), "cue.mod/module.cue")
	if err != nil {
		return nil, err
	}
	return modfile.ParseNonStrict(data, filename)
}

// localModuleHint returns a parenthesized hint to append to the error
// reported when the package with the given import path cannot be found,
// or the empty string if there is no useful hint to give.
//
// A cue.mod/local-module.cue file replaces module.cue's dependencies
// entirely rather than adding to them, so a dependency that it omits
// cannot be resolved even though module.cue declares it. That is easy to
// mistake for a broken cache or registry, so point at the file and at
// "cue mod tidy", which restores the missing entry.
func (c *Config) localModuleHint(importPath string) string {
	if c.baseModFile == nil {
		return ""
	}
	mv, ok := c.baseModFile.ModuleForImportPath(importPath)
	if !ok {
		return ""
	}
	if _, ok := c.modFile.ModuleForImportPath(importPath); ok {
		return ""
	}
	return fmt.Sprintf(" (module %s is declared in cue.mod/%s but missing from cue.mod/%s; try running \"cue mod tidy\")", mv.Path(), moduleFile, localModuleFile)
}

func (c Config) isModRoot(dir string) bool {
	// Note: cue.mod used to be a file. We still allow both to match.
	_, err := c.fileSystem.stat(pkgpath.Join([]string{dir, modDir}, c.pathOS))
	return err == nil
}

// findModRoot returns the module root that's ancestor
// of the given absolute directory path, or "" if none was found.
func (c Config) findModRoot(absDir string) string {
	abs := absDir
	for {
		if c.isModRoot(abs) {
			return abs
		}
		d := pkgpath.Dir(abs, c.pathOS)
		if pkgpath.Base(d, c.pathOS) == modDir {
			// The package was located within a "cue.mod" dir and there was
			// not cue.mod found until now. So there is no root.
			return ""
		}
		if len(d) >= len(abs) {
			return "" // reached top of file system, no cue.mod
		}
		abs = d
	}
}

func (c *Config) newErrInstance(err error) *build.Instance {
	i := c.Context.NewInstance("", nil)
	i.Root = c.ModuleRoot
	i.Module = c.Module
	if c.Module != "" {
		i.ModuleVersion, _ = module.NewVersion(c.Module, "")
	}
	i.ModuleFile = c.modFile
	i.Err = errors.Promote(err, "")
	i.SetTargetLanguageVersion(c.targetVersion)
	if c.FS != nil {
		i.RootLoc = makeFSLoc(c.FS, c.ModuleRoot, c.FromFSPath)
		if c.FromFSPath != nil {
			i.Root = c.FromFSPath(c.ModuleRoot)
		}
	} else if c.ModuleRoot != "" {
		ov, _ := c.fileSystem.(*overlayFileSystem)
		i.RootLoc = makeOSFSLoc(c.ModuleRoot, c.pathOS, ov)
	}
	return i
}

// insideCueMod reports whether absDir is inside a cue.mod directory,
// using pathOS to interpret it. This is equivalent to [modpkgload.InsideCueMod]
// but not reliant on filepath.
// TODO rewrite modpkgload.InsideCueMod like this?
func insideCueMod(absDir string, pathOS pkgpath.OS) bool {
	lastPart := ""
	for {
		base := pkgpath.Base(absDir, pathOS)
		if base == "cue.mod" {
			switch lastPart {
			case "pkg", "usr", "gen":
				return false
			}
			return true
		}
		d := pkgpath.Dir(absDir, pathOS)
		if d == absDir {
			return false
		}
		absDir = d
		lastPart = base
	}
}
