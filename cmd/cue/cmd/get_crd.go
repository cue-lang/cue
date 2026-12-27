// Copyright 2025 The CUE Authors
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
	"cmp"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/ast/astutil"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/encoding/jsonschema"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/encoding"
)

func newCRDCmd(c *Command) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "crd <files>",
		Short: "convert Kubernetes CRDs to packages in the current module",
		Long: `crd converts Kubernetes Custom Resource Definitions (CRDs)
to CUE packages.

It reads all the argument files and creates a version package
in the current directory for each CRD found that matches the group
specified by the --group flag, as determined by the spec.group field.

If the --group flag is not provided, then all the CRDs found must have the same group.

Each package contains a definition named after the spec.names.kind field in
each extracted CRD.

Example:

	cue get crd --group example.com ./crds/*.yaml
	curl https://raw.githubusercontent.com/example/crd.yaml | cue get crd yaml: -
`,
		RunE: mkRunE(c, runCRD),
	}

	cmd.Flags().StringP(string(flagGroup), "g", "", "CRD group to filter by")
	addLanguageVersionFlag(cmd)
	return cmd
}

func runCRD(cmd *Command, args []string) error {
	group := flagGroup.String(cmd)
	if len(args) == 0 {
		return fmt.Errorf("must specify at least one file")
	}
	// TODO could potentially support URLs as arguments, as
	// it's common to use URLs to specify CRDs in other
	// Kubernetes-related tools.
	langVersion, err := languageVersionFlag(cmd.Flags())
	if err != nil {
		return err
	}
	// The instance only locates the package, so [Command.beforeLoad] does not apply.
	insts := load.Instances(args, &load.Config{LanguageVersion: langVersion})
	if len(insts) != 1 {
		if len(insts) > 1 {
			return fmt.Errorf("cannot specify multiple packages to cue get crd")
		}
		// TODO although other similar places in cmd/cue check
		// for this case (load.Instances returning zero instances),
		// I believe it's not actually possible.
		return fmt.Errorf("no files or packages specified")
	}
	inst := insts[0]
	if inst.Err != nil {
		return inst.Err
	}
	if !inst.User {
		// TODO remove this restriction? It might potentially be useful
		// to import CRD data from a CUE package.
		return fmt.Errorf("input must be individual files not packages")
	}
	// The output lands in the working directory, wherever the input lies.
	declared, err := new(moduleVersions).enclosing(".")
	if err != nil {
		return err
	}
	langVersion = cmp.Or(declared, langVersion)
	groups := make(map[string]bool)
	// versionFiles holds the files to write, keyed by version.
	versionFiles := make(map[string][]*ast.File)
	autoGroup := group == ""
	for _, f := range inst.OrphanedFiles {
		d := encoding.NewDecoder(cmd.ctx, f, &encoding.Config{TargetLanguageVersion: langVersion})
		for ; !d.Done(); d.Next() {
			v := cmd.ctx.BuildFile(d.EvalFile())
			if err := v.Err(); err != nil {
				return err
			}
			crds, err := jsonschema.ExtractCRDs(v, &jsonschema.CRDConfig{TargetLanguageVersion: langVersion})
			if err != nil {
				// TODO include the filename of the original in the error message?
				return err
			}
			for _, crd := range crds {
				if autoGroup {
					groups[crd.Data.Spec.Group] = true
					if group == "" {
						group = crd.Data.Spec.Group
					} else if crd.Data.Spec.Group != group {
						// We'll generate the error later when we know all the groups involved.
						continue
					}
				} else if crd.Data.Spec.Group != group {
					continue
				}
				for version, file := range crd.Versions {
					// The version and singular name are safe to use in a path,
					// as ExtractCRDs only accepts DNS labels.
					newf := &ast.File{
						Filename: filepath.Join(version, crd.Data.Spec.Names.Singular+".cue"),
						Decls: []ast.Decl{
							&ast.Package{
								Name: ast.NewIdent(file.PackageName()),
							},
							&ast.Field{
								Label: ast.NewIdent("#" + crd.Data.Spec.Names.Kind),
								Value: internal.ToExpr(file),
							},
						},
					}
					versionFiles[version] = append(versionFiles[version], newf)
				}
			}
		}
		if err := d.Err(); err != nil {
			return err
		}
	}
	if autoGroup && len(groups) > 1 {
		return fmt.Errorf("multiple CRD groups found: %v", strings.Join(slices.Sorted(maps.Keys(groups)), " "))
	}
	for _, version := range slices.Sorted(maps.Keys(versionFiles)) {
		files := versionFiles[version]
		// Add appropriate imports. All files for a version form one package.
		if err := astutil.SanitizeFiles(files); err != nil {
			return err
		}
		if err := os.MkdirAll(version, 0o777); err != nil {
			return err
		}
		for _, f := range files {
			data, err := format.Node(f, format.Simplify())
			if err != nil {
				return err
			}
			log.Printf("writing %s", f.Filename)
			if err := os.WriteFile(f.Filename, data, 0o666); err != nil {
				return err
			}
		}
	}
	return nil
}
