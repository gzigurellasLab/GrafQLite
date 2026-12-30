package cypher

import (
	"errors"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The results were observed on Neo4j 5.26.31 and 2026.11.
func TestProcedureCallsAreCheckedBeforeTheQueryRuns(t *testing.T) {
	for query, valid := range map[string]bool{
		`CALL db.labels`:                                                       true,
		`CALL db.labels YIELD label`:                                           true,
		`CALL db.labels YIELD *`:                                               true,
		`CALL db.awaitIndexes`:                                                 true,
		`EXPLAIN CALL db.labels`:                                               true,
		`CALL db.labels YIELD label RETURN label`:                              false,
		`OPTIONAL CALL db.labels YIELD label RETURN label`:                     false,
		`MATCH (n:Nope) CALL db.labels YIELD label RETURN label`:               false,
		`MATCH (n:Nope) CALL db.awaitIndexes`:                                  false,
		`CALL db.awaitIndexes RETURN 1`:                                        false,
		`CALL { CALL db.labels YIELD label RETURN label } RETURN label`:        false,
		`CALL db.labels() YIELD *, label`:                                      false,
		`CALL db.labels() YIELD label, *`:                                      false,
		`CALL db.labels() YIELD * RETURN 1`:                                    false,
		`MATCH (n:Nope) CALL db.labels(1) YIELD label RETURN 1`:                false,
		`MATCH (n:Nope) CALL db.awaitIndex() RETURN 1`:                         false,
		`MATCH (n:Nope) CALL db.awaitIndexes('a') RETURN 1`:                    false,
		`MATCH (n:Nope) CALL db.awaitIndexes(1.0) RETURN 1`:                    false,
		`MATCH (n:Nope) CALL db.awaitIndexes(n) RETURN 1`:                      false,
		`WITH 'a' AS x CALL db.awaitIndexes(x) RETURN 1`:                       false,
		`CALL db.index.fulltext.queryNodes('a', 'b', 1) YIELD node RETURN 1`:   false,
		`CALL db.index.vector.queryNodes('a', '1', [1.0]) YIELD node RETURN 1`: false,
		`MATCH (n:Nope) CALL db.awaitIndexes(n.k) RETURN 1`:                    true,
	} {
		assertAcceptance(t, query, valid)
	}
}

func TestProcedureArgumentsOfAWrongType(t *testing.T) {
	var syntax *SyntaxError
	var typ *TypeError
	for _, test := range []struct {
		query  string
		params Params
		want   any
	}{
		{`CALL db.awaitIndexes($p)`, Params{"p": 1.0}, nil},
		{`CALL db.awaitIndexes`, Params{"timeOutSeconds": int64(5)}, nil},
		{`CALL db.awaitIndexes($p)`, Params{"p": "a"}, &syntax},
		{`CALL db.awaitIndexes`, Params{"timeOutSeconds": "a"}, &typ},
		{`CALL db.awaitIndex`, Params{"indexName": int64(5)}, &typ},
		{`UNWIND [1, 'a'] AS x CALL db.awaitIndexes(x) RETURN 1`, nil, &typ},
	} {
		_, err := ExecParams(graph.New(), mustParse(t, test.query), test.params)
		if test.want == nil && err != nil || test.want != nil && !errors.As(err, test.want) {
			t.Errorf("%s with %v: %v", test.query, test.params, err)
		}
	}
	if err := runErr(t, graph.New(), `CALL db.awaitIndex`); err.Error() != "cypher: Expected parameter(s): indexName" {
		t.Errorf("missing argument: %v", err)
	}
}

func TestStandaloneCallAfterUseReturnsItsRows(t *testing.T) {
	query := mustParse(t, `USE neo4j CALL db.labels()`)
	if last := len(query.Clauses) - 1; !reflect.DeepEqual(query.Clauses[last], mustParse(t, `CALL db.labels()`).Clauses[1]) {
		t.Errorf("clauses = %#v, want the columns of the procedure at the end", query.Clauses)
	}
}
