package javaregex

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/runenames"
)

type flags int

const (
	ignoreCase flags = 1 << iota
	unixLines
	multiLine
	dotAll
	unicodeCase
	comments
	unicodeClass
)

// flagOf has the letters of (?i).
var flagOf = map[rune]flags{
	'i': ignoreCase, 'd': unixLines, 'm': multiLine, 's': dotAll,
	'u': unicodeCase, 'x': comments, 'U': unicodeClass | unicodeCase,
}

// Error is a mistake in a pattern. Its message is that of Java.
type Error struct {
	Description string
	Pattern     string
	Index       int // of the character, or -1
}

func (e *Error) Error() string {
	if e.Index < 0 {
		return e.Description + "\n" + e.Pattern
	}
	message := fmt.Sprintf("%s near index %d\n%s", e.Description, e.Index, e.Pattern)
	if e.Index < len(utf16.Encode([]rune(e.Pattern))) {
		message += "\n" + strings.Repeat(" ", e.Index) + "^"
	}
	return message
}

const end rune = -1

const newLine = `(?:\u000D\u000A|[` + verticalLine + `])`

// symbol is a character of the pattern. Between \Q and \E it is only itself.
type symbol struct {
	char   rune
	quoted bool
}

// parser reads a pattern of java.util.regex and writes it for the engine.
type parser struct {
	pattern string
	symbols []symbol
	at      int
	flags   flags
	names   map[string]int
	groups  int // the capturing groups that begin before this place
}

type parseError struct{ *Error }

func (p *parser) fail(at int, format string, args ...any) {
	panic(parseError{&Error{Description: fmt.Sprintf(format, args...), Pattern: p.pattern, Index: at}})
}

// translate returns the pattern for the engine and the numbers of its named
// groups.
func translate(pattern string) (translated string, names map[string]int, err error) {
	p := &parser{pattern: pattern, names: make(map[string]int)}
	defer func() {
		if failure := recover(); failure != nil {
			mistake, ok := failure.(parseError)
			if !ok {
				panic(failure)
			}
			err = mistake.Error
		}
	}()
	p.readSymbols()
	translated = p.alternatives()
	if p.at < len(p.symbols) {
		p.fail(p.at-1, "Unmatched closing ')'")
	}
	return translated, p.names, nil
}

func (p *parser) readSymbols() {
	quoted := false
	for rest := p.pattern; rest != ""; {
		switch {
		case !quoted && strings.HasPrefix(rest, `\Q`):
			quoted, rest = true, rest[2:]
			continue
		case quoted && strings.HasPrefix(rest, `\E`):
			quoted, rest = false, rest[2:]
			continue
		case !quoted && strings.HasPrefix(rest, `\\`):
			p.symbols = append(p.symbols, symbol{char: '\\'}, symbol{char: '\\'})
			rest = rest[2:]
			continue
		}
		r, size := utf8.DecodeRuneInString(rest)
		p.symbols = append(p.symbols, symbol{r, quoted})
		rest = rest[size:]
	}
}

// char returns the character at a place, and end after the last one or if it is
// quoted, so that it has no meaning.
func (p *parser) char(at int) rune {
	if at >= len(p.symbols) || p.symbols[at].quoted {
		return end
	}
	return p.symbols[at].char
}

// peek returns the next character. The flag x leaves out spaces and comments.
func (p *parser) peek() rune {
	for p.flags&comments != 0 && p.at < len(p.symbols) {
		switch c := p.char(p.at); {
		case c == ' ' || c >= '\t' && c <= '\r':
			p.at++
		case c == '#':
			for p.at < len(p.symbols) && !strings.ContainsRune(p.lineBreaks(), p.symbols[p.at].char) {
				p.at++
			}
		default:
			return c
		}
	}
	return p.char(p.at)
}

func (p *parser) lineBreaks() string {
	if p.flags&unixLines != 0 {
		return "\n"
	}
	return "\n\r\u0085\u2028\u2029"
}

func (p *parser) accept(c rune) bool {
	if p.peek() != c {
		return false
	}
	p.at++
	return true
}

func (p *parser) atEnd() bool {
	p.peek()
	return p.at >= len(p.symbols)
}

func (p *parser) alternatives() string {
	var out strings.Builder
	for {
		out.WriteString(p.sequence())
		if !p.accept('|') {
			return out.String()
		}
		out.WriteByte('|')
	}
}

func (p *parser) sequence() string {
	var out strings.Builder
	for {
		var atom string
		switch c := p.peek(); {
		case p.at >= len(p.symbols) || c == '|' || c == ')':
			return out.String()
		case c == '*' || c == '+' || c == '?':
			p.fail(p.at, "Dangling meta character '%c'", c)
		case c == '{': // repeats nothing
		case c == '(':
			var onlyFlags bool
			if atom, onlyFlags = p.group(); onlyFlags {
				continue
			}
		case c == '[':
			atom = p.class().String()
		case c == '\\':
			p.at++
			atom = p.escape()
		default:
			atom = p.symbol(c)
		}
		out.WriteString(p.repeated(atom))
	}
}

// symbol reads a character that is no escape and begins no group or class.
func (p *parser) symbol(c rune) string {
	p.at++
	breaks := setOf(lineBreak)
	afterReturn := `(?<!\u000D(?=\u000A))`
	if p.flags&unixLines != 0 {
		breaks, afterReturn = setOf(`\u000A`), ""
	}
	switch c {
	case '.':
		if p.flags&dotAll != 0 {
			return `[\s\S]`
		}
		return breaks.not().String()
	case '^':
		if p.flags&multiLine != 0 {
			return `(?:\A|(?<=` + breaks.String() + `)` + afterReturn + `)(?!\z)`
		}
		return `\A`
	case '$':
		if p.flags&multiLine != 0 {
			return `(?:(?=` + breaks.String() + `)` + afterReturn + `|\z)`
		}
		return p.lastLineEnd()
	}
	return p.literal(p.symbols[p.at-1].char)
}

// lastLineEnd is the end of the text or the line break before it.
func (p *parser) lastLineEnd() string {
	if p.flags&unixLines != 0 {
		return `(?=\u000A?\z)`
	}
	return `(?:(?=(?:\u000D\u000A|[` + lineBreak + `])?\z)(?<!\u000D(?=\u000A)))`
}

func (p *parser) literal(r rune) string { return p.span(r, r).String() }

func (p *parser) span(low, high rune) charSet {
	if p.flags&ignoreCase != 0 {
		return foldCase(low, high, p.flags&unicodeCase != 0)
	}
	return rangeOf(low, high)
}

// repeated reads the quantifier after an atom.
func (p *parser) repeated(atom string) string {
	var quantifier string
	switch c := p.peek(); c {
	case '*', '+', '?':
		p.at++
		quantifier = string(c)
	case '{':
		quantifier = p.counts()
	default:
		return atom
	}
	repeated := "(?:" + atom + ")" + quantifier
	if atom == newLine {
		repeated = "(?>" + atom + ")" + quantifier
	}
	switch {
	case p.accept('?'):
		return repeated + "?"
	case p.accept('+'):
		return "(?>" + repeated + ")"
	}
	return repeated
}

func (p *parser) counts() string {
	p.at++
	if c := p.char(p.at); c < '0' || c > '9' {
		p.fail(p.at, "Illegal repetition")
	}
	number := func() int {
		n := 0
		for c := p.peek(); c >= '0' && c <= '9'; c = p.peek() {
			if n = n*10 + int(c-'0'); n > math.MaxInt32 {
				p.fail(p.at, "Illegal repetition range")
			}
			p.at++
		}
		return n
	}
	least := number()
	quantifier := "{" + strconv.Itoa(least)
	if p.accept(',') {
		quantifier += ","
		if p.peek() != '}' {
			most := number()
			if p.peek() == '}' && most < least {
				p.fail(p.at, "Illegal repetition range")
			}
			quantifier += strconv.Itoa(most)
		}
	}
	if !p.accept('}') {
		p.fail(p.at, "Unclosed counted closure")
	}
	return quantifier + "}"
}

// group reads a group. onlyFlags is set for (?i), which holds until the group
// around it ends.
func (p *parser) group() (text string, onlyFlags bool) {
	p.at++
	before := p.flags
	open := "("
	if !p.accept('?') {
		p.groups++
	} else {
		switch c := p.peek(); c {
		case ':', '=', '!', '>':
			p.at++
			open = "(?" + string(c)
		case '<':
			p.at++
			if c := p.char(p.at); c == '=' || c == '!' {
				p.at++
				open = "(?<" + string(c)
				break
			}
			name := p.groupName()
			if _, ok := p.names[name]; ok {
				p.fail(p.at-1, "Named capturing group <%s> is already defined", name)
			}
			p.groups++
			p.names[name] = p.groups
		case '$', '@':
			p.fail(p.at, "Unknown group type")
		default:
			p.readFlags()
			if p.accept(')') {
				return "", true
			}
			if !p.accept(':') {
				p.fail(p.at, "Unknown inline modifier")
			}
			open = "(?:"
		}
	}
	text = open + p.alternatives() + ")"
	if !p.accept(')') {
		p.fail(p.at, "Unclosed group")
	}
	p.flags = before
	return text, false
}

func (p *parser) readFlags() {
	remove := false
	for {
		c := p.peek()
		flag, ok := flagOf[c]
		switch {
		case c == '-' && !remove:
			remove = true
		case !ok:
			return
		case remove:
			p.flags &^= flag
		default:
			p.flags |= flag
		}
		p.at++
	}
}

func isLatin(c rune) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// groupName reads the name of a group and the > after it.
func (p *parser) groupName() string {
	if !isLatin(p.peek()) {
		p.fail(p.at, "capturing group name does not start with a Latin letter")
	}
	var name strings.Builder
	for c := p.char(p.at); isLatin(c) || c >= '0' && c <= '9'; c = p.char(p.at) {
		name.WriteRune(c)
		p.at++
	}
	if p.char(p.at) != '>' {
		p.fail(p.at, "named capturing group is missing trailing '>'")
	}
	p.at++
	return name.String()
}

// escape reads what follows a backslash outside a class.
func (p *parser) escape() string {
	const mark = `[\p{M}\u200D]`
	switch c := p.char(p.at); {
	case c == 'A':
		p.at++
		return `\A`
	case c == 'G':
		p.at++
		return `\G`
	case c == 'z':
		p.at++
		return `\z`
	case c == 'Z':
		p.at++
		return p.lastLineEnd()
	case c == 'R':
		p.at++
		return newLine
	case c == 'X':
		p.at++
		return grapheme
	case c == 'b' && p.char(p.at+1) == '{' && p.char(p.at+2) == 'g' && p.char(p.at+3) == '}':
		p.at += 4
		return `(?:(?!` + mark + `)(?<!\u200D)(?<!\u000D(?=\u000A))|\A|\z)`
	case c == 'b' || c == 'B':
		p.at++
		// A mark belongs to the word if there is a letter or digit before it.
		const marked = `[\p{L}\p{Nd}]\p{Mn}+`
		word := p.word().String()
		before, after := word+`|`+marked, word+`|\p{Mn}(?<=`+marked+`)`
		if c == 'b' {
			return `(?:(?<=` + before + `)(?!` + after + `)|(?<!` + before + `)(?=` + after + `))`
		}
		return `(?:(?<=` + before + `)(?=` + after + `)|(?<!` + before + `)(?!` + after + `))`
	case c == 'k':
		p.at++
		if p.char(p.at) != '<' {
			p.fail(p.at, `\k is not followed by '<' for named capturing group`)
		}
		p.at++
		name := p.groupName()
		number, ok := p.names[name]
		if !ok {
			p.fail(p.at-1, "named capturing group <%s> does not exist", name)
		}
		return p.reference(number)
	case c >= '1' && c <= '9':
		number := 0
		for c := p.char(p.at); c >= '0' && c <= '9' && (number == 0 || number*10+int(c-'0') <= p.groups); c = p.char(p.at) {
			number = number*10 + int(c-'0')
			p.at++
		}
		return p.reference(number)
	}
	set, single := p.escapedSet()
	if set != nil {
		return set.String()
	}
	return p.literal(single)
}

// reference matches the text of a group. A group without text never matches.
func (p *parser) reference(group int) string {
	switch {
	case group > p.groups:
		return "(?!)"
	case p.flags&ignoreCase != 0:
		return fmt.Sprintf(`(?i:\k<%d>)`, group)
	}
	return fmt.Sprintf(`\k<%d>`, group)
}

func (p *parser) word() charSet {
	if p.flags&unicodeClass != 0 {
		return unicodeWord()
	}
	return setOf(`a-zA-Z0-9_`)
}

// escapedSet reads what follows a backslash, inside or outside a class: a set,
// or a single character.
func (p *parser) escapedSet() (*charSet, rune) {
	if p.at >= len(p.symbols) {
		p.fail(p.at, "Unescaped trailing backslash")
	}
	c := p.symbols[p.at].char
	p.at++
	either := func(set charSet, small rune) (*charSet, rune) {
		if c != small {
			set = set.not()
		}
		return &set, 0
	}
	switch c {
	case 'd', 'D':
		if p.flags&unicodeClass != 0 {
			return either(setOf(`\p{Nd}`), 'd')
		}
		return either(setOf(`0-9`), 'd')
	case 's', 'S':
		if p.flags&unicodeClass != 0 {
			return either(setOf(whiteSpace), 's')
		}
		return either(setOf(`\u0009-\u000D\u0020`), 's')
	case 'w', 'W':
		return either(p.word(), 'w')
	case 'h', 'H':
		return either(setOf(horizontal), 'h')
	case 'v', 'V':
		return either(setOf(verticalLine), 'v')
	case 'p', 'P':
		return either(p.namedSet(), 'p')
	case 'a':
		return nil, '\a'
	case 'e':
		return nil, 0x1B
	case 'f':
		return nil, '\f'
	case 'n':
		return nil, '\n'
	case 'r':
		return nil, '\r'
	case 't':
		return nil, '\t'
	case 'c':
		if p.at >= len(p.symbols) {
			p.fail(p.at-1, "Illegal control escape sequence")
		}
		p.at++
		return nil, p.symbols[p.at-1].char ^ 64
	case '0':
		return nil, p.octal()
	case 'x':
		return nil, p.hexadecimal()
	case 'u':
		return nil, p.unicodeEscape()
	case 'N':
		return nil, p.namedCharacter()
	}
	if isLatin(c) || c >= '0' && c <= '9' {
		p.fail(p.at-1, "Illegal/unsupported escape sequence")
	}
	return nil, c
}

func (p *parser) octal() rune {
	digit := func() (rune, bool) {
		c := p.peek()
		return c - '0', c >= '0' && c <= '7'
	}
	value, ok := digit()
	if !ok {
		p.fail(p.at, "Illegal octal escape sequence")
	}
	p.at++
	for limit := 1; limit <= 2; limit++ {
		next, ok := digit()
		if !ok || limit == 2 && value > 31 {
			break
		}
		value = value*8 + next
		p.at++
	}
	return value
}

func hexDigit(c rune) (rune, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func (p *parser) hexadecimal() rune {
	open := p.at
	var value rune
	if p.char(p.at) != '{' {
		for range 2 {
			digit, ok := hexDigit(p.peek())
			if !ok {
				p.fail(p.at, "Illegal hexadecimal escape sequence")
			}
			value = value*16 + digit
			p.at++
		}
		return value
	}
	p.at++
	digit, ok := hexDigit(p.char(p.at))
	if !ok {
		p.fail(open, "Illegal hexadecimal escape sequence")
	}
	for ; ok; digit, ok = hexDigit(p.char(p.at)) {
		if value = value*16 + digit; value > unicode.MaxRune {
			p.fail(p.at, "Hexadecimal codepoint is too big")
		}
		p.at++
	}
	if p.char(p.at) != '}' {
		p.fail(p.at, "Unclosed hexadecimal escape sequence")
	}
	p.at++
	return value
}

func (p *parser) unicodeEscape() rune {
	unit := func() rune {
		var value rune
		for range 4 {
			digit, ok := hexDigit(p.char(p.at))
			if !ok {
				p.fail(p.at, "Illegal Unicode escape sequence")
			}
			value = value*16 + digit
			p.at++
		}
		return value
	}
	first := unit()
	if first >= 0xD800 && first < 0xDC00 && p.char(p.at) == '\\' && p.char(p.at+1) == 'u' {
		before := p.at
		p.at += 2
		if pair := utf16.DecodeRune(first, unit()); pair != unicode.ReplacementChar {
			return pair
		}
		p.at = before
	}
	return first
}

func (p *parser) namedCharacter() rune {
	if p.char(p.at) != '{' {
		p.fail(p.at, "Illegal character name escape sequence")
	}
	p.at++
	begin := p.at
	for p.at < len(p.symbols) && p.char(p.at) != '}' {
		p.at++
	}
	if p.at >= len(p.symbols) {
		p.fail(max(p.at-1, begin), "Unclosed character name escape sequence")
	}
	name := p.text(begin, p.at)
	p.at++
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if known := runenames.Name(r); known != "" && strings.EqualFold(known, name) {
			return r
		}
	}
	p.fail(p.at-1, "Unknown character name [%s]", name)
	return 0
}

func (p *parser) text(from, to int) string {
	var text strings.Builder
	for _, s := range p.symbols[from:to] {
		text.WriteRune(s.char)
	}
	return text.String()
}

// namedSet reads the name after \p.
func (p *parser) namedSet() charSet {
	if p.peek() != '{' {
		name := "\x00"
		if p.at < len(p.symbols) {
			name = string(p.symbols[p.at].char)
		}
		set, ok := p.property(name)
		if !ok {
			p.fail(p.at, "Unknown character property name {%s}", name)
		}
		p.at++
		return set
	}
	p.at++
	begin := p.at
	for p.at < len(p.symbols) && p.char(p.at) != '}' {
		p.at++
	}
	if p.at >= len(p.symbols) {
		p.fail(p.at, "Unclosed character family")
	}
	name := p.text(begin, p.at)
	if name == "" {
		p.fail(p.at, "Empty character family")
	}
	set, ok := p.property(name)
	if key, value, isPair := strings.Cut(name, "="); !ok && isPair {
		p.fail(p.at, "Unknown Unicode property {name=<%s>, value=<%s>}", strings.ToLower(key), value)
	} else if !ok {
		p.fail(p.at, "Unknown character property name {%s}", name)
	}
	p.at++
	return set
}

// class reads a class from its [.
func (p *parser) class() charSet {
	p.at++
	negated := p.accept('^')
	set := p.classItems()
	p.at++ // the ]
	if negated {
		return set.not()
	}
	return set
}

// classItems reads a class up to its ], which is not read. An && with nothing
// after it intersects with the last item that is more than an ordinary
// character, and is an error after an ordinary character.
func (p *parser) classItems() charSet {
	var set, last charSet
	some, ordinary := false, false // whether there are items, and ordinary characters since the last &&
	for {
		c := p.peek()
		switch {
		case p.at >= len(p.symbols):
			p.fail(p.at-1, "Unclosed character class")
		case c == ']' && (some || ordinary):
			return set
		case c == '[':
			last, some, ordinary = p.class(), true, false
			set = set.or(last)
		case c == '&' && p.char(p.at+1) == '&':
			p.at += 2
			right, hasRight := p.rightSide()
			switch {
			case p.atEnd():
				continue
			case !hasRight && some && ordinary:
				p.fail(p.at-1, "Bad intersection syntax")
			case !hasRight && !some && !ordinary:
				p.fail(p.at-1, "Bad class syntax")
			case !some && !ordinary:
				set, last = right, right
			case hasRight:
				set, last = set.and(right), right
			case some:
				set = set.and(last)
			default:
				last = set
			}
			some, ordinary = true, false
		default:
			item, isOrdinary := p.classRange()
			if isOrdinary {
				ordinary = true
			} else {
				last, some, ordinary = item, true, false
			}
			set = set.or(item)
		}
	}
}

// rightSide reads what follows && in a class.
func (p *parser) rightSide() (set charSet, some bool) {
	for {
		switch c := p.peek(); {
		case p.at >= len(p.symbols) || c == ']' || c == '&':
			return set, some
		case c == '[':
			set, some = set.or(p.class()), true
		default:
			return set.or(p.classItems()), true
		}
	}
}

// classRange reads a character, a range or an escaped set in a class. ordinary
// is set for a character of Latin-1.
func (p *parser) classRange() (item charSet, ordinary bool) {
	set, low := p.classCharacter(false)
	if set != nil {
		return *set, false
	}
	if p.peek() != '-' {
		return p.span(low, low), low <= 0xFF
	}
	hyphen := p.at
	p.at++
	if next := p.peek(); next == ']' || next == '[' {
		p.at = hyphen
		return p.span(low, low), low <= 0xFF
	}
	if p.at >= len(p.symbols) {
		p.fail(p.at, "Illegal character range")
	}
	if p.peek() == '\\' && (p.char(p.at+1) == 'p' || p.char(p.at+1) == 'P') {
		p.fail(p.at+1, "Illegal/unsupported escape sequence")
	}
	set, high := p.classCharacter(true)
	if set != nil || high < low {
		p.fail(p.at-1, "Illegal character range")
	}
	return p.span(low, high), false
}

func (p *parser) classCharacter(rangeEnd bool) (*charSet, rune) {
	if p.peek() == '\\' {
		p.at++
		if p.at >= len(p.symbols) {
			p.fail(p.at, "Unclosed character class")
		}
		if p.char(p.at) == 'v' && (rangeEnd || p.char(p.at+1) == '-') {
			p.at++
			return nil, '\v' // the set of \v cannot begin or end a range
		}
		return p.escapedSet()
	}
	p.at++
	return nil, p.symbols[p.at-1].char
}
