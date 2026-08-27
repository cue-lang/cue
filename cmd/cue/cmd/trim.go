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

package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/internal/diff"
	"cuelang.org/go/tools/trim"
)

// TODO:
// - remove the limitations mentioned in the documentation
// - implement verification post-processing as extra safety

// newTrimCmd creates a trim command
func newTrimCmd(c *Command) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "trim [flags] [inputs]",
		Short: "remove superfluous fields",
		Long: `trim removes fields from structs that can be inferred from constraints

A field, struct, or list is removed if it is implied by a constraint, such
as from an optional field matching a required field, a list type value,
a comprehension or any other implied content. It will modify the files in place,
except for standard input given as "-", which is written to standard output.


Limitations

Removal is on a best effort basis. Some caveats:
- Fields in implied content may refer to fields within the struct in which
  they are included, but are only resolved on a best-effort basis.
- Disjunctions that contain structs in implied content cannot be used to
  remove fields.
- There is currently no verification step: manual verification is required.

Examples:

	$ cat <<EOF > foo.cue
	light: [string]: {
		room:          string
		brightnessOff: *0.0 | >=0 & <=100.0
		brightnessOn:  *100.0 | >=0 & <=100.0
	}

	light: ceiling50: {
		room:          "MasterBedroom"
		brightnessOff: 0.0    // this line
		brightnessOn:  100.0  // and this line will be removed
	}
	EOF

	$ cue trim foo.cue
	$ cat foo.cue
	light: [string]: {
		room:          string
		brightnessOff: *0.0 | >=0 & <=100.0
		brightnessOn:  *100.0 | >=0 & <=100.0
	}

	light: ceiling50: {
		room: "MasterBedroom"
	}

It is guaranteed that the resulting files give the same output as before the
removal.
`,
		RunE: mkRunE(c, runTrim),
	}

	addOutFlags(cmd)
	addCUEOutputFlags(cmd)
	cmd.Flags().Bool(string(flagTrace), false, "trace computation")
	cmd.Flags().BoolP(string(flagDryRun), "n", false, "only run simulation")
	addLanguageVersionFlag(cmd)

	return cmd
}

func runTrim(cmd *Command, args []string) error {
	defCfg, err := defaultConfig()
	if err != nil {
		return err
	}
	defCfg.loadCfg.Stdin = cmd.InOrStdin()
	if defCfg.loadCfg.LanguageVersion, err = languageVersionFlag(cmd.Flags()); err != nil {
		return err
	}
	binst, err := loadFromArgs(cmd, args, defCfg.loadCfg)
	if err != nil {
		return err
	}
	if binst == nil {
		return nil
	}
	instances, err := buildInstances(cmd, binst)
	if err != nil {
		return err
	}
	if !flagIgnore.Bool(cmd) {
		if err := validateInstances(instances); err != nil {
			return err
		}
	}

	dst := flagOutFile.String(cmd)
	if dst != "" && dst != "-" && !flagForce.Bool(cmd) {
		switch _, err := os.Stat(dst); {
		case os.IsNotExist(err):
		default:
			return fmt.Errorf("error writing %q: file already exists", dst)
		}
	}

	cfg := *defCfg.loadCfg
	cfg.Overlay = map[string]load.Source{}

	for i, inst := range binst {
		root := instances[i]
		err := trim.Files(inst.Files, root.Value(), &trim.Config{
			Trace: flagTrace.Bool(cmd),
		})
		if err != nil {
			return err
		}

		for _, f := range inst.Files {
			if f.Filename == "-" {
				// The overlay cannot hold stdin, so reload it from the trimmed file.
				b, err := format.Node(f)
				if err != nil {
					return err
				}
				cfg.Stdin = bytes.NewReader(b)
				continue
			}
			cfg.Overlay[f.Filename] = load.FromFile(f)
		}
	}

	tbinst, err := loadInstances(cmd, args, &cfg)
	if err != nil {
		return err
	}
	tinsts, err := buildInstances(cmd, tbinst)
	if err != nil {
		return err
	}
	if len(tinsts) != len(binst) {
		return errors.New("unexpected number of new instances")
	}
	if !flagIgnore.Bool(cmd) {
		if err := validateInstances(tinsts); err != nil {
			return err
		}
		for i, p := range instances {
			k, script := diff.Final.Diff(p.Value(), tinsts[i].Value())
			if k != diff.Identity {
				diff.Print(os.Stdout, script)
				fmt.Println("Aborting trim, output differs after trimming. This is a bug! Use -i to force trim.")
				fmt.Println("You can file a bug here: https://cuelang.org/issues/new?assignees=&labels=NeedsInvestigation&template=bug_report.md&title=")
				return ErrPrintedError
			}
		}
	}

	if flagDryRun.Bool(cmd) {
		return nil
	}

	// Instances in subdirectories share the files of their parent
	// directories; write each of them in place only once.
	done := map[*ast.File]bool{}
	for _, inst := range binst {
		// load.Instances populates Files in lockstep with BuildFiles, so the
		// two slices are index-parallel: Files[fi] holds the parsed AST for
		// BuildFiles[fi], and BuildFiles[fi].Source holds its raw bytes.
		for fi, f := range inst.Files {
			filename := f.Filename
			if dst == "" && filename != "-" {
				if done[f] {
					continue
				}
				done[f] = true
			}

			opts := []format.Option{}
			if flagSimplify.Bool(cmd) {
				opts = append(opts, format.Simplify())
			}

			b, err := format.Node(f, opts...)
			if err != nil {
				return fmt.Errorf("error formatting file: %v", err)
			}

			// Trimmed stdin goes to stdout unless an output file is given.
			if dst == "-" || (dst == "" && filename == "-") {
				_, err := cmd.OutOrStdout().Write(b)
				if err != nil {
					return err
				}
				continue
			}
			oldData, _ := inst.BuildFiles[fi].Source.([]byte)
			if dst != "" {
				filename = dst
				oldData = nil
			}
			err = writeFileIfChanged(filename, oldData, b, 0666)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// validateInstances returns the errors of the first instance which fails
// to validate.
func validateInstances(insts []*instance) error {
	for _, inst := range insts {
		if err := inst.Value().Validate(); err != nil {
			return err
		}
	}
	return nil
}
