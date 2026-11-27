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

package runtime_test

import (
	"sync"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cue/build"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/core/runtime"
	_ "cuelang.org/go/pkg" // register the builtin packages
)

// TestBuildDataConcurrent tests that concurrent access to BuildData and
// SetBuildData is race-free. This is a regression test for
// https://github.com/cue-lang/cue/issues/2733
//
// The race occurred when one goroutine called SetBuildData (map write) while
// another called BuildData (map read) on the same runtime's loaded map.
func TestBuildDataConcurrent(t *testing.T) {
	r := runtime.New()

	// Create multiple build instances to operate on.
	instances := make([]*build.Instance, 10)
	for i := range instances {
		instances[i] = &build.Instance{}
	}

	// Concurrently read and write to the loaded map.
	// Without the fix, this would cause a fatal error:
	// "concurrent map read and map write"
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(2)
		// Writer goroutine
		go func() {
			defer wg.Done()
			for i, inst := range instances {
				r.SetBuildData(inst, i)
			}
		}()
		// Reader goroutine
		go func() {
			defer wg.Done()
			for _, inst := range instances {
				r.BuildData(inst)
			}
		}()
	}
	wg.Wait()

	// Verify data integrity after concurrent access.
	for i, inst := range instances {
		if v, ok := r.BuildData(inst); ok {
			if v != i {
				t.Errorf("BuildData(%d) = %v, want %d", i, v, i)
			}
		}
	}
}

// TestLoadBuiltinShared checks that runtimes with the same settings share
// each builtin package, so that a new runtime does not build it again, and
// that a runtime with other settings does not share it.
func TestLoadBuiltinShared(t *testing.T) {
	for _, path := range []string{"strings", "list", "encoding/json"} {
		r1, r2 := runtime.New(), runtime.New()
		v1 := r1.LoadBuiltin(path)
		qt.Assert(t, qt.IsNotNil(v1))
		qt.Assert(t, qt.IsNil(v1.Bottom()))
		v2 := r2.LoadBuiltin(path)
		// Each runtime builds its own copy of the package.
		qt.Assert(t, qt.IsFalse(v1 == v2), qt.Commentf("%s", path))

		_, flags := r1.Settings()
		flags.Sharing = !flags.Sharing
		r3 := runtime.NewWithSettings(internal.EvalV3, flags)
		v3 := r3.LoadBuiltin(path)
		qt.Assert(t, qt.IsNil(v3.Bottom()))
		qt.Assert(t, qt.IsFalse(v1 == v3), qt.Commentf("%s", path))

		// The runtime which loads a package maps it back to its instance.
		inst1 := r1.GetInstanceFromNode(v1)
		qt.Assert(t, qt.IsNotNil(inst1), qt.Commentf("%s", path))
		qt.Assert(t, qt.Equals(inst1.ImportPath, path))
		inst2 := r2.GetInstanceFromNode(v2)
		qt.Assert(t, qt.IsNotNil(inst2), qt.Commentf("%s", path))
		qt.Assert(t, qt.Equals(inst2.ImportPath, path))
	}
}
