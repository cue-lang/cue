// Copyright 2019 CUE Authors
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
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"cuelang.org/go/internal/cueversion"
)

// Common flags
const (
	flagAll                 flagName = "all"
	flagAllErrors           flagName = "all-errors"
	flagAllMajor            flagName = "all-major"
	flagAllVersions         flagName = "all-versions"
	flagChdir               flagName = "chdir"
	flagCheck               flagName = "check"
	flagDeps                flagName = "deps"
	flagDiff                flagName = "diff"
	flagDryRun              flagName = "dry-run"
	flagEscape              flagName = "escape"
	flagExact               flagName = "exact"
	flagExpression          flagName = "expression"
	flagExt                 flagName = "ext"
	flagExtConfig           flagName = "extconfig"
	flagExtProfile          flagName = "extprofile"
	flagFiles               flagName = "files"
	flagForce               flagName = "force"
	flagFrom                flagName = "from"
	flagGlob                flagName = "name"
	flagGroup               flagName = "group"
	flagIdent               flagName = "ident"
	flagIgnore              flagName = "ignore"
	flagInject              flagName = "inject"
	flagInjectVars          flagName = "inject-vars"
	flagInlineImports       flagName = "inline-imports"
	flagJSON                flagName = "json"
	flagLanguageVersion     flagName = "language-version"
	flagList                flagName = "list"
	flagListen              flagName = "listen"
	flagListenTimeout       flagName = "listen-timeout"
	flagLocalOnly           flagName = "local-only"
	flagMerge               flagName = "merge"
	flagMod                 flagName = "mod"
	flagNoDeps              flagName = "no-deps"
	flagOmitEmpty           flagName = "omitempty"
	flagOut                 flagName = "out"
	flagOutFile             flagName = "outfile"
	flagPackage             flagName = "package"
	flagPath                flagName = "path"
	flagPos                 flagName = "pos"
	flagProtoEnum           flagName = "proto_enum"
	flagProtoPath           flagName = "proto_path"
	flagRecursive           flagName = "recursive"
	flagRefs                flagName = "refs"
	flagRemote              flagName = "remote"
	flagRemoteListenTimeout flagName = "remote-listen-timeout"
	flagSchema              flagName = "schema"
	flagSimplify            flagName = "simplify"
	flagSource              flagName = "source"
	flagTo                  flagName = "to"
	flagTrace               flagName = "trace"
	flagUpdateIdent         flagName = "update-ident"
	flagVerbose             flagName = "verbose"
	flagWithContext         flagName = "with-context"

	// Hidden flags.
	flagCpuProfile flagName = "cpuprofile"
	flagMemProfile flagName = "memprofile"
)

func addOutFlags(cmd *cobra.Command) {
	f := cmd.Flags()

	switch cmd.Name() {
	case "def", "eval", "export":
		f.String(string(flagOut), "",
			`output format (run 'cue help filetypes' for more info)`)
	}
	f.StringP(string(flagOutFile), "o", "",
		`filename or - for stdout with optional file prefix (run 'cue help filetypes' for more info)`)
	f.BoolP(string(flagForce), "f", false, "overwrite existing regular files")
}

func addGlobalFlags(cmd *cobra.Command) {
	f := cmd.PersistentFlags()

	// TODO: --ignore is only used by eval and trim,
	// so it should not be a global flag.
	f.BoolP(string(flagIgnore), "i", false,
		"proceed in the presence of errors")
	f.BoolP(string(flagAllErrors), "E", false, "print all available errors")
	f.VarP(chdirFlag{}, string(flagChdir), "C", "change working directory before running command (must be the first flag)")

	f.String(string(flagCpuProfile), "", "write a CPU profile to the specified file before exiting")
	f.MarkHidden(string(flagCpuProfile))
	f.String(string(flagMemProfile), "", "write an allocation profile to the specified file before exiting")
	f.MarkHidden(string(flagMemProfile))
}

// addCUEOutputFlags adds flags for commands which emit CUE.
func addCUEOutputFlags(cmd *cobra.Command) {
	cmd.Flags().BoolP(string(flagSimplify), "s", false, "simplify output")
}

func addOrphanFlags(cmd *cobra.Command) {
	f := cmd.Flags()

	f.StringP(string(flagPackage), "p", "", "package name for non-CUE files and CUE output")
	f.StringArrayP(string(flagSchema), "d", nil,
		"expression to select schema for evaluating values in non-CUE files")
	f.StringArrayP(string(flagPath), "l", nil, "CUE expression for single path component (see 'cue help flags' for details)")
	f.Bool(string(flagList), false, "concatenate multiple objects into a list")
	f.Bool(string(flagWithContext), false, "import as object with contextual data (see 'cue help flags' for details)")
	f.StringArrayP(string(flagProtoPath), "I", nil, "paths in which to search for imports")
	f.String(string(flagProtoEnum), "int", "mode for rendering enums (int|json)")
	f.Bool(string(flagMerge), true, "merge non-CUE files")
}

// addLanguageVersionFlag adds the flag which selects the language version of
// input outside a module.
func addLanguageVersionFlag(cmd *cobra.Command) {
	cmd.Flags().String(string(flagLanguageVersion), "",
		"fallback language version for input outside a module (for example, v0.17.0)")
}

// languageVersionFlag returns the language version selected with
// --language-version, or "" if the flag is unset or was not added.
// Pass it to the loader, whose
// [cuelang.org/go/cue/build.Instance.TargetLanguageVersion] falls back to it.
func languageVersionFlag(flags *pflag.FlagSet) (string, error) {
	f := flags.Lookup(string(flagLanguageVersion))
	if f == nil {
		return "", nil
	}
	if v := f.Value.String(); v != "" {
		return cueversion.CheckLanguageVersion(v)
	}
	return "", nil
}

func addInjectionFlags(cmd *cobra.Command) {
	f := cmd.Flags()

	f.StringArrayP(string(flagInject), "t", nil,
		"set the value of a tagged field")
	autoInject := cmd.Name() == "cmd"
	f.BoolP(string(flagInjectVars), "T", autoInject,
		"inject system variables in tags")
}

type flagName string

// ensureAdded detects if a flag is being used without it first being
// added to the flagSet. Because flagNames are global, it is quite
// easy to accidentally use a flag in a command without adding it to
// the flagSet.
func (f flagName) ensureAdded(cmd *Command) {
	if cmd.Flags().Lookup(string(f)) == nil {
		panic(fmt.Sprintf("Cmd %q uses flag %q without adding it", cmd.Name(), f))
	}
}

// IsSet reports whether f was provided by the user, which is useful to tell
// `cue` apart from `cue --flag=` when the flag's default value is the zero value.
func (f flagName) IsSet(cmd *Command) bool {
	f.ensureAdded(cmd)
	found := false
	cmd.Flags().Visit(func(pf *pflag.Flag) {
		if pf.Name == string(f) {
			found = true
		}
	})
	return found
}

func (f flagName) Bool(cmd *Command) bool {
	f.ensureAdded(cmd)
	v, _ := cmd.Flags().GetBool(string(f))
	return v
}

func (f flagName) Duration(cmd *Command) time.Duration {
	f.ensureAdded(cmd)
	v, _ := cmd.Flags().GetDuration(string(f))
	return v
}

func (f flagName) String(cmd *Command) string {
	f.ensureAdded(cmd)
	v, _ := cmd.Flags().GetString(string(f))
	return v
}

func (f flagName) StringArray(cmd *Command) []string {
	f.ensureAdded(cmd)
	v, _ := cmd.Flags().GetStringArray(string(f))
	return v
}
