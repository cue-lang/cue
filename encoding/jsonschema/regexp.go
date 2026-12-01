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

package jsonschema

import (
	"errors"
	"fmt"
	"maps"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
)

// ecmaRegexp translates the Go regular expression re into an ECMA-262
// regular expression, as JSON Schema patterns use, which matches the same
// strings when evaluated with the "u" flag.
// Unicode classes and case folding follow Go's Unicode tables,
// so a validator on another Unicode version may differ on some runes.
//
// The result uses only syntax that Go accepts with the same meaning,
// so that decoding the generated schema gives back an equivalent regexp.
func ecmaRegexp(re string) (string, error) {
	t, err := syntax.Parse(re, syntax.Perl)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if err := writeECMA(&b, t); err != nil {
		return "", err
	}
	return b.String(), nil
}

// errUnsupportedRegexp is returned by [ecmaRegexp] for a valid Go regexp
// which has no translation that Go can also parse back.
var errUnsupportedRegexp = errors.New("regexp has no ECMA-262 equivalent")

func writeECMA(b *strings.Builder, t *syntax.Regexp) error {
	switch t.Op {
	case syntax.OpEmptyMatch:
		// Valid wherever it appears; a quantifier groups it as it is not an atom.
	case syntax.OpLiteral:
		for _, r := range t.Rune {
			switch {
			case !utf8.ValidRune(r):
				return errUnsupportedRegexp // a surrogate
			case t.Flags&syntax.FoldCase != 0 && unicode.SimpleFold(r) != r:
				// The "i" flag cannot be scoped, and its case folding differs,
				// so spell out each rune's case folding orbit, as Go uses.
				b.WriteByte('[')
				writeECMARune(b, r, true)
				for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
					writeECMARune(b, f, true)
				}
				b.WriteByte(']')
			default:
				writeECMARune(b, r, false)
			}
		}
	case syntax.OpCharClass:
		return writeECMAClass(b, t.Rune)
	case syntax.OpAnyCharNotNL:
		// Unlike Go's, ECMA-262's dot does not match \r, \u2028, or \u2029.
		b.WriteString(`[^\n]`)
	case syntax.OpAnyChar:
		b.WriteString(`[\s\S]`)
	case syntax.OpBeginText:
		b.WriteString(`^`)
	case syntax.OpEndText:
		b.WriteString(`$`)
	case syntax.OpWordBoundary:
		b.WriteString(`\b`)
	case syntax.OpNoWordBoundary:
		b.WriteString(`\B`)
	case syntax.OpCapture:
		return writeECMAGroup(b, t.Sub[0], `(`)
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		open := `(?:`
		if isECMAAtom(t.Sub[0]) {
			open = ""
		}
		if err := writeECMAGroup(b, t.Sub[0], open); err != nil {
			return err
		}
		switch t.Op {
		case syntax.OpStar:
			b.WriteByte('*')
		case syntax.OpPlus:
			b.WriteByte('+')
		case syntax.OpQuest:
			b.WriteByte('?')
		case syntax.OpRepeat:
			b.WriteByte('{')
			b.WriteString(strconv.Itoa(t.Min))
			if t.Max != t.Min {
				b.WriteByte(',')
				if t.Max >= 0 {
					b.WriteString(strconv.Itoa(t.Max))
				}
			}
			b.WriteByte('}')
		}
		if t.Flags&syntax.NonGreedy != 0 {
			b.WriteByte('?')
		}
	case syntax.OpConcat:
		for _, sub := range t.Sub {
			open := ""
			if sub.Op == syntax.OpAlternate {
				open = `(?:`
			}
			if err := writeECMAGroup(b, sub, open); err != nil {
				return err
			}
		}
	case syntax.OpAlternate:
		for i, sub := range t.Sub {
			if i > 0 {
				b.WriteByte('|')
			}
			if err := writeECMA(b, sub); err != nil {
				return err
			}
		}
	default:
		// Such as multi-line anchors, which would need lookarounds
		// like (?<![^\n]) that Go does not support.
		return errUnsupportedRegexp
	}
	return nil
}

// writeECMAGroup writes t, grouped between open and a closing parenthesis
// unless open is empty.
func writeECMAGroup(b *strings.Builder, t *syntax.Regexp, open string) error {
	b.WriteString(open)
	if err := writeECMA(b, t); err != nil {
		return err
	}
	if open != "" {
		b.WriteByte(')')
	}
	return nil
}

// isECMAAtom reports whether t is written as a single atom
// which a quantifier can follow without grouping.
func isECMAAtom(t *syntax.Regexp) bool {
	switch t.Op {
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL, syntax.OpCapture:
		return true
	case syntax.OpLiteral:
		return len(t.Rune) == 1
	}
	return false
}

func writeECMAClass(b *strings.Builder, ranges []rune) error {
	switch {
	case len(ranges) == 0:
		b.WriteString(`[^\s\S]`)
		return nil
	case len(ranges) == 2 && ranges[0] == 0 && ranges[1] == unicode.MaxRune:
		b.WriteString(`[\s\S]`)
		return nil
	}
	if esc := classEscapes()[fmt.Sprint(ranges)]; esc != "" {
		b.WriteString(esc)
		return nil
	}
	b.WriteByte('[')
	// Prefer the shorter negated form of a class
	// which includes both U+0000 and U+10FFFF.
	if ranges[0] == 0 && ranges[len(ranges)-1] == unicode.MaxRune {
		b.WriteByte('^')
		ranges = complementRanges(ranges)
	}
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		if !utf8.ValidRune(lo) || !utf8.ValidRune(hi) {
			return errUnsupportedRegexp // a surrogate
		}
		writeECMARune(b, lo, true)
		if hi > lo+1 {
			b.WriteByte('-')
		}
		if hi > lo {
			writeECMARune(b, hi, true)
		}
	}
	b.WriteByte(']')
	return nil
}

// classEscapes maps the formatted ranges of a character class
// to an escape which matches the same runes in both Go and ECMA-262.
var classEscapes = sync.OnceValue(func() map[string]string {
	escs := []string{`\d`, `\D`, `\w`, `\W`}
	// Sort the names so that the result is deterministic
	// should two categories ever contain the same runes.
	for _, name := range slices.Sorted(maps.Keys(unicode.Categories)) {
		escs = append(escs, `\p{`+name+`}`, `\P{`+name+`}`)
	}
	m := make(map[string]string)
	for _, esc := range escs {
		t, err := syntax.Parse(esc, syntax.Perl)
		if err != nil {
			panic(err)
		}
		key := fmt.Sprint(t.Rune)
		if _, ok := m[key]; !ok && t.Op == syntax.OpCharClass {
			m[key] = esc
		}
	}
	return m
})

func complementRanges(ranges []rune) []rune {
	var out []rune
	next := rune(0)
	for i := 0; i < len(ranges); i += 2 {
		if lo := ranges[i]; lo > next {
			out = append(out, next, lo-1)
		}
		next = ranges[i+1] + 1
	}
	if next <= unicode.MaxRune {
		out = append(out, next, unicode.MaxRune)
	}
	return out
}

func writeECMARune(b *strings.Builder, r rune, inClass bool) {
	special := `\^$.*+?()[]{}|`
	if inClass {
		special = `\^[]-`
	}
	switch {
	case r < ' ' || r == 0x7f:
		fmt.Fprintf(b, `\x%02X`, r)
		return
	case strings.ContainsRune(special, r):
		b.WriteByte('\\')
	}
	b.WriteRune(r)
}

// goRegexp translates the ECMA-262 regexp re into Go, with the "u" flag which
// JSON Schema 2020-12 asks for, and which suits earlier versions too.
// Other syntax is left for Go to read or reject.
func goRegexp(re string) string {
	var b strings.Builder
	inClass := false
	for i := 0; i < len(re); i++ {
		switch c := re[i]; {
		case c == '[' && inClass:
			b.WriteString(`\[`) // not a POSIX class like [:alpha:] in Go
		case c == '[':
			inClass = true
			for _, class := range ecmaWholeClasses {
				if strings.HasPrefix(re[i:], class[0]) {
					b.WriteString(class[1])
					i += len(class[0]) - 1
					inClass = false
					break
				}
			}
			if inClass {
				b.WriteByte(c)
			}
		case c == ']':
			inClass = false
			b.WriteByte(c)
		case c == '.' && !inClass:
			b.WriteString(`[^\n\r\x{2028}\x{2029}]`)
		case c == '-' && inClass && isClassEscape(re[i+1:]):
			b.WriteString(`\-`) // a literal next to a class escape, as in [a-\s]
		case c == '\\' && i+1 < len(re):
			i++
			switch c := re[i]; {
			case (c == 's' || c == 'S') && inClass:
				if c == 's' {
					b.WriteString(ecmaSpaces)
				} else {
					b.WriteString(ecmaNonSpaces)
				}
				if i+1 < len(re) && re[i+1] == '-' {
					b.WriteString(`\-`) // a literal, as in [\s-.]
					i++
				}
			case c == 's':
				b.WriteString(`[` + ecmaSpaces + `]`)
			case c == 'S':
				b.WriteString(`[^` + ecmaSpaces + `]`)
			case c == 'b' && inClass:
				b.WriteString(`\x08`) // a backspace
			case c == 'c' && i+1 < len(re) && 'a' <= re[i+1]|0x20 && re[i+1]|0x20 <= 'z':
				i++
				writeECMARune(&b, rune(re[i]%32), inClass) // a control character
			case c == 'u':
				if hex, n := ecmaUnicodeEscape(re[i+1:]); n > 0 {
					b.WriteString(`\x{` + hex + `}`)
					i += n
					break
				}
				b.WriteString(`\u`) // left for Go to reject
			default:
				b.WriteByte('\\')
				b.WriteByte(c)
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// isClassEscape reports whether s starts with a class escape such as \s.
func isClassEscape(s string) bool {
	return len(s) > 1 && s[0] == '\\' && strings.IndexByte("dDsSwW", s[1]) >= 0
}

// ecmaWholeClasses maps ECMA-262 classes matching all runes or none to short
// Go forms; Go reads a "]" just after "[" or "[^" literally.
var ecmaWholeClasses = [][2]string{
	{`[\s\S]`, `[\s\S]`},
	{`[^\s\S]`, `[^\s\S]`},
	{`[^]`, `[\s\S]`},
	{`[]`, `[^\s\S]`},
}

// ecmaSpaces and ecmaNonSpaces are Go class contents for ECMA-262's \s and \S,
// listing the Unicode Zs spaces so that they stay complements of each other.
const (
	ecmaSpaces    = `\t-\r \x{A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}\x{FEFF}`
	ecmaNonSpaces = `\x00-\x08\x0E-\x1F!-\x{9F}\x{A1}-\x{167F}\x{1681}-\x{1FFF}\x{200B}-\x{2027}\x{202A}-\x{202E}\x{2030}-\x{205E}\x{2060}-\x{2FFF}\x{3001}-\x{FEFE}\x{FF00}-\x{10FFFF}`
)

// ecmaUnicodeEscape returns the hex digits of the "{X...}" or "XXXX" which
// follows a \u escape in s, and their length, or zero if not a valid rune.
func ecmaUnicodeEscape(s string) (hex string, n int) {
	if inner, ok := strings.CutPrefix(s, "{"); ok {
		hex, _, _ = strings.Cut(inner, "}")
		n = len(hex) + 2
	} else {
		hex, n = s[:min(4, len(s))], 4
	}
	if n > len(s) {
		return "", 0 // unterminated
	}
	if r, err := strconv.ParseUint(hex, 16, 32); err != nil || !utf8.ValidRune(rune(r)) {
		return "", 0 // not hex digits, or a surrogate
	}
	return hex, n
}

// A regexpTerm is a Go regexp which a string must match,
// or must not match if not is set.
type regexpTerm struct {
	re  string
	not bool
}

// goPattern translates a JSON Schema pattern into Go regexp terms which
// all hold exactly where the pattern matches, or returns a parse error.
// Leading lookaheads in an anchored pattern become separate terms,
// such as !~"^A" and =~"^B" for "^(?!A)B". Unless ecma is set,
// the pattern is a Go regexp already, as in Kubernetes.
func goPattern(re string, ecma bool) ([]regexpTerm, error) {
	var terms []regexpTerm
	rest, ok := strings.CutPrefix(re, "^")
	for ecma && ok && (strings.HasPrefix(rest, "(?=") || strings.HasPrefix(rest, "(?!")) {
		end := ecmaSkip(rest, 0)
		if end > len(rest) {
			return nil, &syntax.Error{Code: syntax.ErrMissingParen, Expr: re}
		}
		body, not := rest[3:end-1], rest[2] == '!'
		rest = rest[end:]
		if strings.IndexAny(body, "*+?{") == 0 || strings.IndexAny(rest, "*+?{") == 0 {
			// Invalid in ECMA-262, but Go would repeat the "^" anchor.
			return nil, &syntax.Error{Code: syntax.ErrMissingRepeatArgument, Expr: re}
		}
		if hasECMAAlternation(body) {
			body = "(?:" + body + ")"
		}
		terms = append(terms, regexpTerm{goRegexp("^" + body), not})
	}
	switch {
	case !ecma:
		terms = []regexpTerm{{re: re}}
	case terms == nil || hasECMAAlternation(rest):
		// Any alternation in rest would not be bound by the lookaheads.
		terms = []regexpTerm{{re: goRegexp(re)}}
	case rest != "":
		terms = append(terms, regexpTerm{re: goRegexp("^" + rest)})
	}
	for _, t := range terms {
		if _, err := syntax.Parse(t.re, syntax.Perl); err != nil {
			return nil, err
		}
	}
	return terms, nil
}

// hasECMAAlternation reports whether the ECMA-262 regexp re has a top-level "|".
func hasECMAAlternation(re string) bool {
	for i := 0; i < len(re); i = ecmaSkip(re, i) {
		if re[i] == '|' {
			return true
		}
	}
	return false
}

// ecmaSkip returns the index just past the atom at index i of the ECMA-262
// regexp re, or len(re)+1 if the atom is unterminated.
func ecmaSkip(re string, i int) int {
	switch re[i] {
	case '\\':
		i++
	case '[':
		for i++; i < len(re) && re[i] != ']'; i++ {
			if re[i] == '\\' {
				i++
			}
		}
	case '(':
		for i++; i < len(re) && re[i] != ')'; {
			i = ecmaSkip(re, i)
		}
	}
	return min(i, len(re)) + 1
}

// patternExpr returns the CUE constraint for a [goPattern] translation,
// or for its negation.
func patternExpr(terms []regexpTerm, negate bool) ast.Expr {
	op := token.AND
	if negate {
		op = token.OR
	}
	var xs []ast.Expr
	for _, t := range terms {
		match := token.MAT
		if t.not != negate {
			match = token.NMAT
		}
		xs = append(xs, &ast.UnaryExpr{Op: match, X: ast.NewString(t.re)})
	}
	x := ast.NewBinExpr(op, xs...)
	if negate && len(xs) > 1 {
		x = &ast.ParenExpr{X: x}
	}
	return x
}
