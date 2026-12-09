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

// Package scanner implements a scanner for CUE source text. It takes a []byte
// as source which can then be tokenized through repeated calls to the Scan
// method.
package scanner

import (
	"bytes"
	"fmt"
	"path/filepath"
	"unicode"
	"unicode/utf8"

	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal/cueexperiment"
)

// An ErrorHandler is a generic error handler used throughout CUE packages.
//
// The position points to the beginning of the offending value.
type ErrorHandler func(pos token.Pos, msg string, args []interface{})

// A Scanner holds the Scanner's internal state while processing
// a given text. It can be allocated as part of another data
// structure but must be initialized via Init before use.
type Scanner struct {
	// immutable state
	file *token.File  // source file handle
	dir  string       // directory portion of file.Name()
	src  []byte       // source
	errh ErrorHandler // error reporting; or nil
	mode Mode         // scanning mode

	// scanning state
	ch              rune // current character
	offset          int  // character offset
	rdOffset        int  // reading offset (position after current character)
	linesSinceLast  int
	spacesSinceLast int
	insertEOL       bool // insert a comma before next newline
	nextHasComma    bool // next token was preceded by an explicit comma
	experiments     *cueexperiment.File

	quoteStack []quoteInfo

	// quoteRuns holds the positions of the runs of quotes that the last
	// scanned multiline string or bytes literal, or fragment of one, holds
	// as text though they look like its closing delimiter.
	quoteRuns []token.Pos

	// public state - ok to modify
	ErrorCount int // number of errors encountered
}

type quoteInfo struct {
	char    rune
	numChar int
	numHash int

	// For multiline strings, persisted across interpolation boundaries.
	startOffset int    // offset of the opening quotes
	minLineWS   []byte // shortest whitespace prefix of any non-empty content line; nil if none
}

const bom = 0xFEFF // byte order mark, only allowed first or inside strings and comments

// Read the next Unicode char into s.ch.
// s.ch < 0 means end-of-file.
func (s *Scanner) next() {
	if s.rdOffset < len(s.src) {
		s.offset = s.rdOffset
		if s.ch == '\n' {
			s.file.AddLine(s.offset)
		}
		r, w := rune(s.src[s.rdOffset]), 1
		switch {
		case r == 0:
			s.errf(s.offset, "illegal character NUL")
		case r >= utf8.RuneSelf:
			// not ASCII
			r, w = utf8.DecodeRune(s.src[s.rdOffset:])
			if r == utf8.RuneError && w == 1 {
				in := s.src[s.rdOffset:]
				if s.offset == 0 &&
					len(in) >= 2 &&
					(in[0] == 0xFF && in[1] == 0xFE || in[0] == 0xFE && in[1] == 0xFF) {
					// U+FEFF BOM at start of file, encoded as big- or little-endian
					// UTF-16. Consume all input to avoid an error cascade.
					s.errf(s.offset, "illegal UTF-8 encoding (got UTF-16)")
					s.rdOffset += len(in)
				} else {
					s.errf(s.offset, "illegal UTF-8 encoding")
				}
			}
		}
		s.rdOffset += w
		s.ch = r
	} else {
		s.offset = len(s.src)
		if s.ch == '\n' {
			s.file.AddLine(s.offset)
		}
		s.ch = -1 // eof
	}
}

// A Mode value is a set of flags (or 0).
// They control scanner behavior.
type Mode uint

// These constants are options to the Init function.
const (
	ScanComments     Mode = 1 << iota // return comments as COMMENT tokens
	DontInsertCommas                  // do not automatically insert commas
)

// Init prepares the scanner s to tokenize the text src by setting the
// scanner at the beginning of src. The scanner uses the file set file
// for position information and it adds line information for each line.
// It is ok to re-use the same file when re-scanning the same file as
// line information which is already present is ignored. Init causes a
// panic if the file size does not match the src size.
//
// Calls to Scan will invoke the error handler err if they encounter a
// syntax error and err is not nil. Also, for each error encountered,
// the Scanner field ErrorCount is incremented by one. The mode parameter
// determines how comments are handled.
//
// Note that Init may call err if there is an error in the first character
// of the file.
func (s *Scanner) Init(file *token.File, src []byte, eh ErrorHandler, mode Mode) {
	// Explicitly initialize all fields since a scanner may be reused.
	if file.Size() != len(src) {
		panic(fmt.Sprintf("file size (%d) does not match src len (%d)", file.Size(), len(src)))
	}
	dir, _ := filepath.Split(file.Name())

	*s = Scanner{
		file: file,
		dir:  dir,
		src:  src,
		errh: eh,
		mode: mode,

		ch: ' ',
	}

	s.next()
	if s.ch == bom {
		s.next() // ignore BOM at file beginning
	}
}

func (s *Scanner) errf(offs int, msg string, args ...interface{}) {
	if s.errh != nil {
		s.errh(s.file.Pos(offs, 0), msg, args)
	}
	s.ErrorCount++
}

func (s *Scanner) scanComment() string {
	// initial '/' already consumed; s.ch == '/'
	offs := s.offset - 1 // position of initial '/'
	hasCR := false

	if s.ch == '/' {
		//-style comment
		s.next()
		for s.ch != '\n' && s.ch >= 0 {
			if s.ch == '\r' {
				hasCR = true
			}
			s.next()
		}
		goto exit
	}

	s.errf(offs, "comment not terminated")

exit:
	lit := s.src[offs:s.offset]
	if hasCR {
		// TODO: preserve /r/n
		lit = stripCR(lit)
	}

	return string(lit)
}

func isLetter(ch rune) bool {
	return 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || ch >= utf8.RuneSelf && unicode.IsLetter(ch)
}

func isDigit(ch rune) bool {
	// TODO(mpvl): Is this correct?
	return '0' <= ch && ch <= '9' || ch >= utf8.RuneSelf && unicode.IsDigit(ch)
}

// scanFieldIdentifier scans the rest of an identifier starting at offs,
// which may precede the current offset.
func (s *Scanner) scanFieldIdentifier(offs int) string {
	if s.ch == '#' {
		s.next()
		// TODO: remove this block to allow #<num>
		if isDigit(s.ch) {
			return string(s.src[offs:s.offset])
		}
	}
	for isLetter(s.ch) || isDigit(s.ch) || s.ch == '_' || s.ch == '$' {
		s.next()
	}
	return string(s.src[offs:s.offset])
}

func (s *Scanner) scanIdentifier() string {
	offs := s.offset
	for isLetter(s.ch) || isDigit(s.ch) || s.ch == '_' || s.ch == '$' {
		s.next()
	}
	return string(s.src[offs:s.offset])
}

func digitVal(ch rune) int {
	switch {
	case '0' <= ch && ch <= '9':
		return int(ch - '0')
	case ch == '_':
		return 0
	case 'a' <= ch && ch <= 'f':
		return int(ch - 'a' + 10)
	case 'A' <= ch && ch <= 'F':
		return int(ch - 'A' + 10)
	}
	return 16 // larger than any legal digit val
}

func (s *Scanner) scanMantissa(base int) {
	var last rune
	for digitVal(s.ch) < base {
		if last == '_' && s.ch == '_' {
			s.errf(s.offset, "illegal '_' in number")
		}
		last = s.ch
		s.next()
	}
	if last == '_' {
		s.errf(s.offset-1, "illegal '_' in number")
	}
}

func (s *Scanner) scanNumber(seenDecimalPoint bool) (token.Token, string) {
	// digitVal(s.ch) < 10
	offs := s.offset
	tok := token.INT

	if seenDecimalPoint {
		offs--
		tok = token.FLOAT
		s.scanMantissa(10)
		goto exponent
	}

	if s.ch == '0' {
		// int or float
		offs := s.offset
		s.next()
		if s.ch == 'x' || s.ch == 'X' {
			// hexadecimal int
			s.next()
			s.scanMantissa(16)
			if s.offset-offs <= 2 {
				// only scanned "0x" or "0X"
				s.errf(offs, "illegal hexadecimal number")
			}
		} else if s.ch == 'b' {
			// binary int
			s.next()
			s.scanMantissa(2)
			if s.offset-offs <= 2 {
				// only scanned "0b"
				s.errf(offs, "illegal binary number")
			}
		} else if s.ch == 'o' {
			// octal int
			s.next()
			s.scanMantissa(8)
			if s.offset-offs <= 2 {
				// only scanned "0o"
				s.errf(offs, "illegal octal number")
			}
		} else {
			// 0 or float
			seenDigits := false
			if s.ch >= '0' && s.ch <= '9' {
				seenDigits = true
				s.scanMantissa(10)
			}
			if p := s.offset + 1; s.ch == '.' && p < len(s.src) && s.src[p] == '.' {
				// The dot is part of a range (..), so this is an integer.
				if seenDigits {
					s.errf(offs, "illegal integer number")
				}
				goto exit
			}
			if s.ch == '.' || s.ch == 'e' || s.ch == 'E' {
				goto fraction
			}
			if seenDigits {
				// integer other than 0 may not start with 0
				s.errf(offs, "illegal integer number")
			}
			// A bare "0" may still be followed by an SI/IEC multiplier,
			// forming a valid si_lit per the spec (e.g. "0M", "0Ki").
			goto exponent
		}
		goto exit
	}

	// decimal int or float
	s.scanMantissa(10)

	// TODO: allow 3h4s, etc.
	// switch s.ch {
	// case 'h', 'm', 's', "µ"[0], 'u', 'n':
	// }

fraction:
	if s.ch == '.' {
		if p := s.offset + 1; p < len(s.src) && s.src[p] == '.' {
			// interpret dot as part of a range.
			goto exit
		}
		tok = token.FLOAT
		s.next()
		s.scanMantissa(10)
	}

exponent:
	switch s.ch {
	case 'K', 'M', 'G', 'T', 'P':
		tok = token.INT // TODO: Or should we allow this to be a float?
		s.next()
		if s.ch == 'i' {
			s.next()
		}
		goto exit
	}

	if s.ch == 'e' || s.ch == 'E' {
		tok = token.FLOAT
		s.next()
		if s.ch == '-' || s.ch == '+' {
			s.next()
		}
		if digitVal(s.ch) >= 10 {
			s.errf(s.offset, "illegal exponent in number")
		}
		s.scanMantissa(10)
	}

exit:
	return tok, string(s.src[offs:s.offset])
}

// scanEscape parses an escape sequence where rune is the accepted
// escaped quote. In case of a syntax error, it stops at the offending
// character (without consuming it) and returns false. Otherwise
// it returns true.
//
// Must be compliant with https://tools.ietf.org/html/rfc4627.
func (s *Scanner) scanEscape(quote quoteInfo) (ok, interpolation bool) {
	for range quote.numHash {
		if s.ch != '#' {
			return true, false
		}
		s.next()
	}

	offs := s.offset

	// An escaped line terminator in a multiline string, optionally
	// preceded by spaces and tabs, which are left out with it.
	// Leave it for scanString, which tracks line starts.
	if quote.numChar == 3 && isEscapedLineEnd(s.src[s.offset:]) {
		return true, false
	}

	var n int
	var base, max uint32
	switch s.ch {
	case '(':
		return true, true
	case 'a', 'b', 'f', 'n', 'r', 't', 'v', '\\', '/', quote.char:
		s.next()
		return true, false
	case '0', '1', '2', '3', '4', '5', '6', '7':
		if quote.char == '"' {
			s.errf(offs, "octal escape not allowed in string literal")
			return false, false
		}
		n, base, max = 3, 8, 255
	case 'x':
		if quote.char == '"' {
			s.errf(offs, "hexadecimal escape not allowed in string literal")
			return false, false
		}
		s.next()
		n, base, max = 2, 16, 255
	case 'u':
		s.next()
		n, base, max = 4, 16, unicode.MaxRune
	case 'U':
		s.next()
		n, base, max = 8, 16, unicode.MaxRune
	default:
		msg := "unknown escape sequence"
		if s.ch < 0 {
			msg = "escape sequence not terminated"
		}
		s.errf(offs, msg)
		return false, false
	}

	var x uint32
	for n > 0 {
		d := uint32(digitVal(s.ch))
		if s.ch == '_' || d >= base {
			if s.ch < 0 {
				s.errf(s.offset, "escape sequence not terminated")
			} else {
				s.errf(s.offset, "illegal character %#U in escape sequence", s.ch)
			}
			return false, false
		}
		x = x*base + d
		s.next()
		n--
	}

	// TODO: this is valid JSON, so remove, but normalize and report an error
	// if for unmatched surrogate pairs .
	if x > max {
		s.errf(offs, "escape sequence is invalid Unicode code point")
		return false, false
	}

	return true, false
}

func (s *Scanner) scanString(offs int, quote quoteInfo, continuation bool) (token.Token, string) {
	// ", """, ', or ''' opening already consumed

	tok := token.STRING

	hasCR := false
	extra := 0
	// For multiline strings, the closing quotes must follow a newline
	// (with optional whitespace indentation).
	// For a new multiline string, the opening newline was already consumed,
	// so we start at a line boundary. For continuations after interpolation,
	// we resume mid-line.
	closeAllowed := false
	if !continuation {
		quote.startOffset = offs
		closeAllowed = quote.numChar == 3
	}
	lineStart := s.offset
	inQuotes := false // whether ch continues a run of unescaped quotes
	for {
		ch := s.ch
		chOffs := s.offset
		if (quote.numChar != 3 && ch == '\n') || ch < 0 {
			s.errf(offs, "string literal not terminated")
			lit := s.src[offs:s.offset]
			if hasCR {
				lit = stripCR(lit)
			}
			return tok, string(lit)
		}

		s.next()
		if quote.numChar != 3 || closeAllowed {
			if _, ok := s.consumeStringClose(ch, quote); ok {
				break
			}
		}
		// Carriage returns are stripped from multiline strings per the spec,
		// so they should not affect closeAllowed or whitespace tracking.
		if ch == '\r' && quote.numChar == 3 {
			hasCR = true
			continue
		}
		if quote.numChar == 3 {
			isQuote := ch == quote.char
			if isQuote && !inQuotes {
				s.recordQuoteRun(chOffs, quote)
			}
			inQuotes = isQuote
		}
		// Track the common whitespace prefix of non-empty content lines,
		// including lines consisting entirely of whitespace.
		// For newlines, len(ws) > 0 skips truly empty lines.
		if closeAllowed && ch != ' ' && ch != '\t' {
			ws := s.src[lineStart : s.offset-1]
			if ch == '\n' {
				// The carriage return of a CRLF line terminator is not
				// part of the line, so a line holding only CRLF is empty.
				ws = bytes.TrimSuffix(ws, []byte("\r"))
			}
			if ch != '\n' || len(ws) > 0 {
				if quote.minLineWS == nil {
					quote.minLineWS = ws
				} else {
					// Shrink minLineWS to the common prefix with ws.
					i := 0
					for i < len(quote.minLineWS) && i < len(ws) && quote.minLineWS[i] == ws[i] {
						i++
					}
					quote.minLineWS = quote.minLineWS[:i]
				}
			}
		}
		switch {
		case ch == '\n':
			closeAllowed = true
			lineStart = s.offset
		case quote.numChar == 3 && closeAllowed && (ch == ' ' || ch == '\t'):
			// preserve closeAllowed
		default:
			closeAllowed = false
		}
		if ch == '\\' {
			if _, interpolation := s.scanEscape(quote); interpolation {
				tok = token.INTERPOLATION
				extra = 1
				s.quoteStack = append(s.quoteStack, quote)
				break
			}
		}
	}
	lit := s.src[offs : s.offset+extra]
	if hasCR {
		lit = stripCR(lit)
	}
	if tok == token.STRING && quote.minLineWS != nil {
		closingWS := s.src[lineStart : s.offset-int(quote.numChar)-quote.numHash]
		if !bytes.HasPrefix(quote.minLineWS, closingWS) {
			s.errf(quote.startOffset, "non-matching whitespace for multiline string (expected %q, got %q)", closingWS, quote.minLineWS)
		}
	}
	return tok, string(lit)
}

// recordQuoteRun records the run of quotes at offs, in the text of a
// multiline literal, if it looks like the literal's closing delimiter:
// three or more quotes followed by the literal's #s. Such a run is text
// where the closing delimiter is not allowed, after other text on its line.
func (s *Scanner) recordQuoteRun(offs int, quote quoteInfo) {
	end := offs
	for end < len(s.src) && rune(s.src[end]) == quote.char {
		end++
	}
	if end-offs < 3 || len(s.src) < end+quote.numHash {
		return
	}
	for _, b := range s.src[end : end+quote.numHash] {
		if b != '#' {
			return
		}
	}
	s.quoteRuns = append(s.quoteRuns, s.file.Pos(offs, token.NoRelPos))
}

func (s *Scanner) consumeQuotes(quote rune, max int) (next rune, n int) {
	for ; n < max; n++ {
		if s.ch != quote {
			return s.ch, n
		}
		s.next()
	}
	return s.ch, n
}

func (s *Scanner) consumeStringClose(ch rune, quote quoteInfo) (next rune, atEnd bool) {
	if quote.char != ch {
		return ch, false
	}
	numChar := quote.numChar
	n := numChar + quote.numHash
	want := quote.char
	for i := 1; i < n; i++ {
		if i == numChar {
			want = '#'
		}
		if want != s.ch {
			return ch, false
		}
		ch = s.ch
		s.next()
	}
	return s.ch, true
}

func (s *Scanner) scanHashes(maxHash int) int {
	for i := range maxHash {
		if s.ch != '#' {
			return i
		}
		s.next()
	}
	return maxHash
}

// isEscapedLineEnd reports whether b, which follows a backslash in a
// multiline string, starts with optional spaces and tabs followed by a
// line terminator, LF or CRLF.
func isEscapedLineEnd(b []byte) bool {
	b = bytes.TrimLeft(b, " \t")
	return bytes.HasPrefix(b, []byte("\n")) || bytes.HasPrefix(b, []byte("\r\n"))
}

func stripCR(b []byte) []byte {
	c := make([]byte, len(b))
	i := 0
	for _, ch := range b {
		if ch != '\r' {
			c[i] = ch
			i++
		}
	}
	return c[:i]
}

// scanAttribute scans aa full attribute of the form @foo(str). An attribute
// is a lexical entry and as such whitespace is treated as normal characters
// within the attribute.
func (s *Scanner) scanAttribute() (tok token.Token, lit string) {
	offs := s.offset - 1 // @ already consumed

	s.scanIdentifier()

	if _, tok, _ := s.Scan(); tok == token.LPAREN {
		s.scanAttributeTokens(token.RPAREN)
	} else {
		s.errf(s.offset, "invalid attribute: expected '('")
	}
	return token.ATTRIBUTE, string(s.src[offs:s.offset])
}

func (s *Scanner) scanAttributeTokens(close token.Token) {
	for {
		switch _, tok, _ := s.Scan(); tok {
		case close:
			return
		case token.EOF:
			s.errf(s.offset, "attribute missing '%s'", close)
			return

		case token.INTERPOLATION:
			s.errf(s.offset, "interpolation not allowed in attribute")
			s.popInterpolation()
			s.recoverParen(1)
		case token.LPAREN:
			s.scanAttributeTokens(token.RPAREN)
		case token.LBRACE:
			s.scanAttributeTokens(token.RBRACE)
		case token.LBRACK:
			s.scanAttributeTokens(token.RBRACK)
		case token.RPAREN, token.RBRACK, token.RBRACE:
			s.errf(s.offset, "unexpected '%s'", tok)
		}
	}
}

// recoverParen is an approximate recovery mechanism to recover from invalid
// attributes.
func (s *Scanner) recoverParen(open int) {
	for {
		switch s.ch {
		case '\n', -1:
			return
		case '(':
			open++
		case ')':
			if open--; open == 0 {
				return
			}
		}
		s.next()
	}
}

func (s *Scanner) skipWhitespace(inc int) {
	for {
		switch s.ch {
		case ' ', '\t':
			s.spacesSinceLast += inc
		case '\n':
			s.linesSinceLast += inc
			if s.insertEOL {
				return
			}
		case '\r':
		default:
			return
		}
		s.next()
	}
}

// Helper functions for scanning multi-byte tokens such as >> += >>= .
// Different routines recognize different length tok_i based on matches
// of ch_i. If a token ends in '=', the result is tok1 or tok3
// respectively. Otherwise, the result is tok0 if there was no other
// matching character, or tok2 if the matching character was ch2.

func (s *Scanner) switch2(tok0, tok1 token.Token) token.Token {
	if s.ch == '=' {
		s.next()
		return tok1
	}
	return tok0
}

func (s *Scanner) popInterpolation() quoteInfo {
	quote := s.quoteStack[len(s.quoteStack)-1]
	s.quoteStack = s.quoteStack[:len(s.quoteStack)-1]
	return quote
}

// ResumeInterpolation resumes scanning of a string interpolation.
// It should be called when the final parenthesis (RPAREN) of an expression
// inside a string interpolation has been consumed, and returns
// the next literal segment of the interpolation string, including
// the closing parenthesis, and possible the opening parenthesis
// of the next interpolation expression if there is one.
func (s *Scanner) ResumeInterpolation() string {
	s.quoteRuns = s.quoteRuns[:0]
	quote := s.popInterpolation()
	_, str := s.scanString(s.offset-1, quote, true)
	return str
}

// Offset returns the current position offset.
func (s *Scanner) Offset() int {
	return s.offset
}

// hiddenScanner allows defining methods in Scanner that are hidden from
// public documentation.
type hiddenScanner = Scanner

// NOTE: this is an internal API and may change at any time without notice.
//
// SetExperiments sets the active per-file experiments that affect scanning.
// The parser calls this after parsing the file's leading experiment
// attributes. Until then, no experiments are active.
func (s *hiddenScanner) SetExperiments(experiments *cueexperiment.File) {
	s.experiments = experiments
}

// NOTE: this is an internal API and may change at any time without notice.
//
// QuoteRuns returns the position of each run of three or more unescaped
// quotes, followed by the literal's # characters, in the text of the
// multiline string or bytes literal, or fragment of an interpolation in
// one, that was scanned last: the quotes that look like its closing
// delimiter but are text, as they follow other text on their line. The
// result is valid until the next call to Scan or ResumeInterpolation.
func (s *hiddenScanner) QuoteRuns() []token.Pos {
	return s.quoteRuns
}

// Scan scans the next token and returns the token position, the token,
// and its literal string if applicable. The source end is indicated by
// EOF.
//
// If the returned token is a literal (IDENT, INT, FLOAT, IMAG, CHAR,
// STRING, INTERPOLATION) or COMMENT or ATTRIBUTE, the literal
// string has the corresponding value, but see below for more
// information on INTERPOLATION.
//
// If the returned token is a keyword, the literal string is the keyword.
//
// If the returned token is Comma, the corresponding
// literal string is "," if the comma was present in the source,
// and "\n" if the semicolon was inserted because of a newline or
// at EOF.
//
// If the returned token is ILLEGAL, the literal string is the
// offending character.
//
// In all other cases, Scan returns an empty literal string.
//
// For more tolerant parsing, Scan will return a valid token if
// possible even if a syntax error was encountered. Thus, even
// if the resulting token sequence contains no illegal tokens,
// a client may not assume that no error occurred. Instead it
// must check the scanner's ErrorCount or the number of calls
// of the error handler, if there was one installed.
//
// Scan adds line information to the file added to the file
// set with Init. Token positions are relative to that file
// and thus relative to the file set.
//
// # String Interpolations
//
// The INTERPOLATION token is treated somewhat specially, as the scanner
// does not itself determine the extent of the interpolation
// expressions.
//
// The scanner relies on the caller to read tokens after the literal
// string segments of the interpolation; when the caller has scanned the
// final parenthesis, it must call [Scanner.ResumeInterpolation], which
// returns the next segment of the interpolation, which may or may not
// itself be an interpolation (it's an interpolation iff the final
// character is an open-parenthesis).
//
// Note that the string literal associated with the INTERPOLATION token
// and the string returned by ResumeInterpolation contain the bounding
// parenthesis characters, even though they are also returned from the
// scanner as separate tokens.
//
// For example, scanning the following CUE
//
//	#"a\#(foo("c \(d)"))"#
//
// would produce the following tokens and literal values:
//
//	INTERPOLATION `#"a\#(`
//	LPAREN
//	IDENT `b`
//	LPAREN
//	IDENT `foo`
//	LPAREN
//	INTERPOLATION `"c \(`
//	IDENT `d`
//	RPAREN
//	ResumeInterpolation -> `)"`
//	RPAREN
//	RPAREN
//	ResumeInterpolation -> `)"#`
func (s *Scanner) Scan() (pos token.Pos, tok token.Token, lit string) {
	s.quoteRuns = s.quoteRuns[:0]
scanAgain:
	s.skipWhitespace(1)

	var rel token.RelPos
	switch {
	case s.linesSinceLast > 1:
		rel = token.NewSection
	case s.linesSinceLast == 1:
		rel = token.Newline
	case s.spacesSinceLast > 0:
		rel = token.Blank
	default:
		rel = token.NoSpace
	}
	// current token start
	offset := s.offset
	pos = s.file.Pos(offset, rel)
	hadComma := s.nextHasComma

	// determine token value
	insertEOL := false
	var quote quoteInfo
	switch ch := s.ch; {
	case '0' <= ch && ch <= '9':
		insertEOL = true
		tok, lit = s.scanNumber(false)
	case isLetter(ch), ch == '$', ch == '#':
		lit = s.scanFieldIdentifier(offset)
		if len(lit) > 1 {
			// keywords are longer than one letter - avoid lookup otherwise
			tok = token.Lookup(lit)
			insertEOL = true
			break
		}
		if ch != '#' || (s.ch != '\'' && s.ch != '"' && s.ch != '#') {
			tok = token.IDENT
			insertEOL = true
			break
		}
		quote.numHash = 1
		ch = s.ch
		fallthrough
	default:
		s.next() // always make progress
		switch ch {
		case -1:
			if s.insertEOL {
				s.insertEOL = false // EOF consumed
				return s.file.Pos(offset, token.Elided), token.COMMA, "\n"
			}
			tok = token.EOF
		case '_':
			if s.ch == '|' && s.rdOffset < len(s.src) && s.src[s.rdOffset] == '_' {
				s.next() // consume '|'
				s.next() // consume '_'
				tok = token.BOTTOM
				lit = "_|_"
			} else {
				tok = token.IDENT
				lit = s.scanFieldIdentifier(offset)
				if lit == "__" && s.ch == '#' {
					s.next() // consume '#'
					lit += "#" + s.scanIdentifier()
					s.errf(s.file.Offset(pos), "illegal token %q", lit)
					tok = token.ILLEGAL
				}
			}
			insertEOL = true

		case '\n':
			// we only reach here if s.insertComma was
			// set in the first place and exited early
			// from s.skipWhitespace()
			s.insertEOL = false // newline consumed
			p := s.file.Pos(offset, token.Elided)
			s.skipWhitespace(1)
			// Don't elide comma before a ',' or ':' to ensure JSON
			// conformance. Note that cue fmt should immediately undo those.
			if s.ch == ',' || s.ch == ':' {
				return s.Scan()
			}
			return p, token.COMMA, "\n"

		case '#':
			for quote.numHash++; s.ch == '#'; quote.numHash++ {
				s.next()
			}
			ch = s.ch
			if ch != '\'' && ch != '"' {
				break
			}
			s.next()
			fallthrough
		case '"', '\'':
			insertEOL = true
			quote.char = ch
			quote.numChar = 1
			offs := s.offset - 1 - quote.numHash
			switch _, n := s.consumeQuotes(ch, 2); n {
			case 0:
				quote.numChar = 1
				tok, lit = s.scanString(offs, quote, false)
			case 1:
				// When the string is surrounded by hashes,
				// a single leading quote is OK (and part of the string)
				// e.g. #""hello""#
				// unless it's succeeded by the correct number of terminating
				// hash characters
				// e.g. ##""##
				if n := s.scanHashes(quote.numHash); n == quote.numHash {
					// It's the empty string.
					tok, lit = token.STRING, string(s.src[offs:s.offset])
				} else {
					tok, lit = s.scanString(offs, quote, false)
				}
			case 2:
				// A raw string with three consecutive quote characters may
				// still be a single-line string whose content is a single
				// quote, e.g. #"""# or ##"""##. This is not covered by the
				// language spec but matches Swift's behavior, which we adopt
				// to keep the scanner aligned with cue/literal's parser.
				if quote.numHash > 0 {
					if n := s.scanHashes(quote.numHash); n == quote.numHash {
						tok, lit = token.STRING, string(s.src[offs:s.offset])
						break
					}
				}
				quote.numChar = 3
				switch s.ch {
				case '\n':
					s.next()
					tok, lit = s.scanString(offs, quote, false)
				case '\r':
					s.next()
					if s.ch == '\n' {
						s.next()
						tok, lit = s.scanString(offs, quote, false)
						break
					}
					fallthrough
				default:
					s.errf(offs, "expected newline after multiline quote %s",
						s.src[offs:s.offset])
					tok, lit = token.STRING, string(s.src[offs:s.offset])
				}
			}
		case '@':
			insertEOL = true
			tok, lit = s.scanAttribute()
		case ':':
			tok = token.COLON
		case ';':
			tok = token.SEMICOLON
			insertEOL = true
		case '?':
			tok = token.OPTION
			insertEOL = true
		case '~':
			tok = token.TILDE
		case '.':
			if '0' <= s.ch && s.ch <= '9' {
				insertEOL = true
				tok, lit = s.scanNumber(true)
			} else if s.ch == '.' {
				s.next()
				if s.ch == '.' {
					s.next()
					tok = token.ELLIPSIS
					insertEOL = true
				} else {
					s.errf(s.file.Offset(pos), "illegal token '..'; expected '.'")
				}
			} else {
				tok = token.PERIOD
			}
		case ',':
			tok = token.COMMA
			lit = ","
			s.nextHasComma = true
		case '(':
			tok = token.LPAREN
		case ')':
			insertEOL = true
			tok = token.RPAREN
		case '[':
			tok = token.LBRACK
		case ']':
			insertEOL = true
			tok = token.RBRACK
		case '{':
			tok = token.LBRACE
		case '}':
			insertEOL = true
			tok = token.RBRACE
		case '+':
			tok = token.ADD // Consider ++ for list concatenate.
		case '-':
			if s.ch == '>' && s.experiments != nil && s.experiments.Functions {
				s.next()
				tok = token.RARROW
			} else {
				tok = token.SUB
			}
		case '*':
			tok = token.MUL
		case '/':
			if s.ch == '/' {
				// comment
				if s.insertEOL {
					// reset position to the beginning of the comment
					s.ch = '/'
					s.offset = s.file.Offset(pos)
					s.rdOffset = s.offset + 1
					s.insertEOL = false // newline consumed
					return s.file.Pos(offset, token.Elided), token.COMMA, "\n"
				}
				comment := s.scanComment()
				if s.mode&ScanComments == 0 {
					// skip comment
					s.insertEOL = false // newline consumed
					goto scanAgain
				}
				tok = token.COMMENT
				lit = comment
			} else {
				tok = token.QUO
			}
		// We no longer use %, but seems like a useful token to use for
		// something else at some point.
		// case '%':
		case '<':
			if s.ch == '-' {
				s.next()
				tok = token.ARROW
			} else {
				tok = s.switch2(token.LSS, token.LEQ)
			}
		case '>':
			tok = s.switch2(token.GTR, token.GEQ)
		case '=':
			if s.ch == '~' {
				s.next()
				tok = token.MAT
			} else {
				tok = s.switch2(token.BIND, token.EQL)
			}
		case '!':
			if s.ch == '~' {
				s.next()
				tok = token.NMAT
			} else {
				tok = s.switch2(token.NOT, token.NEQ)
			}
		case '&':
			switch s.ch {
			case '&':
				s.next()
				tok = token.LAND
			default:
				tok = token.AND
			}
		case '|':
			if s.ch == '|' {
				s.next()
				tok = token.LOR
			} else {
				tok = token.OR
			}
		default:
			switch ch {
			case bom:
				s.errf(s.file.Offset(pos), "illegal byte order mark")
			case '“', '”':
				// Report an informative error for curly quotation marks,
				// which are easily introduced via copy and paste.
				s.errf(s.file.Offset(pos), "curly quotation mark %q (use neutral %q)", ch, '"')
			case '‘', '’':
				s.errf(s.file.Offset(pos), "curly quotation mark %q (use neutral %q)", ch, '\'')
			default:
				s.errf(s.file.Offset(pos), "illegal character %#U", ch)
			}
			insertEOL = s.insertEOL // preserve insertSemi info
			tok = token.ILLEGAL
			lit = string(ch)
		}
	}
	if s.mode&DontInsertCommas == 0 {
		s.insertEOL = insertEOL
	}

	// Mark all tokens as scanned (produced by the scanner, not programmatic).
	pos = pos.WithScanned(true)

	// Apply the HasComma bit to the first non-comment token after an
	// explicit comma. Comments between a comma and the next token must
	// not consume the bit.
	if hadComma && tok != token.COMMENT {
		pos = pos.WithComma(true)
		s.nextHasComma = false
	}

	s.linesSinceLast = 0
	s.spacesSinceLast = 0
	return
}
