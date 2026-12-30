package cypher

import (
	"errors"
	"testing"
)

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestNormalFormIsAKeyword(t *testing.T) {
	for query, valid := range map[string]bool{
		"RETURN normalize('a')":                     true,
		"RETURN normalize('a', NFC)":                true,
		"RETURN normalize('a', nfkd)":               true,
		"WITH 1 AS NFC RETURN normalize('a', NFC)":  true,
		"RETURN normalize('a', `NFC`)":              false,
		"RETURN normalize('a', 'NFC')":              false,
		"RETURN normalize('a', 1)":                  false,
		"RETURN normalize('a', null)":               false,
		"RETURN normalize('a', $form)":              false,
		"RETURN normalize('a', NFC || '')":          false,
		"UNWIND [] AS l RETURN normalize('a', NFX)": false,
		"WITH 'NFC' AS f RETURN normalize('a', f)":  false,
		"RETURN normalize('a', NFC, NFC)":           false,
	} {
		assertAcceptance(t, query, valid)
	}
}

func TestRangeWithNull(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		`RETURN range(null, 3)`, `RETURN range(1, null)`, `RETURN range(1, 3, null)`,
		`UNWIND [null, 1] AS v RETURN range(v, 3)`,
	} {
		_, err := Exec(g, mustParse(t, query))
		if !errors.As(err, new(*TypeError)) || errors.As(err, new(*SyntaxError)) {
			t.Errorf("%s: %T %v, want a TypeError", query, err, err)
		}
	}
	_, err := Exec(g, mustParse(t, `RETURN range(null, 1, 0)`))
	if !errors.As(err, new(*ArgumentError)) {
		t.Errorf("a step of 0 comes first: %T %v", err, err)
	}
}
