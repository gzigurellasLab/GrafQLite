package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// CALL { USE ... } needs the same privileges as the same query without USE, on
// both kinds of server and in both kinds of transaction.
func TestUseSubqueriesNeedPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	managed, err := manager.Get("gql")
	if err != nil {
		t.Fatal(err)
	}
	for name, server := range map[string]*Server{
		"one database": NewServerWithAuth(database, "test", "neo4j", "password"),
		"manager":      NewServerWithManagerAndAuth(manager, "test", "neo4j", "password"),
	} {
		graph := database
		if name == "manager" {
			graph = managed
		}
		for _, setup := range []string{
			"CREATE ROLE outsider", "GRANT ACCESS ON DATABASE * TO outsider",
			"CREATE ROLE noSecrets", "GRANT ACCESS ON DATABASE * TO noSecrets", "GRANT MATCH {*} ON GRAPH * TO noSecrets",
			"DENY TRAVERSE ON GRAPH * NODES Secret TO noSecrets",
		} {
			cs := &connState{principal: "neo4j", roles: []string{"admin"}, database: "gql"}
			if err := server.authorizeQuery(cs, setup); err != nil {
				t.Fatal(err)
			}
			if _, err := server.executeQuery(cs, setup, cypher.Params{}); err != nil {
				t.Fatal(err)
			}
		}
		for _, explicit := range []bool{false, true} {
			run := func(role, query string) (*cypher.Result, error) {
				cs := &connState{principal: "user", roles: []string{role}, database: "gql"}
				params := cypher.Params{}
				if explicit {
					cs.txn = graph.BeginWorking()
				}
				if err := server.authorizeQueryWithParams(cs, query, params); err != nil {
					return nil, err
				}
				result, err := server.executeQuery(cs, query, params)
				if err == nil && explicit {
					err = graph.CommitWorking(cs.txn)
				}
				return result, err
			}
			t.Run(fmt.Sprintf("%s, explicit transaction %v", name, explicit), func(t *testing.T) {
				for _, write := range []string{
					"CALL { USE gql CREATE (:X) } RETURN 1",
					"CALL { USE graph.byName('gql') CREATE (:X) RETURN 1 AS x } RETURN x",
					"CALL { CALL { USE gql CREATE (:X) RETURN 1 AS x } RETURN x } RETURN x",
					"MATCH (n:Keep) CALL { USE gql MATCH (m:Keep) DETACH DELETE m } RETURN 1",
					"MATCH (n:Keep) CALL { USE gql MATCH (m:Keep) SET m:X } RETURN 1",
					"UNWIND [1, 2] AS i CALL { USE gql CREATE (:X) } IN TRANSACTIONS RETURN i",
					"CALL { USE gql RETURN 1 AS x UNION CREATE (:X) RETURN 1 AS x } RETURN x",
					"CALL { RETURN 1 AS x UNION USE gql CREATE (:X) RETURN 1 AS x } RETURN x",
				} {
					if _, err := graph.Query("MATCH (n) DETACH DELETE n"); err != nil {
						t.Fatal(err)
					}
					if _, err := graph.Query("CREATE (:Keep), (:Secret)"); err != nil {
						t.Fatal(err)
					}
					_, err := run("reader", write)
					state, stateErr := graph.Query("MATCH (n) RETURN count(CASE WHEN n:Keep THEN 1 END), count(CASE WHEN n:X THEN 1 END)")
					if stateErr != nil {
						t.Fatal(stateErr)
					}
					if got := fmt.Sprint(state.Rows[0]); got != "[1 0]" || err == nil {
						t.Errorf("reader: %s: error %v, data %s", write, err, got)
					}
				}
				const read = "CALL { USE gql MATCH (n) RETURN count(n) AS c } RETURN c"
				if result, err := run("reader", read); err != nil || fmt.Sprint(result.Rows) != "[[2]]" {
					if name != "one database" || !explicit {
						t.Errorf("reader cannot read: %v, %v", result, err)
					}
				}
				if result, err := run("outsider", read); err == nil {
					t.Errorf("a role without read access got %v", result.Rows)
				}
				if result, err := run("noSecrets", read); err == nil && fmt.Sprint(result.Rows) != "[[1]]" {
					t.Errorf("a role that must not see Secret nodes got %v", result.Rows)
				}
				if _, err := run("publisher", "CALL { USE gql CREATE (:Allowed) } RETURN 1"); err != nil {
					if name != "one database" || !explicit {
						t.Errorf("publisher cannot write: %v", err)
					}
				}
			})
		}
	}
}
