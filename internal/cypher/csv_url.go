package cypher

import (
	"fmt"
	"strings"
	"unicode"
)

// invalidURLCharacter says which character a URL cannot have, with the words of
// Java. It returns nothing if there is none.
func invalidURLCharacter(source string) string {
	scheme, _, ok := strings.Cut(source, ":")
	if !ok || strings.ContainsAny(scheme, "/?#") {
		return ""
	}
	part, allowed := "path", pathCharacters
	if strings.HasPrefix(source[len(scheme):], "://") {
		part, allowed = "authority", authorityCharacters
	}
	index := 0 // in the units of UTF-16
	for at, character := range source {
		switch slash := at >= len(scheme)+len("://"); {
		case at <= len(scheme):
		case character == '/' && part == "authority" && slash:
			part, allowed = "path", pathCharacters
		case character == '?' && (part == "authority" && slash || part == "path"):
			part, allowed = "query", queryCharacters
		case character == '#' && part != "fragment":
			part, allowed = "fragment", queryCharacters
		case character == '%':
			if escape := source[at+1:]; len(escape) < 2 || strings.Trim(escape[:2], "0123456789abcdefABCDEF") != "" {
				return fmt.Sprintf("Malformed escape pair at index %d: %s", index, source)
			}
		case !isURLCharacter(character, allowed):
			return fmt.Sprintf("Illegal character in %s at index %d: %s", part, index, source)
		}
		if index++; character > 0xffff {
			index++
		}
	}
	return ""
}

const (
	pathCharacters      = "-_.!~*'()/;:@&=+$,"
	authorityCharacters = pathCharacters + "[]"
	queryCharacters     = pathCharacters + "?[]"
)

func isURLCharacter(character rune, allowed string) bool {
	if character < unicode.MaxASCII {
		return character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || strings.ContainsRune(allowed, character)
	}
	return !unicode.IsControl(character) && !unicode.IsSpace(character)
}
