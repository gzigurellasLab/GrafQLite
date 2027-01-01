package boltserver

import (
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// A transaction on system can use one graph, whose changes it commits.
func TestUseGraphInSystemTransaction(t *testing.T) {
	driver := administrator(t)
	const (
		afterWrite = "Tried to execute Administration command after executing Write query"
		afterAdmin = "Tried to execute Write query after executing Administration command"
	)
	type step struct{ query, want string }
	for name, test := range map[string]struct {
		steps    []step
		rollback bool
		want     string // the nodes afterwards
	}{
		"commit": {steps: []step{
			{"CALL db.info() YIELD name", "[[system]]"},
			{"USE neo4j CREATE (:A {k: 1})", "[]"},
			{"CALL db.info() YIELD name", "[[system]]"},
			{"USE neo4j MATCH (n:A) RETURN n.k", "[[1]]"},
			{"USE neo4j CALL db.info() YIELD name", "[[neo4j]]"},
		}, want: "[[1]]"},
		"rollback": {steps: []step{{"USE neo4j CREATE (:A {k: 1})", "[]"}}, rollback: true, want: "[]"},
		"schema": {steps: []step{
			{"USE neo4j CREATE INDEX i FOR (n:A) ON (n.k)", "[]"},
			{"USE neo4j SHOW INDEXES YIELD name WHERE name = 'i'", "[[i]]"},
			{"CALL db.info() YIELD name", "[[system]]"},
		}, want: "[]"},
		"administration after a write": {steps: []step{{"USE neo4j CREATE (:A {k: 1})", "[]"}, {"SHOW USERS YIELD user", afterWrite}}, rollback: true, want: "[]"},
		"write after administration":   {steps: []step{{"SHOW USERS YIELD user", "[[neo4j]]"}, {"USE neo4j CREATE (:A)", afterAdmin}}, rollback: true, want: "[]"},
		"unknown graph":                {steps: []step{{"USE nope RETURN 1", "Graph not found: nope"}}, rollback: true, want: "[]"},
	} {
		t.Run(name, func(t *testing.T) {
			session := driver.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
			defer session.Close()
			transaction, err := session.BeginTransaction()
			if err != nil {
				t.Fatal(err)
			}
			run := func(query string) (neo4j.Result, error) { return transaction.Run(query, nil) }
			for _, step := range test.steps {
				if got := textOfRun(run, step.query); got != step.want {
					t.Errorf("%s: %s, want %s", step.query, got, step.want)
				}
			}
			end := transaction.Commit
			if test.rollback {
				end = transaction.Rollback
			}
			if err := end(); err != nil && !test.rollback {
				t.Fatal(err)
			}
			graph := driver.NewSession(neo4j.SessionConfig{DatabaseName: "neo4j"})
			defer graph.Close()
			read := func(query string) (neo4j.Result, error) { return graph.Run(query, nil) }
			if got := textOfRun(read, "MATCH (n:A) RETURN n.k"); got != test.want {
				t.Errorf("the graph has %s, want %s", got, test.want)
			}
			// The transaction left no locks.
			if got := textOfRun(read, "MATCH (n:A) DETACH DELETE n"); got != "[]" {
				t.Error(got)
			}
		})
	}
}
