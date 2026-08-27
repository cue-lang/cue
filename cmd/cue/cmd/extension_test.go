// Copyright 2026 The CUE Authors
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

package cmd_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-quicktest/qt"

	"cuelang.org/go/cmd/cue/cmd"
	"cuelang.org/go/cue/build"
	"cuelang.org/go/cue/cuecontext"
	cueerrors "cuelang.org/go/cue/errors"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/runtime"
)

// TestCommandExtension checks the extension mechanism on its own terms,
// with an extension that has nothing to do with any particular feature.
func TestCommandExtension(t *testing.T) {
	var configured bool
	var beforeLoad int
	run := func(c *cmd.Command, args []string) error {
		name, err := c.Flags().GetString("name")
		qt.Assert(t, qt.IsNil(err))
		loud, err := c.Flags().GetBool("loud")
		qt.Assert(t, qt.IsNil(err))
		if loud {
			name = strings.ToUpper(name)
		}
		_, err = io.WriteString(c.OutOrStdout(), "toy ran for "+name+"\n")
		return err
	}
	ext := cmd.Extension{
		Commands: []cmd.Subcommand{{
			Use:   "toy <cmd>",
			Short: "group of toy commands",
			Subcommands: []cmd.Subcommand{{
				Use:    "run",
				Run:    run,
				NoArgs: true,
				Flags: []cmd.Flag{
					{Name: "name", Shorthand: "n", Default: "nobody", Usage: "who to run for"},
					{Name: "loud", Default: false, Usage: "shout"},
				},
			}},
		}},
		Configure:  func(*cmd.Command) { configured = true },
		BeforeLoad: func(*cmd.Command) error { beforeLoad++; return nil },
	}
	runToy := func(args ...string) (stdout, stderr string, err error) {
		c, err := cmd.NewWithExtensions(args, ext)
		qt.Assert(t, qt.IsNil(err))
		var outBuf, errBuf bytes.Buffer
		c.SetOut(&outBuf)
		c.SetErr(&errBuf)
		err = c.Run(context.Background())
		return outBuf.String(), errBuf.String(), err
	}

	stdout, _, err := runToy("toy", "run")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.IsTrue(configured))
	qt.Assert(t, qt.Equals(stdout, "toy ran for nobody\n"))
	qt.Assert(t, qt.Equals(beforeLoad, 0)) // the toy command loads nothing

	stdout, _, err = runToy("toy", "run", "-n", "gopher", "--loud")
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(stdout, "toy ran for GOPHER\n"))

	// NoArgs rejects positional arguments.
	_, _, err = runToy("toy", "run", "extra")
	qt.Assert(t, qt.ErrorMatches(err, `.*accepts 0 arg.*`))

	// A Subcommand without Run behaves like the built-in command groups.
	_, stderr, err := runToy("toy", "walk")
	qt.Assert(t, qt.ErrorIs(err, cmd.ErrPrintedError))
	qt.Assert(t, qt.StringContains(stderr, `toy must be run as one of its subcommands: unknown subcommand "walk"`))
}

// TestNoExtensions checks that the extension-aware entry points behave
// exactly like the originals when given none.
func TestNoExtensions(t *testing.T) {
	c, err := cmd.NewWithExtensions([]string{"help", "export"})
	qt.Assert(t, qt.IsNil(err))
	c.SetOut(io.Discard)
	c.SetErr(io.Discard)
	qt.Assert(t, qt.IsNil(c.Run(context.Background())))
}

// writeFiles writes the given files, a map from slash-separated relative
// filename to content, below a new temporary directory, and makes that
// directory the current one.
func writeFiles(t *testing.T, files map[string]string) string {
	dir := t.TempDir()
	// Getwd may resolve symlinks in the temporary directory path.
	dir, err := filepath.EvalSymlinks(dir)
	qt.Assert(t, qt.IsNil(err))
	for name, data := range files {
		name = filepath.Join(dir, filepath.FromSlash(name))
		qt.Assert(t, qt.IsNil(os.MkdirAll(filepath.Dir(name), 0o777)))
		qt.Assert(t, qt.IsNil(os.WriteFile(name, []byte(data), 0o666)))
	}
	t.Chdir(dir)
	return dir
}

var extensionModule = map[string]string{
	"cue.mod/module.cue": `module: "mod.test/ext@v0"
language: version: "v0.9.0"
source: kind: "self"
`,
	"x.cue": `package x

a: 1
`,
	"x_tool.cue": `package x

import "tool/cli"

command: hello: say: cli.Print & {text: "hello"}
`,
	"sub/y.cue": `package y

b: 2
`,
	"go.mod": `module mod.test/ext

go 1.24
`,
	"gopkg/gopkg.go": `package gopkg

type T struct{ A int }
`,
}

// TestExtensionBeforeLoad checks that every command which loads CUE
// instances to evaluate them runs the BeforeLoad hooks first, and that a
// failing hook stops the command before it does anything else.
func TestExtensionBeforeLoad(t *testing.T) {
	tests := [][]string{
		{"eval"},
		{"export"},
		{"def"},
		{"vet"},
		{"trim"},
		{"cmd", "hello"},
		{"cmd", "--help"},
		{"help", "cmd", "hello"},
		{"add", "x.cue"},
		{"exp", "gengotypes"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			root := writeFiles(t, extensionModule)
			before := listFiles(t, root)

			refused := errors.New("load refused by the test extension")
			var calls int
			c, err := cmd.NewWithExtensions(args, cmd.Extension{
				BeforeLoad: func(*cmd.Command) error { calls++; return refused },
			})
			qt.Assert(t, qt.IsNil(err))
			var stdout, stderr bytes.Buffer
			c.SetOut(&stdout)
			c.SetErr(&stderr)
			c.SetInput(strings.NewReader("c: 3\n"))
			err = c.Run(context.Background())

			qt.Assert(t, qt.Equals(calls, 1))
			// The command fails with the hook's error, also when asked
			// for a help text, so that the caller decides how to report it.
			qt.Assert(t, qt.ErrorIs(err, refused))
			qt.Assert(t, qt.Equals(stderr.String(), ""))
			// No command and no workflow command is listed or run.
			qt.Assert(t, qt.Not(qt.StringContains(stdout.String()+stderr.String(), "hello")))
			// Nothing is generated or rewritten.
			qt.Assert(t, qt.DeepEquals(listFiles(t, root), before))
		})
	}
}

// listFiles returns the content of all files below dir by relative filename.
func listFiles(t *testing.T, dir string) map[string]string {
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files[filepath.ToSlash(rel)] = string(data)
		return err
	})
	qt.Assert(t, qt.IsNil(err))
	return files
}

// TestExtensionBeforeLoadSyntaxOnly checks that the BeforeLoad hooks do not
// run for commands which load instances without evaluating them.
func TestExtensionBeforeLoadSyntaxOnly(t *testing.T) {
	tests := [][]string{
		{"fmt"},
		{"fix", "."},
		{"exp", "ast", "print"},
		{"exp", "ast", "join"},
		{"get", "go", "./gopkg"},
		{"mod", "rename", "mod.test/other"},
		{"refactor", "imports", "mod.test/a", "mod.test/b"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, "_"), func(t *testing.T) {
			writeFiles(t, extensionModule)
			var calls int
			c, err := cmd.NewWithExtensions(args, cmd.Extension{
				BeforeLoad: func(*cmd.Command) error {
					calls++
					return errors.New("load refused by the test extension")
				},
			})
			qt.Assert(t, qt.IsNil(err))
			c.SetOut(io.Discard)
			c.SetErr(io.Discard)
			// Whether the command succeeds is not at stake here.
			_ = c.Run(context.Background())
			qt.Assert(t, qt.Equals(calls, 0))
		})
	}
}

// TestExtensionBeforeLoadCalled checks that the hooks run when a command
// loads instances, and that they may let it proceed.
func TestExtensionBeforeLoadCalled(t *testing.T) {
	writeFiles(t, extensionModule)
	var calls int
	c, err := cmd.NewWithExtensions([]string{"export", "-e", "a"}, cmd.Extension{
		BeforeLoad: func(*cmd.Command) error { calls++; return nil },
	})
	qt.Assert(t, qt.IsNil(err))
	var stdout bytes.Buffer
	c.SetOut(&stdout)
	qt.Assert(t, qt.IsNil(c.Run(context.Background())))
	qt.Assert(t, qt.Equals(stdout.String(), "1\n"))
	qt.Assert(t, qt.Equals(calls, 1))
}

// toyInjection injects a constant for each @toy() attribute.
type toyInjection struct{ value adt.Expr }

func (toyInjection) Kind() string { return "toy" }

func (i toyInjection) InjectorForInstance(*build.Instance, *runtime.Runtime) (runtime.Injector, cueerrors.Error) {
	return i, nil
}

func (i toyInjection) InjectedValue(*runtime.ExternAttr, *adt.Vertex) (adt.Expr, cueerrors.Error) {
	return i.value, nil
}

// TestExtensionContextOptions checks that the options of every extension
// reach each evaluation context a command creates, including the one for
// the help text of workflow commands, and that an error aborts the command.
func TestExtensionContextOptions(t *testing.T) {
	files := map[string]string{
		"cue.mod/module.cue": extensionModule["cue.mod/module.cue"],
		"x.cue": `@extern(toy)

package x

a: _ @toy()
`,
		"x_tool.cue": `@extern(toy)

package x

import "tool/cli"

greeting: _ @toy()

command: hello: {
	$short: "say \(greeting)"
	say: cli.Print & {text: greeting}
}
`,
	}
	tests := []struct {
		args []string
		want string // in the standard output
	}{
		{[]string{"export", "-e", "a"}, `"injected"`},
		{[]string{"cmd", "hello"}, "injected\n"},
		{[]string{"help", "cmd", "hello"}, "say injected"},
		{[]string{"cmd", "--help"}, "say injected"},
	}
	for _, test := range tests {
		t.Run(strings.Join(test.args, "_"), func(t *testing.T) {
			writeFiles(t, files)
			var calls [2]int
			options := func(i int, value adt.Expr) func(*cmd.Command) ([]cuecontext.Option, error) {
				return func(*cmd.Command) ([]cuecontext.Option, error) {
					calls[i]++
					return []cuecontext.Option{cuecontext.WithInjection(toyInjection{value})}, nil
				}
			}
			// The value is only a concrete string with both extensions.
			c, err := cmd.NewWithExtensions(test.args,
				cmd.Extension{ContextOptions: options(0, &adt.BasicType{K: adt.StringKind})},
				cmd.Extension{ContextOptions: options(1, &adt.String{Str: "injected"})},
			)
			qt.Assert(t, qt.IsNil(err))
			var stdout bytes.Buffer
			c.SetOut(&stdout)
			c.SetErr(io.Discard)
			qt.Assert(t, qt.IsNil(c.Run(context.Background())))
			qt.Assert(t, qt.StringContains(stdout.String(), test.want))
			qt.Assert(t, qt.Equals(calls, [2]int{1, 1}))

			refused := errors.New("context refused by the test extension")
			c, err = cmd.NewWithExtensions(test.args, cmd.Extension{
				ContextOptions: func(*cmd.Command) ([]cuecontext.Option, error) { return nil, refused },
			})
			qt.Assert(t, qt.IsNil(err))
			var stderr bytes.Buffer
			c.SetOut(io.Discard)
			c.SetErr(&stderr)
			err = c.Run(context.Background())
			if !errors.Is(err, refused) {
				qt.Assert(t, qt.ErrorIs(err, cmd.ErrPrintedError))
				qt.Assert(t, qt.StringContains(stderr.String(), refused.Error()))
			}
		})
	}
}

// TestExtensionBeforePublish checks that the hooks run when publishing a
// module, with its root directory, and that an error aborts the publish.
func TestExtensionBeforePublish(t *testing.T) {
	root := writeFiles(t, extensionModule)
	t.Chdir(filepath.Join(root, "sub"))
	// Nothing may reach the registry: the hook refuses the publish.
	t.Setenv("CUE_REGISTRY", "registry.invalid")
	t.Setenv("CUE_CACHE_DIR", t.TempDir())

	refused := errors.New("publish refused by the test extension")
	var gotRoot string
	c, err := cmd.NewWithExtensions([]string{"mod", "publish", "v0.0.1"}, cmd.Extension{
		BeforePublish: func(_ context.Context, _ *cmd.Command, modRoot string) error {
			gotRoot = modRoot
			return refused
		},
	})
	qt.Assert(t, qt.IsNil(err))
	c.SetOut(io.Discard)
	c.SetErr(io.Discard)
	qt.Assert(t, qt.ErrorIs(c.Run(context.Background()), refused))
	qt.Assert(t, qt.Equals(gotRoot, root))
}

// TestCommandModuleRoot checks that ModuleRoot is that of the directory
// each command was constructed in, however many commands there are.
func TestCommandModuleRoot(t *testing.T) {
	root1 := writeFiles(t, extensionModule)
	t.Chdir(filepath.Join(root1, "sub"))
	c1, err := cmd.New(nil)
	qt.Assert(t, qt.IsNil(err))
	got, err := c1.ModuleRoot()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got, root1))

	// The directory is that at construction, also when first asked later.
	c1b, err := cmd.New(nil)
	qt.Assert(t, qt.IsNil(err))

	root2 := writeFiles(t, extensionModule)
	c2, err := cmd.New(nil)
	qt.Assert(t, qt.IsNil(err))
	got, err = c1b.ModuleRoot()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got, root1))
	got, err = c2.ModuleRoot()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got, root2))

	// The second command does not affect the first.
	got, err = c1.ModuleRoot()
	qt.Assert(t, qt.IsNil(err))
	qt.Assert(t, qt.Equals(got, root1))

	writeFiles(t, nil)
	c3, err := cmd.New(nil)
	qt.Assert(t, qt.IsNil(err))
	_, err = c3.ModuleRoot()
	qt.Assert(t, qt.ErrorMatches(err, "module root not found"))
}

func TestExtensionInvocationArgs(t *testing.T) {
	for _, prefix := range [][]string{
		nil,
		{"-C", "sub"},
		{"-C=sub"},
		{"--chdir", "sub"},
		{"--chdir=sub"},
	} {
		t.Run(strings.Join(prefix, " "), func(t *testing.T) {
			dir := t.TempDir()
			qt.Assert(t, qt.IsNil(os.Mkdir(filepath.Join(dir, "sub"), 0o755)))
			t.Chdir(dir)
			want := []string{"inspect", "--", "-C", "argument"}
			args := slices.Concat(prefix, want)
			original := slices.Clone(args)
			var invocation *cmd.Command
			var ran bool
			c, err := cmd.NewWithExtensions(args, cmd.Extension{
				Commands: []cmd.Subcommand{{
					Use: "inspect",
					Run: func(_ *cmd.Command, args []string) error {
						ran = true
						qt.Check(t, qt.DeepEquals(args, []string{"-C", "argument"}))
						return nil
					},
				}},
				Configure: func(c *cmd.Command) {
					invocation = c
					qt.Check(t, qt.DeepEquals(invocation.InvocationArgs(), want))
				},
			})
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.DeepEquals(args, original))
			wd, err := os.Getwd()
			qt.Assert(t, qt.IsNil(err))
			if len(prefix) != 0 {
				dir = filepath.Join(dir, "sub")
			}
			// Getwd may resolve symlinks in the temporary directory path.
			// Check the actual directory, not the spelling of its name.
			wdInfo, err := os.Stat(wd)
			qt.Assert(t, qt.IsNil(err))
			dirInfo, err := os.Stat(dir)
			qt.Assert(t, qt.IsNil(err))
			qt.Check(t, qt.IsTrue(os.SameFile(wdInfo, dirInfo)))

			// Both the caller's input and the returned slice belong to their
			// callers. Neither may mutate the command or another observation.
			args[len(prefix)] = "corrupted"
			invocation.InvocationArgs()[0] = "also-corrupted"
			qt.Check(t, qt.DeepEquals(invocation.InvocationArgs(), want))
			qt.Assert(t, qt.IsNil(c.Run(t.Context())))
			qt.Check(t, qt.IsTrue(ran))
			qt.Check(t, qt.DeepEquals(invocation.InvocationArgs(), want))
		})
	}
}
