// SPDX-License-Identifier: BSD-3-Clause
// Copyright 2020 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Derived from
// golang.org/x/tools/gopls/internal/test/integration/fake/sandbox.go at
// revision c11269ccb0bf.

package fake

import (
	"fmt"
	"os"
	"path/filepath"

	"cuelang.org/go/internal/robustio"
	"golang.org/x/tools/txtar"
)

// Sandbox holds a collection of temporary resources to use for working with
// files in tests.
type Sandbox struct {
	rootdir string
	Workdir *Workdir
}

// NewSandbox creates a sandbox in rootDir, with the given files in
// its "work" subdirectory, which is the working directory.
func NewSandbox(rootDir string, files map[string][]byte) (*Sandbox, error) {
	dir := filepath.Join(rootDir, "work")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	workdir, err := NewWorkdir(dir, files)
	if err != nil {
		return nil, err
	}
	return &Sandbox{rootdir: rootDir, Workdir: workdir}, nil
}

func UnpackTxt(txt string) map[string][]byte {
	dataMap := make(map[string][]byte)
	archive := txtar.Parse([]byte(txt))
	for _, f := range archive.Files {
		if _, ok := dataMap[f.Name]; ok {
			panic(fmt.Sprintf("found file %q twice", f.Name))
		}
		dataMap[f.Name] = f.Data
	}
	return dataMap
}

// Close removes all state associated with the sandbox.
func (sb *Sandbox) Close() error {
	err := robustio.RemoveAll(sb.rootdir)
	if err != nil {
		return fmt.Errorf("error(s) cleaning sandbox: removing files: %v", err)
	}
	return nil
}
