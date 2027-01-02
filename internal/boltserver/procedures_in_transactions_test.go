package boltserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// Procedures do the same inside and outside an explicit transaction, which
// drivers use for most queries.
func TestProceduresInExplicitTransactions(t *testing.T) {
	address, stop := startServer(t)
	defer stop()
	driver := newDriver(t, address)
	defer func() { _ = driver.Close() }()
	session := driver.NewSession(neo4j.SessionConfig{})
	defer func() { _ = session.Close() }()
	for _, query := range []string{
		`CREATE (:A {name: 'a', size: 1})-[:B {since: 2}]->(:C)`, `MATCH (a:A) REMOVE a.size`, `CALL db.createLabel('OnlyAName')`,
		`CREATE INDEX names FOR (a:A) ON (a.name)`, `CREATE CONSTRAINT one FOR (c:C) REQUIRE c.id IS UNIQUE`,
	} {
		result, err := session.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		if err != nil {
			t.Fatal(query, err)
		}
	}
	outcome := func(run func(string, map[string]any) (neo4j.Result, error), query string) string {
		result, err := run(query, nil)
		if err == nil {
			records, problem := result.Collect()
			if err = problem; err == nil {
				rows := ""
				for _, record := range records {
					rows += fmt.Sprintln(record.Values)
				}
				return rows
			}
		}
		return err.Error()
	}
	check := func(query string) {
		t.Helper()
		alone := outcome(func(query string, parameters map[string]any) (neo4j.Result, error) {
			return session.Run(query, parameters)
		}, query)
		transaction, err := session.BeginTransaction()
		if err != nil {
			t.Fatal(err)
		}
		inside := outcome(transaction.Run, query)
		_ = transaction.Close()
		if alone != inside {
			t.Errorf("%s: %s\nin a transaction: %s", query, alone, inside)
		}
		if strings.Contains(alone, "UnknownError") {
			t.Errorf("%s: %s", query, alone)
		}
	}
	result, err := session.Run(`SHOW PROCEDURES YIELD name, argumentDescription, mode WHERE NOT any(argument IN argumentDescription WHERE argument.default IS NULL) 
		AND NOT name IN ['dbms.listPools', 'dbms.listTransactions', 'grafqlite.backup'] RETURN name // without those about the moment`, nil)
	if err != nil {
		t.Fatal(err)
	}
	records, err := result.Collect()
	if err != nil || len(records) < 20 {
		t.Fatalf("%d procedures, %v", len(records), err)
	}
	check(`CALL grafqlite.backup() YIELD data RETURN count(data) > 0 AS any`)
	check(`CALL grafqlite.backup('') YIELD data RETURN count(data) > 0 AS any`)
	for _, record := range records {
		check(fmt.Sprintf("CALL %s()", record.Values[0]))
	}
}
