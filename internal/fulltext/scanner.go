package fulltext

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

type tokenKind int

const (
	endToken     tokenKind = iota
	wordToken              // a word without wildcards
	patternToken           // a word with wildcards
	starToken              // *
	bareToken              // an operator before a space, which is no operator
	phraseToken            // "a phrase"
	regexpToken            // /a pattern/
	rangeToken             // [a TO b]
	andToken               // AND &&
	orToken                // OR ||
	notToken               // NOT !
	plusToken              // +
	minusToken             // -
	openToken              // (
	closeToken             // )
	colonToken             // :
	tildeToken             // ~ and what follows
	boostToken             // ^ and a number
)

type token struct {
	kind   tokenKind
	text   string // as in the query
	value  string
	bounds bounds // of a range
}

const (
	querySpace = " \t\n\r\u3000"
	// syntaxCharacters are no part of a word without a backslash before them.
	syntaxCharacters = querySpace + `!():^[]"{}~*?\/`
)

var boostNumber = regexp.MustCompile(`^[0-9]+(?:\.[0-9]+)?`)

type scanner struct{ rest string }

// scan splits a query into tokens. The last two ones are the end.
func scan(text string) ([]token, error) {
	s := &scanner{text}
	var tokens []token
	for {
		s.rest = strings.TrimLeft(s.rest, querySpace)
		if s.rest == "" {
			return append(tokens, token{}, token{}), nil
		}
		before := s.rest
		found, err := s.next()
		if err != nil {
			return nil, err
		}
		found.text = before[:len(before)-len(s.rest)]
		tokens = append(tokens, found)
	}
}

func (s *scanner) take(length int) string {
	taken := s.rest[:length]
	s.rest = s.rest[length:]
	return taken
}

var marks = map[byte]tokenKind{
	'+': plusToken, '-': minusToken, '!': notToken, '(': openToken, ')': closeToken, ':': colonToken,
}

func (s *scanner) next() (token, error) {
	first := s.rest[0]
	switch first {
	case '+', '-', '!':
		if strings.IndexAny(s.rest[1:], querySpace) == 0 {
			return token{kind: bareToken, value: s.take(1)}, nil
		}
		fallthrough
	case '(', ')', ':':
		s.take(1)
		return token{kind: marks[first]}, nil
	case '"':
		s.take(1)
		text, err := s.quoted()
		return token{kind: phraseToken, value: text}, err
	case '/':
		return s.regexp()
	case '[', '{':
		s.take(1)
		return s.span(first == '[')
	case '^':
		s.take(1)
		number := boostNumber.FindString(s.rest)
		if number == "" {
			return token{}, errors.New("a number must follow ^")
		}
		return token{kind: boostToken, value: s.take(len(number))}, nil
	case '~':
		s.take(1)
		length, _, err := s.wordLength(false)
		return token{kind: tildeToken, value: s.take(length)}, err
	case ']', '}':
		return token{}, errors.New("unexpected " + string(first))
	}
	length, wildcards, err := s.wordLength(true)
	if err != nil {
		return token{}, err
	}
	switch word := s.take(length); {
	case word == "*":
		return token{kind: starToken, value: word}, nil
	case wildcards:
		return token{kind: patternToken, value: word}, nil
	case word == "AND" || word == "&&":
		return token{kind: andToken}, nil
	case word == "OR" || word == "||":
		return token{kind: orToken}, nil
	case word == "NOT":
		return token{kind: notToken}, nil
	default:
		value, err := unescape(word)
		return token{kind: wordToken, value: value}, err
	}
}

// wordLength returns the length of the word that begins the rest, and if it
// has wildcards.
func (s *scanner) wordLength(allowWildcards bool) (length int, wildcards bool, err error) {
	for length < len(s.rest) {
		at := strings.IndexAny(s.rest[length:], syntaxCharacters)
		if at < 0 {
			return len(s.rest), wildcards, nil
		}
		length += at
		switch c := s.rest[length]; {
		case c == '\\':
			if length++; length == len(s.rest) {
				return 0, false, errors.New("a character must follow the backslash")
			}
			for length++; length < len(s.rest) && s.rest[length]&0xc0 == 0x80; { // the rest of a character
				length++
			}
		case allowWildcards && (c == '*' || c == '?'):
			wildcards = true
			length++
		default:
			return length, wildcards, nil
		}
	}
	return length, wildcards, nil
}

// quoted reads up to the closing quote.
func (s *scanner) quoted() (string, error) {
	for i := 0; i < len(s.rest); i++ {
		switch s.rest[i] {
		case '\\':
			i++
		case '"':
			text := s.take(i)
			s.take(1)
			return unescape(text)
		}
	}
	return "", errors.New("the phrase does not end")
}

// regexp reads up to the closing slash.
func (s *scanner) regexp() (token, error) {
	end := -1
	for i := 1; i < len(s.rest); i++ {
		if s.rest[i] == '/' {
			end = i
			if s.rest[i-1] != '\\' {
				break
			}
		}
	}
	if end < 0 {
		return token{}, errors.New("the regular expression does not end")
	}
	return token{kind: regexpToken, value: s.take(end + 1)[1:end]}, nil
}

// bounds are the first and the last term of a range.
type bounds struct {
	from, to               string
	openFrom, openTo       bool // without a first or a last term
	includeFrom, includeTo bool
}

func (b bounds) normalized(a analyzer) bounds {
	b.from, b.to = a.normalize(b.from), a.normalize(b.to)
	return b
}

func (b bounds) contain(term string) bool {
	return (b.openFrom || term > b.from || b.includeFrom && term == b.from) &&
		(b.openTo || term < b.to || b.includeTo && term == b.to)
}

// span reads a range after its opening bracket.
func (s *scanner) span(includeFrom bool) (token, error) {
	b := bounds{includeFrom: includeFrom}
	var err error
	if b.from, b.openFrom, err = s.bound(); err != nil {
		return token{}, err
	}
	s.rest = strings.TrimLeft(s.rest, querySpace)
	if !strings.HasPrefix(s.rest, "TO") || strings.IndexAny(s.rest[2:], " ]}") != 0 {
		return token{}, errors.New("TO must follow the first term of a range")
	}
	s.take(2)
	if b.to, b.openTo, err = s.bound(); err != nil {
		return token{}, err
	}
	s.rest = strings.TrimLeft(s.rest, querySpace)
	if s.rest == "" || s.rest[0] != ']' && s.rest[0] != '}' {
		return token{}, errors.New("the range does not end")
	}
	b.includeTo = s.take(1) == "]"
	return token{kind: rangeToken, bounds: b}, nil
}

func (s *scanner) bound() (text string, open bool, err error) {
	s.rest = strings.TrimLeft(s.rest, querySpace)
	if strings.HasPrefix(s.rest, `"`) {
		s.take(1)
		text, err = s.quoted()
		return text, false, err
	}
	length := strings.IndexAny(s.rest, " ]}")
	if length <= 0 {
		return "", false, errors.New("the range has no term")
	}
	if text = s.take(length); text == "*" {
		return "", true, nil
	}
	text, err = unescape(text)
	return text, false, err
}

// unescape removes the backslashes of a text, and replaces the numbers of
// characters after \u.
func unescape(text string) (string, error) {
	if !strings.Contains(text, `\`) {
		return text, nil
	}
	var out strings.Builder
	for {
		plain, rest, found := strings.Cut(text, `\`)
		out.WriteString(plain)
		if !found {
			return out.String(), nil
		}
		if rest == "" {
			return "", errors.New("a character must follow the backslash")
		}
		text = rest
		if rest[0] != 'u' {
			_, size := firstRune(rest)
			out.WriteString(rest[:size])
			text = rest[size:]
			continue
		}
		if len(rest) < 5 {
			return "", errors.New(`four digits must follow \u`)
		}
		number, err := strconv.ParseUint(rest[1:5], 16, 16)
		if err != nil {
			return "", errors.New(`four digits must follow \u`)
		}
		out.WriteRune(rune(number))
		text = rest[5:]
	}
}
