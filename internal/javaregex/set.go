package javaregex

import (
	"fmt"
	"strings"
	"unicode"
)

// charSet is a set of characters as an expression for the engine. Most sets are
// one class: ranges is what stands between the brackets. The others need
// lookaheads, in expression.
type charSet struct {
	ranges     string
	negated    bool
	expression string
}

func (s charSet) String() string {
	switch {
	case s.expression != "":
		return s.expression
	case s.ranges == "" && s.negated:
		return `[\s\S]`
	case s.ranges == "":
		return "(?!)"
	case s.negated:
		return "[^" + s.ranges + "]"
	}
	return "[" + s.ranges + "]"
}

func (s charSet) not() charSet {
	if s.expression != "" {
		return charSet{expression: `(?:(?!` + s.expression + `)[\s\S])`}
	}
	s.negated = !s.negated
	return s
}

func (s charSet) or(other charSet) charSet {
	plain := func(s charSet) bool { return s.expression == "" && !s.negated }
	switch {
	case plain(s) && plain(other):
		return charSet{ranges: s.ranges + other.ranges}
	case plain(s) && s.ranges == "":
		return other
	case plain(other) && other.ranges == "":
		return s
	}
	return charSet{expression: "(?:" + s.String() + "|" + other.String() + ")"}
}

func (s charSet) and(other charSet) charSet {
	return charSet{expression: "(?:(?=" + s.String() + ")" + other.String() + ")"}
}

// char writes a character so that it has no meaning for the engine.
func char(r rune) string {
	switch {
	case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)), r > 0xFFFF:
		return string(r)
	}
	return fmt.Sprintf(`\u%04X`, r)
}

func rangeOf(low, high rune) charSet {
	if low == high {
		return charSet{ranges: char(low)}
	}
	return charSet{ranges: char(low) + "-" + char(high)}
}

func setOf(ranges string) charSet { return charSet{ranges: ranges} }

func table(ranges []unicode.Range32) charSet {
	var out strings.Builder
	for _, r := range ranges {
		out.WriteString(rangeOf(rune(r.Lo), rune(r.Hi)).ranges)
	}
	return setOf(out.String())
}

// foldCase adds the characters that are the same as one of the range if the
// case does not count.
func foldCase(low, high rune, unicodeCase bool) charSet {
	set := rangeOf(low, high)
	if !unicodeCase {
		for _, letters := range [][2]rune{{'a', 'z'}, {'A', 'Z'}} {
			if from, to := max(low, letters[0]), min(high, letters[1]); from <= to {
				set = set.or(rangeOf(from^0x20, to^0x20))
			}
		}
		return set
	}
	const lastWithCase = 0x1E943
	if high-low > 1000 {
		// Every character that has another case is looked up.
		for r := rune(0); r <= lastWithCase; r++ {
			upper := unicode.ToUpper(r)
			if lower := unicode.ToLower(upper); (r < low || r > high) && (low <= upper && upper <= high || low <= lower && lower <= high) {
				set = set.or(rangeOf(r, r))
			}
		}
		return set
	}
	for r := low; r <= high; r++ {
		if lower := unicode.ToLower(unicode.ToUpper(r)); lower != unicode.ToUpper(r) {
			for _, other := range sameLetter()[lower] {
				if other < low || other > high {
					set = set.or(rangeOf(other, other))
				}
			}
		}
	}
	return set
}
