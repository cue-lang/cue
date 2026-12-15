// Copyright 2026 CUE Authors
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

package pretty

import (
	"unicode/utf8"

	"cuelang.org/go/cue/ast"
)

// defaultTabWidth is the visual column width we assume for a `"\t"`
// indent string when IndentWidth is not set explicitly. Four matches
// the convention `gofmt` and most editors use for displaying tabs.
const defaultTabWidth = 4

// Config controls the behaviour of the pretty printer.
type Config struct {
	// Indent is the string emitted for one level of indentation. The
	// empty string disables indentation entirely. Common choices are
	// "\t" for tabs and a fixed run of spaces (e.g. "  ") for
	// space-based indentation.
	Indent string

	// IndentWidth is the visual column width of one indent level, used
	// by the line-breaking heuristics. When greater than zero we use it
	// unchanged. When zero or negative, we infer IndentWidth from
	// Indent: "" gives 0, "\t" gives defaultTabWidth, and any other
	// string gives its rune count.
	IndentWidth int

	// Width is the target line width for line-breaking decisions. If
	// zero, it defaults to 120.
	Width int

	// Prefix is a verbatim string emitted at the start of every line,
	// before any indentation, except for blank lines and for the lines
	// of a multi-line literal which are emitted verbatim. It counts
	// towards the line width.
	Prefix string
}

func (cfg *Config) indentWidth() int {
	if cfg.IndentWidth > 0 {
		return cfg.IndentWidth
	}
	switch cfg.Indent {
	case "":
		return 0
	case "\t":
		return defaultTabWidth
	}
	return utf8.RuneCountInString(cfg.Indent)
}

func (cfg *Config) width() int {
	if cfg.Width == 0 {
		return 120
	}
	return cfg.Width
}

// Node formats an AST node as pretty-printed bytes. It returns a
// non-nil error when we could not format the node faithfully (for
// example, it contains an invalid identifier in expression position);
// the returned bytes are still a best-effort rendering.
func (cfg *Config) Node(n ast.Node) ([]byte, error) {
	var c converter
	doc := c.node(n)
	b := cfg.Render(doc)
	if c.errs != nil {
		return b, c.errs
	}
	return b, nil
}
