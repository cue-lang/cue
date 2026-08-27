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

package cmd

import (
	"context"
	"fmt"
	"slices"

	"github.com/spf13/cobra"

	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/mod/modconfig"
)

// An Extension composes additional behavior into the cue command. It
// exists so that a command distributed separately from this module can
// add subcommands and hook into the shared machinery without this package
// having to know anything about it.
//
// Extensions are values, passed in when the command is assembled: there
// is no registry and no import side effect, so two commands built in one
// process cannot affect each other. Every field is optional, and an
// Extension with none behaves exactly like no extension at all.
//
// New fields may be added over time; existing ones will not change
// meaning.
type Extension struct {
	// Commands lists subcommands to add to the root command.
	Commands []Subcommand

	// Configure runs once the command tree is assembled, for adjustments
	// to commands that already exist, such as adding a flag to one.
	Configure func(*Command)

	// ContextOptions runs before an evaluation context is created and
	// returns options to create it with, in addition to those of the
	// command itself and of earlier extensions. This includes the context
	// which evaluates tool files for the help text of "cue cmd". An error
	// aborts the command.
	ContextOptions func(*Command) ([]cuecontext.Option, error)

	// BeforeLoad runs before a command loads CUE instances in order to
	// evaluate them, once for each such load. An error aborts the command
	// before anything is loaded.
	//
	// It does not run for commands which only read or rewrite the syntax
	// of instances, such as "cue fmt", "cue fix", and "cue mod rename".
	BeforeLoad func(*Command) error

	// BeforePublish runs while publishing a module, before it is
	// uploaded. It receives the module root directory. An error aborts
	// the publish.
	BeforePublish func(context.Context, *Command, string) error

	// HandleError runs when a command returns an error. Returning
	// handled true claims the error and supplies the process exit code;
	// an unclaimed error follows the standard path.
	//
	// It is part of how [MainWithExtensions] reports errors, so it does
	// not run for a caller of [NewWithExtensions] and [Command.Run],
	// which receives the error itself.
	HandleError func(error) (exitCode int, handled bool)

	// ErrorSuggestions runs after an error has been printed and returns
	// further lines to print. Empty strings are skipped.
	//
	// Like HandleError, it only runs in [MainWithExtensions].
	ErrorSuggestions func(error) []string
}

// A Subcommand describes a command which an [Extension] adds to the cue
// command. It gives such a command the same footing as a built-in one
// without exposing the library the commands are implemented with.
type Subcommand struct {
	// Use is the one-line usage: the name of the command followed by a
	// summary of its arguments.
	Use string

	// Short and Long are the short and long help texts.
	Short, Long string

	// Run implements the command. It runs after the standard
	// initialization of every command: experiment setup, profiling,
	// statistics, and creation of the evaluation context.
	//
	// A Subcommand without Run only groups its Subcommands.
	Run func(cmd *Command, args []string) error

	// NoArgs makes the command reject positional arguments.
	NoArgs bool

	// Flags lists the flags of the command.
	Flags []Flag

	// Subcommands lists the commands nested under this one.
	Subcommands []Subcommand
}

// A Flag describes a command-line flag of a [Subcommand].
type Flag struct {
	// Name is the long name of the flag, without the leading dashes.
	Name string

	// Shorthand is an optional one-letter abbreviation.
	Shorthand string

	// Default is the value of the flag when it is not set. Its type,
	// which must be string or bool, is the type of the flag.
	Default any

	// Usage is the help text of the flag.
	Usage string
}

// newSubcommand returns the command described by s. It panics for a flag of
// an unsupported type, which is a programming error in the extension.
func newSubcommand(c *Command, s Subcommand) *cobra.Command {
	cmd := &cobra.Command{
		Use:   s.Use,
		Short: s.Short,
		Long:  s.Long,
	}
	if s.NoArgs {
		cmd.Args = cobra.ExactArgs(0)
	}
	for _, f := range s.Flags {
		switch def := f.Default.(type) {
		case string:
			cmd.Flags().StringP(f.Name, f.Shorthand, def, f.Usage)
		case bool:
			cmd.Flags().BoolP(f.Name, f.Shorthand, def, f.Usage)
		default:
			panic(fmt.Sprintf("flag --%s of command %q: unsupported type %T", f.Name, s.Use, f.Default))
		}
	}
	if s.Run != nil {
		cmd.RunE = mkRunE(c, s.Run)
	} else {
		commandGroup(cmd)
	}
	for _, sub := range s.Subcommands {
		cmd.AddCommand(newSubcommand(c, sub))
	}
	return cmd
}

// InvocationArgs returns a copy of the arguments supplied when the command
// was constructed, with any leading working-directory flag removed. The
// directory change has already taken effect. An extension can pass these
// arguments to a replacement command in the current directory without
// applying the directory change twice.
//
// Subsequent calls to the embedded Cobra command's SetArgs do not change
// this record of the original invocation.
func (c *Command) InvocationArgs() []string {
	return slices.Clone(c.invocationArgs)
}

// ModuleRoot returns the root of the module enclosing the directory which
// the command was constructed in.
func (c *Command) ModuleRoot() (string, error) {
	if c.workingDirErr != nil {
		return "", c.workingDirErr
	}
	return findModuleRootFrom(c.workingDir)
}

// Registry returns the registry the command is configured to use.
func Registry() (modconfig.CachedRegistry, error) {
	return getRegistry()
}
