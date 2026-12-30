package fulltext

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func firstRune(text string) (rune, int) { return utf8.DecodeRuneInString(text) }

// parsePattern reads a word with * for any characters and ? for one.
func parsePattern(pattern string) func(term string) bool {
	type part struct {
		character rune
		any, one  bool
	}
	var parts []part
	for pattern != "" {
		r, size := firstRune(pattern)
		pattern = pattern[size:]
		switch r {
		case '*':
			parts = append(parts, part{any: true})
			continue
		case '?':
			parts = append(parts, part{one: true})
			continue
		case '\\':
			if pattern != "" {
				r, size = firstRune(pattern)
				pattern = pattern[size:]
			}
		}
		parts = append(parts, part{character: r})
	}
	return func(term string) bool {
		runes := []rune(term)
		at, i := 0, 0
		star, retry := -1, 0 // the last * and where to try again after it
		for i < len(runes) {
			switch {
			case at < len(parts) && parts[at].any:
				star, retry = at, i
				at++
			case at < len(parts) && (parts[at].one || parts[at].character == runes[i]):
				at++
				i++
			case star >= 0:
				retry++
				at, i = star+1, retry
			default:
				return false
			}
		}
		for at < len(parts) && parts[at].any {
			at++
		}
		return at == len(parts)
	}
}

// expression is a part of a regular expression. It returns the places where a
// match can end that starts at one of the given places.
type expression func(text []rune, starts places) places

// places has an element for each place in a text and for its end.
type places []bool

func (p places) none() bool {
	for _, set := range p {
		if set {
			return false
		}
	}
	return true
}

// parseRegexp reads a regular expression with the operators of Lucene:
//
//	| & * + ? {n} {n,} {n,m} [a-z] [^a-z] . # @ "text" (a) () <1-20> \d \w \s
func parseRegexp(pattern string) (func(term string) bool, error) {
	if pattern == "" {
		return func(term string) bool { return term == "" }, nil
	}
	p := &regexpParser{rest: pattern}
	whole, err := p.union(0)
	if err != nil {
		return nil, err
	}
	if p.rest != "" {
		return nil, errors.New("unexpected " + p.rest)
	}
	return func(term string) bool {
		text := []rune(term)
		starts := make(places, len(text)+1)
		starts[0] = true
		return whole(text, starts)[len(text)]
	}, nil
}

type regexpParser struct{ rest string }

func (p *regexpParser) accept(prefix string) bool {
	rest, found := strings.CutPrefix(p.rest, prefix)
	p.rest = rest
	return found
}

func (p *regexpParser) union(depth int) (expression, error) {
	if depth > maxDepth {
		return nil, errDepth
	}
	parts, err := p.list("|", func() (expression, error) { return p.intersection(depth) })
	if err != nil || len(parts) == 1 {
		return first(parts), err
	}
	return func(text []rune, starts places) places {
		ends := make(places, len(starts))
		for _, part := range parts {
			for i, end := range part(text, starts) {
				ends[i] = ends[i] || end
			}
		}
		return ends
	}, nil
}

func first(parts []expression) expression {
	if len(parts) == 0 {
		return nil
	}
	return parts[0]
}

func (p *regexpParser) list(separator string, read func() (expression, error)) ([]expression, error) {
	var parts []expression
	for {
		part, err := read()
		if err != nil {
			return nil, err
		}
		if parts = append(parts, part); !p.accept(separator) {
			return parts, nil
		}
	}
}

func (p *regexpParser) intersection(depth int) (expression, error) {
	parts, err := p.list("&", func() (expression, error) { return p.sequence(depth) })
	if err != nil || len(parts) == 1 {
		return first(parts), err
	}
	return fromEachStart(func(text []rune, start places) places {
		ends := parts[0](text, start)
		for _, part := range parts[1:] {
			for i, end := range part(text, start) {
				ends[i] = ends[i] && end
			}
		}
		return ends
	}), nil
}

// fromEachStart applies an expression to each start alone, because the ends
// of its parts belong to the same start.
func fromEachStart(apply expression) expression {
	return func(text []rune, starts places) places {
		ends := make(places, len(starts))
		for i, start := range starts {
			if !start {
				continue
			}
			one := make(places, len(starts))
			one[i] = true
			for j, end := range apply(text, one) {
				ends[j] = ends[j] || end
			}
		}
		return ends
	}
}

func (p *regexpParser) sequence(depth int) (expression, error) {
	var parts []expression
	for first := true; first || p.rest != "" && !strings.ContainsAny(p.rest[:1], ")|&"); first = false {
		part, err := p.repetition(depth)
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return func(text []rune, starts places) places {
		for _, part := range parts {
			starts = part(text, starts)
		}
		return starts
	}, nil
}

func (p *regexpParser) repetition(depth int) (expression, error) {
	part, err := p.simple(depth)
	if err != nil {
		return nil, err
	}
	for {
		switch {
		case p.accept("?"):
			part = repeat(part, 0, 1)
		case p.accept("*"):
			part = repeat(part, 0, -1)
		case p.accept("+"):
			part = repeat(part, 1, -1)
		case p.accept("{"):
			least, err := p.number()
			if err != nil {
				return nil, err
			}
			most := least
			if p.accept(",") {
				most = -1
				if !strings.HasPrefix(p.rest, "}") {
					if most, err = p.number(); err != nil {
						return nil, err
					}
				}
			}
			if !p.accept("}") {
				return nil, errors.New("expected }")
			}
			if most >= 0 && most < least {
				return nil, errors.New("the greatest count is less than the least one")
			}
			part = repeat(part, least, most)
		default:
			return part, nil
		}
	}
}

func (p *regexpParser) number() (int, error) {
	digits := len(p.rest) - len(strings.TrimLeft(p.rest, "0123456789"))
	number, err := strconv.ParseInt(p.rest[:digits], 10, 32)
	if err != nil {
		return 0, errors.New("expected a number")
	}
	p.rest = p.rest[digits:]
	return int(number), nil
}

// repeat applies a part from least to most times. A negative most is no limit.
func repeat(part expression, least, most int) expression {
	return func(text []rune, starts places) places {
		for range least {
			next := part(text, starts)
			if same(next, starts) {
				break // more times change nothing
			}
			starts = next
		}
		ends := append(places(nil), starts...)
		for count := least; count != most && !starts.none(); count++ {
			starts = part(text, starts)
			added := false
			for i, end := range starts {
				added = added || end && !ends[i]
				ends[i] = ends[i] || end
			}
			if !added {
				break
			}
		}
		return ends
	}
}

func same(a, b places) bool {
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p *regexpParser) simple(depth int) (expression, error) {
	switch {
	case p.rest == "":
		return nil, errors.New("the regular expression ends too early")
	case p.accept("."):
		return character(func(rune) bool { return true }), nil
	case p.accept("#"):
		return func(_ []rune, starts places) places { return make(places, len(starts)) }, nil
	case p.accept("@"):
		return repeat(character(func(rune) bool { return true }), 0, -1), nil
	case p.accept("()"):
		return func(_ []rune, starts places) places { return starts }, nil
	case p.accept("("):
		part, err := p.union(depth + 1)
		if err == nil && !p.accept(")") {
			err = errors.New("expected )")
		}
		return part, err
	case p.accept(`"`):
		text, rest, found := strings.Cut(p.rest, `"`)
		if !found {
			return nil, errors.New(`expected "`)
		}
		p.rest = rest
		return literal(text), nil
	case p.accept("["):
		return p.class()
	case p.accept("<"):
		text, rest, found := strings.Cut(p.rest, ">")
		if !found {
			return nil, errors.New("expected >")
		}
		p.rest = rest
		return interval(text)
	}
	r, class, err := p.character()
	if class != nil {
		return character(class), err
	}
	return literal(string(r)), err
}

func character(matches func(rune) bool) expression {
	return func(text []rune, starts places) places {
		ends := make(places, len(starts))
		for i, r := range text {
			ends[i+1] = starts[i] && matches(r)
		}
		return ends
	}
}

func literal(text string) expression {
	wanted := []rune(text)
	return func(text []rune, starts places) places {
		ends := make(places, len(starts))
	next:
		for i := range len(text) - len(wanted) + 1 {
			if !starts[i] {
				continue
			}
			for j, r := range wanted {
				if text[i+j] != r {
					continue next
				}
			}
			ends[i+len(wanted)] = true
		}
		return ends
	}
}

// interval matches the numbers of a range. If both limits have as many digits,
// so has the number.
func interval(limits string) (expression, error) {
	from, to, _ := strings.Cut(limits, "-")
	least, err := strconv.ParseInt(from, 10, 32)
	most, err2 := strconv.ParseInt(to, 10, 32)
	if err != nil || err2 != nil || least < 0 || most < 0 {
		return nil, fmt.Errorf("the numbers of the range <%s> are not valid", limits)
	}
	digits := 0
	if len(from) == len(to) {
		digits = len(from)
	}
	least, most = min(least, most), max(least, most)
	return func(text []rune, starts places) places {
		ends := make(places, len(starts))
		for i, start := range starts {
			if !start {
				continue
			}
			number := int64(0)
			for j := i; j < len(text) && text[j] >= '0' && text[j] <= '9' && number <= most; j++ {
				number = number*10 + int64(text[j]-'0')
				if number >= least && number <= most && (digits == 0 || j-i+1 == digits) {
					ends[j+1] = true
				}
			}
		}
		return ends
	}, nil
}

// character reads one character, or a class such as \d.
func (p *regexpParser) character() (r rune, class func(rune) bool, err error) {
	escaped := p.accept(`\`)
	if p.rest == "" {
		return 0, nil, errors.New("the regular expression ends too early")
	}
	r, size := firstRune(p.rest)
	p.rest = p.rest[size:]
	if escaped {
		switch unicode.ToLower(r) {
		case 'd':
			class = func(r rune) bool { return r >= '0' && r <= '9' }
		case 'w':
			class = func(r rune) bool {
				return r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '_'
			}
		case 's':
			class = func(r rune) bool { return strings.ContainsRune(" \t\n\r", r) }
		}
		if class != nil && unicode.IsUpper(r) {
			included := class
			class = func(r rune) bool { return !included(r) }
		}
	}
	return r, class, nil
}

// class reads the characters in brackets.
func (p *regexpParser) class() (expression, error) {
	excluded := p.accept("^")
	var included []func(rune) bool
	for first := true; first || !strings.HasPrefix(p.rest, "]"); first = false {
		from, class, err := p.character()
		if err != nil {
			return nil, err
		}
		if class != nil {
			included = append(included, class)
			continue
		}
		to := from
		if p.accept("-") {
			if to, _, err = p.character(); err != nil {
				return nil, err
			}
			if to < from {
				return nil, fmt.Errorf("the range %c-%c is not valid", from, to)
			}
		}
		included = append(included, func(r rune) bool { return r >= from && r <= to })
	}
	p.accept("]")
	return character(func(r rune) bool {
		for _, matches := range included {
			if matches(r) {
				return !excluded
			}
		}
		return excluded
	}), nil
}
