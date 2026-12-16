// Copyright 2021 CUE Authors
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

package cue

import (
	"bytes"
	"fmt"
	"math/big"
	"strings"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/internal/core/adt"
	"cuelang.org/go/internal/core/export"
)

// TODO:
// * allow '-' to strip outer curly braces?
//     -    simplify output; can be used in combination with other flags
// * advertise:
//     c    like v, but print comments
//     a    like c, but print attributes and package-local hidden fields as well

// Format prints a CUE value.
//
// WARNING: although we are narrowing down the semantics, the verbs and options
// are still subject to change. this API is experimental although it is likely
// getting close to the final design.
//
// It recognizes the following verbs:
//
//	v    print CUE value
//
// The verbs support the following flags:
//
//	#    print as schema and include definitions.
//	     The result is printed as a self-contained file, instead of the
//	     expression format.
//	+    evaluate: resolve defaults and error on incomplete errors
//
// Indentation can be controlled as follows:
//
//	width      indent the cue block by <width> levels (e.g. %2v)
//	precision  indent with <precision> spaces instead of tabs (e.g. %.2v),
//	           where a value of 0 means no indentation or newlines (TODO).
//
// If the value kind corresponds to one of the following Go types, the
// usual Go formatting verbs for that type can be used:
//
//	Int:          b,d,o,O,x,X
//	Float:        f,e,E,g,G
//	String/Bytes: s,q,x,X
//
// The %v directive will be used if the type is not supported for that verb.
func (v Value) Format(state fmt.State, verb rune) {
	if v.v == nil {
		fmt.Fprint(state, "<nil>")
		return
	}

	switch verb {
	case 'a':
		formatCUE(state, v, true, true)
	case 'c':
		formatCUE(state, v, true, false)
	case 'v':
		formatCUE(state, v, false, false)

	// The verbs below check the kind of the default first, as errors from
	// Int, Decimal, and Bytes can be costly to build.

	case 'b', 'd', 'o', 'O', 'x', 'X':
		d, _ := v.Default()
		switch k := d.Kind(); {
		case k&IntKind != 0:
			var i big.Int
			_, _ = d.Int(&i)
			i.Format(state, verb)

		case k&(StringKind|BytesKind) != 0 && (verb == 'x' || verb == 'X'):
			b, _ := d.Bytes()
			// TODO: this drops other formatting directives
			msg := "%x"
			if verb == 'X' {
				msg = "%X"
			}
			fmt.Fprintf(state, msg, b)

		default:
			formatCUE(state, v, false, false)
		}

	case 'f', 'e', 'E', 'g', 'G':
		d, _ := v.Default()
		if d.Kind()&NumberKind == 0 {
			formatCUE(state, v, false, false)
			return
		}
		dec, _ := d.Decimal()
		dec.Format(state, verb)

	case 's', 'q':
		// TODO: this drops other formatting directives
		msg := "%s"
		if verb == 'q' {
			msg = "%q"
		}

		if d, _ := v.Default(); d.Kind()&(StringKind|BytesKind) != 0 {
			b, _ := d.Bytes()
			fmt.Fprintf(state, msg, b)
		} else {
			s := fmt.Sprintf("%+v", v)
			fmt.Fprintf(state, msg, s)
		}

	default:
		formatCUE(state, v, false, false)
	}
}

func formatCUE(state fmt.State, v Value, showDocs, showAll bool) {

	pkgPath, langVersion := packageSyntaxInfo(v.idx, v.v)

	p := *export.Simplified

	isDef := false
	switch {
	case state.Flag('#'):
		isDef = true
		p = export.Profile{
			ShowOptional:    true,
			ShowDefinitions: true,
			ShowHidden:      true,
		}

	case state.Flag('+'):
		p = *export.Final
		fallthrough

	default:
		p.ShowHidden = showAll
	}

	p.ShowDocs = showDocs
	p.ShowAttributes = showAll
	p.TargetLanguageVersion = langVersion

	var n ast.Node
	if isDef {
		n, _ = p.Def(v.idx, pkgPath, v.v)
	} else {
		ctx := adt.NewContext(v.idx, v.v)
		n, _ = p.Value(ctx, pkgPath, v.v)
		adt.AddStats(ctx)
	}

	formatExpr(state, n)
}

func formatExpr(state fmt.State, n ast.Node) {
	opts := make([]format.Option, 0, 3)
	if state.Flag('-') {
		opts = append(opts, format.Simplify())
	}
	// TODO: handle verbs to allow formatting based on type:
	if width, ok := state.Width(); ok {
		opts = append(opts, format.IndentPrefix(width))
	}
	// TODO: consider this: should tabs or spaces be the default?
	if tabwidth, ok := state.Precision(); ok {
		// TODO: 0 means no newlines.
		opts = append(opts, format.Indent(strings.Repeat(" ", tabwidth)))
	}
	// TODO: consider this.
	//  else if state.Flag(' ') {
	// 	opts = append(opts, format.Indent("    "))
	// }

	b, _ := format.Node(n, opts...)
	b = bytes.Trim(b, "\n\r")
	_, _ = state.Write(b)
}
