package codegraph

import (
	"bytes"
	"strings"
)

// tsImports returns the module specifiers a TypeScript or TSX file imports or
// re-exports from, in source order. It reads static imports only: a dynamic
// import(), a require() call and `import x = require()` are not listed.
//
// It is a scanner in plain Go, not a parser, so every build of Peasant reads
// TypeScript the same way: releases are built without cgo and cannot link a C
// parser. An import statement can be recognized from its own tokens, so all the
// scanner needs from the rest of the file is what is not code: comments,
// strings, templates and regular expressions. Text between JSX tags is scanned
// as if it were code; an apostrophe or a slash there is given up at the end of
// its line, so it cannot hide the lines that follow.
//
// It never fails. A file that is not valid TypeScript gives the imports that
// can still be read. ts_imports_parser_test.go compares it with tree-sitter.
func tsImports(src []byte) []string {
	s := tsScanner{src: bytes.TrimPrefix(src, []byte("\ufeff"))}
	if bytes.HasPrefix(s.src, []byte("#!")) {
		s.skipLine()
	}
	var out []string
	token := s.next()
	for token.kind != tsTokenEnd {
		if token.kind != tsTokenWord || !token.startsStatement {
			token = s.next()
			continue
		}
		var specifier string
		switch token.keyword {
		case tsKeywordImport:
			specifier, token = s.importSource()
		case tsKeywordExport:
			specifier, token = s.exportSource()
		default:
			token = s.next()
		}
		if specifier != "" {
			out = append(out, specifier)
		}
	}
	return out
}

// tsKeyword is a word that import and export statements are recognized by.
type tsKeyword int

const (
	// tsKeywordNone is any other word.
	tsKeywordNone tsKeyword = iota
	tsKeywordImport
	tsKeywordExport
	tsKeywordFrom
	tsKeywordType
)

var tsKeywords = map[string]tsKeyword{
	"import": tsKeywordImport,
	"export": tsKeywordExport,
	"from":   tsKeywordFrom,
	"type":   tsKeywordType,
}

// tsTokenKind classifies the tokens the scanner tells apart.
type tsTokenKind int

const (
	tsTokenEnd tsTokenKind = iota
	tsTokenWord
	tsTokenString
	// tsTokenMark is one byte of punctuation.
	tsTokenMark
	// tsTokenLiteral is a template or a regular expression. Its text is not kept.
	tsTokenLiteral
)

type tsToken struct {
	kind tsTokenKind
	// text is the word, the punctuation byte, or the string without its quotes.
	text string
	// keyword is set on a word only.
	keyword tsKeyword
	// startsStatement reports whether a statement can begin at this token: it is
	// the first on its line, or it follows `;`, `{` or `}`.
	startsStatement bool
}

func (t tsToken) isMark(mark string) bool { return t.kind == tsTokenMark && t.text == mark }

// endsStatement reports whether a statement can begin right after t.
func (t tsToken) endsStatement() bool {
	switch t.kind {
	case tsTokenEnd:
		return true
	case tsTokenMark:
		return strings.Contains(";{}", t.text)
	default:
		return false
	}
}

// importSource reads the statement after the word `import` and returns its
// module specifier, or "" when it has none, and the first token it did not use.
func (s *tsScanner) importSource() (string, tsToken) {
	token := s.next()
	if token.kind == tsTokenString {
		return token.text, s.next()
	}
	return s.fromSource(token)
}

// exportSource is importSource for the word `export`. Only `export *` and
// `export {}`, each with an optional `type`, can name a module.
func (s *tsScanner) exportSource() (string, tsToken) {
	token := s.next()
	if token.keyword == tsKeywordType {
		token = s.next()
	}
	if !token.isMark("*") && !token.isMark("{") {
		return "", token
	}
	return s.fromSource(token)
}

// fromSource reads a clause that starts at token up to `from "specifier"`. A
// token that cannot be part of a clause ends it without a specifier.
func (s *tsScanner) fromSource(token tsToken) (string, tsToken) {
	afterFrom, inBraces := false, false
	for {
		switch {
		case token.kind == tsTokenString && afterFrom && !inBraces:
			return token.text, s.next()
		case token.kind == tsTokenString && inBraces: // import { "a-b" as c }
		case token.kind == tsTokenWord:
		case token.isMark("{") && !inBraces:
			inBraces = true
		case token.isMark("}") && inBraces:
			inBraces = false
		case token.isMark("*"), token.isMark(","):
		default:
			return "", token
		}
		afterFrom = token.keyword == tsKeywordFrom
		token = s.next()
	}
}

type tsScanner struct {
	src []byte
	pos int
	// last is the token before pos.
	last tsToken
	// open holds one entry per open brace: true for the `${` of a template,
	// whose closing brace continues the template.
	open []bool
	// noRegexBefore is the end of a line on which a regular expression was
	// looked for and not found, so that line is searched only once.
	noRegexBefore int
}

// next returns the next token that is not a space or a comment.
func (s *tsScanner) next() tsToken {
	newLine := s.skipTrivia()
	token := tsToken{startsStatement: newLine || s.last.endsStatement()}
	if s.pos >= len(s.src) {
		return tsToken{}
	}
	start := s.pos
	c := s.src[s.pos]
	switch {
	case isTSWordByte(c):
		for s.pos < len(s.src) && isTSWordByte(s.src[s.pos]) {
			s.pos++
		}
		token.kind, token.text = tsTokenWord, string(s.src[start:s.pos])
		token.keyword = tsKeywords[token.text]
	case (c == '"' || c == '\'') && s.skipQuoted(c):
		token.kind, token.text = tsTokenString, string(s.src[start+1:s.pos-1])
	case c == '`':
		s.pos++
		s.skipTemplate()
		token.kind = tsTokenLiteral
	case c == '}' && s.closeBrace():
		s.skipTemplate()
		token.kind = tsTokenLiteral
	case c == '/' && s.regexCanStart() && s.skipRegex():
		token.kind = tsTokenLiteral
	default:
		if c == '{' {
			s.open = append(s.open, false)
		}
		s.pos = start + 1
		token.kind, token.text = tsTokenMark, string(s.src[start:s.pos])
	}
	s.last = token
	return token
}

// skipTrivia moves past spaces and comments and reports whether it crossed the
// end of a line.
func (s *tsScanner) skipTrivia() bool {
	newLine := false
	for s.pos < len(s.src) {
		rest := s.src[s.pos:]
		switch {
		case rest[0] == '\n' || rest[0] == '\r':
			newLine = true
			s.pos++
		case strings.IndexByte(" \t\v\f", rest[0]) >= 0:
			s.pos++
		case bytes.HasPrefix(rest, []byte("//")):
			s.skipLine()
		case bytes.HasPrefix(rest, []byte("/*")):
			end := bytes.Index(rest[2:], []byte("*/"))
			if end < 0 {
				s.pos = len(s.src)
				return newLine
			}
			comment := rest[:end+4]
			newLine = newLine || bytes.IndexByte(comment, '\n') >= 0
			s.pos += len(comment)
		default:
			return newLine
		}
	}
	return newLine
}

func (s *tsScanner) skipLine() { s.pos = s.lineEnd() }

// lineEnd returns the position of the end of the current line.
func (s *tsScanner) lineEnd() int {
	if i := bytes.IndexByte(s.src[s.pos:], '\n'); i >= 0 {
		return s.pos + i
	}
	return len(s.src)
}

// skipQuoted moves past the string that starts here. It reports false, and does
// not move, when the line ends first: the quote is then not a string.
func (s *tsScanner) skipQuoted(quote byte) bool {
	for i := s.pos + 1; i < len(s.src); i++ {
		switch s.src[i] {
		case '\\':
			i++
		case '\n':
			return false
		case quote:
			s.pos = i + 1
			return true
		}
	}
	return false
}

// skipTemplate moves past template text, up to its closing backtick or into
// its next `${`, where code starts again.
func (s *tsScanner) skipTemplate() {
	for s.pos < len(s.src) {
		c := s.src[s.pos]
		s.pos++
		switch {
		case c == '\\':
			s.pos = min(s.pos+1, len(s.src))
		case c == '`':
			return
		case c == '$' && s.pos < len(s.src) && s.src[s.pos] == '{':
			s.pos++
			s.open = append(s.open, true)
			return
		}
	}
}

// closeBrace closes the innermost brace. It reports true, and moves past the
// brace, when that brace was the `${` of a template.
func (s *tsScanner) closeBrace() bool {
	if len(s.open) == 0 {
		return false
	}
	template := s.open[len(s.open)-1]
	s.open = s.open[:len(s.open)-1]
	if template {
		s.pos++
	}
	return template
}

// tsWordsBeforeRegex are the words an expression can follow, so a slash after
// one starts a regular expression. After any other word it divides.
var tsWordsBeforeRegex = map[string]bool{
	"await": true, "case": true, "delete": true, "do": true, "else": true,
	"in": true, "instanceof": true, "new": true, "of": true, "return": true,
	"throw": true, "typeof": true, "void": true, "yield": true,
}

// regexCanStart reports whether a slash here starts a regular expression. After
// a value it divides, and after `<` it closes a JSX tag.
func (s *tsScanner) regexCanStart() bool {
	if s.pos < s.noRegexBefore {
		return false
	}
	switch s.last.kind {
	case tsTokenEnd:
		return true
	case tsTokenWord:
		return tsWordsBeforeRegex[s.last.text]
	case tsTokenMark:
		switch s.last.text {
		case ")", "]", "}", "<":
			return false
		}
		return true
	default:
		return false
	}
}

// skipRegex moves past the regular expression that starts here. It reports
// false, and does not move, when the line ends first. Its flags are left to be
// read as a word.
func (s *tsScanner) skipRegex() bool {
	inClass := false
	for i := s.pos + 1; i < len(s.src); i++ {
		switch s.src[i] {
		case '\\':
			i++
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '/':
			if !inClass {
				s.pos = i + 1
				return true
			}
		case '\n':
			s.noRegexBefore = i
			return false
		}
	}
	s.noRegexBefore = len(s.src)
	return false
}

// isTSWordByte reports whether c can be part of an identifier or a number. Every
// byte of a character outside ASCII counts.
func isTSWordByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	default:
		return c == '_' || c == '$' || c >= 0x80
	}
}
