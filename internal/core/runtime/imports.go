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

package runtime

import (
	"path"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/cuedebug"
)

type PackageFunc func(ctx adt.Runtime) (*adt.Vertex, errors.Error)

func RegisterBuiltin(inst *build.Instance, f PackageFunc) {
	stdBuiltins.registerBuiltin(inst, f)
}

var stdBuiltins = &builtins{
	importPaths: make(map[string]*build.Instance),
	instances:   make(map[*build.Instance]func(*Runtime) (*adt.Vertex, error)),
	shortNames:  make(map[string]*build.Instance),
	built:       make(map[builtinKey]func() (*adt.Vertex, error)),
}

// builtins defines a set of builtin packages (usually the CUE standard library).
type builtins struct {
	importPaths map[string]*build.Instance
	instances   map[*build.Instance]func(*Runtime) (*adt.Vertex, error)
	shortNames  map[string]*build.Instance

	// built holds the packages built so far, which runtimes share.
	builtMu sync.Mutex
	built   map[builtinKey]func() (*adt.Vertex, error)
}

// builtinKey identifies a build of a builtin package. Labels are
// process-wide, so a package depends only on the settings of the runtime
// which builds it.
type builtinKey struct {
	inst    *build.Instance
	version internal.EvaluatorVersion
	flags   cuedebug.Config
}

// build returns the package which key identifies, building it on first use
// in a runtime of its own, so that it keeps no caller's runtime alive.
func (b *builtins) build(key builtinKey) (*adt.Vertex, error) {
	return b.once(key)()
}

func (b *builtins) once(key builtinKey) func() (*adt.Vertex, error) {
	b.builtMu.Lock()
	defer b.builtMu.Unlock()
	f, ok := b.built[key]
	if !ok {
		f = sync.OnceValues(func() (*adt.Vertex, error) {
			return b.instances[key.inst](NewWithSettings(key.version, key.flags))
		})
		b.built[key] = f
	}
	return f
}

func (b *builtins) registerBuiltin(inst *build.Instance, f PackageFunc) {
	b.importPaths[inst.ImportPath] = inst
	b.instances[inst] = func(r *Runtime) (*adt.Vertex, error) {
		return f(r)
	}
	base := path.Base(inst.ImportPath)
	if _, ok := b.shortNames[base]; ok {
		b.shortNames[base] = nil // Don't allow ambiguous base paths.
	} else {
		b.shortNames[base] = inst
	}
}

// BuiltinPackagePath converts a short-form builtin package identifier to its
// full path or "" if this doesn't exist.
func (x *Runtime) BuiltinPackagePath(ident string) string {
	inst := x.BuiltinPackageInstance(ident)
	if inst == nil {
		return ""
	}
	return inst.ImportPath
}

// BuiltinPackageInstance converts a short-form builtin package identifier to its
// build instance or nil if this doesn't exist.
func (x *Runtime) BuiltinPackageInstance(ident string) *build.Instance {
	if x.index.builtins == nil {
		return nil
	}
	return x.index.builtins.shortNames[ident]
}

// index caches the results of converting [build.Instance]
// values to ADT nodes, and also defines the namespace
// of builtin packages.
type index struct {
	builtins *builtins

	// lock is used to guard imports-related maps.
	lock           sync.RWMutex
	imports        map[*adt.Vertex]*build.Instance
	importsByBuild map[*build.Instance]*adt.Vertex
	// buildErrs holds the errors of the builds in importsByBuild which
	// failed. [build.Instance.Err] holds load errors alone, as a build with
	// other options may succeed.
	buildErrs map[*build.Instance]errors.Error

	// self identifies the index on the roots which record it, without being
	// kept alive by them.
	self weak.Pointer[index]

	// recorded lists the roots which record the index.
	recorded *recordedRoots

	// id identifies the index within the process; see [adt.MakeLetLabel].
	id           uint64
	nextUniqueID uint64
	typeCache    sync.Map // map[reflect.Type]evaluated
}

var lastIndexID atomic.Uint64

func (i *index) getNextUniqueID() (id, runtimeID uint64) {
	// TODO: use atomic increment instead.
	i.lock.Lock()
	i.nextUniqueID++
	x := i.nextUniqueID
	i.lock.Unlock()
	return x, i.id
}

func newIndex() *index {
	i := &index{
		imports:        map[*adt.Vertex]*build.Instance{},
		importsByBuild: map[*build.Instance]*adt.Vertex{},
		buildErrs:      map[*build.Instance]errors.Error{},
		recorded:       &recordedRoots{},
		id:             lastIndexID.Add(1),
	}
	i.self = weak.Make(i)
	return i
}

// rootInfo is what a runtime records on a root which it builds.
type rootInfo struct {
	// inst is cleared once the owner is collected.
	inst atomic.Pointer[build.Instance]

	// owner is the index of the runtime which built the root.
	owner weak.Pointer[index]
}

// recordRoot records that v is the root which x built from p. It must be
// called before v is shared.
func (x *index) recordRoot(v *adt.Vertex, p *build.Instance) {
	info := &rootInfo{owner: x.self}
	info.inst.Store(p)
	v.SetRootInfo(info)
	x.recorded.add(x, info)
}

// recordedRoots weakly lists what an index recorded on roots, so that a
// cleanup can clear their build instances once the index is collected, as
// the values of other runtimes can keep roots alive but cannot reach those.
// The cleanup holds the list, so it must not lead to the index, even via a
// root or build instance.
type recordedRoots struct {
	lock  sync.Mutex
	infos []weak.Pointer[rootInfo]
}

// add lists info, which x recorded on a root.
func (r *recordedRoots) add(x *index, info *rootInfo) {
	r.lock.Lock()
	defer r.lock.Unlock()
	if r.infos == nil {
		// Many runtimes record no roots, so register the cleanup lazily.
		runtime.AddCleanup(x, (*recordedRoots).forget, r)
	}
	if len(r.infos) == cap(r.infos) {
		live := slices.DeleteFunc(r.infos, func(p weak.Pointer[rootInfo]) bool {
			return p.Value() == nil
		})
		// A new array with room to double amortizes growth, and shrinks the
		// list once most of its roots are collected.
		r.infos = append(make([]weak.Pointer[rootInfo], 0, 2*len(live)+16), live...)
	}
	r.infos = append(r.infos, weak.Make(info))
}

// forget clears the build instances which the listed roots record.
func (r *recordedRoots) forget() {
	r.lock.Lock()
	defer r.lock.Unlock()
	for _, p := range r.infos {
		if info := p.Value(); info != nil {
			info.inst.Store(nil)
		}
	}
}

func (r *Runtime) AddInst(key *adt.Vertex, p *build.Instance) {
	r.index.lock.Lock()
	defer r.index.lock.Unlock()

	x := r.index
	if key == nil {
		panic("key must not be nil")
	}
	x.imports[key] = p
	x.importsByBuild[p] = key
}

func (r *Runtime) GetInstanceFromNode(key *adt.Vertex) *build.Instance {
	// A per-evaluation instance of an imported package is not registered
	// itself; resolve it to the shared package root that is.
	if t := key.ImportTemplate(); t != nil {
		key = t
	}
	// Roots are shared with the values of other runtimes, for which they are
	// not the root of any instance.
	if info, ok := key.RootInfo().(*rootInfo); ok && info.owner == r.index.self {
		inst := info.inst.Load()
		// Were the index collected before the load, its cleanup could clear
		// the instance first.
		runtime.KeepAlive(r.index)
		return inst
	}
	r.index.lock.RLock()
	defer r.index.lock.RUnlock()

	return r.index.imports[key]
}

// built returns the root and the errors of an earlier build of key, if any.
func (r *Runtime) built(key *build.Instance) (*adt.Vertex, errors.Error) {
	r.index.lock.RLock()
	defer r.index.lock.RUnlock()

	return r.index.importsByBuild[key], r.index.buildErrs[key]
}

// addBuild records v as the root of a shared build of p, with its errors.
func (r *Runtime) addBuild(v *adt.Vertex, p *build.Instance, errs errors.Error) {
	r.index.lock.Lock()
	defer r.index.lock.Unlock()

	r.index.imports[v] = p
	r.index.importsByBuild[p] = v
	if errs != nil {
		r.index.buildErrs[p] = errs
	}
}

// LoadBuiltin loads the builtin package with the given import path.
func (r *Runtime) LoadBuiltin(importPath string) *adt.Vertex {
	x := r.index
	inst := x.builtins.importPaths[importPath]
	if inst == nil {
		return nil
	}
	if v := r.LoadInstance(inst); v != nil {
		return v
	}
	v, err := x.builtins.build(builtinKey{inst, r.version, r.flags})
	if err != nil {
		// TODO why not just cache the error, or even just have the
		// builtin builder return *adt.Bottom?
		return adt.ToVertex(&adt.Bottom{Err: errors.Promote(err, "builtin")})
	}
	// Goroutines racing to get here record the same vertex.
	r.AddInst(v, inst)
	return v
}

func (r *Runtime) LoadInstance(inst *build.Instance) *adt.Vertex {
	r.index.lock.RLock()
	defer r.index.lock.RUnlock()
	return r.index.importsByBuild[inst]
}
