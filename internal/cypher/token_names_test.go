package cypher

import (
	"errors"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestTokenNamesCannotBeEmpty(t *testing.T) {
	for query, valid := range map[string]bool{
		"MATCH (n:``) RETURN n":             false,
		"MATCH (n:!``) RETURN n":            false,
		"MATCH (n:A|``) RETURN n":           false,
		"MATCH (n {``: 1}) RETURN n":        false,
		"MATCH ()-[r:``]->() RETURN r":      false,
		"MATCH ()-[r {``: 1}]->() RETURN r": false,
		"MATCH (n) RETURN n.`` AS a":        false,
		"MATCH (n) RETURN n:`` AS a":        false,
		"MATCH (n) RETURN n {.``} AS a":     false,
		"RETURN {``: 1}.`` AS a":            false,
		"CREATE (:``)":                      false,
		"CREATE (:N {``: 1})":               false,
		"CREATE (:A)-[:``]->(:B)":           false,
		"MERGE (:N {``: 1})":                false,
		"MATCH (n) SET n.`` = 1":            false,
		"MATCH (n) SET n:``":                false,
		"MATCH (n) REMOVE n.``":             false,
		"MATCH (n) REMOVE n:``":             false,
		"CREATE (:`a\x00b`)":                false,
		"RETURN {``: 1} AS a":               true,
		"RETURN 1 AS ``":                    true,
		"MATCH (n) RETURN n {``: 1} AS a":   true,
	} {
		assertAcceptance(t, query, valid)
	}
	var tokenName *TokenNameError
	if _, err := Parse("RETURN n.``"); errors.As(err, &tokenName) {
		t.Error("an empty name in the text of a query is a SyntaxError")
	}
	for _, query := range []string{"CREATE (n:N) SET n = {``: 1}", "CREATE (n:N) SET n += {``: 1}"} {
		var name *TokenNameError
		if err := runErr(t, graph.New(), query); !errors.As(err, &name) {
			t.Errorf("%s: %v", query, err)
		}
	}
	var name *TokenNameError
	_, err := ExecParams(graph.New(), mustParse(t, "CREATE (:N $p)"), Params{"p": map[string]any{"": int64(1)}})
	if !errors.As(err, &name) {
		t.Errorf("CREATE with a parameter: %v", err)
	}
}

func TestNumericParameterNames(t *testing.T) {
	for name, versions := range map[string]string{
		"1": "5 25", "10": "5 25", "0": "5 25", "1a": "5 25", "1_0": "5 25", "`01`": "5 25",
		"01": "25", "0a": "25", "0o1": "25", "007b": "25", "0_1": "25",
		"0x1": "", "0x": "", "0xg": "", "1e1": "", "0e1": "",
	} {
		for _, version := range []string{"5", "25"} {
			valid := versions == "5 25" || versions == version
			query := "CYPHER " + version + " RETURN $" + name
			parsed, err := Parse(query)
			if err == nil {
				_, err = ExecParams(graph.New(), parsed, Params{name: int64(1), "01": int64(1)})
			}
			var syntax *SyntaxError
			if valid && err != nil || !valid && !errors.As(err, &syntax) {
				t.Errorf("valid = %v, %s: %v", valid, query, err)
			}
		}
	}
}

func TestUnterminatedCommentIsASyntaxError(t *testing.T) {
	var syntax *SyntaxError
	if _, err := StripComments("RETURN 1 /* a"); !errors.As(err, &syntax) {
		t.Errorf("error %v, want a SyntaxError", err)
	}
}
