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

package build

import (
	"slices"
	"strconv"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/token"
)

type LoadFunc func(pos token.Pos, path string) *Instance

type cueError = errors.Error

type buildError struct {
	cueError
	inputs []token.Pos
}

func (e *buildError) InputPositions() []token.Pos {
	return e.inputs
}

func (inst *Instance) complete() errors.Error {
	var (
		c        = inst.ctxt
		imported = map[string][]token.Pos{}
	)

	for _, f := range inst.Files {
		for spec := range f.ImportSpecs() {
			quoted := spec.Path.Value
			path, err := strconv.Unquote(quoted)
			if err != nil {
				inst.Err = errors.Append(inst.Err,
					errors.Newf(
						spec.Path.Pos(),
						"%s: parser returned invalid quoted string: <%s>",
						f.Filename, quoted))
			}
			path = inst.canonicalImportPath(path)
			imported[path] = append(imported[path], spec.Pos())
		}
	}

	paths := make([]string, 0, len(imported))
	for path := range imported {
		paths = append(paths, path)
		if path == "" {
			return &buildError{
				errors.Newf(token.NoPos, "empty import path"),
				imported[path],
			}
		}
	}

	slices.Sort(paths)

	if inst.loadFunc != nil {
		for i, path := range paths {
			imp := c.imports[path]
			if imp == nil {
				pos := imported[path][0]
				imp = inst.loadFunc(pos, path)
				if imp == nil {
					continue
				}
				if imp.Err != nil {
					return errors.Wrapf(imp.Err, pos, "import failed")
				}
				imp.ImportPath = path
				c.imports[path] = imp
			}
			paths[i] = imp.ImportPath

			inst.addImport(imp)
			if imp.Incomplete {
				inst.Incomplete = true
			}
		}
	}

	inst.ImportPaths = paths
	inst.ImportPos = imported

	// The imports are unique and sorted by path, like paths above.
	for _, imp := range inst.Imports {
		inst.Deps = append(inst.Deps, imp.ImportPath)
		if imp.Err != nil {
			inst.DepsErrors = append(inst.DepsErrors, imp.Err)
		}
	}

	return nil
}
