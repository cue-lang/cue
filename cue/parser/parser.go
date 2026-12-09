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

package parser

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/errors"
	"cuelang.org/go/cue/literal"
	"cuelang.org/go/cue/scanner"
	"cuelang.org/go/cue/token"
	"cuelang.org/go/internal"
	"cuelang.org/go/internal/cueexperiment"
	"cuelang.org/go/internal/cueversion"
	"cuelang.org/go/internal/mod/semver"
)

// The parser structure holds the parser's internal state.
type parser struct {
	file    *token.File
	errors  errors.Error
	scanner scanner.Scanner

	expAttrs    []*ast.Attribute   // @experiment file attributes
	experiments cueexperiment.File // none until setExperiments succeeds; the scanner may point to it

	// versionAttr is the file's @version attribute, if it has one in the
	// right place, and fileVersion the language version it declares.
	versionAttr *ast.Attribute
	fileVersion string
	fileAttrs   int // number of file attributes read so far

	// Tracing/debugging
	cfg       Config
	trace     bool // == (cfg.Mode & Trace != 0)
	panicking bool // set if we are bailing out due to too many errors.
	indent    int  // indentation used for tracing output

	// Comments
	leadComment  *ast.CommentGroup
	comments     *commentState
	freeComments *commentState // [commentState] values to reuse, linked by parent

	// Next token, filled by [parser.next0].
	pos token.Pos   // token position
	tok token.Token // one token look-ahead
	lit string      // token literal
	end int         // offset immediately after the token

	// Token after next, filled by [parser.peek].
	peekToken struct {
		scanned bool

		pos token.Pos
		tok token.Token
		lit string
		end int
	}

	// Error recovery
	// (used to limit the number of calls to sync... functions
	// w/o making scanning progress - avoids potential endless
	// loops across multiple parser functions during error recovery)
	syncPos token.Pos // last synchronization position
	syncCnt int       // number of calls to sync... functions without progress

	// Non-syntactic parser control
	exprLev int // < 0: in control clause, >= 0: in expression

	// inLookahead is set while speculatively scanning ahead with a copy of
	// the scanner. Scan errors are suppressed while it is set: the real
	// parse re-scans the same tokens and reports any errors.
	inLookahead bool

	// noFuncSyntaxBefore is the offset of the ")" closing the last "func"
	// call that [parser.disabledFuncSyntaxAhead] scanned without finding a
	// ")" followed by "->" or ":", so no "func" before it starts function
	// syntax either. It keeps nested calls from scanning the same tokens
	// once per level.
	noFuncSyntaxBefore int

	// nestLevel tracks and limits the expression nesting depth during
	// parsing. See [maxNestLevel].
	nestLevel int

	// chainLevel tracks and limits the nesting depth of syntax built
	// iteratively during parsing. See [maxChainLevel].
	chainLevel int

	// closers holds the closing tokens of the enclosing constructs being
	// parsed, innermost last, for error recovery. See [parser.pushCloser].
	closers []token.Token
}

func (p *parser) init(filename string, src []byte, opts []Option) {
	p.cfg = NewConfig().Apply(opts...)
	p.file = token.NewFile(filename, -1, len(src))

	var m scanner.Mode
	if p.cfg.Mode&ParseComments != 0 {
		m = scanner.ScanComments
	}
	eh := func(pos token.Pos, msg string, args []interface{}) {
		if p.inLookahead {
			return
		}
		p.errf(pos, msg, args...)
	}
	p.scanner.Init(p.file, src, eh, m)

	p.trace = p.cfg.Mode&Trace != 0 // for convenience (p.trace is used frequently)

	p.comments = p.allocCommentState()
	p.comments.pos = -1

	p.next()
}

// versionAtLeast reports whether the file's language version is at least v.
// An absent version (empty string) is treated as the latest version.
func (p *parser) versionAtLeast(v string) bool {
	fv := p.experiments.LanguageVersion()
	return fv == "" || semver.Compare(fv, v) >= 0
}

type commentState struct {
	parent *commentState // or the next free state, for one which is free
	groups []*ast.CommentGroup

	// lists are not attached to nodes themselves. Enclosed expressions may
	// miss a comment due to commas and line termination. closeLists ensures
	// that comments will be passed to someone.
	isList    int
	lastChild ast.Node

	pos     int8
	lastPos int8
}

// commentChunkSize is the number of comment states which are allocated at
// once, as a parse needs one for each level of nesting.
const commentChunkSize = 8

func (p *parser) allocCommentState() *commentState {
	if p.freeComments == nil {
		chunk := new([commentChunkSize]commentState)
		for i := range chunk {
			chunk[i].parent = p.freeComments
			p.freeComments = &chunk[i]
		}
	}
	c := p.freeComments
	p.freeComments, c.parent = c.parent, nil
	return c
}

func (p *parser) freeCommentState(c *commentState) {
	// Ensure no pointers remain, which can hold onto memory, other than
	// the link to the next free state. We only reuse the groups slice capacity.
	*c = commentState{parent: p.freeComments, groups: c.groups[:0]}
	p.freeComments = c
}

// openComments reserves the next doc comment for the caller and flushes
func (p *parser) openComments() *commentState {
	child := p.allocCommentState()
	child.parent = p.comments
	if c := p.comments; c != nil && c.isList > 0 {
		if c.lastChild != nil {
			var groups []*ast.CommentGroup
			for _, cg := range c.groups {
				if cg.Position == 0 {
					groups = append(groups, cg)
				}
			}
			groups = append(groups, ast.Comments(c.lastChild)...)
			for _, cg := range c.groups {
				if cg.Position != 0 {
					cg.Position = c.lastPos
					groups = append(groups, cg)
				}
			}
			ast.SetComments(c.lastChild, groups)
		} else {
			// attach before next
			for _, cg := range c.groups {
				cg.Position = 0
			}
			child.groups = append(child.groups, c.groups...)
		}
		c.groups = c.groups[:0]
	}
	if p.leadComment != nil {
		child.groups = append(child.groups, p.leadComment)
		p.leadComment = nil
	}
	p.comments = child
	return child
}

// openList is used to treat a list of comments as a single comment
// position in a production.
func (p *parser) openList() {
	if p.comments.isList > 0 {
		p.comments.isList++
		return
	}
	c := p.allocCommentState()
	c.parent = p.comments
	c.isList = 1
	p.comments = c
}

func (c *commentState) add(g *ast.CommentGroup) {
	g.Position = c.pos
	c.groups = append(c.groups, g)
}

func (p *parser) closeList() {
	c := p.comments
	if c.lastChild != nil {
		for _, cg := range c.groups {
			cg.Position = c.lastPos
			ast.AddComment(c.lastChild, cg)
		}
		c.groups = c.groups[:0]
	}
	switch c.isList--; {
	case c.isList < 0:
		if !p.panicking {
			err := errors.Newf(p.pos, "unmatched close list")
			p.errors = errors.Append(p.errors, err)
			p.panicking = true
			panic(err)
		}
	case c.isList == 0:
		parent := c.parent
		if len(c.groups) > 0 {
			parent.groups = append(parent.groups, c.groups...)
		}
		parent.pos++
		p.comments = parent
		p.freeCommentState(c)
	}
}

func (c *commentState) closeNode(p *parser, n ast.Node) ast.Node {
	if p.comments != c {
		if !p.panicking {
			err := errors.Newf(p.pos, "unmatched comments")
			p.errors = errors.Append(p.errors, err)
			p.panicking = true
			panic(err)
		}
		return n
	}
	p.comments = c.parent
	if c.parent != nil {
		c.parent.lastChild = n
		c.parent.lastPos = c.pos
		c.parent.pos++
	}
	for _, cg := range c.groups {
		if n != nil {
			if cg != nil {
				ast.AddComment(n, cg)
			}
		}
	}
	p.freeCommentState(c)
	return n
}

func (c *commentState) closeExpr(p *parser, n ast.Expr) ast.Expr {
	c.closeNode(p, n)
	return n
}

func (c *commentState) closeClause(p *parser, n ast.Clause) ast.Clause {
	c.closeNode(p, n)
	return n
}

// ----------------------------------------------------------------------------
// Parsing support

func (p *parser) printTrace(a ...interface{}) {
	const dots = ". . . . . . . . . . . . . . . . . . . . . . . . . . . . . . . . "
	const n = len(dots)
	pos := p.file.Position(p.pos)
	fmt.Printf("%5d:%3d: ", pos.Line, pos.Column)
	i := 2 * p.indent
	for i > n {
		fmt.Print(dots)
		i -= n
	}
	// i <= n
	fmt.Print(dots[0:i])
	fmt.Println(a...)
}

func trace(p *parser, msg string) *parser {
	p.printTrace(msg, "(")
	p.indent++
	return p
}

// Usage pattern: defer un(trace(p, "..."))
func un(p *parser) {
	p.indent--
	p.printTrace(")")
}

// maxNestLevel is the deepest expression nesting the parser accepts. Input
// nested more deeply is rejected rather than recursed into any further.
const maxNestLevel = 10_000

// pushCloser records that the construct being parsed ends with tok,
// until the matching call to [parser.popCloser].
func (p *parser) pushCloser(tok token.Token) {
	p.closers = append(p.closers, tok)
}

func (p *parser) popCloser() {
	p.closers = p.closers[:len(p.closers)-1]
}

// atCloser reports whether the current token closes the innermost
// enclosing construct.
func (p *parser) atCloser() bool {
	n := len(p.closers)
	return n > 0 && p.tok == p.closers[n-1]
}

// incNestLevel increments the parser's nesting depth, bailing out with an
// error once it grows past [maxNestLevel]. It pairs with [decNestLevel] in the
// same way as [trace] and [un]: defer decNestLevel(incNestLevel(p)).
func incNestLevel(p *parser) *parser {
	p.nestLevel++
	if p.nestLevel > maxNestLevel {
		p.panicking = true
		p.errf(p.pos, "expression exceeds maximum nesting depth of %d", maxNestLevel)
		panic("expression too deeply nested")
	}
	return p
}

// decNestLevel decrements the parser's nesting depth. See [incNestLevel].
func decNestLevel(p *parser) {
	p.nestLevel--
}

// maxChainLevel is the deepest nesting the parser accepts from syntax which
// it builds iteratively, such as chained fields like a: b: c: 1 or binary
// expressions like 1+2+3. As these do not grow the parser's stack, they may
// nest further than [maxNestLevel], but must still be bounded so that
// recursive walks of the resulting syntax tree do not overflow the stack.
const maxChainLevel = 100_000

// incChainLevel increments the parser's chain depth, bailing out with an
// error once it grows past [maxChainLevel]. Callers subtract the levels
// they added from p.chainLevel once they are done.
func incChainLevel(p *parser) {
	p.chainLevel++
	if p.chainLevel > maxChainLevel {
		p.panicking = true
		p.errf(p.pos, "expression exceeds maximum nesting depth of %d", maxChainLevel)
		panic("expression too deeply nested")
	}
}

// Advance to the next
func (p *parser) next0() {
	// Because of one-token look-ahead, print the previous token
	// when tracing as it provides a more readable output. The
	// very first token (!p.pos.IsValid()) is not initialized
	// (it is ILLEGAL), so don't print it .
	if p.trace && p.pos.IsValid() {
		s := p.tok.String()
		switch {
		case p.tok.IsLiteral():
			p.printTrace(s, p.lit)
		case p.tok.IsOperator(), p.tok.IsKeyword():
			p.printTrace("\"" + s + "\"")
		default:
			p.printTrace(s)
		}
	}

	// We had peeked one token, effectively scanning it early; use it now.
	if p.peekToken.scanned {
		p.pos, p.tok, p.lit, p.end = p.peekToken.pos, p.peekToken.tok, p.peekToken.lit, p.peekToken.end
		p.peekToken.scanned = false
		return
	}

	p.pos, p.tok, p.lit = p.scanner.Scan()
	p.end = p.scanner.Offset()
}

// peek scans one more token as a look-ahead and stores it in [parser.peekToken].
// Peeking multiple tokens ahead is not supported.
func (p *parser) peek() {
	if p.peekToken.scanned {
		panic("can only peek one token at a time")
	}
	p.peekToken.pos, p.peekToken.tok, p.peekToken.lit = p.scanner.Scan()
	p.peekToken.end = p.scanner.Offset()
	p.peekToken.scanned = true
}

// litLen returns the length of the current token in the source.
func (p *parser) litLen() int {
	return p.end - p.pos.Offset()
}

// Consume a comment and return it and the line on which it ends.
func (p *parser) consumeComment() (comment *ast.Comment, endline int) {
	endline = p.file.Line(p.pos)

	comment = &ast.Comment{Slash: p.pos, Text: p.lit}
	p.next0()

	return
}

// Consume a group of adjacent comments, add it to the parser's
// comments list, and return it together with the line at which
// the last comment in the group ends. A non-comment token or n
// empty lines terminate a comment group.
func (p *parser) consumeCommentGroup(prevLine, n int) (comments *ast.CommentGroup, endline int) {
	var list []*ast.Comment
	var rel token.RelPos
	endline = p.file.Line(p.pos)
	switch endline - prevLine {
	case 0:
		rel = token.Blank
	case 1:
		rel = token.Newline
	default:
		rel = token.NewSection
	}
	for p.tok == token.COMMENT && p.file.Line(p.pos) <= endline+n {
		var comment *ast.Comment
		comment, endline = p.consumeComment()
		list = append(list, comment)
	}

	cg := &ast.CommentGroup{List: list}
	ast.SetRelPos(cg, rel)
	comments = cg
	return
}

// Advance to the next non-comment  In the process, collect
// any comment groups encountered, and refield the last lead and
// line comments.
//
// A lead comment is a comment group that starts and ends in a
// line without any other tokens and that is followed by a non-comment
// token on the line immediately after the comment group.
//
// A line comment is a comment group that follows a non-comment
// token on the same line, and that has no tokens after it on the line
// where it ends.
//
// Lead and line comments may be considered documentation that is
// stored in the AST.
func (p *parser) next() {
	// A leadComment may not be consumed if it leads an inner token of a node.
	if p.leadComment != nil {
		p.comments.add(p.leadComment)
	}
	p.leadComment = nil
	prev := p.pos
	p.next0()
	p.comments.pos++

	if p.tok == token.COMMENT {
		var comment *ast.CommentGroup
		var endline int

		currentLine := p.file.Line(p.pos)
		prevLine := p.file.Line(prev)
		if prevLine == currentLine {
			// The comment is on same line as the previous token; it
			// cannot be a lead comment but may be a line comment.
			comment, endline = p.consumeCommentGroup(prevLine, 0)
			if p.file.Line(p.pos) != endline || p.tok == token.EOF {
				// The next token is on a different line, or there is
				// none, thus the last comment group is a line comment.
				comment.Line = true
			}
		}

		// consume successor comments, if any
		endline = -1
		for p.tok == token.COMMENT {
			if comment != nil {
				p.comments.add(comment)
			}
			comment, endline = p.consumeCommentGroup(prevLine, 1)
			prevLine = currentLine
			currentLine = p.file.Line(p.pos)

		}

		if endline+1 == p.file.Line(p.pos) && p.tok != token.EOF {
			// The next token is following on the line immediately after the
			// comment group, thus the last comment group is a lead comment.
			comment.Doc = true
			p.leadComment = comment
		} else {
			p.comments.add(comment)
		}
	}
}

func (p *parser) errf(pos token.Pos, msg string, args ...interface{}) {
	// ePos := p.file.Position(pos)
	ePos := pos

	// If AllErrors is not set, discard errors reported on the same line
	// as the last recorded error and stop parsing if there are more than
	// 10 errors.
	if p.cfg.Mode&AllErrors == 0 {
		errors := errors.Errors(p.errors)
		n := len(errors)
		if n > 0 && errors[n-1].Position().Line() == ePos.Line() {
			return // discard - likely a spurious error
		}
		if n > 10 {
			p.panicking = true
			panic("too many errors")
		}
	}

	p.errors = errors.Append(p.errors, errors.Newf(ePos, msg, args...))
}

func (p *parser) errorExpected(pos token.Pos, obj string) {
	if pos != p.pos {
		p.errf(pos, "expected %s", obj)
		return
	}
	// the error happened at the current position;
	// make the error message more specific
	if p.tok == token.COMMA && p.lit == "\n" {
		p.errf(pos, "expected %s, found newline", obj)
		return
	}

	if p.tok.IsLiteral() {
		p.errf(pos, "expected %s, found '%s' %s", obj, p.tok, p.lit)
	} else {
		p.errf(pos, "expected %s, found '%s'", obj, p.tok)
	}
}

func (p *parser) expect(tok token.Token) token.Pos {
	pos := p.pos
	if p.tok != tok {
		p.errorExpected(pos, "'"+tok.String()+"'")
		pos = token.NoPos
	}
	p.next() // make progress
	return pos
}

// expectClosing is like expect but provides a better error message
// for the common case of a missing comma before a newline.
func (p *parser) expectClosing(tok token.Token, context string) token.Pos {
	if p.tok != tok && p.tok == token.COMMA && p.lit == "\n" {
		p.errf(p.pos, "missing ',' before newline in %s", context)
		p.next()
	}
	return p.expect(tok)
}

func (p *parser) expectComma() {
	switch p.tok {
	case token.COMMA:
		p.next()
	// the comma is optional before a closing ')', ']', '}', or newline
	case token.RPAREN, token.RBRACE, token.EOF:
	default:
		p.errorExpected(p.pos, "','")
		syncExpr(p)
	}
}

func (p *parser) atComma(context string, follow ...token.Token) bool {
	if p.tok == token.COMMA {
		return true
	}
	if slices.Contains(follow, p.tok) {
		return false
	}
	// TODO: find a way to detect crossing lines now we don't have a semi.
	if p.lit == "\n" {
		p.errf(p.pos, "missing ',' before newline")
	} else {
		p.errf(p.pos, "missing ',' in %s", context)
	}
	return true // "insert" comma and continue
}

// syncExpr advances to the next field in a field list.
// Used for synchronization after an error.
func syncExpr(p *parser) {
	for {
		switch p.tok {
		case token.COMMA:
			// Return only if parser made some progress since last
			// sync or if it has not reached 10 sync calls without
			// progress. Otherwise consume at least one token to
			// avoid an endless parser loop (it is possible that
			// both parseOperand and parseStmt call syncStmt and
			// correctly do not advance, thus the need for the
			// invocation limit p.syncCnt).
			if p.pos == p.syncPos && p.syncCnt < 10 {
				p.syncCnt++
				return
			}
			if p.syncPos.Compare(p.pos) < 0 {
				p.syncPos = p.pos
				p.syncCnt = 0
				return
			}
			// Reaching here indicates a parser bug, likely an
			// incorrect token list in this function, but it only
			// leads to skipping of possibly correct code if a
			// previous error is present, and thus is preferred
			// over a non-terminating parse.
		case token.EOF:
			return
		}
		p.next()
	}
}

// ----------------------------------------------------------------------------
// Identifiers

func (p *parser) parseIdent() *ast.Ident {
	c := p.openComments()
	name := p.lit
	pos := p.expect(token.IDENT)
	if !pos.IsValid() {
		name = "_"
	}
	ident := &ast.Ident{NamePos: pos, Name: name}
	c.closeNode(p, ident)
	return ident
}

// checkDeclIdent validates that an identifier is not a reserved
// double-underscore identifier. Use this when an identifier is being declared.
func (p *parser) checkDeclIdent(ident *ast.Ident) {
	if strings.HasPrefix(ident.Name, "__") {
		p.errf(ident.NamePos, "identifiers starting with '__' are reserved")
	}
}

// parseIdentDecl parses an identifier and validates that it's not a reserved
// double-underscore identifier. Use this for identifier declarations.
func (p *parser) parseIdentDecl() *ast.Ident {
	ident := p.parseIdent()
	p.checkDeclIdent(ident)
	return ident
}

func (p *parser) parseKeyIdent() *ast.Ident {
	c := p.openComments()
	pos := p.pos
	name := p.lit
	p.next()
	ident := &ast.Ident{NamePos: pos, Name: name}
	c.closeNode(p, ident)
	return ident
}

// ----------------------------------------------------------------------------
// Expressions

// parseOperand returns an expression.
// Callers must verify the result.
func (p *parser) parseOperand() (expr ast.Expr) {
	if p.trace {
		defer un(trace(p, "Operand"))
	}

	switch p.tok {
	case token.IDENT:
		if p.lit == "#" {
			if x := p.parseClosedLiteral(); x != nil {
				return x
			}
		}
		ident := p.parseIdent()
		// Check for optional reference marker (?)
		// Don't consume ? if it's followed by : (that's a field constraint, not optional reference)
		if p.tok == token.OPTION {
			// Peek ahead to see if this is a field constraint (foo?: value)
			p.peek()
			if p.peekToken.tok != token.COLON {
				return p.wrapOptional(ident, p.tok)
			}
		}
		return ident

	case token.LBRACE:
		return p.parseStruct()

	case token.LBRACK:
		return p.parseList()

	case token.FUNC:
		if p.functionsEnabled() {
			return p.parseFunc()
		}
		if p.disabledFuncSyntaxAhead() {
			p.errf(p.pos, "function syntax requires @experiment(functions)")
			// Recover by parsing the function literal as if the experiment
			// were enabled, including any "->" tokens. The experiment is left
			// enabled in the scanner: the file failed already, and any further
			// function syntax is best recovered the same way.
			p.scanner.SetExperiments(p.scannerExperiments(true))
			return p.parseFunc()
		}
		return p.parseKeyIdent()

	case token.BOTTOM:
		c := p.openComments()
		x := &ast.BottomLit{Bottom: p.pos}
		p.next()
		return c.closeExpr(p, x)

	case token.NULL, token.TRUE, token.FALSE, token.INT, token.FLOAT, token.STRING:
		c := p.openComments()
		x := &ast.BasicLit{ValuePos: p.pos, ValueLen: p.litLen(), Kind: p.tok, Value: p.lit}
		if x.Kind == token.STRING {
			p.checkMultilineQuotes(x.Value)
		}
		p.next()
		return c.closeExpr(p, x)

	case token.INTERPOLATION:
		return p.parseInterpolation()

	case token.LPAREN:
		c := p.openComments()
		defer func() { c.closeNode(p, expr) }()
		lparen := p.pos
		p.next()
		p.pushCloser(token.RPAREN)
		defer p.popCloser()
		p.exprLev++
		p.openList()
		x := p.parseRHS() // types may be parenthesized: (some type)
		p.closeList()
		p.exprLev--
		rparen := p.expect(token.RPAREN)
		return &ast.ParenExpr{
			Lparen: lparen,
			X:      x,
			Rparen: rparen,
		}

	default:
		if p.tok.IsKeyword() {
			return p.parseKeyIdent()
		}
	}

	// we have an error
	c := p.openComments()
	pos := p.pos
	p.errorExpected(pos, "operand")
	syncExpr(p)
	return c.closeExpr(p, &ast.BadExpr{From: pos, To: p.pos})
}

func (p *parser) parseIndexOrSlice(x ast.Expr) (expr ast.Expr) {
	if p.trace {
		defer un(trace(p, "IndexOrSlice"))
	}

	c := p.openComments()
	defer func() { c.closeNode(p, expr) }()
	c.pos = 1

	const N = 2
	lbrack := p.expect(token.LBRACK)
	p.pushCloser(token.RBRACK)
	defer p.popCloser()

	p.exprLev++
	var index [N]ast.Expr
	var colons [N - 1]token.Pos
	if p.tok == token.RBRACK {
		// An empty index is not permitted; accept it for parsing
		// tolerance, but complain.
		p.errorExpected(p.pos, "operand")
		index[0] = &ast.BadExpr{From: p.pos, To: p.pos}
	} else if p.tok != token.COLON {
		index[0] = p.parseRHS()
	}
	nColons := 0
	for p.tok == token.COLON && nColons < len(colons) {
		colons[nColons] = p.pos
		nColons++
		p.next()
		if p.tok != token.COLON && p.tok != token.RBRACK && p.tok != token.EOF {
			index[nColons] = p.parseRHS()
		}
	}
	if nColons == 0 && p.tok == token.COMMA {
		p.next()
	}
	p.exprLev--
	rbrack := p.expect(token.RBRACK)

	if nColons > 0 {
		return &ast.SliceExpr{
			X:      x,
			Lbrack: lbrack,
			Low:    index[0],
			High:   index[1],
			Rbrack: rbrack,
		}
	}

	result := &ast.IndexExpr{
		X:      x,
		Lbrack: lbrack,
		Index:  index[0],
		Rbrack: rbrack,
	}
	return p.wrapOptional(result, p.tok)
}

func (p *parser) wrapOptional(x ast.Expr, tok token.Token) ast.Expr {
	if tok == token.OPTION {
		pos := p.pos
		p.next()
		return &ast.PostfixExpr{X: x, Op: token.OPTION, OpPos: pos}
	}
	return x
}

func (p *parser) parseCallOrConversion(fun ast.Expr) (expr *ast.CallExpr) {
	if p.trace {
		defer un(trace(p, "CallOrConversion"))
	}
	c := p.openComments()
	defer func() { c.closeNode(p, expr) }()

	p.openList()
	defer p.closeList()

	lparen := p.expect(token.LPAREN)
	p.pushCloser(token.RPAREN)
	defer p.popCloser()

	p.exprLev++
	var list []ast.Expr
	var labels []ast.Label
	var ellipsis token.Pos
	seenLabel := false
	for p.tok != token.RPAREN && p.tok != token.EOF {
		if p.tok == token.ELLIPSIS {
			// A trailing "..." marks a partial application and must be the
			// last element of the argument list.
			if !p.functionsEnabled() {
				p.errf(p.pos, "partial application requires @experiment(functions)")
			}
			ellipsis = p.pos
			p.next()
			if p.tok == token.COMMA {
				p.next()
			}
			break
		}
		label := p.parseCallArgLabel()
		if label != nil {
			seenLabel = true
		} else if seenLabel {
			p.errf(p.pos, "positional argument after labeled argument")
		}
		list = append(list, p.parseRHS()) // builtins may expect a type: make(some type, ...)
		if label != nil || labels != nil {
			if labels == nil {
				labels = make([]ast.Label, len(list)-1)
			}
			labels = append(labels, label)
		}
		if !p.atComma("argument list", token.RPAREN) {
			break
		}
		p.next()
	}
	p.exprLev--
	rparen := p.expectClosing(token.RPAREN, "argument list")

	return &ast.CallExpr{
		Fun:       fun,
		Lparen:    lparen,
		Args:      list,
		ArgLabels: labels,
		Ellipsis:  ellipsis,
		Rparen:    rparen,
	}
}

func (p *parser) parseCallArgLabel() ast.Label {
	if p.tok != token.IDENT {
		return nil
	}
	p.peek()
	if p.peekToken.tok != token.COLON {
		return nil
	}
	if !p.functionsEnabled() {
		p.errf(p.pos, "labeled arguments require @experiment(functions)")
	}
	label := p.parseIdent()
	// Mirror the parameter name restrictions of function signatures; see
	// checkFuncParamName.
	switch {
	case internal.IsDef(label.Name):
		p.errf(label.NamePos, "definitions are not allowed as argument labels")
	case label.Name == "_":
		p.errf(label.NamePos, "_ is not allowed as an argument label")
	}
	p.expect(token.COLON)
	return label
}

// TODO: inline this function in parseFieldList once we no longer user comment
// position information in parsing.
func (p *parser) consumeDeclComma() {
	if p.atComma("struct literal", token.RBRACE, token.EOF) {
		p.next()
	}
}

func (p *parser) parseFieldList() (list []ast.Decl) {
	if p.trace {
		defer un(trace(p, "FieldList"))
	}
	p.openList()
	defer p.closeList()

	for p.tok != token.RBRACE && p.tok != token.EOF {
		switch p.tok {
		case token.ATTRIBUTE:
			list = append(list, p.parseAttribute(false))
			p.consumeDeclComma()

		case token.ELLIPSIS:
			c := p.openComments()
			ellipsis := &ast.Ellipsis{Ellipsis: p.pos}
			p.next()
			c.closeNode(p, ellipsis)
			list = append(list, ellipsis)
			p.consumeDeclComma()

		default:
			list = append(list, p.parseField())
		}

		// TODO: handle next comma here, after disallowing non-colon separator
		// and we have eliminated the need comment positions.
	}

	return
}

func (p *parser) parseLetDecl() (decl ast.Decl, ident *ast.Ident) {
	if p.trace {
		defer un(trace(p, "Field"))
	}

	c := p.openComments()

	letPos := p.expect(token.LET)
	if p.tok != token.IDENT {
		c.closeNode(p, ident)
		return nil, &ast.Ident{
			NamePos: letPos,
			Name:    "let",
		}
	}
	defer func() { c.closeNode(p, decl) }()

	ident = p.parseIdentDecl()
	assign := p.expect(token.BIND)
	expr := p.parseRHS()

	p.consumeDeclComma()

	return &ast.LetClause{
		Let:   letPos,
		Ident: ident,
		Equal: assign,
		Expr:  expr,
	}, nil
}

func (p *parser) parseComprehension() (decl ast.Decl, ident *ast.Ident) {
	if p.trace {
		defer un(trace(p, "Comprehension"))
	}

	c := p.openComments()
	defer func() { c.closeNode(p, decl) }()

	tok := p.tok
	pos := p.pos
	clauses, fc := p.parseComprehensionClauses()
	if fc != nil {
		ident = &ast.Ident{
			NamePos: pos,
			Name:    tok.String(),
		}
		fc.closeNode(p, ident)
		return nil, ident
	}

	sc := p.openComments()
	expr := p.parseStruct()
	sc.closeExpr(p, expr)

	var fallbackClause *ast.FallbackClause
	if p.tok == token.ELSE || p.tok == token.FALLBACK || p.tok == token.OTHERWISE {
		fallbackClause = p.parseFallbackClause(clauses)
	}

	if p.atComma("struct literal", token.RBRACE) { // TODO: may be EOF
		p.next()
	}

	return &ast.Comprehension{
		Clauses:  clauses,
		Value:    expr,
		Fallback: fallbackClause,
	}, nil
}

func (p *parser) parseField() (decl ast.Decl) {
	if p.trace {
		defer un(trace(p, "Field"))
	}

	c := p.openComments()
	defer func() { c.closeNode(p, decl) }()

	pos := p.pos
	tok := p.tok

	label, expr, decl, ok := p.parseLabel(false)
	if decl != nil {
		return decl
	}

	if !ok {
		if expr == nil {
			expr = p.parseRHS()
		}
		if _, isAlias := expr.(*ast.Alias); isAlias {
			p.errorExpected(p.pos, "label or ':'")
			p.consumeDeclComma()
			return &ast.BadDecl{From: pos, To: p.pos}
		}
		e := &ast.EmbedDecl{Expr: expr}
		p.consumeDeclComma()
		return e
	}

	this := &ast.Field{}
	m := this
	m.Label = label

	// Parse postfix alias if present
	m.Alias = p.parsePostfixAlias()

	switch p.tok {
	case token.OPTION, token.NOT:
		p.rejectPatternConstraintMarker(m.Label)
		m.Constraint = p.tok
		p.next()
	}

	// TODO: consider disallowing comprehensions with more than one label.
	// This can be a bit awkward in some cases, but it would naturally
	// enforce the proper style that a comprehension be defined in the
	// smallest possible scope.
	// allowComprehension = false

	switch p.tok {
	case token.COLON:
		// Now we know it's being used as a label, validate double-underscore
		if ident, ok := label.(*ast.Ident); ok {
			p.checkDeclIdent(ident)
		}
	case token.COMMA:
		p.expectComma() // sync parser.
		fallthrough

	case token.RBRACE, token.EOF:
		if _, isAlias := expr.(*ast.Alias); !isAlias {
			switch tok {
			case token.IDENT, token.LBRACK, token.LPAREN,
				token.STRING, token.INTERPOLATION,
				token.NULL, token.TRUE, token.FALSE,
				token.FOR, token.IF, token.LET, token.IN,
				token.TRY, token.ELSE, token.FALLBACK, token.OTHERWISE:
				return &ast.EmbedDecl{Expr: expr}
			}
		}
		fallthrough

	default:
		p.errorExpected(p.pos, "label or ':'")
		return &ast.BadDecl{From: pos, To: p.pos}
	}

	m.TokenPos = p.pos
	p.expect(token.COLON)

	// Each chained label nests its value in another struct.
	var n int
	for {
		if l, ok := m.Label.(*ast.ListLit); ok {
			switch {
			case l.Hash.IsValid():
				p.errf(l.Pos(), "a closed list literal cannot be a label")
			case len(l.Elts) != 1:
				p.errf(l.Pos(), "square bracket must have exactly one element")
			}
		}

		label, expr, _, ok := p.parseLabel(true)
		if !ok || (p.tok != token.COLON && p.tok != token.OPTION && p.tok != token.NOT && p.tok != token.TILDE) {
			if expr == nil {
				expr = p.parseRHS()
			}
			m.Value = expr
			break
		}
		n++
		incChainLevel(p)
		field := &ast.Field{Label: label}
		m.Value = &ast.StructLit{Elts: []ast.Decl{field}}
		m = field

		// Parse postfix alias if present
		m.Alias = p.parsePostfixAlias()

		switch p.tok {
		case token.OPTION, token.NOT:
			p.rejectPatternConstraintMarker(m.Label)
			m.Constraint = p.tok
			p.next()
		}

		m.TokenPos = p.pos
		p.expect(token.COLON)
	}
	p.chainLevel -= n

	if attrs := p.parseAttributes(); attrs != nil {
		m.Attrs = attrs
	}

	p.consumeDeclComma()

	return this
}

// rejectPatternConstraintMarker errors if the current ? or ! marker is on a
// pattern constraint label such as [string], which is optional by construction.
func (p *parser) rejectPatternConstraintMarker(label ast.Label) {
	if _, ok := label.(*ast.ListLit); !ok {
		return
	}
	switch p.tok {
	case token.OPTION:
		p.errf(p.pos, "pattern constraint cannot be marked optional")
	case token.NOT:
		p.errf(p.pos, "pattern constraint cannot be marked required")
	}
}

func (p *parser) parseAttributes() (attrs []*ast.Attribute) {
	p.openList()
	for p.tok == token.ATTRIBUTE {
		attrs = append(attrs, p.parseAttribute(false))
	}
	p.closeList()
	return attrs
}

func (p *parser) parseAttribute(inPreamble bool) *ast.Attribute {
	c := p.openComments()
	a := &ast.Attribute{At: p.pos, Text: p.lit}

	if inPreamble {
		p.addFileAttribute(a, true)
	}
	p.next()
	c.closeNode(p, a)
	return a
}

// addFileAttribute records the experiments enabled by a, a file attribute,
// if it is an @experiment attribute, and the language version it declares
// if it is the file's @version attribute: the first file attribute, before
// the package clause. [parser.checkVersionAttrs] reports any other @version
// attribute.
func (p *parser) addFileAttribute(a *ast.Attribute, beforePackage bool) {
	defer func() { p.fileAttrs++ }()
	switch a.Name() {
	case "experiment":
		p.expAttrs = append(p.expAttrs, a)
	case "version":
		if p.fileAttrs > 0 || !beforePackage {
			return
		}
		p.versionAttr = a
		attr := internal.ParseAttr(a)
		var v string
		var err error
		switch {
		case attr.Err != nil:
			err = attr.Err
		case len(attr.Fields) != 1:
			err = fmt.Errorf("want a single language version")
		default:
			if v, err = attr.String(0); err == nil {
				v, err = cueversion.CheckLanguageVersion(v)
			}
		}
		if err != nil {
			p.errf(a.At, "invalid @version attribute: %v", err)
			return
		}
		p.fileVersion = v
	}
}

// checkVersionAttrs reports any top-level @version attribute of decls other
// than the file's own: one among the leading attributes repeats it, and any
// other is misplaced.
func (p *parser) checkVersionAttrs(decls []ast.Decl) {
	leading := true
	for _, d := range decls {
		a, ok := d.(*ast.Attribute)
		switch {
		case !ok:
			_, comment := d.(*ast.CommentGroup)
			leading = leading && comment
		case a == p.versionAttr || a.Name() != "version":
		case leading && p.versionAttr != nil:
			p.errf(a.At, "repeated @version attribute")
		default:
			p.errf(a.At, "@version must be the first file attribute, before the package clause, any @experiment attribute, and any declaration")
		}
	}
}

func (p *parser) parseLabel(rhs bool) (label ast.Label, expr ast.Expr, decl ast.Decl, ok bool) {
	tok := p.tok
	switch tok {

	case token.FOR, token.IF, token.TRY:
		if rhs {
			expr = p.parseExpr()
			break
		}
		comp, ident := p.parseComprehension()
		if comp != nil {
			return nil, nil, comp, false
		}
		expr = ident

	case token.ELSE, token.FALLBACK, token.OTHERWISE:
		// These keywords can be used as field labels
		expr = p.parseExpr()

	case token.LET:
		let, ident := p.parseLetDecl()
		if let != nil {
			return nil, nil, let, false
		}
		expr = ident

	case token.IDENT, token.STRING, token.INTERPOLATION, token.LPAREN,
		token.NULL, token.TRUE, token.FALSE, token.IN, token.FUNC:
		expr = p.parseExpr()

	case token.LBRACK:
		expr = p.parseRHS()
		switch x := expr.(type) {
		case *ast.ListLit:
			// Note: caller must verify this list is suitable as a label.
			label, ok = x, true
		}
	}

	switch x := expr.(type) {
	case *ast.BasicLit:
		switch x.Kind {
		case token.STRING, token.NULL, token.TRUE, token.FALSE, token.FUNC:
			// Keywords that represent operands.

			// Allowing keywords to be used as a labels should not interfere with
			// generating good errors: any keyword can only appear on the RHS of a
			// field (after a ':'), whereas labels always appear on the LHS.

			label, ok = x, true
		}

	case *ast.Ident:
		expr = p.parseAlias(x)
		if a, ok := expr.(*ast.Alias); ok {
			if _, ok = a.Expr.(ast.Label); !ok {
				break
			}
			label = a
		} else {
			label = x
		}
		ok = true

	case ast.Label:
		label, ok = x, true
	}
	return label, expr, nil, ok
}

func (p *parser) parseStruct() (expr ast.Expr) {
	lbrace := p.expect(token.LBRACE)

	if p.trace {
		defer un(trace(p, "StructLit"))
	}

	p.pushCloser(token.RBRACE)
	defer p.popCloser()
	elts := p.parseStructBody()
	rbrace := p.expectClosing(token.RBRACE, "struct literal")
	return &ast.StructLit{
		Lbrace: lbrace,
		Elts:   elts,
		Rbrace: rbrace,
	}
}

func (p *parser) parseStructBody() []ast.Decl {
	if p.trace {
		defer un(trace(p, "StructBody"))
	}

	p.exprLev++
	var elts []ast.Decl

	// TODO: consider "stealing" non-lead comments.
	// for _, cg := range p.comments.groups {
	// 	if cg != nil {
	// 		elts = append(elts, cg)
	// 	}
	// }
	// p.comments.groups = p.comments.groups[:0]

	if p.tok != token.RBRACE {
		elts = p.parseFieldList()
	}
	p.exprLev--

	return elts
}

// parseComprehensionClauses parses comprehension clauses.
// Should we now disallow keywords as identifiers? If not, we need to
// return a list of discovered labels as the alternative.
func (p *parser) parseComprehensionClauses() (clauses []ast.Clause, c *commentState) {
	// TODO: reuse Template spec, which is possible if it doesn't check the
	// first is an identifier.
	first := true
	for {
		switch p.tok {
		case token.FOR:
			c := p.openComments()
			forPos := p.expect(token.FOR)
			if first {
				switch p.tok {
				case token.COLON, token.BIND, token.OPTION, token.NOT,
					token.COMMA, token.EOF:
					return nil, c
				}
			}

			var key, value *ast.Ident
			var colon token.Pos
			value = p.parseIdentDecl()
			if p.tok == token.COMMA {
				colon = p.expect(token.COMMA)
				key = value
				value = p.parseIdentDecl()
			}
			c.pos = 4
			// params := p.parseParams(nil, ARROW)
			clauses = append(clauses, c.closeClause(p, &ast.ForClause{
				For:    forPos,
				Key:    key,
				Colon:  colon,
				Value:  value,
				In:     p.expect(token.IN),
				Source: p.parseRHS(),
			}))

		case token.IF:
			c := p.openComments()
			ifPos := p.expect(token.IF)
			if first {
				switch p.tok {
				case token.COLON, token.BIND, token.OPTION,
					token.COMMA, token.EOF:
					return nil, c
				case token.NOT:
					p.peek()
					if p.peekToken.tok == token.COLON {
						return nil, c
					}
				}
			}

			clauses = append(clauses, c.closeClause(p, &ast.IfClause{
				If:        ifPos,
				Condition: p.parseRHS(),
			}))

		case token.LET:
			c := p.openComments()
			letPos := p.expect(token.LET)

			ident := p.parseIdentDecl()
			assign := p.expect(token.BIND)
			expr := p.parseRHS()

			clauses = append(clauses, c.closeClause(p, &ast.LetClause{
				Let:   letPos,
				Ident: ident,
				Equal: assign,
				Expr:  expr,
			}))

		case token.TRY:
			c := p.openComments()
			tryPos := p.expect(token.TRY)
			if first {
				switch p.tok {
				case token.COLON, token.BIND, token.OPTION, token.NOT,
					token.COMMA, token.EOF:
					return nil, c
				}
			}

			tc := &ast.TryClause{Try: tryPos}

			// Check for assignment form: try x = expr
			if p.tok == token.IDENT {
				tc.Ident = p.parseIdent()
				tc.Equal = p.expect(token.BIND)
				tc.Expr = p.parseRHS()
			}

			clauses = append(clauses, c.closeClause(p, tc))

		default:
			return clauses, nil
		}
		if p.tok == token.COMMA {
			p.next()
		}
		first = false
	}
}

// parseFallbackClause parses an else or fallback clause in a comprehension.
// It determines the appropriate keyword based on the clause composition:
// - Single if or try clause: expects ELSE, errors on FALLBACK
// - Everything else: expects FALLBACK, errors on ELSE
func (p *parser) parseFallbackClause(clauses []ast.Clause) *ast.FallbackClause {
	if p.trace {
		defer un(trace(p, "FallbackClause"))
	}
	c := p.openComments()

	if !p.experiments.Try {
		p.errf(p.pos, "%s requires @experiment(try)", p.tok)
	}

	// Determine if this is a single if or try clause
	isSingleGuard := len(clauses) == 1
	if isSingleGuard {
		switch clauses[0].(type) {
		case *ast.IfClause, *ast.TryClause:
			// Single if or try: use else
		default:
			isSingleGuard = false
		}
	}

	var pos token.Pos
	if isSingleGuard {
		// Single if/try clause: must use else
		if p.tok == token.FALLBACK || p.tok == token.OTHERWISE {
			p.errf(p.pos, "use 'else' with single 'if' or 'try' clause")
			pos = p.pos
			p.next()
		} else {
			pos = p.expect(token.ELSE)
		}
	} else {
		// Everything else: must use otherwise (or legacy fallback)
		if p.tok == token.ELSE {
			p.errf(p.pos, "use 'otherwise' for comprehensions with multiple clauses or 'for' clauses")
			pos = p.pos
			p.next()
		} else {
			// Accept both 'otherwise' (primary) and 'fallback' (legacy alias)
			// TODO: once support for fallback token is removed, use
			// p.expect(token.OTHERWISE) here instead.
			pos = p.pos
			p.next()
		}
	}
	body := p.parseStruct()
	return c.closeClause(p, &ast.FallbackClause{
		Fallback: pos,
		Body:     body.(*ast.StructLit),
	}).(*ast.FallbackClause)
}

// parseClosedLiteral parses a closed literal, #[...] or #{...}, if the
// current token is the identifier "#" immediately followed by a bracket, and
// returns nil otherwise.
//
// Without the openlists experiment, "#[" indexes a definition named "#", as
// it always has. With the experiment, "#[" always starts a closed list, and
// such an index is written "(#)[...]": "# [" is rejected rather than parsed
// as an index, as formatting would remove the space.
func (p *parser) parseClosedLiteral() ast.Expr {
	// A caller may already have peeked at the token after "#", as call
	// arguments do to recognize labels.
	if !p.peekToken.scanned {
		p.peek()
	}
	next := p.peekToken
	adjacent := next.pos.Offset() == p.pos.Offset()+1
	enabled := p.experiments.OpenLists

	switch {
	case next.tok == token.LBRACE && adjacent:
		if !enabled {
			p.errf(p.pos, "closed literals require @experiment(openlists)")
		}
		hash := p.pos
		p.next()
		s, ok := p.parseStruct().(*ast.StructLit)
		if ok {
			s.Hash = hash
		}
		return s

	case next.tok == token.LBRACK && enabled && !adjacent:
		p.errf(next.pos, "an index on a definition named # must be written (#)[...] with @experiment(openlists)")

	case next.tok == token.LBRACK && enabled:
		hash := p.pos
		p.next()
		l, ok := p.parseList().(*ast.ListLit)
		if !ok {
			return l
		}
		l.Hash = hash
		if n := len(l.Elts); n > 0 {
			if e, ok := l.Elts[n-1].(*ast.Ellipsis); ok {
				p.errf(e.Ellipsis, "closed list literal cannot end in an ellipsis")
			}
		}
		return l
	}
	return nil
}

func (p *parser) functionsEnabled() bool {
	return p.cfg.Mode&ParseFuncs != 0 || p.experiments.Functions
}

func (p *parser) functionsExperimentEnabled() bool {
	return p.experiments.Functions
}

// setExperiments sets up the experiments of the file's attributes for the
// given language version, reporting whether it succeeded. On failure, the
// error is recorded and the parser must not proceed past the preamble.
func (p *parser) setExperiments(version string) bool {
	names := make([]string, len(p.expAttrs))
	for i, a := range p.expAttrs {
		_, names[i] = a.Split()
	}
	exp, err := cueexperiment.NewFile(version, names...)
	if err != nil {
		report := func(err error, pos token.Pos) {
			e := errors.Wrapf(err, pos, "parsing experiments for version %q", version)
			p.errors = errors.Append(p.errors, e)
		}
		// Report each attribute which fails on its own at its position,
		// and the combined error only if none does.
		failed := false
		for i, a := range p.expAttrs {
			if _, aerr := cueexperiment.NewFile(version, names[i]); aerr != nil {
				report(aerr, a.At)
				failed = true
			}
		}
		if !failed {
			report(err, p.pos)
		}
		return false
	}
	p.experiments = *exp
	p.file.SetExperiments(exp)
	p.scanner.SetExperiments(p.scannerExperiments(false))
	return true
}

// scannerExperiments returns the experiment state used for scanning. The
// ParseFuncs compatibility mode and error recovery can force function tokens
// on without changing the experiment state recorded on the parsed file.
func (p *parser) scannerExperiments(forceFunctions bool) *cueexperiment.File {
	if !forceFunctions && p.cfg.Mode&ParseFuncs == 0 {
		// p.experiments only changes in [parser.setExperiments],
		// which then sets the scanner's experiments again.
		return &p.experiments
	}
	experiments := p.experiments
	experiments.Functions = true
	return &experiments
}

// disabledFuncSyntaxAhead reports whether the tokens following a "func"
// keyword look like function syntax, that is, a parenthesized parameter list
// followed by "->" or ":". It is used to report a helpful error when function
// syntax is used while the functions experiment is disabled.
//
// The lookahead scans with a copy of the scanner so that the position of the
// parser itself is unaffected. Scan errors encountered during the lookahead
// are suppressed; if the input is genuinely malformed, the real parse of the
// same tokens reports the error.
//
// TODO: remove this lookahead once the functions experiment concludes and
// slightly worse errors for older language versions, where "func" can be a
// regular identifier, become acceptable.
func (p *parser) disabledFuncSyntaxAhead() bool {
	if p.pos.Offset() < p.noFuncSyntaxBefore {
		return false
	}
	s := p.scanner
	// Recognize "->" during the lookahead: it is precisely the token that
	// distinguishes function syntax.
	s.SetExperiments(p.scannerExperiments(true))

	p.inLookahead = true
	defer func() { p.inLookahead = false }()

	// next returns the next non-comment token, tracking the parenthesis
	// nesting depth and driving string interpolations per the scanner
	// contract (see [scanner.Scanner.Scan]): an interpolation expression is
	// bounded by LPAREN and RPAREN tokens, and after its RPAREN is scanned,
	// ResumeInterpolation continues the enclosing string literal.
	depth := 0
	var interp []int // parenthesis depths of open interpolation expressions
	var rparen token.Pos
	afterRParen := false // the previous token was an RPAREN
	decider := false     // a "->" or ":" followed an RPAREN
	next := func() token.Token {
		for {
			pos, tok, _ := s.Scan()
			switch tok {
			case token.COMMENT:
				continue
			case token.INTERPOLATION:
				// The LPAREN opening the interpolation expression is
				// returned as the next token.
				interp = append(interp, depth+1)
				continue
			case token.LPAREN:
				depth++
			case token.RPAREN:
				if n := len(interp); n > 0 && interp[n-1] == depth {
					// This parenthesis closes an interpolation expression;
					// it is part of the string literal, not of the
					// expression structure.
					depth--
					lit := s.ResumeInterpolation()
					if !strings.HasSuffix(lit, "(") {
						// No further interpolation expression follows in
						// this string literal.
						interp = interp[:n-1]
					}
					continue
				}
				depth--
			}
			if afterRParen && (tok == token.RARROW || tok == token.COLON) {
				decider = true
			}
			afterRParen = tok == token.RPAREN
			if afterRParen {
				rparen = pos
			}
			return tok
		}
	}

	if next() != token.LPAREN {
		return false
	}
	for depth > 0 {
		if next() == token.EOF {
			return false
		}
	}
	switch next() {
	case token.RARROW, token.COLON:
		return true
	default:
		if !decider {
			p.noFuncSyntaxBefore = rparen.Offset()
		}
		return false
	}
}

func (p *parser) parseFunc() (expr ast.Expr) {
	if p.trace {
		defer un(trace(p, "Func"))
	}
	tok := p.tok
	pos := p.pos
	fun := p.expect(token.FUNC)

	// "func" might be used as an identifier, in which case bail out early.
	switch p.tok {
	case token.COLON, token.BIND, token.OPTION,
		token.COMMA, token.EOF:

		return &ast.Ident{
			NamePos: pos,
			Name:    tok.String(),
		}
	}

	lparen := p.expect(token.LPAREN)
	p.pushCloser(token.RPAREN)
	defer p.popCloser()
	params, ellipsis := p.parseFuncParams()
	rparen := p.expectClosing(token.RPAREN, "function parameter list")

	var arrow token.Pos
	var ret ast.Expr
	var colon token.Pos
	var body ast.Expr
	if p.tok == token.RARROW {
		arrow = p.pos
		p.next()
		ret = p.parseExpr()
		if p.tok == token.COLON {
			colon = p.pos
			p.next()
			body = p.parseExpr()
		}
	} else if p.tok == token.COLON {
		colon = p.pos
		p.next()
		if p.functionsExperimentEnabled() {
			body = p.parseExpr()
		} else {
			// Compatibility for the old experimental parser hook.
			ret = p.parseExpr()
		}
	}
	if ellipsis != token.NoPos && body != nil {
		p.errf(ellipsis, "open function signature cannot have a body")
	}

	return &ast.Func{
		Func:     fun,
		Lparen:   lparen,
		Params:   params,
		Ellipsis: ellipsis,
		Rparen:   rparen,
		Arrow:    arrow,
		Ret:      ret,
		Colon:    colon,
		Body:     body,
		//lint:ignore SA1019 keep populating Args for older consumers
		Args: funcParamArgs(params),
	}
}

func funcParamArgs(params []*ast.FuncParam) []ast.Expr {
	if len(params) == 0 {
		return nil
	}
	args := make([]ast.Expr, 0, len(params))
	for _, p := range params {
		args = append(args, p.Value)
	}
	return args
}

func (p *parser) parseFuncParams() (list []*ast.FuncParam, ellipsis token.Pos) {
	if p.trace {
		defer un(trace(p, "FuncParams"))
	}
	p.openList()
	defer p.closeList()

	seenNamed := false
	seenNameOnly := false
	for p.tok != token.RPAREN && p.tok != token.EOF {
		if p.tok == token.ELLIPSIS {
			pos := p.pos
			p.next()
			switch p.tok {
			case token.COMMA, token.RPAREN, token.EOF:
			case token.ATTRIBUTE:
				p.errf(p.pos, "attributes are not allowed after ... in a parameter list")
				p.parseAttributes() // recover: skip the attributes
			default:
				p.errf(p.pos, "variadic parameters are not supported")
				p.parseExpr() // recover: skip the variadic type expression
			}
			if ellipsis == token.NoPos {
				ellipsis = pos
			} else {
				p.errf(pos, "duplicate ... in parameter list")
			}
			p.expectComma() // skip over a trailing comma or newline
			continue
		}
		param := p.parseFuncParam()
		if ellipsis != token.NoPos {
			p.errf(param.Pos(), "parameter after ... in parameter list")
		}
		if (seenNamed && isPositionalOnlyFuncParam(param)) ||
			(seenNameOnly && isPositionalFuncParam(param)) {
			p.errf(param.Pos(), "positional parameter after named parameter")
		}
		if isNamedFuncParam(param) {
			seenNamed = true
		}
		if isNameOnlyFuncParam(param) {
			seenNameOnly = true
		}
		list = append(list, param)
		p.expectComma() // skip over a trailing comma or newline
	}

	return list, ellipsis
}

func isNamedFuncParam(param *ast.FuncParam) bool {
	if param == nil {
		return false
	}
	ident, ok := param.Label.(*ast.Ident)
	return ok && ident.Name != "_"
}

func isPositionalOnlyFuncParam(param *ast.FuncParam) bool {
	if param == nil || param.Label == nil {
		return true
	}
	ident, ok := param.Label.(*ast.Ident)
	return ok && ident.Name == "_"
}

func isPositionalFuncParam(param *ast.FuncParam) bool {
	if isPositionalOnlyFuncParam(param) {
		return true
	}
	return param != nil && param.Constraint == token.ILLEGAL
}

func isNameOnlyFuncParam(param *ast.FuncParam) bool {
	return isNamedFuncParam(param) && param.Constraint != token.ILLEGAL
}

func (p *parser) parseFuncParam() (param *ast.FuncParam) {
	if p.trace {
		defer un(trace(p, "FuncParam"))
	}
	c := p.openComments()
	defer func() { c.closeNode(p, param) }()

	param = &ast.FuncParam{Constraint: token.ILLEGAL}

	// Parameter lists are a restricted form of struct declarations: only
	// simple (possibly anonymous) parameter declarations are allowed. Report
	// dedicated errors for the more common declaration forms.
	switch p.tok {
	case token.LET:
		p.errf(p.pos, "let declarations are not allowed in a parameter list")
		param.Value = p.skipFuncParam(p.pos)
		return param

	case token.ATTRIBUTE:
		p.errf(p.pos, "attribute declarations are not allowed in a parameter list")
		param.Value = p.skipFuncParam(p.pos)
		return param
	}

	if p.tok == token.IDENT {
		p.peek()
		switch p.peekToken.tok {
		case token.COLON, token.OPTION, token.NOT, token.TILDE:
			param.Label = p.parseIdent()
			param.Alias = p.parseFuncPostfixAlias()
			switch p.tok {
			case token.OPTION, token.NOT:
				param.Constraint = p.tok
				p.next()
			}
			p.checkFuncParamName(param)
			param.TokenPos = p.expect(token.COLON)
			param.Value = p.parseExpr()
			p.parseFuncParamDefault(param)
			p.checkFuncParamColon(param)
			param.Attrs = p.parseAttributes()
			return param
		}
	}

	param.Value = p.parseExpr()
	p.parseFuncParamDefault(param)
	p.checkFuncParamColon(param)
	param.Attrs = p.parseAttributes()
	return param
}

// parseFuncParamDefault parses the optional default that may follow a
// parameter's constraint: "=" and an expression, as in a: int = 2. The
// default applies when a call leaves the parameter unbound. A required
// parameter (a!) is the name-only counterpart of a named one, so a default
// makes it omittable in the same way. An optional parameter (a?) is absent
// from the body when omitted, so a default on it could never apply and is
// reported; the expression is still parsed to keep the parameter list in
// sync.
func (p *parser) parseFuncParamDefault(param *ast.FuncParam) {
	if p.tok != token.BIND {
		return
	}
	param.Equal = p.pos
	if param.Constraint == token.OPTION {
		name := "_"
		if ident, ok := param.Label.(*ast.Ident); ok {
			name = ident.Name
		}
		p.errf(p.pos, "optional parameter %s cannot have a default; declare it as %s! instead", name, name)
	}
	p.next()
	param.Default = p.parseExpr()
}

// checkFuncParamName reports a dedicated error for a parameter name that is a
// syntactically valid identifier but not permitted as a parameter name: a
// definition (#a), or a blank name carrying an optional or required marker
// (_?, _!), which could never be bound.
func (p *parser) checkFuncParamName(param *ast.FuncParam) {
	ident, ok := param.Label.(*ast.Ident)
	if !ok {
		return
	}
	if internal.IsDef(ident.Name) {
		p.errf(ident.Pos(), "definitions are not allowed in a parameter list")
		return
	}
	if ident.Name == "_" && param.Constraint != token.ILLEGAL {
		p.errf(ident.Pos(), "an anonymous parameter cannot be marked optional or required")
	}
}

// checkFuncParamColon reports a dedicated error when a parameter declaration
// is followed by another colon, which indicates a declaration form that is
// not allowed in a parameter list, such as a multi-part label (a: b: int), a
// pattern constraint ([string]: int), or a quoted or dynamic label. It
// consumes the offending suffix so that subsequent parameters can still be
// parsed.
func (p *parser) checkFuncParamColon(param *ast.FuncParam) {
	if p.tok != token.COLON {
		return
	}
	switch {
	case param.Label != nil:
		p.errf(p.pos, "multiple labels are not allowed in a parameter list")
	case isFuncParamPattern(param.Value):
		p.errf(p.pos, "pattern constraints are not allowed in a parameter list")
	default:
		// The expression parsed as the value was actually intended as a
		// label, such as a quoted ("a-b":) or dynamic ((x):) label.
		p.errf(p.pos, "a parameter name must be an identifier")
	}
	for p.tok == token.COLON {
		p.next()
		p.parseExpr() // recover: skip the remainder of the declaration
	}
}

func isFuncParamPattern(v ast.Expr) bool {
	_, ok := v.(*ast.ListLit)
	return ok
}

// skipFuncParam skips the remainder of a malformed parameter declaration up
// to the next comma or closing parenthesis, returning a BadExpr covering the
// skipped range.
func (p *parser) skipFuncParam(from token.Pos) ast.Expr {
	for p.tok != token.COMMA && p.tok != token.RPAREN && p.tok != token.EOF {
		p.next()
	}
	return &ast.BadExpr{From: from, To: p.pos}
}

func (p *parser) parseList() (expr ast.Expr) {
	lbrack := p.expect(token.LBRACK)

	if p.trace {
		defer un(trace(p, "ListLiteral"))
	}

	p.pushCloser(token.RBRACK)
	defer p.popCloser()
	elts := p.parseListElements()

	if p.tok == token.ELLIPSIS {
		ellipsis := &ast.Ellipsis{
			Ellipsis: p.pos,
		}
		elts = append(elts, ellipsis)
		p.next()
		if p.tok != token.COMMA && p.tok != token.RBRACK {
			ellipsis.Type = p.parseRHS()
		}
		if p.atComma("list literal", token.RBRACK) {
			p.next()
		}
	}

	rbrack := p.expectClosing(token.RBRACK, "list literal")
	return &ast.ListLit{
		Lbrack: lbrack,
		Elts:   elts,
		Rbrack: rbrack,
	}
}

func (p *parser) parseListElements() (list []ast.Expr) {
	if p.trace {
		defer un(trace(p, "ListElements"))
	}
	p.openList()
	defer p.closeList()

	for p.tok != token.RBRACK && p.tok != token.ELLIPSIS && p.tok != token.EOF {
		expr, ok := p.parseListElement()
		list = append(list, expr)
		if !ok {
			break
		}
	}

	return
}

func (p *parser) parseListElement() (expr ast.Expr, ok bool) {
	if p.trace {
		defer un(trace(p, "ListElement"))
	}
	c := p.openComments()
	defer func() { c.closeNode(p, expr) }()

	switch p.tok {
	case token.FOR, token.IF, token.TRY:
		tok := p.tok
		pos := p.pos
		clauses, fc := p.parseComprehensionClauses()
		if clauses != nil {
			sc := p.openComments()
			expr := p.parseStruct()
			sc.closeExpr(p, expr)

			var fallbackClause *ast.FallbackClause
			if p.tok == token.ELSE || p.tok == token.FALLBACK || p.tok == token.OTHERWISE {
				fallbackClause = p.parseFallbackClause(clauses)
			}

			if p.atComma("list literal", token.RBRACK) { // TODO: may be EOF
				p.next()
			}

			return &ast.Comprehension{
				Clauses:  clauses,
				Value:    expr,
				Fallback: fallbackClause,
			}, true
		}

		expr = &ast.Ident{
			NamePos: pos,
			Name:    tok.String(),
		}
		fc.closeNode(p, expr)

	default:
		expr = p.parseUnaryExpr()
	}

	expr = p.parseBinaryExprTail(token.LowestPrec+1, expr)
	expr = p.parseAlias(expr)

	// Before v0.17.0 the parser required explicit commas between list
	// elements; automatic (newline-inserted) commas were not accepted.
	if !p.versionAtLeast("v0.17.0") && p.tok == token.COMMA && p.lit != "," {
		p.next()
		// Allow missing comma for last element to be compliant with JSON.
		if p.tok == token.RBRACK || p.tok == token.FOR || p.tok == token.IF {
			return expr, false
		}
		p.errf(p.pos, "missing ',' before newline in list literal")
		goto exit
	}

	if !p.atComma("list literal", token.RBRACK, token.FOR, token.IF) {
		return expr, false
	}
exit:
	p.next()

	return expr, true
}

// parseAlias turns an expression into an alias.
func (p *parser) parseAlias(lhs ast.Expr) (expr ast.Expr) {
	if p.tok != token.BIND {
		return lhs
	}
	pos := p.pos

	// Check if old-style aliases are disallowed
	if p.experiments.AliasV2 {
		// Blame the language version once aliasv2 is stable there, else the attribute.
		cause := "with @experiment(aliasv2)"
		if cueexperiment.IsStable("aliasv2", p.experiments.LanguageVersion()) {
			cause = "as of language version v0.18.0"
		}
		p.errf(pos, "old-style alias syntax (=) is not allowed %s; use postfix syntax (~X or ~(K,V))", cause)
		p.next()
		expr = p.parseRHS()
		return expr
	}

	p.next()
	expr = p.parseRHS()
	if expr == nil {
		panic("empty return")
	}
	switch x := lhs.(type) {
	case *ast.Ident:
		p.checkDeclIdent(x)
		return &ast.Alias{Ident: x, Equal: pos, Expr: expr}
	}
	p.errorExpected(p.pos, "identifier for alias")
	return expr
}

// parsePostfixAlias parses the postfix alias syntax: ~X or ~(K,V).
// Returns nil if no alias is present.
func (p *parser) parsePostfixAlias() *ast.PostfixAlias {
	return p.parsePostfixAliasAllowed(false)
}

func (p *parser) parseFuncPostfixAlias() *ast.PostfixAlias {
	a := p.parsePostfixAliasAllowed(true)
	if a != nil && a.Label != nil {
		p.errf(a.Pos(), "dual postfix alias not supported in function parameters")
	}
	return a
}

func (p *parser) parsePostfixAliasAllowed(allowFunctions bool) *ast.PostfixAlias {
	if p.tok != token.TILDE {
		return nil
	}

	pos := p.pos

	// Check if postfix alias syntax requires experiment
	aliasEnabled := p.experiments.AliasV2
	functionAliasEnabled := allowFunctions && p.functionsExperimentEnabled()
	if !aliasEnabled && !functionAliasEnabled {
		p.errf(pos, "postfix alias syntax requires language version v0.18.0 or @experiment(aliasv2)")
	}

	p.next()

	switch p.tok {
	case token.LPAREN:
		// Parenthesized form: ~(X) or ~(K,V)
		lparen := p.pos
		p.next()

		if p.tok != token.IDENT {
			p.errorExpected(p.pos, "identifier for label alias")
			return nil
		}
		k := p.parseIdent()

		if p.tok == token.RPAREN {
			// Single form with parens: ~(X)
			rparen := p.pos
			p.next()
			return &ast.PostfixAlias{
				Tilde:  pos,
				Lparen: lparen,
				Field:  k,
				Rparen: rparen,
			}
		}

		comma := p.expect(token.COMMA)
		if !comma.IsValid() {
			// Recovery: treat as simple form with just K
			return &ast.PostfixAlias{
				Tilde: pos,
				Field: k,
			}
		}

		if p.tok != token.IDENT {
			p.errorExpected(p.pos, "identifier for field alias")
			// Recovery: return what we have
			return &ast.PostfixAlias{
				Tilde:  pos,
				Lparen: lparen,
				Label:  k,
				Comma:  comma,
				Field:  k, // Use K as field too for recovery
			}
		}
		v := p.parseIdent()

		rparen := p.expect(token.RPAREN)

		return &ast.PostfixAlias{
			Tilde:  pos,
			Lparen: lparen,
			Label:  k,
			Comma:  comma,
			Field:  v,
			Rparen: rparen,
		}

	case token.IDENT:
		// Simple form: ~X
		ident := p.parseIdent()
		return &ast.PostfixAlias{
			Tilde: pos,
			Field: ident,
		}

	default:
		p.errorExpected(p.pos, "identifier or '('")
		return nil
	}
}

// checkExpr checks that x is an expression (and not a type).
// A [ast.ParenExpr] is accepted as is: its inner expression was already
// checked when it was parsed.
func (p *parser) checkExpr(x ast.Expr) ast.Expr {
	switch x.(type) {
	case *ast.BadExpr:
	case *ast.BottomLit:
	case *ast.Ident:
	case *ast.BasicLit:
	case *ast.Interpolation:
	case *ast.Func:
	case *ast.StructLit:
	case *ast.ListLit:
	case *ast.ParenExpr:
	case *ast.SelectorExpr:
	case *ast.IndexExpr:
	case *ast.SliceExpr:
	case *ast.CallExpr:
	case *ast.UnaryExpr:
	case *ast.BinaryExpr:
	case *ast.PostfixExpr:
	default:
		// all other nodes are not proper expressions
		p.errorExpected(x.Pos(), "expression")
		x = &ast.BadExpr{
			From: x.Pos(), To: x.End(),
		}
	}
	return x
}

// If lhs is set and the result is an identifier, it is not resolved.
func (p *parser) parsePrimaryExpr() ast.Expr {
	if p.trace {
		defer un(trace(p, "PrimaryExpr"))
	}

	return p.parsePrimaryExprTail(p.parseOperand())
}

func (p *parser) parsePrimaryExprTail(operand ast.Expr) ast.Expr {
	x := operand
	// Each iteration nests x one level deeper.
	var n int
L:
	for n = 1; ; n++ {
		incChainLevel(p)
		switch p.tok {
		case token.PERIOD:
			period := p.pos
			c := p.openComments()
			c.pos = 1
			p.next()
			switch p.tok {
			case token.IDENT:
				x = &ast.SelectorExpr{
					X:      p.checkExpr(x),
					Period: period,
					Sel:    p.parseIdent(),
				}
				x = p.wrapOptional(x, p.tok)
			case token.STRING:
				if strings.HasPrefix(p.lit, `"`) && !strings.HasPrefix(p.lit, `""`) {
					str := &ast.BasicLit{
						ValuePos: p.pos,
						ValueLen: p.litLen(),
						Kind:     token.STRING,
						Value:    p.lit,
					}
					p.next()
					x = &ast.SelectorExpr{
						X:      p.checkExpr(x),
						Period: period,
						Sel:    str,
					}
					x = p.wrapOptional(x, p.tok)
					break
				}
				fallthrough
			default:
				if p.tok.IsKeyword() {
					x = &ast.SelectorExpr{
						X:      p.checkExpr(x),
						Period: period,
						Sel:    p.parseKeyIdent(),
					}
					x = p.wrapOptional(x, p.tok)
					break
				}

				pos := p.pos
				p.errorExpected(pos, "selector")
				// Leave a comma or the closing token of the enclosing
				// construct for it to consume, so that the error does not
				// cascade.
				if p.tok != token.COMMA && !p.atCloser() {
					p.next() // make progress
				}
				x = &ast.SelectorExpr{
					X:      x,
					Period: period,
					Sel:    &ast.Ident{NamePos: pos, Name: "_"},
				}
			}
			c.closeNode(p, x)
		case token.LBRACK:
			x = p.parseIndexOrSlice(p.checkExpr(x))
		case token.LPAREN:
			x = p.parseCallOrConversion(p.checkExpr(x))
		case token.ELLIPSIS:
			if p.experiments.ExplicitOpen {
				pos := p.pos
				c := p.openComments()
				p.next()
				x = c.closeExpr(p, &ast.PostfixExpr{
					X:     p.checkExpr(x),
					Op:    token.ELLIPSIS,
					OpPos: pos,
				})
			} else {
				// Consume the token and give a clear error
				pos := p.pos
				p.next()
				p.errf(pos, "postfix ... operator requires language version v0.18.0 or @experiment(explicitopen)")
				// Return a BadExpr to continue parsing
				x = &ast.BadExpr{From: pos, To: p.pos}
			}
		default:
			break L
		}
	}
	p.chainLevel -= n

	return x
}

// If lhs is set and the result is an identifier, it is not resolved.
func (p *parser) parseUnaryExpr() ast.Expr {
	if p.trace {
		defer un(trace(p, "UnaryExpr"))
	}
	// Every level of expression nesting reaches this point, so guarding
	// here alone bounds the parser's recursion depth.
	defer decNestLevel(incNestLevel(p))

	switch p.tok {
	case token.EQL:
		if !p.experiments.StructCmp {
			break
		}
		fallthrough
	case token.ADD, token.SUB, token.NOT, token.MUL,
		token.LSS, token.LEQ, token.GEQ, token.GTR,
		token.NEQ, token.MAT, token.NMAT:
		pos, op := p.pos, p.tok
		c := p.openComments()
		p.next()
		return c.closeExpr(p, &ast.UnaryExpr{
			OpPos: pos,
			Op:    op,
			X:     p.checkExpr(p.parseUnaryExpr()),
		})
	}

	return p.parsePrimaryExpr()
}

// If lhs is set and the result is an identifier, it is not resolved.
func (p *parser) parseBinaryExpr(prec1 int) ast.Expr {
	if p.trace {
		defer un(trace(p, "BinaryExpr"))
	}
	p.openList()
	defer p.closeList()

	return p.parseBinaryExprTail(prec1, p.parseUnaryExpr())
}

func (p *parser) parseBinaryExprTail(prec1 int, x ast.Expr) ast.Expr {
	// Each iteration nests x one level deeper.
	for n := 1; ; n++ {
		incChainLevel(p)
		op, prec := p.tok, p.tok.Precedence()
		if prec < prec1 {
			p.chainLevel -= n
			return x
		}
		c := p.openComments()
		c.pos = 1
		pos := p.expect(p.tok)
		x = c.closeExpr(p, &ast.BinaryExpr{
			X:     p.checkExpr(x),
			OpPos: pos,
			Op:    op,
			// Treat nested expressions as RHS.
			Y: p.checkExpr(p.parseBinaryExpr(prec + 1)),
		})
	}
}

func (p *parser) parseInterpolation() (expr ast.Expr) {
	c := p.openComments()
	defer func() { c.closeNode(p, expr) }()

	p.openList()
	defer p.closeList()

	cc := p.openComments()

	lit := p.lit
	pos := p.pos
	open := lit // the opening delimiter starts the first fragment
	p.checkMultilineQuotes(open)
	p.next()
	last := &ast.BasicLit{ValuePos: pos, Kind: token.STRING, Value: lit}
	exprs := []ast.Expr{last}

	// Each interpolated expression ends with a closing parenthesis.
	p.pushCloser(token.RPAREN)
	defer p.popCloser()

	// Note: we can only tell if the string returned by ResumeInterpolation
	// starts a new interpolated expression by whether it ends in a parenthesis.
	for strings.HasSuffix(last.Value, "(") {
		// The scanner also returns that parenthesis as the current token,
		// so the fragment ends where it does.
		last.ValueLen = p.end - last.ValuePos.Offset()
		c.pos = 1
		p.expect(token.LPAREN)
		cc.closeExpr(p, last)

		exprs = append(exprs, p.parseRHS())

		cc = p.openComments()
		// If a comma was inserted, consume it to find the closing parenthesis.
		// Newlines inside string interpolations are allowed; the formatter
		// normalizes leading/trailing newlines to be both present or both absent.
		if p.tok == token.COMMA && p.lit == "\n" {
			p.next()
		}
		if p.tok != token.RPAREN {
			p.errorExpected(p.pos, "')' for string interpolation")
		}
		lit = p.scanner.ResumeInterpolation()
		last = &ast.BasicLit{ValuePos: p.pos, Kind: token.STRING, Value: lit}
		p.checkMultilineQuotes(open)
		if !strings.HasSuffix(lit, "(") {
			// The last fragment ends where the scanner stopped;
			// the others end at the parenthesis scanned next.
			last.ValueLen = p.scanner.Offset() - last.ValuePos.Offset()
		}
		p.next()
		exprs = append(exprs, last)
	}
	cc.closeExpr(p, last)
	return &ast.Interpolation{Elts: exprs}
}

// checkMultilineQuotes reports, for a file at language version v0.19.0 or
// later, each run of three or more unescaped quotes that the scanner read
// as text in the multiline string or bytes literal, or fragment of one, that
// it scanned last: such a run looks like the literal's closing delimiter,
// which needs a line of its own. lit starts with the literal's opening
// delimiter. The literal keeps its value, which reads such a run as text,
// as before v0.19.0.
func (p *parser) checkMultilineQuotes(lit string) {
	runs := p.scanner.QuoteRuns()
	if len(runs) == 0 || !p.versionAtLeast("v0.19.0") {
		return
	}
	quotes := strings.TrimLeft(lit, "#")
	escape := `\` + lit[:len(lit)-len(quotes)] + quotes[:3]
	for _, pos := range runs {
		p.errf(pos, "three quotes in a multiline string: closing quotes need a line of their own; escape a quote (%s) to include them", escape)
	}
}

// Callers must check the result (using checkExpr), depending on context.
func (p *parser) parseExpr() (expr ast.Expr) {
	if p.trace {
		defer un(trace(p, "Expression"))
	}

	c := p.openComments()
	defer func() { c.closeExpr(p, expr) }()

	return p.parseBinaryExpr(token.LowestPrec + 1)
}

func (p *parser) parseRHS() ast.Expr {
	x := p.checkExpr(p.parseExpr())
	return x
}

// ----------------------------------------------------------------------------
// Declarations

func isValidImport(lit string) bool {
	const illegalChars = `!"#$%&'()*,:;<=>?[\]^{|}` + "`\uFFFD"
	s, _ := literal.Unquote(lit) // go/scanner returns a legal string literal
	if p := strings.LastIndexByte(s, ':'); p >= 0 {
		s = s[:p]
	}
	for _, r := range s {
		if !unicode.IsGraphic(r) || unicode.IsSpace(r) || strings.ContainsRune(illegalChars, r) {
			return false
		}
	}
	return s != ""
}

func (p *parser) parseImportSpec() *ast.ImportSpec {
	if p.trace {
		defer un(trace(p, "ImportSpec"))
	}

	c := p.openComments()

	var ident *ast.Ident
	if p.tok == token.IDENT {
		ident = p.parseIdentDecl()
		if internal.IsDef(ident.Name) {
			p.errf(p.pos, "cannot import package as definition identifier")
		}
	}

	pos := p.pos
	var path string
	var n int
	switch {
	case p.tok == token.STRING:
		path, n = p.lit, p.litLen()
		// The spec only allows single-line double-quoted strings.
		if !strings.HasPrefix(path, `"`) || strings.HasPrefix(path, `"""`) {
			p.errf(pos, "import path must be a double-quoted string")
		} else if !isValidImport(path) {
			p.errf(pos, "invalid import path: %s", path)
		}
		p.next()
	case p.tok == token.INTERPOLATION:
		p.errf(pos, "import path must not be interpolated")
		p.parseInterpolation()
	case p.tok.IsLiteral():
		p.errf(pos, "import path must be a string")
		p.next()
	default:
		p.errorExpected(pos, "import path")
		p.skipImportSpec()
	}
	p.expectComma() // skip over a comma or newline
	// collect imports
	spec := &ast.ImportSpec{
		Name: ident,
		Path: &ast.BasicLit{ValuePos: pos, ValueLen: n, Kind: token.STRING, Value: path},
	}
	c.closeNode(p, spec)

	return spec
}

// skipImportSpec skips to the end of a malformed import spec, without
// consuming the comma or the closing parenthesis of the import group,
// so that what follows is still parsed.
func (p *parser) skipImportSpec() {
	depth := 0 // of nested brackets within the import spec
	for p.tok != token.EOF {
		switch p.tok {
		case token.COMMA:
			if depth == 0 {
				return
			}
		case token.LPAREN, token.LBRACK, token.LBRACE:
			depth++
		case token.RPAREN, token.RBRACK, token.RBRACE:
			if depth > 0 {
				depth--
			} else if p.atCloser() {
				return
			}
		case token.INTERPOLATION:
			p.parseInterpolation()
			continue
		}
		p.next()
	}
}

func (p *parser) parseImports() *ast.ImportDecl {
	if p.trace {
		defer un(trace(p, "Imports"))
	}
	c := p.openComments()

	ident := p.parseIdent()
	var lparen, rparen token.Pos
	var list []*ast.ImportSpec
	if p.tok == token.LPAREN {
		lparen = p.pos
		p.next()
		p.openList()
		p.pushCloser(token.RPAREN)
		defer p.popCloser()
		for p.tok != token.RPAREN && p.tok != token.EOF {
			list = append(list, p.parseImportSpec())
		}
		p.closeList()
		rparen = p.expect(token.RPAREN)
		p.expectComma() // skip over a comma or newline
	} else {
		list = append(list, p.parseImportSpec())
	}

	d := &ast.ImportDecl{
		Import: ident.Pos(),
		Lparen: lparen,
		Specs:  list,
		Rparen: rparen,
	}
	c.closeNode(p, d)
	return d
}

// ----------------------------------------------------------------------------
// Source files

func (p *parser) parseFile() *ast.File {
	if p.trace {
		defer un(trace(p, "File"))
	}

	c := p.comments

	// Don't bother parsing the rest if we had errors scanning the first
	// Likely not a CUE source file at all.
	if p.errors != nil {
		return nil
	}
	p.openList()

	var decls []ast.Decl

	// Attributes before the package clause are file attributes.
	for p.tok == token.ATTRIBUTE {
		decls = append(decls, p.parseAttribute(true))
		p.consumeDeclComma()
	}

	// The package clause is not a declaration: it does not appear in any
	// scope.
	if p.tok == token.IDENT && p.lit == "package" {
		c := p.openComments()

		pos := p.pos
		var name *ast.Ident
		p.expect(token.IDENT)
		name = p.parseIdent()
		if name.Name == "_" && p.cfg.Mode&DeclarationErrors != 0 {
			p.errf(p.pos, "invalid package name _")
		}
		if internal.IsDef(name.Name) {
			p.errf(p.pos, "invalid package name %s", name.Name)
		}
		pkg := &ast.Package{
			PackagePos: pos,
			Name:       name,
		}
		decls = append(decls, pkg)
		p.expectComma() // skip over a comma or newline
		c.closeNode(p, pkg)
	}

	// Attributes after the package clause are file attributes only when an
	// import declaration follows them; see [ast.File.Preamble]. Their
	// experiments are read once that is known.
	var attrs []*ast.Attribute
	for p.tok == token.ATTRIBUTE {
		a := p.parseAttribute(false)
		attrs = append(attrs, a)
		decls = append(decls, a)
		p.consumeDeclComma()
	}
	if p.tok == token.IDENT && p.lit == "import" {
		for _, a := range attrs {
			p.addFileAttribute(a, false)
		}
	}

	// A file's own @version attribute takes precedence over the configured
	// version, which is the default for files without one. On failure, stop
	// after the preamble, which does not depend on experiments and is what
	// loaders need.
	expOK := p.setExperiments(cmp.Or(p.fileVersion, p.cfg.Version))
	if p.cfg.Mode&PackageClauseOnly == 0 {
		// import decls
		for p.tok == token.IDENT && p.lit == "import" {
			decls = append(decls, p.parseImports())
		}

		if expOK && p.cfg.Mode&ImportsOnly == 0 {
			// rest of package decls
			// TODO: loop and allow multiple expressions.
			if list := p.parseFieldList(); decls == nil {
				decls = list // with no preamble, use the list as is
			} else {
				decls = append(decls, list...)
			}
			p.expect(token.EOF)
		}
	}
	p.closeList()
	p.checkVersionAttrs(decls)

	f := &ast.File{Decls: decls}
	c.closeNode(p, f)
	return f
}
