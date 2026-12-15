// Copyright 2025 CUE Authors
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

package cache

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/inject/embed"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/internal/mod/modpkgload"
	"cuelang.org/go/unstable/lsp/eval"
)

type packageOrModule interface {
	// markFileDirty records that the file is dirty. It is required
	// that the file is relevant (i.e. don't try to tell a package that
	// a file is dirty if that file has nothing to do with that
	// package)
	markFileDirty(file protocol.DocumentURI)
	// encloses reports whether the file is enclosed by the package or
	// module.
	encloses(file protocol.DocumentURI) bool
	// activeFilesAndDirs adds entries for the package or module's
	// active files and directories to the given files or dirs maps
	// respectively.
	//
	// An "active" file is any file that we have loaded. This includes
	// modules loading cue.mod/module.cue files, along with all the cue
	// files loaded by each package that we've loaded.
	//
	// If a directory contains an active file then that directory is an
	// active directory, as are all of its ancestors, up to the module
	// root (inclusive).
	activeFilesAndDirs(files map[protocol.DocumentURI][]packageOrModule, dirs map[protocol.DocumentURI]struct{})
}

// evalGraphMember is anything owning an evaluator in the shared
// evaluator graph: currently packages, and standalone files.
type evalGraphMember interface {
	// evaluator returns the member's evaluator, or nil if it has none.
	evaluator() *eval.Evaluator
	// evalNeighbours yields every member whose evaluator is entangled
	// with this member's evaluator.
	evalNeighbours() iter.Seq[evalGraphMember]
}

// embedding couples an [embed.Embed] embed attribute with the results
// of its expansion.
type embedding struct {
	*embed.Embed
	results []*embeddingResult
}

type embeddingResult struct {
	// fileUri is immutable.
	fileUri protocol.DocumentURI
	// pkg may be nil for example if an embed attribute specifies a
	// file which does not exist. It may later be updated to non-nil.
	pkg *Package
}

// Package models a single CUE package within a CUE module.
type Package struct {
	// immutable fields: all set at construction only

	// module contains this package.
	module *Module
	// importPath for this package. It is always normalized and
	// canonical. It will always have a non-empty major version,
	// except for standard library packages and packages of the old
	// module system or of modules that could not be found.
	importPath ast.ImportPath

	// dirURIs are the "leaf" directories for the package. The package
	// consists of cue files in these directories and (optionally) any
	// ancestor directories only. It can contain more than one
	// directory only if the package is found using the old module
	// system (cue.mod/{gen|pkg|usr}).
	dirURIs []protocol.DocumentURI

	// mutable fields:

	// importedBy contains the graph members - packages and, for
	// standard library packages, standalone files - that directly
	// import this package.
	importedBy []evalGraphMember

	// imports contains the packages that are imported by this package.
	imports []*Package

	// unresolvedImports contains the (canonical, version-stripped)
	// import paths of this package's import specs which could not be
	// resolved to a loaded package - e.g. the imported package does
	// not exist (yet). If a package satisfying such an import later
	// comes into existence, this package must be reloaded.
	unresolvedImports map[ast.ImportPath]struct{}

	// embeddedBy contains the packages that directly embed this package.
	embeddedBy []*Package

	// embeddings contain the expansion of embed attributes extracted
	// from the files within this package.
	embeddings map[token.Pos]*embedding

	// isDirty means that the package needs reloading.
	isDirty bool

	// eval for the files in this package. This is updated
	// whenever the package is (re)loaded.
	eval *eval.Evaluator

	// isCue records whether this package is made of regular ".cue"
	// files. If false, this is a package that could be embedded.
	isCue bool

	// files contains the files that make up this package.
	files map[protocol.DocumentURI]*File
}

// newPackage creates a new [Package] and adds it to the module.
func (m *Module) newPackage(importPath ast.ImportPath, dirs []protocol.DocumentURI) *Package {
	slices.Sort(dirs)
	pkg := &Package{
		module:     m,
		importPath: importPath,
		dirURIs:    dirs,
		isDirty:    true,
	}
	m.packages[importPath] = pkg
	m.workspace.debugLogf("%v Created", pkg)
	return pkg
}

func (pkg *Package) String() string {
	return fmt.Sprintf("Package dirs=%v importPath=%v", pkg.dirURIs, pkg.importPath)
}

// encloses implements [packageOrModule]
func (pkg *Package) encloses(file protocol.DocumentURI) bool {
	return slices.Contains(pkg.dirURIs, file.Dir())
}

// activeFilesAndDirs implements [packageOrModule]
func (pkg *Package) activeFilesAndDirs(files map[protocol.DocumentURI][]packageOrModule, dirs map[protocol.DocumentURI]struct{}) {
	root := pkg.module.rootURI
	for fileUri := range pkg.files {
		files[fileUri] = append(files[fileUri], pkg)
		// the root will already be in dirs - the module will have seen
		// to that:
		for dir := fileUri.Dir(); dir != root; dir = dir.Dir() {
			if _, found := dirs[dir]; found {
				break
			}
			dirs[dir] = struct{}{}
		}
	}
}

// markFileDirty implements [packageOrModule]
func (pkg *Package) markFileDirty(file protocol.DocumentURI) {
	pkg.module.dirtyFiles[file] = struct{}{}
	pkg.markDirty()
}

// markDirty marks the current package as being dirty.
func (pkg *Package) markDirty() {
	pkg.isDirty = true
}

// matchesUnknownEmbedding reports whether the current pkg should
// embed, but does not currently, the given fileUri.
//
// For example, if this pkg has an embed that uses a glob, and some
// time after this pkg is loaded, new file is created which also
// matches the glob, then this method would return true.
func (pkg *Package) matchesUnknownEmbedding(fileUri protocol.DocumentURI) bool {
	filepath, wasCut := strings.CutPrefix(fileUri.Path(), pkg.module.rootURI.Path()+"/")
	if !wasCut {
		return false
	}
	for _, embedding := range pkg.embeddings {
		if embedding.Matches(filepath) {
			for _, embedded := range embedding.results {
				if embedded.fileUri == fileUri {
					return false
				}
			}
			return true
		}
	}
	return false
}

// resetEvalComponent resets the evaluators of the connected component
// containing member: every graph member (package or standalone file)
// reachable from it over the import and embed relationships, followed
// in both directions.
//
// Evaluators write into each other during evaluation: a package's
// evaluator records usages within the evaluators of the packages it
// imports and embeds, and holds pointers into their state (and vice
// versa). Resetting one evaluator therefore invalidates state held
// by, and within, its neighbours, transitively: the entire connected
// component must be reset together. Anything less leaves some
// third-party package holding pointers into a reset evaluator. For
// example, when two packages embed the same file, resetting one
// embedder (and hence the embedded package) must also reset the other
// embedder: otherwise its usage records within the embedded package's
// evaluator are lost, and its own memoized state prevents them from
// ever being re-recorded, so find-references within the embedded file
// silently misses results.
func resetEvalComponent(member evalGraphMember) {
	seen := map[evalGraphMember]struct{}{member: {}}
	worklist := []evalGraphMember{member}
	for len(worklist) > 0 {
		m := worklist[0]
		worklist = worklist[1:]
		if e := m.evaluator(); e != nil {
			e.Reset()
		}
		for n := range m.evalNeighbours() {
			if _, found := seen[n]; !found {
				seen[n] = struct{}{}
				worklist = append(worklist, n)
			}
		}
	}
}

// evaluator implements [evalGraphMember]
func (pkg *Package) evaluator() *eval.Evaluator {
	return pkg.eval
}

// evalNeighbours implements [evalGraphMember]
func (pkg *Package) evalNeighbours() iter.Seq[evalGraphMember] {
	return func(yield func(evalGraphMember) bool) {
		for _, p := range pkg.imports {
			if !yield(p) {
				return
			}
		}
		for _, m := range pkg.importedBy {
			if !yield(m) {
				return
			}
		}
		for _, p := range pkg.embeddedBy {
			if !yield(p) {
				return
			}
		}
		for _, embedding := range pkg.embeddings {
			for _, embedded := range embedding.results {
				if embeddedPkg := embedded.pkg; embeddedPkg != nil {
					if !yield(embeddedPkg) {
						return
					}
				}
			}
		}
	}
}

// delete removes this package from its module. The deletion is
// recorded in the workspace, for [Workspace.reloadPackages] to mark
// the package's importers and embedders dirty.
func (pkg *Package) delete() {
	resetEvalComponent(pkg)

	m := pkg.module
	delete(m.packages, pkg.importPath)

	w := m.workspace
	w.deletedPkgs = append(w.deletedPkgs, pkg)
	for fileUri := range pkg.files {
		sfile := w.standalone.ensureFile(fileUri)
		sfile.markFileDirty(fileUri)
		sfile.reload()
		w.GetFile(fileUri).removeUser(pkg)
	}

	// upstream - packages we import
	for _, importedPkg := range pkg.imports {
		importedPkg.RemoveImportedBy(pkg)
	}

	// upstream - files/pkgs we embed
	for _, embedding := range pkg.embeddings {
		for _, embedded := range embedding.results {
			if embeddedPkg := embedded.pkg; embeddedPkg != nil {
				embeddedPkg.RemoveEmbeddedBy(pkg)
			}
		}
	}

	w.debugLogf("%v Deleted", pkg)
	pkg.files = nil
	pkg.isDirty = false
	w.invalidateActiveFilesAndDirs()
}

// ErrBadPackage is returned by any method that cannot proceed because
// package is in an errored state (e.g. it's been deleted).
var ErrBadPackage = errors.New("bad package")

// update instructs the package to update its state based on the
// provided [modpkgload.Package]. If this modpkg is in error then the
// package is deleted and [ErrBadPackage] is returned.
func (pkg *Package) update(modpkg *modpkgload.Package) error {
	m := pkg.module
	w := m.workspace
	if err := modpkg.Error(); err != nil {
		w.debugLogf("%v Error when reloading: %v", m, err)
		// It could be that the last file within this package was
		// deleted, so attempting to load it will create an error. So
		// the correct thing to do now is just remove any record of
		// the pkg.
		pkg.delete()
		return ErrBadPackage
	}
	w.debugLogf("%v Reloaded", pkg)

	oldFilesSet := pkg.files
	pkg.isDirty = false

	resetEvalComponent(pkg)

	for _, importedPkg := range pkg.imports {
		importedPkg.RemoveImportedBy(pkg)
	}

	for _, embedding := range pkg.embeddings {
		for _, embedded := range embedding.results {
			if embeddedPkg := embedded.pkg; embeddedPkg != nil {
				embeddedPkg.RemoveEmbeddedBy(pkg)
			}
		}
	}

	pkg.imports = pkg.imports[:0]
	pkg.unresolvedImports = nil

	importCanonicalisation := make(map[string]ast.ImportPath)
	importCanonicalisation[modpkg.ImportPath()] = pkg.importPath
	importCanonicalisation[ast.ParseImportPath(modpkg.ImportPath()).Canonical().String()] = pkg.importPath

	for _, importedModpkg := range modpkg.Imports() {
		ip := normalizeImportPath(importedModpkg)
		if importedModpkg.IsStdlibPackage() {
			// Standard library packages live in the workspace's
			// sentinel stdlib module, loaded on demand from embedded
			// definition files, rather than being loaded through
			// modpkgload like the packages below.
			if stdlibPkg := w.ensureStdlibPkg(ip); stdlibPkg != nil {
				stdlibPkg.EnsureImportedBy(pkg)
				pkg.imports = append(pkg.imports, stdlibPkg)
				importCanonicalisation[importedModpkg.ImportPath()] = stdlibPkg.importPath
			}
			continue
		}
		if !importedModpkg.Mod().IsValid() {
			// The import could not be resolved to any module,
			// e.g. the imported package does not exist (yet).
			pkg.markImportUnresolved(ip)
			continue
		}
		modRootURI := moduleRootURI(importedModpkg)
		if importedPkg, found := w.findPackage(modRootURI, ip); found {
			importedPkg.EnsureImportedBy(pkg)
			pkg.imports = append(pkg.imports, importedPkg)
			importCanonicalisation[importedModpkg.ImportPath()] = importedPkg.importPath
			importCanonicalisation[ast.ParseImportPath(importedModpkg.ImportPath()).Canonical().String()] = importedPkg.importPath
		} else {
			// The import names a module we know about, but the
			// package itself is not loaded, e.g. its load errored.
			pkg.markImportUnresolved(ip)
		}
	}
	pkg.imports = slices.Clip(pkg.imports)

	// The imports of a package from a dependency module are resolved
	// with that module's default major versions, so the import paths
	// above may carry a version which the import specs omit.
	for path, resolved := range modpkg.ResolvedImports() {
		if ip, ok := importCanonicalisation[resolved]; ok {
			importCanonicalisation[path] = ip
		}
	}

	modpkgFiles := modpkg.Files()
	evalASTs := make([]*ast.File, 0, len(modpkgFiles))
	filesSet := make(map[protocol.DocumentURI]*File, len(modpkgFiles))
	isCue := true
	var embeddings map[token.Pos]*embedding
	extv := m.extValidator

	for _, modpkgFile := range modpkgFiles {
		fileUri := joinURI(m.rootURI, modpkgFile.FilePath)
		delete(m.dirtyFiles, fileUri)

		syntax, bf, _, _, err := m.ReadCUEFile(fileUri)
		isCue = isCue && bf != nil && bf.Encoding == build.CUE
		// Package membership is decided by a scan which parses only
		// the package clause and imports, so a member file can still
		// lack a usable AST: the full parse may bail out on its body.
		// Such a file stays in the package, with its error published
		// as a diagnostic below, but contributes nothing to the
		// evaluator.
		if syntax != nil {
			evalASTs = append(evalASTs, syntax)
		}

		file := w.ensureFile(fileUri)
		filesSet[fileUri] = file
		var content []byte
		if syntax == nil {
			// Even without an AST, the file's content allows errors
			// to be converted to diagnostics for this file.
			if fh, err := w.overlayFS.ReadFile(fileUri); err == nil {
				content = fh.Content()
			}
		}
		file.setSyntax(syntax, content)

		var errs []error
		if err != nil {
			errs = append(errs, err)
		} else if modpkgFile.SyntaxError != nil {
			errs = append(errs, modpkgFile.SyntaxError)
		}

		if isCue && syntax != nil {
			// embedded files are "upstream" of us, in the same way that
			// imported packages are upstream. modpkgload discovers the
			// import graph for a given package. This includes all
			// (transitively) imported upstream packages, but no
			// downstream packages. We take the same approach for embeds,
			// so here we take a snapshot in time of the file system,
			// expanding embed attributes to file paths. Later on,
			// [Package.linkWithEmbeddedFiles] will be called which will
			// enable us to link these file paths to any packages which
			// have been found and loaded.
			//
			// There is one key difference between imported packages and
			// embedded packages: a glob embed attribute expands to
			// several packages, and so this can change over time as
			// files are added and removed from the file system. This is
			// not possible with imported packages: an import spec always
			// refers to exactly one package.
			embeddedPaths, err := embed.EmbeddedPaths(modpkgFile.FilePath, syntax)
			if err != nil {
				errs = append(errs, err)
			}
			if len(embeddedPaths) > 0 {
				if embeddings == nil {
					embeddings = make(map[token.Pos]*embedding)
				}
				fs := w.overlayFS.IoFS(m.rootURI.FilePath())
				for _, embed := range embeddedPaths {
					embedding := &embedding{Embed: embed}
					embeddings[embed.Attribute.Pos] = embedding
					matches, err := embed.FindAll(fs)
					if err != nil {
						errs = append(errs, err)
						continue
					}
					for _, filePath := range matches {
						embedding.results = append(embedding.results, &embeddingResult{
							fileUri: joinURI(m.rootURI, filePath),
						})
					}
				}
			}
		}

		file.ensureUser(pkg, errs...)
		w.standalone.deleteFile(fileUri)
		file.extValidator = extv
	}
	pkg.isCue = isCue
	pkg.embeddings = embeddings

	filesChanged := len(filesSet) != len(oldFilesSet)
	for fileUri, file := range oldFilesSet {
		if _, found := filesSet[fileUri]; !found {
			file.removeUser(pkg)
			filesChanged = true
		}
	}
	pkg.files = filesSet

	// The package's active files and dirs only depend on its set of files.
	if filesChanged {
		w.invalidateActiveFilesAndDirs()
	}
	if extv != nil {
		extv.MarkDirty()
	}

	config := eval.Config{
		IP:                     pkg.importPath,
		ImportCanonicalisation: importCanonicalisation,
		ForPackage:             pkg.forPackage,
		PkgImporters:           pkg.pkgImporters,
		ForEmbedAttribute:      pkg.forEmbedAttribute,
		PkgEmbedders:           pkg.pkgEmbedders,
		PackageIsEmbedded:      !isCue,
	}

	// eval.New does almost no work - calculation of resolutions is
	// done lazily. So no need to launch go-routines here.
	pkg.eval = eval.New(config, evalASTs...)

	return nil
}

// linkWithEmbeddedFiles works through the pkg's embeddings,
// populating existing expansions of embed attributes with their
// corresponding package, on a best-effort basis.
func (pkg *Package) linkWithEmbeddedFiles() {
	activeFiles, _ := pkg.module.workspace.activeFilesAndDirs()

	for _, embedding := range pkg.embeddings {
		for _, embedded := range embedding.results {
			fileUri := embedded.fileUri
			if embedded.pkg != nil {
				continue
			}

			remotePkgs := activeFiles[fileUri]
			if len(remotePkgs) == 0 {
				continue
			}
			if l := len(remotePkgs); l > 1 {
				panic(fmt.Sprintf("Invariant failure: embedded file %q has %d packages. Must only have 1.", fileUri, l))
			}
			// A file open in the editor whose encoding cannot be
			// decoded into a package is held by a standalone file
			// instead: there is nothing to link it to.
			remotePkg, isPkg := remotePkgs[0].(*Package)
			if !isPkg {
				continue
			}
			embedded.pkg = remotePkg
			remotePkg.EnsureEmbeddedBy(pkg)
		}
	}
}

// forPackage is a callback for the evaluator. See
// [eval.Config.ForPackage]
func (pkg *Package) forPackage(importPath ast.ImportPath) *eval.Evaluator {
	for _, importedPkg := range pkg.imports {
		if importedPkg.importPath == importPath {
			return importedPkg.eval
		}
	}
	return nil
}

// pkgImporters is a callback for the evaluator. See
// [eval.Config.PkgImporters]
func (pkg *Package) pkgImporters() []*eval.Evaluator {
	if len(pkg.importedBy) == 0 {
		return nil
	}
	evals := make([]*eval.Evaluator, 0, len(pkg.importedBy))
	for _, importer := range pkg.importedBy {
		if e := importer.evaluator(); e != nil {
			evals = append(evals, e)
		}
	}
	return evals
}

// forEmbedAttribute is a callback for the evaluator. See
// [eval.Config.ForEmbedAttribute]
func (pkg *Package) forEmbedAttribute(attrPos token.Pos) (*embed.Embed, []*eval.Evaluator) {
	if !pkg.isCue {
		return nil, nil
	}

	// Scenario: we are a normal cue package, and we're trying to
	// resolve an embed attribute into a set of evaluators of those
	// remote embedded packages/files.

	embedding, found := pkg.embeddings[attrPos]
	if !found {
		return nil, nil
	}
	evals := make([]*eval.Evaluator, 0, len(embedding.results))
	for _, embedded := range embedding.results {
		if embeddedPkg := embedded.pkg; embeddedPkg != nil {
			evals = append(evals, embeddedPkg.eval)
		}
	}

	return embedding.Embed, evals
}

// pkgEmbedders is a callback for the evaluator. See
// [eval.Config.PkgEmbedders]
func (pkg *Package) pkgEmbedders() map[*eval.Evaluator][]*embed.Embed {
	if pkg.isCue {
		return nil
	}
	// Scenario: we are an embedded package, and we're trying to find
	// out which cue packages embed us.

	evals := make(map[*eval.Evaluator][]*embed.Embed)
	// For each package which embeds us,
	for _, embedderPkg := range pkg.embeddedBy {
		// look through all their embed attributes.
		for _, embedding := range embedderPkg.embeddings {
			// For each embed attribute, look at every pkg it expanded
			// to:
			for _, embedded := range embedding.results {
				if embedded.pkg != pkg {
					continue
				}
				evals[embedderPkg.eval] = append(evals[embedderPkg.eval], embedding.Embed)
				break
			}
		}
	}

	return evals
}

// markImportUnresolved records that this package has an import spec
// for the given import path which could not be resolved to a loaded
// package. The recorded path is version-stripped, so that a package
// which later satisfies the import can be matched regardless of
// whether the failed resolution knew the major version.
func (pkg *Package) markImportUnresolved(ip ast.ImportPath) {
	ip.Version = ""
	if pkg.unresolvedImports == nil {
		pkg.unresolvedImports = make(map[ast.ImportPath]struct{})
	}
	pkg.unresolvedImports[ip] = struct{}{}
}

// EnsureImportedBy ensures that importer is recorded as a user of
// this package. This method is idempotent.
func (pkg *Package) EnsureImportedBy(importer evalGraphMember) {
	if slices.Contains(pkg.importedBy, importer) {
		return
	}
	pkg.importedBy = append(pkg.importedBy, importer)
}

// RemoveImportedBy ensures that importer is not recorded as a user of
// this package. This method is idempotent.
func (pkg *Package) RemoveImportedBy(importer evalGraphMember) {
	pkg.importedBy = slices.DeleteFunc(pkg.importedBy, func(m evalGraphMember) bool {
		return m == importer
	})
}

// EnsureEmbeddedBy ensures that embedder is recorded as a user of
// this package. This method is idempotent.
func (pkg *Package) EnsureEmbeddedBy(embedder *Package) {
	if slices.Contains(pkg.embeddedBy, embedder) {
		return
	}
	pkg.embeddedBy = append(pkg.embeddedBy, embedder)
}

// RemoveEmbeddedBy ensures that embedder is not recorded as a user of
// this package. This method is idempotent.
func (pkg *Package) RemoveEmbeddedBy(embedder *Package) {
	pkg.embeddedBy = slices.DeleteFunc(pkg.embeddedBy, func(p *Package) bool {
		return p == embedder
	})
}
