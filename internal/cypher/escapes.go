package cypher

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// unescape returns the text of a backslash followed by c in a string. Without
// a special meaning for c the backslash stays, as in the pattern '\d+'.
func unescape(c byte) string {
	switch c {
	case 'b':
		return "\b"
	case 'f':
		return "\f"
	case 'n':
		return "\n"
	case 'r':
		return "\r"
	case 't':
		return "\t"
	case '\\', '\'', '"':
		return string(c)
	}
	return "\\" + string(rune(c))
}

// DecodeUnicodeEscapes replaces the escapes \uXXXX of a query. As in Neo4j,
// this comes before anything else reads the query, so an escape can stand for
// any character, even for the quote that ends a string.
//
// Code that inspects a query and code that runs it must see the same text. An
// escape that makes a new escape is an error, so that decoding the result again
// changes nothing.
func DecodeUnicodeEscapes(query string) (string, error) {
	decoded, err := decodeUnicodeEscapes(query)
	if err == nil && decoded != query {
		if again, againErr := decodeUnicodeEscapes(decoded); againErr != nil || again != decoded {
			err = fmt.Errorf("cypher: a unicode escape cannot produce another unicode escape")
		}
	}
	return decoded, syntaxError(err)
}

func decodeUnicodeEscapes(query string) (string, error) {
	if !strings.Contains(query, `\u`) {
		return query, nil
	}
	var text strings.Builder
	for i := 0; i < len(query); {
		switch {
		case strings.HasPrefix(query[i:], `\\`):
			text.WriteString(`\\`)
			i += 2
		case strings.HasPrefix(query[i:], `\u`):
			unit, err := unicodeEscape(query, i)
			if err != nil {
				return "", err
			}
			i += 6
			if utf16.IsSurrogate(unit) && strings.HasPrefix(query[i:], `\u`) {
				low, err := unicodeEscape(query, i)
				if err != nil {
					return "", err
				}
				if pair := utf16.DecodeRune(unit, low); pair != utf8.RuneError {
					unit = pair
					i += 6
				}
			}
			text.WriteRune(unit)
		default:
			text.WriteByte(query[i])
			i++
		}
	}
	return text.String(), nil
}

func unicodeEscape(src string, start int) (rune, error) {
	digits := src[start+2 : min(start+6, len(src))]
	unit, err := strconv.ParseUint(digits, 16, 16)
	if err != nil || len(digits) != 4 {
		return 0, fmt.Errorf("cypher: invalid input %q at byte %d: expected four hexadecimal digits specifying a unicode character", digits, start)
	}
	return rune(unit), nil
}
