package db

import (
	"errors"
	"testing"
)

// Neo4j refuses what would change a read-only database, and runs the other
// queries even if they have clauses that write.
func TestReadOnlyDatabase(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE (:A {a: 1})")
	mustQuery(t, d, "CREATE INDEX a FOR (n:A) ON (n.a)")
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	inTransaction := func(query string) error {
		txn := d.BeginWorking()
		defer d.ReleaseWorkingTxnLocks(txn)
		if _, err := d.QueryWorking(txn, query, nil); err != nil {
			return err
		}
		return d.CommitWorking(txn)
	}
	alone := func(query string) error { _, err := d.Query(query); return err }
	for _, query := range []string{
		"CREATE (n:A) RETURN 1",
		"MATCH (n:A) SET n.x = 1",
		"MATCH (n:A) SET n:New",
		"MATCH (n:A) REMOVE n.a",
		"MATCH (n:A) DELETE n",
		"MERGE (n:A {a: 2})",
	} {
		for kind, run := range map[string]func(string) error{"alone": alone, "in a transaction": inTransaction} {
			wantReadOnly(t, query+" "+kind, run(query))
		}
	}
	for _, query := range []string{
		"CALL (*) { CREATE (:Z) } IN TRANSACTIONS",
		"UNWIND [1] AS x CALL (x) { CREATE (:Z) } IN TRANSACTIONS",
		"CREATE INDEX x FOR (n:A) ON (n.x)",
		"CREATE INDEX a IF NOT EXISTS FOR (n:A) ON (n.a)",
		"CREATE CONSTRAINT c FOR (n:A) REQUIRE n.a IS UNIQUE",
		"DROP INDEX nope IF EXISTS",
		"DROP CONSTRAINT nope",
		"CALL db.createLabel('Q')",
		"CALL db.createProperty('q')",
		"CYPHER 25 ALTER CURRENT GRAPH TYPE SET { (:A => {a :: INTEGER}) }",
	} {
		wantReadOnly(t, query, alone(query))
	}
	for _, query := range []string{
		"MATCH (n) RETURN count(n)",
		"EXPLAIN CREATE (n)",
		"MERGE (n:A {a: 1})",
		"MATCH (n:Nope) SET n.x = 1",
		"MATCH (n:A) REMOVE n.nope",
		"UNWIND [] AS x CREATE (:Z)",
		"UNWIND [] AS x CALL (x) { CREATE (:Z) } IN TRANSACTIONS",
	} {
		if err := alone(query); err != nil {
			t.Errorf("%s: %v", query, err)
		}
	}
	if err := inTransaction("MATCH (n:Nope) SET n.x = 1"); err != nil {
		t.Error(err)
	}
	if rows := rowsOf(t, d, "MATCH (n) RETURN labels(n), properties(n)"); len(rows) != 1 || len(rows[0][1].(map[string]any)) != 1 {
		t.Errorf("the database has changed: %v", rows)
	}
}

func wantReadOnly(t *testing.T, query string, err error) {
	t.Helper()
	const message = "No write operations are allowed on this database. The database is in read-only mode on this GrafQLite instance."
	var refused *CommandError
	if !errors.As(err, &refused) || refused.Code != "Neo.ClientError.General.WriteOnReadOnlyAccessDatabase" || refused.Message != message {
		t.Errorf("%s: %v", query, err)
		return
	}
	if status := refused.GQLStatus(); status == nil || status.Code != "42N18" {
		t.Errorf("%s: status %v", query, status)
	}
}
