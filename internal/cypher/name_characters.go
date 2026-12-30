package cypher

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// onlyInCypher5 tells if Cypher 25 no longer accepts the character in a name
// without backticks.
func onlyInCypher5(r rune) bool {
	return strings.ContainsRune("$¢£¤¥\u2e2f", r) || unicode.Is(unicode.Cf, r)
}

// checkNameCharacters reads the names that Cypher 25 rejects. It returns the
// deprecated characters of each name for Cypher 5, and the error for Cypher 25.
func checkNameCharacters(source string, tokens []token) (uses []deprecatedUse, rejected error) {
	for _, name := range tokens {
		if name.kind != tIdent && name.kind != tParam || name.quoted || strings.HasPrefix(source[name.start:], "$`") {
			continue
		}
		characters := []rune(name.text)
		characters = slices.DeleteFunc(characters, func(r rune) bool { return !onlyInCypher5(r) })
		if len(characters) == 0 {
			continue
		}
		if rejected == nil {
			rejected = fmt.Errorf("cypher: invalid input '%c': add backticks around the name `%s`", characters[0], name.text)
		}
		if name.kind == tParam {
			continue
		}
		slices.Sort(characters)
		for _, character := range slices.Compact(characters) {
			message := fmt.Sprintf("The character with the Unicode representation `\\u%04x` is deprecated for unescaped identifiers and will not be supported in the future. "+
				"To continue using it, escape the identifier by adding backticks around the identifier `%s`.", character, name.text)
			uses = append(uses, deprecatedUse{offset: name.start, status: func(string) map[string]any {
				return deprecatedStatus(message, message)
			}})
		}
	}
	return uses, rejected
}
