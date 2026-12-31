package cypher

import "strings"

// QueryPrefix is what a query says before its text, as in EXPLAIN CYPHER 25.
type QueryPrefix struct {
	Version          string
	Explain, Profile bool
}

// SplitPrefix separates the prefix of a query from its text. If the prefix is
// wrong, it returns the whole query with the error.
func SplitPrefix(query string) (prefix QueryPrefix, text string, err error) {
	if !hasPrefix(query) {
		return prefix, query, nil
	}
	toks, err := lex(query)
	if err != nil {
		return prefix, query, err
	}
	p := &parser{toks: toks, src: query, deprecations: map[int]deprecatedUse{}}
	q := &Query{}
	if err := p.parsePrefixes(q); err != nil {
		return prefix, query, err
	}
	return QueryPrefix{q.CypherVersion, q.Explain, q.Profile}, query[p.peek().start:], nil
}

// hasPrefix saves the reading of the whole text of most queries.
func hasPrefix(query string) bool {
	query = strings.TrimLeft(query, " \t\r\n")
	for _, word := range []string{"CYPHER", "EXPLAIN", "PROFILE"} {
		if len(query) >= len(word) && strings.EqualFold(query[:len(word)], word) {
			return true
		}
	}
	return false
}
