package cypher

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind int

const (
	tEOF tokKind = iota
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
	tNeq     // <> or !=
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
	"drop": true, "show": true, "constraint": true, "constraints": true, "indexes": true,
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
}

func lex(src string) ([]token, error) {
	l := &lexer{src: src}
	for l.pos < len(l.src) {
		c := l.src[l.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			l.pos++
		case c == '/' && l.peek(1) == '/':
			for l.pos < len(l.src) && l.src[l.pos] != '\n' {
				l.pos++
			}
		case c == '/' && l.peek(1) == '*':
			l.pos += 2
			for l.pos < len(l.src) && !(l.src[l.pos] == '*' && l.peek(1) == '/') {
				l.pos++
			}
			if l.pos >= len(l.src) {
				return nil, fmt.Errorf("cypher: unterminated block comment at byte %d", l.pos)
			}
			l.pos += 2
		default:
			start, first := l.pos, len(l.toks)
			if err := l.lexToken(); err != nil {
				return nil, err
			}
			for i := first; i < len(l.toks); i++ {
				l.toks[i].start, l.toks[i].end = start, l.pos
			}
		}
	}
	l.toks = append(l.toks, token{kind: tEOF, pos: l.pos})
	return l.toks, nil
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
		l.emit(tNeq, "", nil)
		l.pos += 2
		return nil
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
	if c == '-' && l.peek(1) == '.' && isDigit(l.peek(2)) {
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

	if isDigit(c) || (c == '-' && isDigit(l.peek(1))) {
		return l.lexNumber()
	}
	r, _ := utf8.DecodeRuneInString(l.src[l.pos:])
	if isIdentStart(r) {
		return l.lexIdent()
	}
	return fmt.Errorf("cypher: unexpected character %q at byte %d", string(rune(c)), start)
}

// lexDelimIdent reads a backtick-delimited identifier. The content is used
// verbatim as the name and is always treated as an identifier (never a
// keyword), so reserved words such as `null` may be used as field names.
func (l *lexer) lexDelimIdent() error {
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
				return nil
			}
		} else {
			b = append(b, l.src[l.pos])
			l.pos++
		}
	}
	return fmt.Errorf("cypher: unterminated delimited identifier")
}

func (l *lexer) emit(k tokKind, text string, val any) {
	l.toks = append(l.toks, token{kind: k, text: text, val: val, pos: l.pos})
}

func (l *lexer) lexParam(start int) error {
	if l.pos >= len(l.src) {
		return fmt.Errorf("cypher: expected parameter name after '$' at byte %d", start)
	}
	if l.src[l.pos] == '(' {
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
					if inner == "" {
						return fmt.Errorf("cypher: expected dynamic token expression after '$(' at byte %d", start)
					}
					l.emit(tDynamic, inner, nil)
					l.pos++
					return nil
				}
			}
			l.pos++
		}
		return fmt.Errorf("cypher: expected ')' after dynamic token expression at byte %d", start)
	}
	c := l.src[l.pos]
	r, _ := utf8.DecodeRuneInString(l.src[l.pos:])
	if !isIdentStart(r) && !(c >= '0' && c <= '9') {
		return fmt.Errorf("cypher: expected parameter name after '$' at byte %d", start)
	}
	nameStart := l.pos
	for l.pos < len(l.src) {
		r, size := utf8.DecodeRuneInString(l.src[l.pos:])
		if !isIdentPart(r) {
			break
		}
		l.pos += size
	}
	l.emit(tParam, l.src[nameStart:l.pos], nil)
	return nil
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
			esc := l.src[l.pos+1]
			switch esc {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case 'r':
				sb.WriteByte('\r')
			case '\\':
				sb.WriteByte('\\')
			case '\'', '"':
				sb.WriteByte(esc)
			case 'u', 'U':
				n := 4
				if esc == 'U' {
					n = 8
				}
				if l.pos+1+n >= len(l.src) {
					return fmt.Errorf("cypher: invalid unicode escape in string")
				}
				hex := l.src[l.pos+2 : l.pos+2+n]
				cp, err := strconv.ParseUint(hex, 16, 32)
				if err != nil {
					return fmt.Errorf("cypher: invalid unicode escape %q in string", "\\"+string(esc)+hex)
				}
				sb.WriteRune(rune(cp))
				l.pos += 2 + n
				continue
			default:
				sb.WriteByte(esc)
			}
			l.pos += 2
			continue
		}
		r, sz := utf8.DecodeRuneInString(l.src[l.pos:])
		sb.WriteRune(r)
		l.pos += sz
	}
	return fmt.Errorf("cypher: unterminated string starting at byte %d", start)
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

func decodeInterpolatedLiteral(input string) (string, error) {
	var output strings.Builder
	for position := 0; position < len(input); {
		if input[position] != '\\' || position+1 >= len(input) {
			r, size := utf8.DecodeRuneInString(input[position:])
			output.WriteRune(r)
			position += size
			continue
		}
		escape := input[position+1]
		switch escape {
		case 'n':
			output.WriteByte('\n')
		case 't':
			output.WriteByte('\t')
		case 'b':
			output.WriteByte('\b')
		case 'f':
			output.WriteByte('\f')
		case 'r':
			output.WriteByte('\r')
		case '\\', '\'', '"':
			output.WriteByte(escape)
		case 'u', 'U':
			digits := 4
			if escape == 'U' {
				digits = 8
			}
			if position+2+digits > len(input) {
				return "", fmt.Errorf("cypher: invalid unicode escape in interpolated string")
			}
			codepoint, err := strconv.ParseUint(input[position+2:position+2+digits], 16, 32)
			if err != nil {
				return "", fmt.Errorf("cypher: invalid unicode escape in interpolated string")
			}
			output.WriteRune(rune(codepoint))
			position += 2 + digits
			continue
		default:
			output.WriteByte(escape)
		}
		position += 2
	}
	return output.String(), nil
}

func (l *lexer) lexNumber() error {
	start := l.pos
	neg := false
	if l.src[l.pos] == '-' {
		neg = true
		l.pos++
	}
	// Hexadecimal (0x/0X) and octal (0o/0O) integer literals.
	if l.pos+1 < len(l.src) && l.src[l.pos] == '0' {
		nxt := l.src[l.pos+1]
		if nxt == 'x' || nxt == 'X' {
			l.pos += 2
			hstart := l.pos
			for l.pos < len(l.src) && isHex(l.src[l.pos]) {
				l.pos++
			}
			if l.pos == hstart {
				return fmt.Errorf("cypher: bad hexadecimal literal at byte %d", start)
			}
			v, err := strconv.ParseUint(l.src[hstart:l.pos], 16, 64)
			if err != nil {
				return fmt.Errorf("cypher: bad hexadecimal literal %q: %v", l.src[hstart:l.pos], err)
			}
			const lim uint64 = 1 << 63 // MaxInt64+1 == -MinInt64
			if v > lim {
				return fmt.Errorf("cypher: integer literal %s is too large", l.src[start:l.pos])
			}
			var val any
			if v == lim {
				val = int64OverflowMag // magnitude 2^63; valid only as -MinInt64
			} else {
				i := int64(v)
				if neg {
					i = -i
				}
				val = i
			}
			l.emit(tNumber, l.src[start:l.pos], val)
			return nil
		}
		if nxt == 'o' || nxt == 'O' {
			l.pos += 2
			ostart := l.pos
			for l.pos < len(l.src) && l.src[l.pos] >= '0' && l.src[l.pos] <= '7' {
				l.pos++
			}
			if l.pos == ostart {
				return fmt.Errorf("cypher: bad octal literal at byte %d", start)
			}
			v, err := strconv.ParseUint(l.src[ostart:l.pos], 8, 64)
			if err != nil {
				return fmt.Errorf("cypher: bad octal literal %q: %v", l.src[ostart:l.pos], err)
			}
			const lim uint64 = 1 << 63 // MaxInt64+1 == -MinInt64
			if v > lim {
				return fmt.Errorf("cypher: integer literal %s is too large", l.src[start:l.pos])
			}
			var val any
			if v == lim {
				val = int64OverflowMag // magnitude 2^63; valid only as -MinInt64
			} else {
				i := int64(v)
				if neg {
					i = -i
				}
				val = i
			}
			l.emit(tNumber, l.src[start:l.pos], val)
			return nil
		}
	}
	// Decimal integer part (may be empty for .5-style floats).
	for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
		l.pos++
	}
	isFloat := false
	if l.pos < len(l.src) && l.src[l.pos] == '.' && l.pos+1 < len(l.src) && isDigit(l.src[l.pos+1]) {
		isFloat = true
		l.pos++
		for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
			l.pos++
		}
	}
	// Exponent (e/E, optional sign) forces a float.
	if l.pos < len(l.src) && (l.src[l.pos] == 'e' || l.src[l.pos] == 'E') {
		ep := l.pos + 1
		if ep < len(l.src) && (l.src[ep] == '+' || l.src[ep] == '-') {
			ep++
		}
		if ep < len(l.src) && isDigit(l.src[ep]) {
			isFloat = true
			l.pos = ep
			for l.pos < len(l.src) && isDigit(l.src[l.pos]) {
				l.pos++
			}
		}
	}
	text := l.src[start:l.pos]
	var val any
	if isFloat {
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return fmt.Errorf("cypher: bad number %q: %v", text, err)
		}
		val = f
	} else {
		i, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			// Only the exact magnitude 2^63 is recoverable (as -MinInt64); any
			// other overflow is a genuine "integer is too large" error.
			if text == "9223372036854775808" {
				val = int64OverflowMag
			} else {
				return fmt.Errorf("cypher: integer literal %s is too large", text)
			}
		} else {
			val = i
		}
	}
	l.emit(tNumber, text, val)
	return nil
}

// int64OverflowMag marks an integer literal whose magnitude is exactly 2^63
// (one beyond MaxInt64). It is only valid when negated to MinInt64; a bare
// positive occurrence is an overflow error.
const int64OverflowMag = math.MinInt64

func isHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func (l *lexer) lexIdent() error {
	start := l.pos
	for l.pos < len(l.src) {
		r, size := utf8.DecodeRuneInString(l.src[l.pos:])
		if !isIdentPart(r) {
			break
		}
		l.pos += size
	}
	text := l.src[start:l.pos]
	if keywords[strings.ToLower(text)] {
		l.emit(tKeyword, text, nil) // keep original case; keyword matching lowercases
	} else {
		l.emit(tIdent, text, nil)
	}
	return nil
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }

func isIdentStart(r rune) bool {
	otherIDStart := unicode.Properties["Other_ID_Start"]
	return r == '_' || unicode.IsLetter(r) || (otherIDStart != nil && unicode.Is(otherIDStart, r))
}

func isIdentPart(r rune) bool {
	otherIDContinue := unicode.Properties["Other_ID_Continue"]
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || unicode.Is(unicode.Pc, r) || (otherIDContinue != nil && unicode.Is(otherIDContinue, r))
}
