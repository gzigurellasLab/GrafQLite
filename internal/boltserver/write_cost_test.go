package boltserver

import (
	"fmt"
	"math"
	"runtime"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// What a user may write must be known without reading the whole graph.
func TestQueriesOfUsersDoNotReadEverything(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	as := serveUsers(t, NewServerWithAuth(database, "test", "neo4j", "password"))
	admin := as("neo4j")
	for _, command := range []string{
		"CREATE ROLE granted", "GRANT ACCESS ON DATABASE * TO granted", "GRANT TRAVERSE ON GRAPH * TO granted",
		"GRANT READ {i, x} ON GRAPH * NODES P TO granted", "GRANT WRITE ON GRAPH * TO granted", "GRANT NAME MANAGEMENT ON DATABASE * TO granted",
		"CREATE ROLE denied AS COPY OF granted", "DENY READ {secret} ON GRAPH * TO denied", "DENY SET LABEL Secret ON GRAPH * TO denied",
		"CREATE CONSTRAINT FOR (n:P) REQUIRE n.i IS UNIQUE",
	} {
		runQuery(t, admin, command, nil)
	}
	roles := []string{"publisher", "editor", "granted", "denied"}
	for _, role := range roles {
		runQuery(t, admin, "CREATE USER "+role+"_user SET PASSWORD 'password' CHANGE NOT REQUIRED", nil)
		runQuery(t, admin, "GRANT ROLE "+role+" TO "+role+"_user", nil)
	}
	queries := []string{
		"MATCH (n:P {i: 1}) RETURN n.x",
		"MATCH (n:P {i: 1}) SET n.x = 1",
		"MATCH (n:P {i: 1}) SET n[$key] = 1",
		"MATCH (n:P {i: 1}) SET n += {x: 2}",
		"MERGE (n:P {i: 1}) SET n.x = 3",
		"MATCH (n:P {i: 1}) SET n:$($label)",
		"MATCH (n:P {i: 2}) REMOVE n:$($label)",
		"CREATE (:$($label) {x: 1})",
		"CREATE (:P {i: -toInteger(rand() * 1e15), x: 1})-[:R]->(:P)",
	}
	cost := func(user, query string) uint64 {
		driver, least := as(user), uint64(math.MaxUint64)
		for range 5 {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			runQuery(t, driver, "CYPHER 25 "+query, map[string]any{"key": "x", "label": "P"})
			runtime.ReadMemStats(&after)
			least = min(least, after.TotalAlloc-before.TotalAlloc)
		}
		return least
	}
	// Reading all nodes takes 11 MB or more. The race detector adds up to about
	// 0.5 MB at random, because it drops some of the buffers kept for reuse.
	const margin = 3 << 20
	small := map[string]uint64{}
	for _, nodes := range []int{100, 50000} {
		runQuery(t, admin, "MATCH (n) DETACH DELETE n", nil)
		runQuery(t, admin, "UNWIND range(1, $nodes) AS i CREATE (:P {i: i, x: 0})", map[string]any{"nodes": nodes})
		for _, user := range []string{"publisher_user", "editor_user", "granted_user", "denied_user"} {
			for _, query := range queries {
				got, name := cost(user, query), fmt.Sprintf("%s: %s", user, query)
				if nodes == 100 {
					small[name] = got
				} else if got > small[name]+margin {
					t.Errorf("%s allocates %d KB with %d nodes, %d KB with 100", name, got>>10, nodes, small[name]>>10)
				}
			}
		}
	}
}
