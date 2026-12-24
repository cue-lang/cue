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

package adt_test

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/tools/txtar"

	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/stats"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/debug"
	"cuelang.org/go/internal/core/runtime"
	"cuelang.org/go/internal/cuedebug"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/cuetdtest"
	"cuelang.org/go/internal/cuetest"
	"cuelang.org/go/internal/cuetxtar"
	"cuelang.org/go/internal/cuetxtar/inlinetest"
	_ "cuelang.org/go/pkg"
)

func TestEvalV3(t *testing.T) {
	test := cuetxtar.TxTarTest{
		Root:   "../../../cue/testdata",
		Name:   "eval",
		Others: []string{"todo.txt"},
	}

	// TODO: also run with sharing disabled, as the v3-noshare entry of
	// cuetdtest.FullMatrix does, and check that the results agree, as sharing
	// should only affect performance. Some cycle tests do not terminate
	// without sharing; see https://cuelang.org/issue/4527.

	test.Run(t, func(t *cuetxtar.Test) {
		// Each archive records stats from its own OpContext, so archives can
		// run in parallel.
		t.Parallel()
		if !cuetxtar.HasTestAttrs(t.Archive) {
			if why, _ := t.Value("inlinetest"); !strings.HasPrefix(why, "exclude ") {
				t.Errorf("archive has no @test directives;\n" +
					"\tadd some or explain why not via '#inlinetest:exclude <reason>' in the archive comment")
			}
			runEvalTest(t)
			return
		}
		writeStats(t, inlinetest.RunArchive(t.Txtar))
	})
}

// writeStats records the stats of evaluating an archive with inline assertions.
// So that minor fluctuations do not churn the archives, it keeps those already
// there unless the change is significant.
func writeStats(t *cuetxtar.Test, counts stats.Counts) {
	w := t.Writer("stats")
	old, _ := t.Golden("stats")
	if !cuetest.UpdateOrDiffGoldenFiles() {
		w.Write(old) // a plain run does not compare them
		return
	}
	if len(old) > 0 && !cuetest.ForceUpdateGoldenFiles() {
		var orig stats.Counts
		t.CueContext().CompileBytes(old).Decode(&orig)
		if !significantStatsChange(orig, counts) {
			w.Write(old)
			return
		}
	}
	fmt.Fprintln(w, counts)
}

// significantStatsChange reports whether the difference between original and new
// evaluation counts represents a significant change worth recording in golden files.
// For now, we mainly care about disjuncts, but other thresholds apply.
// TODO: add triggers once the disjunction issues have been solved.
func significantStatsChange(orig, counts stats.Counts) bool {
	switch {
	case orig.Disjuncts < counts.Disjuncts,
		orig.Disjuncts > counts.Disjuncts*5 && counts.Disjuncts > 20,
		orig.Conjuncts > counts.Conjuncts*2,
		counts.Notifications > 10,
		counts.NumCloseIDs > 100,
		counts.MaxReqSets > 15,
		counts.Leaks()-orig.Leaks() > 17,
		counts.Allocs-orig.Allocs > 50:
		return true
	}
	return false
}

func runEvalTest(t *cuetxtar.Test) {
	a := t.Instance()
	r := t.Runtime()

	v, err := r.Build(nil, a)
	if err != nil {
		t.WriteErrors(err)
		return
	}

	ctx := adt.NewContext(r, v)
	v.Finalize(ctx)

	if _, ok := t.Golden("stats"); ok {
		fmt.Fprintln(t.Writer("stats"), ctx.Stats())
	}

	var errs errors.Error
	for _, b := range adt.ValidateAll(ctx, v, nil) {
		errs = errors.Append(errs, b.Err)
	}
	if errs != nil {
		fmt.Fprintln(t, "Errors:")
		t.WriteErrors(errs)
		fmt.Fprintln(t, "")
		fmt.Fprintln(t, "Result:")
	}

	if v == nil {
		return
	}

	t.Write(debug.AppendNode(nil, r, v, &debug.Config{Cwd: t.Dir}))
}

// TestX is for debugging. Do not delete.
func TestX(t *testing.T) {
	// adt.OpenGraphs = true

	flags := cuedebug.Config{
		Sharing: true, // Uncomment to turn sharing off.
		LogEval: 1,    // Uncomment to turn logging off
	}
	cueexperiment.Init()
	exps := cueexperiment.Flags

	version := internal.EvalV3

	in := `
-- cue.mod/module.cue --
module: "mod.test"

language: version: "v0.15.0"

-- in.cue --
	`

	if strings.HasSuffix(strings.TrimSpace(in), ".cue --") {
		t.Skip()
	}

	if adt.OpenGraphs {
		adt.GraphDir = t.ArtifactDir()
	}

	a := txtar.Parse([]byte(in))
	instance := cuetxtar.Load(a, t.TempDir())[0]
	if instance.Err != nil {
		t.Fatal(instance.Err)
	}

	r := runtime.NewWithSettings(version, flags)
	r.SetGlobalExperiments(&exps)

	v, err := r.Build(nil, instance)
	if err != nil {
		t.Fatal(err)
	}

	ctx := adt.NewContext(r, v)
	ctx.Config = flags
	v.Finalize(ctx)

	out := debug.NodeString(r, v, nil)

	for _, b := range adt.ValidateAll(ctx, v, nil) {
		t.Log(errors.Details(b.Err, nil))
	}

	t.Error(out)

	t.Log(ctx.Stats())
}

// TestY is for debugging inline tests. Do not delete.
func TestY(t *testing.T) {
	in := `
-- cue.mod/module.cue --
module: "mod.test"

language: version: "v0.15.0"

-- in.cue --
// s1: !="b" & =~"c"     @test(eq, =~"c")
// s2: !=null @test(eq, !=null)
a: 1 @test(shareID=A)
b: c: a @test(shareID=A)
	`

	if strings.HasSuffix(strings.TrimSpace(in), ".cue --") {
		t.Skip()
	}

	m := &cuetdtest.M{
		Flags: cuedebug.Config{
			Sharing: true, // Comment out to test without sharing.
			// LogEval: 1, // Uncomment to enable evaluator logging.
		},
	}

	archive := txtar.Parse([]byte(in))
	runner := inlinetest.NewInlineRunner(t, m, archive, t.TempDir())
	runner.Run()
}
