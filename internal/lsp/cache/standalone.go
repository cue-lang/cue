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
	"strconv"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/parser"
	"cuelang.org/go/internal/golangorgx/gopls/protocol"
	"cuelang.org/go/unstable/lsp/eval"
)

// Standalone models cue files which cannot be placed within a
// [Package] within a [Module]. This could be because:
//
//   - The cue file has no valid package declaration;
//   - No cue.mod/module.cue file could be found in any of the cue
//     file's ancestor directories;
//   - The cue.mod/module.cue file is invalid.
//
// It should be impossible for a file to simultaneously exist within a
// Package and within Standalone.
type Standalone struct {
	workspace *Workspace
	files     map[protocol.DocumentURI]*standaloneFile
}

func NewStandalone(workspace *Workspace) *Standalone {
	return &Standalone{
		workspace: workspace,
		files:     make(map[protocol.DocumentURI]*standaloneFile),
	}
}

// ensureFile ensures that a standalone file exists for uri.
func (s *Standalone) ensureFile(uri protocol.DocumentURI) *standaloneFile {
	sfile, found := s.files[uri]
	if found {
		return sfile
	}

	sfile = &standaloneFile{
		standalone: s,
		uri:        uri,
		file:       s.workspace.ensureFile(uri),
		isDirty:    true,
	}
	sfile.file.ensureUser(sfile)
	s.files[uri] = sfile
	s.workspace.invalidateActiveFilesAndDirs()
	s.workspace.debugLogf("%v Created", sfile)
	return sfile
}

func (s *Standalone) activeFilesAndDirs(files map[protocol.DocumentURI][]packageOrModule, dirs map[protocol.DocumentURI]struct{}) {
	for _, file := range s.files {
		file.activeFilesAndDirs(files, dirs)
	}
}

// reloadFiles reloads all standalone files that are dirty. If any such
// file cannot be reloaded, it is deleted.
//
// This method does not attempt to detect if any file has a valid
// package declaration, or exists within a valid module. It attempts
// to reload the existing standalone files only.
func (s *Standalone) reloadFiles() {
	for _, file := range s.files {
		_ = file.reload()
	}
}

// deleteFile ensures that a standalone file does not exist for uri.
func (s *Standalone) deleteFile(uri protocol.DocumentURI) {
	file, found := s.files[uri]
	if found {
		file.delete()
	}
}

// subtractModulesAndPackages attempts to transition standalone files
// to packages and modules. If a file has a package name, and if an
// existing valid module can be found, and a suitable package within
// that module exists or can be created, then that package is marked
// dirty and the file is removed from standalone. If any of those
// requirements are not met, then the file remains as a standalone
// file.
func (s *Standalone) subtractModulesAndPackages() error {
	for fileUri, sfile := range s.files {
		if sfile.file.syntax == nil {
			// The file's content cannot currently be parsed at all.
			continue
		}
		if pkgName := sfile.file.syntax.PackageName(); pkgName == "" {
			continue
		}

		m, err := s.workspace.FindModuleForFile(fileUri)
		if err != nil && err != errModuleNotFound {
			return err
		} else if m != nil {
			ip, dirUris, err := m.FindImportPathForFile(fileUri)
			if err != nil || ip == nil || len(dirUris) == 0 {
				continue
			}
			sfile.delete()
			m.EnsurePackage(*ip, dirUris).markFileDirty(fileUri)
		}
	}
	return nil
}

type standaloneFile struct {
	standalone *Standalone

	// uri is the URI for the file. Immutable.
	uri protocol.DocumentURI

	// isDirty means the standalone file should be reloaded.
	isDirty bool

	// definitions for this standalone file only. This is updated
	// whenever the file is reloaded.
	definitions *eval.Evaluator

	// imports contains the standard library packages imported by this
	// file; standalone files resolve no other imports. It is rebuilt
	// on every reload.
	imports []*Package

	file *File
}

func (f *standaloneFile) String() string {
	return fmt.Sprintf("StandaloneFile %v", f.uri)
}

var _ packageOrModule = (*standaloneFile)(nil)

// markFileDirty implements [packageOrModule]
func (f *standaloneFile) markFileDirty(file protocol.DocumentURI) {
	if file != f.uri {
		panic(fmt.Sprintf("%v being told about file %v", f, file))
	}
	f.isDirty = true
}

// encloses implements [packageOrModule]
func (f *standaloneFile) encloses(file protocol.DocumentURI) bool {
	return f.uri == file
}

// activeFilesAndDirs implements [packageOrModule]
func (f *standaloneFile) activeFilesAndDirs(files map[protocol.DocumentURI][]packageOrModule, dirs map[protocol.DocumentURI]struct{}) {
	files[f.uri] = append(files[f.uri], f)
	dirs[f.uri.Dir()] = struct{}{}
}

var standaloneParserConfig = parser.NewConfig(parser.ParseComments)

// evaluator implements [evalGraphMember]
func (f *standaloneFile) evaluator() *eval.Evaluator {
	return f.definitions
}

// evalNeighbours implements [evalGraphMember]
func (f *standaloneFile) evalNeighbours() iter.Seq[evalGraphMember] {
	return func(yield func(evalGraphMember) bool) {
		for _, pkg := range f.imports {
			if !yield(pkg) {
				return
			}
		}
	}
}

// forPackage is a callback for the evaluator. See
// [eval.Config.ForPackage]
func (f *standaloneFile) forPackage(importPath ast.ImportPath) *eval.Evaluator {
	for _, importedPkg := range f.imports {
		if importedPkg.importPath == importPath {
			return importedPkg.eval
		}
	}
	return nil
}

// resetImports resets the connected component containing the file,
// and severs the file's import edges. It is called when the file's
// evaluator is about to be discarded: the usage records it left in
// the evaluators of the packages it imports die with it.
func (f *standaloneFile) resetImports() {
	if len(f.imports) == 0 {
		return
	}
	resetEvalComponent(f)
	for _, pkg := range f.imports {
		pkg.RemoveImportedBy(f)
	}
	f.imports = nil
}

// delete removes the standalone file from the workspace.
func (f *standaloneFile) delete() {
	delete(f.standalone.files, f.uri)
	f.file.removeUser(f)
	w := f.standalone.workspace
	f.resetImports()
	w.invalidateActiveFilesAndDirs()
	w.debugLogf("%v Deleted", f)
}

// reload reloads the file, reparses it and updates its state,
// updating the syntax and definitions fields.
//
// If the file cannot be read at all then the file is deleted and
// [ErrBadFile] is returned.
//
// This method does not attempt to detect if the file has a valid
// package declaration, or exists within a valid module. It attempts
// to reload the existing standalone file only.
func (f *standaloneFile) reload() error {
	if !f.isDirty {
		return nil
	}
	f.isDirty = false

	w := f.standalone.workspace
	// The file's current evaluator is discarded on every path below.
	f.resetImports()
	fh, err := w.overlayFS.ReadFile(f.uri)
	if err != nil {
		w.debugLogf("%v Error when reloading: %v", f, err)
		f.delete()
		return ErrBadFile
	}

	syntax, _, err := fh.ReadCUE(standaloneParserConfig)
	file := f.file
	file.setSyntax(syntax, fh.Content())
	if err == nil {
		file.ensureUser(f)
	} else {
		file.ensureUser(f, err)
	}

	if syntax == nil {
		// The file's content cannot be parsed at all. Keep the
		// standalone file, with its error, so that the error is
		// published as a diagnostic and any previously published
		// diagnostics are updated; but there is no evaluator for it.
		f.definitions = nil
		w.debugLogf("%v Error when reloading: %v", f, err)
		return ErrBadFile
	}
	if extm := w.extValidatorMgr; extm != nil {
		extv := extm.EnsureValidator(f.uri, w.extValidatorOnDirtyChanged)
		file.extValidator = extv
		if extv != nil {
			extv.MarkDirty()
		}
	}

	// Standard library packages are the only imports a standalone
	// file can resolve. The import edges are built eagerly: searching
	// for the usages of a standard library package's member must
	// reach every importer, including those whose evaluators have not
	// yet run.
	for spec := range syntax.ImportSpecs() {
		str, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		pkg := w.ensureStdlibPkg(ast.ParseImportPath(str).Canonical())
		if pkg == nil || slices.Contains(f.imports, pkg) {
			continue
		}
		f.imports = append(f.imports, pkg)
		pkg.EnsureImportedBy(f)
	}

	f.definitions = eval.New(eval.Config{ForPackage: f.forPackage}, syntax)
	w.debugLogf("%v Reloaded", f)
	return nil
}

var ErrBadFile = errors.New("bad file")
