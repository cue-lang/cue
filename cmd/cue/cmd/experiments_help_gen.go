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

// Code generated from experiment declarations and documentation; DO NOT EDIT.

package cmd

import "github.com/spf13/cobra"

var experimentsHelp = &cobra.Command{
	Use:     "experiments",
	Aliases: []string{"experiment"},
	Short:   "experimental language features",
	Long: `
Experimental features that can be enabled in CUE.

There are two types of experiments:

1. Per-file experiments: Enabled via @experiment attribute in CUE files
2. Global experiments: Enabled via the CUE_EXPERIMENT environment variable

## Per-file Experiments

Experiments are enabled in CUE files using file-level attributes:

	@experiment(try)

	package mypackage

	// experiment is now active for this file

Multiple experiments can be enabled:

	@experiment(try,openlists)
	@experiment(functions)

The behavior of per-file experiments tracks the language version declared in their module,
or if none exists, the language version reported by "cue version".
An experiment accepted in that language version is active without an attribute;
its attribute can be removed with "cue fix".

Available per-file experiments:

  structcmp (preview: v0.14.0, stable: v0.15.0)
    Enables comparison of structs and defines == on all values. For
    instance, 1 == "foo" returns false instead of an error.

    Documentation: https://cue.dev/docs/reference/experiments/structcmp/
    Proposal:      https://cuelang.org/issue/2583

  aliasv2 (preview: v0.15.0, stable: v0.18.0)
    Enables self references and postfix aliases (~X and ~(K,V)). Files at
    v0.18.0 or later must use the postfix syntax instead of the older prefix
    syntax (X=); run cue fix when upgrading.

    Documentation: https://cue.dev/docs/reference/experiments/aliasv2/
    Proposal:      https://cuelang.org/issue/4014

  explicitopen (preview: v0.15.0, stable: v0.18.0)
    Enables the postfix ... operator to open closed structs so additional
    fields can be added. At v0.18.0 or later, struct embedding is strict
    unless explicitly opened; run cue fix when upgrading older files.

    Documentation: https://cue.dev/docs/reference/experiments/explicitopen/
    Proposal:      https://cuelang.org/issue/4032

  try (preview: v0.16.0)
    Enables try clauses and optional reference markers (?). A try clause
    conditionally includes fields when optional references resolve. Markers
    such as a?, a.b?, and a[i]? are valid only in a try context.

    Documentation: https://cue.dev/docs/reference/experiments/try/
    Proposal:      https://cuelang.org/issue/4019

  shortcircuit (preview: v0.17.0, stable: v0.19.0)
    Enables short-circuit evaluation for && and ||. When the left operand
    determines the result (false && ... or true || ...), the right operand
    is not evaluated, so its errors and incomplete values are suppressed.

    Documentation: https://cue.dev/docs/reference/experiments/shortcircuit/

  functions (preview: v0.18.0)
    Enables experimental function signatures and native CUE function bodies.

    Documentation: https://cue.dev/docs/reference/experiments/functions/
    Proposal:      https://cuelang.org/issue/4484

  openlists (preview: v0.18.0)
    Makes list literals open by default outside definitions. A list is
    closed in a definition, by the close builtin, or with #[...]; #[1, 2]
    has the old meaning of [1, 2]. The #{...} syntax closes a struct at its
    own level, and (#)[i] indexes a definition named #.

    Documentation: https://cue.dev/docs/reference/experiments/openlists/
    Proposal:      https://cuelang.org/issue/1999

  predicates (preview: v0.19.0)
    Enables the predicate builtins exists, isValid, isConcrete, existsN, and
    countN for presence, validity, concreteness, and cardinality checks.
    They replace the historical != _|_ pattern.

    Documentation: https://cue.dev/docs/reference/experiments/predicates/
    Discussion:    https://cuelang.org/discussion/4386


## Global Experiments

Global experiments are enabled via the CUE_EXPERIMENT environment variable:

	export CUE_EXPERIMENT=openapiv2,yamlgoccy
	cue export myfile.cue

The behavior of global experiments tracks the language version reported by "cue version".

Available global experiments:

  modules (preview: v0.8.0, default: v0.9.0, stable: v0.11.0)
    Enables module and package management.

    Documentation: https://cue.dev/docs/reference/experiments/modules/
    Discussion:    https://cuelang.org/discussion/2939

  evalv3 (preview: v0.9.0, default: v0.13.0, stable: v0.15.0)
    Enables the newer CUE evaluator with improved algorithms for
    disjunctions, closedness, and cycles.

    Documentation: https://cue.dev/docs/reference/experiments/evalv3/

  yamlv3decoder (preview: v0.9.0, default: v0.9.0, stable: v0.11.0)
    Selects the YAML decoder based on yaml.v3 instead of the former internal
    decoder.

    Documentation: https://cue.dev/docs/reference/experiments/yamlv3decoder/

  embed (preview: v0.10.0, default: v0.12.0, stable: v0.14.0)
    Enables support for embedded data files.

    Documentation: https://cue.dev/docs/reference/experiments/embed/
    Discussion:    https://cuelang.org/discussion/3264

  decodeint64 (preview: v0.11.0, default: v0.12.0, stable: v0.13.0)
    Makes Value.Decode choose int64 rather than int for CUE integers,
    including on 32-bit platforms.

    Documentation: https://cue.dev/docs/reference/experiments/decodeint64/

  toposort (preview: v0.11.0, default: v0.12.0, stable: v0.14.0)
    Enables topological sorting of struct fields.

    Documentation: https://cue.dev/docs/reference/experiments/toposort/
    Discussion:    https://cuelang.org/issue/3558

  cmdreferencepkg (preview: v0.13.0, default: v0.14.0, stable: v0.16.0)
    Requires references to imported tool packages to declare tasks;
    declarations through $id or kind are disallowed.

    Documentation: https://cue.dev/docs/reference/experiments/cmdreferencepkg/

  keepvalidators (preview: v0.14.0, default: v0.14.0, stable: v0.15.0)
    Prevents validators from simplifying into concrete values, even when a
    concrete value can be derived.

    Documentation: https://cue.dev/docs/reference/experiments/keepvalidators/
    Discussion:    https://cuelang.org/discussion/3775

  formatv2 (preview: v0.18.0, default: v0.18.0, stable: v0.19.0)
    Selects the Wadler-Lindig pretty-printer behind cue fmt and cue/format.

    Documentation: https://cue.dev/docs/reference/experiments/formatv2/

  openapiv2 (preview: v0.18.0)
    Selects the whole-document OpenAPI implementation for cue import and cue
    export, including complete documents rather than only schemas.

    Documentation: https://cue.dev/docs/reference/experiments/openapiv2/

  yamlgoccy (preview: v0.18.0)
    Selects the goccy/go-yaml decoder and encoder, retaining more precise
    positions and comments than yaml.v3.

    Documentation: https://cue.dev/docs/reference/experiments/yamlgoccy/

Each experiment's lifecycle tracks language versions as follows:
- preview:   experimental feature that can be enabled
- default:   experiment enabled by default, can still be disabled
- stable:    experiment permanently enabled, experiment flag has no effect
- withdrawn: experiment removed and permanently disabled

Language experiments may change behavior, syntax, or semantics.
Use with caution in production code.
`[1:],
}
