package cypher

import (
	"fmt"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind int

const (
	tEOF     tokKind = iota
	tInvalid         // a character that starts no token
	tIdent
	tKeyword
	tString
	tInterpolatedString
	tNumber
	tParam    // $name
	tDynamic  // $(name), used by dynamic labels and relationship types
	tLParen   // (
	tRParen   // )
	tLBrace   // {
	tRBrace   // }
	tLBracket // [
	tRBracket // ]
	tComma
	tDot     // .
	tDotDot  // ..
	tColon   // :
	tSemi    // ;
	tPipe    // |
	tAmp     // &
	tBang    // !
	tEq      // =
	tNeq     // <>
	tLt      // <
	tLe      // <=
	tGt      // >
	tGe      // >=
	tPlus    // +
	tMinus   // -
	tStar    // *
	tSlash   // /
	tPercent // %
	tPow     // ^
	tConcat  // ||
	tMatch   // =~
	tArrowL  // <-
	tArrowR  // ->
	tVecSim  // <->
)

type token struct {
	kind tokKind
	text string
	val  any
	pos  int
	// quoted marks a name in backticks.
	quoted bool
	// start and end delimit the token in the source.
	start, end int
}

func (t token) String() string {
	if t.text == "" {
		return tokName(t.kind)
	}
	return t.text
}

func tokName(k tokKind) string {
	switch k {
	case tEOF:
		return "end of input"
	case tIdent:
		return "identifier"
	case tKeyword:
		return "keyword"
	case tString:
		return "string"
	case tInterpolatedString:
		return "interpolated string"
	case tNumber:
		return "number"
	case tParam:
		return "parameter"
	case tLParen:
		return "'('"
	case tRParen:
		return "')'"
	case tLBrace:
		return "'{'"
	case tRBrace:
		return "'}'"
	case tLBracket:
		return "'['"
	case tRBracket:
		return "']'"
	case tComma:
		return "','"
	case tDot:
		return "'.'"
	case tDotDot:
		return "'..'"
	case tColon:
		return "':'"
	case tSemi:
		return "';'"
	case tPipe:
		return "'|'"
	case tAmp:
		return "'&'"
	case tBang:
		return "'!'"
	case tEq:
		return "'='"
	case tNeq:
		return "'<>'"
	case tLt:
		return "'<'"
	case tLe:
		return "'<='"
	case tGt:
		return "'>'"
	case tGe:
		return "'>='"
	case tPlus:
		return "'+'"
	case tMinus:
		return "'-'"
	case tStar:
		return "'*'"
	case tSlash:
		return "'/'"
	case tPercent:
		return "'%'"
	case tPow:
		return "'^'"
	case tConcat:
		return "'||'"
	case tMatch:
		return "'=~'"
	case tArrowL:
		return "'<-'"
	case tArrowR:
		return "'->'"
	case tVecSim:
		return "'<->'"
	default:
		return "token"
	}
}

var keywords = map[string]bool{
	"match": true, "optional": true, "where": true, "return": true,
	"create": true, "merge": true, "on": true, "set": true, "remove": true,
	"delete": true, "detach": true, "nodetach": true, "with": true, "unwind": true,
	"foreach": true, "as": true, "and": true, "or": true, "not": true,
	"xor": true, "distinct": true, "order": true, "by": true, "limit": true,
	"skip": true, "asc": true, "desc": true, "ascending": true, "descending": true, "true": true, "false": true,
	"null": true, "in": true, "starts": true, "ends": true, "contains": true,
	"from": true, "of": true,
	"is": true, "case": true, "when": true, "then": true, "else": true,
	"end": true, "union": true, "all": true, "using": true, "index": true,
	"scan": true, "call": true, "yield": true, "exists": true,
	"drop": true, "show": true, "terminate": true, "constraint": true, "constraints": true, "indexes": true,
	"for": true, "if": true,
	"any": true, "none": true, "single": true, "join": true, "disjoint": true, "auto": true,
	"shortest": true, "groups": true,
	"use": true, "load": true, "csv": true, "headers": true,
	"fieldterminator": true, "insert": true, "finish": true,
	"let": true, "filter": true, "next": true, "offset": true,
	"explain": true, "profile": true, "cypher": true, "runtime": true,
	"planner": true, "operatorengine": true, "transactions": true,
	"concurrent": true, "rows": true, "search": true, "normalized": true,
	"repeatable": true, "elements": true, "acyclic": true, "trail": true, "walk": true,
	"different": true,
	"vector":    true, "fulltext": true,
	"labeled": true, "error": true, "retry": true, "continue": true,
	"break": true, "fail": true, "report": true, "status": true,
}

type lexer struct {
	src  string
	pos  int
	toks []token
	// annotated is set if the text has an @.
	annotated bool
}

func lex(src string) ([]token, error) {
	l := &lexer{src: src}
	err := l.run()
	if err == nil && l.annotated {
		l.toks, _, err = dropAnnotations(src, l.toks)
	}
	return l.toks, err
}

// run reads the whole text.
func (l *lexer) run() error {
	for {
		if err := l.skipSpace(); err != nil {
			l.toks = nil
			return err
		}
		if l.pos >= len(l.src) {
			break
		}
		start, first := l.pos, len(l.toks)
		if err := l.lexToken(); err != nil {
			return err
		}
		for i := first; i < len(l.toks); i++ {
			l.toks[i].start, l.toks[i].end = start, l.pos
		}
	}
	l.toks = append(l.toks, token{kind: tEOF, pos: l.pos, start: l.pos, end: l.pos})
	return nil
}

// skipSpace moves past spaces and comments.
func (l *lexer) skipSpace() error {
	for l.pos < len(l.src) {
		r, size := utf8.DecodeRuneInString(l.src[l.pos:])
		switch {
		case isSpace(r):
			l.pos += size
		case r == '/' && l.peek(1) == '/':
			for l.pos < len(l.src) && l.src[l.pos] != '\n' && l.src[l.pos] != '\r' {
				l.pos++
			}
		case r == '/' && l.peek(1) == '*':
			length := strings.Index(l.src[l.pos+2:], "*/")
			if length < 0 {
				return fmt.Errorf("cypher: unterminated block comment at byte %d", l.pos)
			}
			l.pos += length + 4
		default:
			return nil
		}
	}
	return nil
}

func (l *lexer) peek(n int) byte {
	if l.pos+n < len(l.src) {
		return l.src[l.pos+n]
	}
	return 0
}

func (l *lexer) lexToken() error {
	c := l.src[l.pos]
	start := l.pos
	if (c == 's' || c == 'S') && (l.peek(1) == '\'' || l.peek(1) == '"') {
		return l.lexInterpolatedString(start)
	}

	// Multi-char operators with lookahead.
	switch {
	case c == '<' && l.peek(1) == '=':
		l.emit(tLe, "", nil)
		l.pos += 2
		return nil
	case c == '<' && l.peek(1) == '>':
		l.emit(tNeq, "", nil)
		l.pos += 2
		return nil
	case c == '<' && l.peek(1) == '-' && l.peek(2) == '>':
		l.emit(tVecSim, "", nil)
		l.pos += 3
		return nil
	case c == '<' && l.peek(1) == '-':
		l.emit(tArrowL, "", nil)
		l.pos += 2
		return nil
	case c == '>' && l.peek(1) == '=':
		l.emit(tGe, "", nil)
		l.pos += 2
		return nil
	case c == '=' && l.peek(1) == '~':
		l.emit(tMatch, "", nil)
		l.pos += 2
		return nil
	case c == '|' && l.peek(1) == '|':
		l.emit(tConcat, "", nil)
		l.pos += 2
		return nil
	case c == '!' && l.peek(1) == '=':
		return fmt.Errorf("cypher: unknown operator != at byte %d, use <>", l.pos)
	case c == '.' && l.peek(1) == '.':
		l.emit(tDotDot, "", nil)
		l.pos += 2
		return nil
	case c == '-' && l.peek(1) == '>':
		l.emit(tArrowR, "", nil)
		l.pos += 2
		return nil
	}

	// Leading-dot floats (.5) must be lexed as numbers before the '.' case.
	if c == '.' && isDigit(l.peek(1)) {
		return l.lexNumber()
	}

	switch c {
	case '$':
		l.pos++
		return l.lexParam(start)
	case '(':
		l.emit(tLParen, "", nil)
		l.pos++
		return nil
	case ')':
		l.emit(tRParen, "", nil)
		l.pos++
		return nil
	case '{':
		l.emit(tLBrace, "", nil)
		l.pos++
		return nil
	case '}':
		l.emit(tRBrace, "", nil)
		l.pos++
		return nil
	case '[':
		l.emit(tLBracket, "", nil)
		l.pos++
		return nil
	case ']':
		l.emit(tRBracket, "", nil)
		l.pos++
		return nil
	case ',':
		l.emit(tComma, "", nil)
		l.pos++
		return nil
	case '.':
		l.emit(tDot, "", nil)
		l.pos++
		return nil
	case ':':
		l.emit(tColon, "", nil)
		l.pos++
		return nil
	case ';':
		l.emit(tSemi, "", nil)
		l.pos++
		return nil
	case '|':
		l.emit(tPipe, "", nil)
		l.pos++
		return nil
	case '&':
		l.emit(tAmp, "", nil)
		l.pos++
		return nil
	case '!':
		l.emit(tBang, "", nil)
		l.pos++
		return nil
	case '=':
		l.emit(tEq, "", nil)
		l.pos++
		return nil
	case '+':
		l.emit(tPlus, "", nil)
		l.pos++
		return nil
	case '*':
		l.emit(tStar, "", nil)
		l.pos++
		return nil
	case '/':
		l.emit(tSlash, "", nil)
		l.pos++
		return nil
	case '%':
		l.emit(tPercent, "", nil)
		l.pos++
		return nil
	case '^':
		l.emit(tPow, "", nil)
		l.pos++
		return nil
	case '-':
		l.emit(tMinus, "", nil)
		l.pos++
		return nil
	case '<':
		l.emit(tLt, "", nil)
		l.pos++
		return nil
	case '>':
		l.emit(tGt, "", nil)
		l.pos++
		return nil
	case '\'', '"':
		return l.lexString()
	case '`':
		return l.lexDelimIdent()
	}

	if isDigit(c) {
		return l.lexNumber()
	}
	r, size := utf8.DecodeRuneInString(l.src[l.pos:])
	if isIdentStart(r) {
		return l.lexIdent()
	}
	l.pos += size
	l.emit(tInvalid, l.src[start:l.pos], nil)
	l.annotated = l.annotated || c == '@'
	return nil
}

// lexDelimIdent reads a backtick-delimited identifier. The content is used
// verbatim as the name and is always treated as an identifier (never a
// keyword), so reserved words such as `null` may be used as field names.
func (l *lexer) lexDelimIdent() error {
	start := l.pos
	l.pos++ // consume opening backtick
	var b []byte
	for l.pos < len(l.src) {
		if l.src[l.pos] == '`' {
			// doubled backtick escapes a literal backtick inside the name
			if l.peek(1) == '`' {
				b = append(b, '`')
				l.pos += 2
			} else {
				l.pos++ // consume closing backtick
				l.emit(tIdent, string(b), nil)
				l.toks[len(l.toks)-1].quoted = true
				return nil
			}
		} else {
			b = append(b, l.src[l.pos])
			l.pos++
		}
	}
	l.pos = start + 1
	l.emit(tInvalid, "`", nil)
	return nil
}

func (l *lexer) emit(k tokKind, text string, val any) {
	l.toks = append(l.toks, token{kind: k, text: text, val: val, pos: l.pos})
}

func (l *lexer) lexParam(start int) error {
	if l.peek(0) == '(' {
		l.pos++ // '('
		exprStart := l.pos
		depth := 1
		quote := byte(0)
		for l.pos < len(l.src) {
			c := l.src[l.pos]
			if quote != 0 {
				if c == '\\' {
					l.pos += 2
					continue
				}
				if c == quote {
					quote = 0
				}
				l.pos++
				continue
			}
			if c == '\'' || c == '"' || c == '`' {
				quote = c
				l.pos++
				continue
			}
			switch c {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					inner := strings.TrimSpace(l.src[exprStart:l.pos])
					l.emit(tDynamic, inner, exprStart+strings.Index(l.src[exprStart:l.pos], inner))
					l.pos++
					return nil
				}
			}
			l.pos++
		}
		return fmt.Errorf("cypher: expected ')' after dynamic token expression at byte %d", start)
	}
	if err := l.skipSpace(); err != nil {
		return err
	}
	if l.peek(0) == '`' {
		if err := l.lexDelimIdent(); err != nil {
			return err
		}
		l.toks[len(l.toks)-1].kind = tParam
		return nil
	}
	if r, _ := utf8.DecodeRuneInString(l.src[l.pos:]); !isIdentStart(r) && !isDigit(l.peek(0)) {
		return l.wrongParameter(start)
	}
	l.emit(tParam, l.identifier(), nil)
	return nil
}

// wrongParameter is the error for what follows a "$" that starts no name.
func (l *lexer) wrongParameter(start int) error {
	at := l.pos
	input := ""
	if at < len(l.src) {
		_, size := utf8.DecodeRuneInString(l.src[at:])
		input = l.src[at : at+size]
		if input == "'" || input == "\"" {
			if text := (&lexer{src: l.src, pos: at}); text.lexString() == nil {
				input = l.src[at:text.pos]
			}
		}
	}
	for i := len(l.toks) - 1; i >= 0; i-- {
		if l.toks[i].kind == tColon && (i == 0 || l.toks[i-1].kind != tColon) {
			return wrongInputAt(at, input, "'(', 'ALL' or 'ANY'")
		}
		break
	}
	return &versionedError{
		wrongInputAt(at, input, "an identifier or an integer value"),
		wrongInputAt(at, input, "an identifier, an integer value or an octal integer value"),
	}
}

func (l *lexer) lexString() error {
	quote := l.src[l.pos]
	start := l.pos
	l.pos++
	var sb strings.Builder
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		if c == quote {
			l.pos++
			l.emit(tString, "", sb.String())
			return nil
		}
		if c == '\\' && l.pos+1 < len(l.src) {
			sb.WriteString(unescape(l.src[l.pos+1]))
			l.pos += 2
			continue
		}
		r, sz := utf8.DecodeRuneInString(l.src[l.pos:])
		sb.WriteRune(r)
		l.pos += sz
	}
	return &placedError{
		place:   place{offset: start},
		message: "Failed to parse string literal. The query must contain an even number of non-escaped quotes.",
		code:    "42I19",
	}
}

// lexInterpolatedString keeps the literal body raw so the expression parser
// can distinguish escaped braces from {expression} placeholders.
func (l *lexer) lexInterpolatedString(start int) error {
	quote := l.src[l.pos+1]
	l.pos += 2
	bodyStart := l.pos
	for l.pos < len(l.src) {
		if l.src[l.pos] == '\\' {
			l.pos += 2
			continue
		}
		if l.src[l.pos] == '{' {
			end, err := interpolationExpressionEnd(l.src, l.pos+1)
			if err != nil {
				return fmt.Errorf("cypher: unterminated interpolated expression starting at byte %d: %w", l.pos, err)
			}
			l.pos = end + 1
			continue
		}
		if l.src[l.pos] == quote {
			body := l.src[bodyStart:l.pos]
			l.pos++
			l.emit(tInterpolatedString, body, nil)
			return nil
		}
		_, size := utf8.DecodeRuneInString(l.src[l.pos:])
		l.pos += size
	}
	return fmt.Errorf("cypher: unterminated interpolated string starting at byte %d", start)
}

func decodeInterpolatedLiteral(input string) string {
	var output strings.Builder
	for position := 0; position < len(input); position++ {
		if input[position] != '\\' || position+1 >= len(input) {
			output.WriteByte(input[position])
			continue
		}
		position++
		if escape := input[position]; escape == '{' || escape == '}' {
			output.WriteByte(escape)
		} else {
			output.WriteString(unescape(escape))
		}
	}
	return output.String()
}

func (l *lexer) lexNumber() error {
	start := l.pos
	decimal := l.src[l.pos] != '0' || l.peek(1) != 'x' && l.peek(1) != 'X'
	for l.pos < len(l.src) {
		r, size := utf8.DecodeRuneInString(l.src[l.pos:])
		if !isIdentPart(r) {
			text := l.src[start:l.pos]
			fraction := r == '.' && !strings.Contains(text, ".")
			exponentSign := (r == '+' || r == '-') && strings.HasSuffix(strings.ToLower(text), "e")
			if !decimal || !fraction && !exponentSign || !isDigit(l.peek(1)) {
				break
			}
		}
		l.pos += size
	}
	text := l.src[start:l.pos]
	l.emit(tNumber, text, numberLiteral(text))
	return nil
}

// int64OverflowMag marks an integer literal whose magnitude is exactly 2^63
// (one beyond MaxInt64). It is only valid when negated to MinInt64; a bare
// positive occurrence is an overflow error.
const int64OverflowMag = math.MinInt64

// identifier reads the characters of a name.
func (l *lexer) identifier() string {
	start := l.pos
	for l.pos < len(l.src) {
		r, size := utf8.DecodeRuneInString(l.src[l.pos:])
		if !isIdentPart(r) {
			break
		}
		l.pos += size
	}
	return l.src[start:l.pos]
}

func (l *lexer) lexIdent() error {
	text := l.identifier()
	if keywords[strings.ToLower(text)] {
		l.emit(tKeyword, text, nil) // keep original case; keyword matching lowercases
	} else {
		l.emit(tIdent, text, nil)
	}
	return nil
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

// isSpace, isIdentStart and isIdentPart follow Neo4j. A character that can
// start a name must also be a part of names, or the lexer does not advance.
func isSpace(r rune) bool {
	return r >= '\t' && r <= '\r' || r >= 0x1c && r <= 0x1f || r == 0x85 || unicode.Is(unicode.Z, r)
}

func isIdentStart(r rune) bool { return unicode.In(r, unicode.L, unicode.Nl, unicode.Pc) }

func isIdentPart(r rune) bool {
	return isIdentStart(r) || unicode.In(r, unicode.Nd, unicode.Mn, unicode.Mc, unicode.Sc, unicode.Cf)
}
