package boltserver

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestExplainGraphTypeCommandsInTransactions(t *testing.T) {
	session := administrator(t).NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
	defer session.Close()
	tx, err := session.BeginTransaction()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Close()
	for query, operator := range map[string]string{
		"EXPLAIN ALTER CURRENT GRAPH TYPE SET { (:A => {a :: INTEGER}) }": "AlterCurrentGraphTypeSet",
		"CYPHER 25 EXPLAIN /* x */ SHOW CURRENT GRAPH TYPE":               "ProduceResults",
	} {
		result, err := tx.Run(query, nil)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			return
		}
		summary, err := result.Consume()
		if err != nil || summary.Plan() == nil || operatorName(summary.Plan()) != operator {
			t.Errorf("%s: %v, %v", query, summary, err)
		}
	}
	// The command did not run, so that the transaction can still write.
	if result, err := tx.Run("CREATE (:A {a: 'text'})", nil); err != nil {
		t.Error(err)
	} else if _, err := result.Consume(); err != nil {
		t.Error(err)
	}
}
