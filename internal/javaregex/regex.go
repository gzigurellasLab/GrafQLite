// Package javaregex matches the regular expressions of java.util.regex, which
// Cypher uses.
//
// It parses a pattern itself, so that the errors are those of Java, and writes
// it in the syntax of the engine without any flag or class whose meaning is
// another one there.
package javaregex

import (
	"fmt"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

const matchTimeout = 5 * time.Second

// grapheme is a character with the marks after it.
const grapheme = `(?>\u000D\u000A|[\s\S](?:\p{M}|\u200D[\s\S])*)`

// Regexp is a compiled pattern.
type Regexp struct {
	find, whole *regexp2.Regexp
	names       map[string]int
}

// Compile reads a pattern. Its error is an *Error.
func Compile(pattern string) (*Regexp, error) {
	translated, names, err := translate(pattern)
	if err != nil {
		return nil, err
	}
	find, err := regexp2.Compile(translated, regexp2.None)
	if err != nil {
		return nil, fmt.Errorf("%q as %q: %w", pattern, translated, err)
	}
	whole, err := regexp2.Compile(`\A(?:`+translated+`)\z`, regexp2.None)
	if err != nil {
		return nil, fmt.Errorf("%q as %q: %w", pattern, translated, err)
	}
	find.MatchTimeout, whole.MatchTimeout = matchTimeout, matchTimeout
	return &Regexp{find, whole, names}, nil
}

// MatchWhole reports whether the pattern matches the whole text.
func (r *Regexp) MatchWhole(text string) (bool, error) {
	return r.whole.MatchString(text)
}

// ReplacementError is a mistake in the replacement of ReplaceAll. Its message
// is that of Java.
type ReplacementError struct{ Description string }

func (e *ReplacementError) Error() string { return e.Description }

// ReplaceAll replaces each match. In the replacement, $1 and ${name} are the
// texts of groups, and a backslash makes the next character an ordinary one.
func (r *Regexp) ReplaceAll(text, replacement string) (string, error) {
	match, err := r.find.FindStringMatch(text)
	if match == nil || err != nil {
		return text, err
	}
	runes := []rune(text)
	var out strings.Builder
	copied := 0
	for ; match != nil; match, err = r.find.FindNextMatch(match) {
		out.WriteString(string(runes[copied:match.Index]))
		if err := r.expand(&out, match, []rune(replacement)); err != nil {
			return "", err
		}
		copied = match.Index + match.Length
	}
	if err != nil {
		return "", err
	}
	out.WriteString(string(runes[copied:]))
	return out.String(), nil
}

func (r *Regexp) expand(out *strings.Builder, match *regexp2.Match, replacement []rune) error {
	isDigit := func(at int) bool {
		return at < len(replacement) && replacement[at] >= '0' && replacement[at] <= '9'
	}
	for i := 0; i < len(replacement); i++ {
		switch replacement[i] {
		case '\\':
			if i++; i == len(replacement) {
				return &ReplacementError{"character to be escaped is missing"}
			}
			out.WriteRune(replacement[i])
		case '$':
			i++
			switch {
			case i == len(replacement):
				return &ReplacementError{"Illegal group reference: group index is missing"}
			case replacement[i] == '{':
				begin := i + 1
				for i = begin; i < len(replacement) && (isLatin(replacement[i]) || isDigit(i)); i++ {
				}
				name := string(replacement[begin:i])
				group, ok := r.names[name]
				switch {
				case name == "":
					return &ReplacementError{"named capturing group has 0 length name"}
				case i == len(replacement) || replacement[i] != '}':
					return &ReplacementError{"named capturing group is missing trailing '}'"}
				case isDigit(begin):
					return &ReplacementError{"capturing group name {" + name + "} starts with digit character"}
				case !ok:
					return &ReplacementError{"No group with name {" + name + "}"}
				}
				out.WriteString(match.GroupByNumber(group).String())
			case isDigit(i):
				group := int(replacement[i] - '0')
				if group >= match.GroupCount() {
					return &ReplacementError{fmt.Sprintf("No group %d", group)}
				}
				for ; isDigit(i+1) && group*10+int(replacement[i+1]-'0') < match.GroupCount(); i++ {
					group = group*10 + int(replacement[i+1]-'0')
				}
				out.WriteString(match.GroupByNumber(group).String())
			default:
				return &ReplacementError{"Illegal group reference"}
			}
		default:
			out.WriteRune(replacement[i])
		}
	}
	return nil
}
