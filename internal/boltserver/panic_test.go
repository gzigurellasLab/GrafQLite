package boltserver

import (
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestServerSurvivesAPanicInAQuery(t *testing.T) {
	err := cypher.RegisterUserFunction("test.panicsOverWire", "", "test.panicsOverWire() :: INTEGER", "", 0, 0, nil, func([]any) (any, error) {
		panic("defect")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cypher.UnregisterUserFunction("test.panicsOverWire")
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer session.Close()

	for query, want := range map[string]string{
		"CREATE (:Lost) WITH 1 AS x RETURN test.panicsOverWire()": "Neo.DatabaseError.General.UnknownError",
		"RETURN " + strings.Repeat("(", 2_000_000):                "Neo.ClientError.Statement.SyntaxError",
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if !hasNeo4jCode(err, want) {
			t.Errorf("%.60s: error %.200v, want %s", query, err, want)
		}
	}
	result, err := session.Run("CREATE (n) WITH n MATCH (lost:Lost) RETURN count(lost)", nil)
	if err != nil {
		t.Fatal(err)
	}
	record, err := result.Single()
	if err != nil || record.Values[0] != int64(0) {
		t.Errorf("nodes of the failed query = %v, %v, want 0", record, err)
	}
}

func TestDeepPackStreamValueIsRejected(t *testing.T) {
	message := []byte(strings.Repeat("\x91", 5_000_000)) // lists of one element
	if _, err := bolt.NewUnpacker(message).ReadValue(); err == nil || !strings.Contains(err.Error(), "nested too deep") {
		t.Errorf("error %v, want nested too deep", err)
	}
}
