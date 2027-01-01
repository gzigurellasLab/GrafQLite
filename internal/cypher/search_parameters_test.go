package cypher

import (
	"errors"
	"testing"
)

func TestMissingIndexBeforeMissingParameters(t *testing.T) {
	for _, query := range []string{
		"CYPHER 25 MATCH (n) SEARCH n IN (VECTOR INDEX nope FOR $v LIMIT 3) RETURN n",
		"CYPHER 25 RETURN $a AS x UNION MATCH (n) SEARCH n IN (FULLTEXT INDEX nope FOR 'a' LIMIT 3) RETURN 1 AS x",
	} {
		if err := runErr(t, fixture(t), query); !errors.As(err, new(*IndexError)) {
			t.Errorf("%s: %v", query, err)
		}
	}
	query := "CYPHER 25 MATCH (n) SEARCH n IN (FULLTEXT INDEX $name FOR 'a' LIMIT 3) RETURN n"
	if err := runErr(t, fixture(t), query); !errors.As(err, new(*MissingParameterError)) {
		t.Errorf("%s: %v", query, err)
	}
}
