// Copyright 2020 CUE Authors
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

package builtintest

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/export"
	"cuelang.org/go/internal/core/runtime"
	"cuelang.org/go/internal/cuetest"
)

// Run evaluates each archive below testdata, whose only CUE file must be in.cue.
// A test which needs more than that can use internal/cuetxtar, at the cost of
// linking the module loader.
func Run(name string, t *testing.T) {
	test := cuetest.TxtarTest{Root: "testdata", Name: name}
	test.Run(t, func(t *cuetest.Txtar) {
		in := t.Archive.Files[0]
		for i, f := range t.Archive.Files {
			if (i == 0 && f.Name != "in.cue") || (i > 0 && strings.HasSuffix(f.Name, ".cue")) {
				t.Fatalf("unexpected file %s; the first and only CUE file must be in.cue", f.Name)
			}
		}
		r := (*runtime.Runtime)(cuecontext.New())
		v, inst := r.Compile(&runtime.Config{Filename: filepath.Join(t.Dir, in.Name)}, in.Data)
		if inst.Err != nil {
			t.Fatal(errors.Details(inst.Err, &errors.Config{Cwd: t.Dir, ToSlash: true}))
		}

		ctx := adt.NewContext(r, v)
		v.Finalize(ctx)

		var verr errors.Error
		for _, b := range adt.ValidateAll(ctx, v, nil) {
			verr = errors.Append(verr, b.Err)
		}
		if verr != nil {
			fmt.Fprintln(t, "Errors:")
			errors.Print(t, verr, &errors.Config{Cwd: t.Dir, ToSlash: true})
			fmt.Fprintln(t, "")
			fmt.Fprintln(t, "Result:")
		}

		p := *export.All
		p.ShowErrors = true

		files, errs := p.Vertex(r, name, v)
		if errs != nil {
			t.Fatal(errs)
		}

		b, err := format.Node(files)
		if err != nil {
			t.Fatal(err)
		}

		fmt.Fprint(t, string(b))
	})
}
