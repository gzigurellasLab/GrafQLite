package cypher

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestLimitsStopTheirMatches(t *testing.T) {
	g, engine := ringGraph(t, 5000)
	for query, want := range map[string]int{
		"MATCH (a) RETURN a LIMIT 5":                                                          5,
		"MATCH (a:A) RETURN a.id LIMIT 5":                                                     5,
		"MATCH (:A) RETURN 1 AS one SKIP 3 LIMIT 5":                                           5,
		"MATCH (a:A) RETURN * LIMIT $n":                                                       4,
		"MATCH (a:A) RETURN a LIMIT 0":                                                        0,
		"MATCH (a:A) RETURN DISTINCT a.group AS g LIMIT 7":                                    7,
		"MATCH (a:A) WHERE a.id % 10 = 3 RETURN a LIMIT 5":                                    5,
		"MATCH (a:A) WHERE a.id > 7 RETURN a LIMIT 5":                                         5,
		"MATCH (a:A)-[r]->(b) RETURN a, b LIMIT 5":                                            5,
		"MATCH ()-[r]->() RETURN r LIMIT 5":                                                   5,
		"MATCH ()-[r:N]-() RETURN r LIMIT 5":                                                  5,
		"MATCH p = (a)-[:N*1..2]->(b) RETURN p LIMIT 5":                                       5,
		"MATCH (a)-[:N]->(b)-[:N]->(c) RETURN a, c LIMIT 5":                                   5,
		"MATCH (a:A) MATCH (a)-[:N]->(b) RETURN b LIMIT 5":                                    5,
		"MATCH (a:A) OPTIONAL MATCH (a)-[:M]->(b) RETURN a, b LIMIT 5":                        5,
		"MATCH (a:A) WITH a, a.id AS id WHERE id > 7 UNWIND [1, 2] AS i RETURN id, i LIMIT 5": 5,
		"MATCH (a:A) WITH a LIMIT 3 MATCH (a)-[:N]->(b) RETURN b":                             3,
		"MATCH (a:A) WITH a LIMIT 3 RETURN count(a) AS c":                                     1,
		"MATCH (a:A) CALL (a) { MATCH (a)-[:N]->(b) RETURN b } RETURN b LIMIT 5":              5,
		"UNWIND [1, 2] AS i CALL (i) { MATCH (a:A) RETURN a LIMIT 2 } RETURN i, a":            4,
		"RETURN EXISTS { MATCH (a:A) WHERE a.id % 10 = 3 } AS e":                              1,
		"RETURN EXISTS { MATCH (a:A)-[:N]->(b) RETURN b } AS e":                               1,
	} {
		engine.reads = 0
		if got := len(runP(t, g, query, Params{"n": int64(4)}).Rows); got != want {
			t.Errorf("%s returns %d rows, want %d", query, got, want)
		}
		if engine.reads > 400 {
			t.Errorf("%s reads %d elements", query, engine.reads)
		}
	}
}

func TestLimitsThatNeedAllMatches(t *testing.T) {
	g, _ := ringGraph(t, 1500)
	for query, want := range map[string]string{
		"MATCH (a:A) RETURN a.id ORDER BY a.group DESC, a.id DESC LIMIT 2":                   "[[1497] [1490]]",
		"MATCH (a:A) RETURN count(a) AS c LIMIT 1":                                           "[[1500]]",
		"MATCH (a:A) WITH a ORDER BY a.id DESC RETURN a.id LIMIT 2":                          "[[1499] [1498]]",
		"MATCH (a:A) WITH max(a.id) AS m RETURN m LIMIT 5":                                   "[[1499]]",
		"MATCH (a:A) WITH a SKIP 1498 RETURN count(*) AS c LIMIT 5":                          "[[2]]",
		"MATCH (a:A) WITH DISTINCT a.group AS g RETURN count(g) AS c LIMIT 5":                "[[7]]",
		"MATCH (a:A) WHERE a.id < 0 RETURN a LIMIT 5":                                        "[]",
		"OPTIONAL MATCH (a:C) RETURN a LIMIT 5":                                              "[[<nil>]]",
		"RETURN EXISTS { MATCH (a:C) } AS e, EXISTS { MATCH (a:A) RETURN a SKIP 1500 } AS f": "[[false false]]",
	} {
		if got := fmt.Sprint(run(t, g, query).Rows); got != want {
			t.Errorf("%s = %s, want %s", query, got, want)
		}
	}
}

// The first rows in an order are the same with and without a limit, also where
// the order leaves several rows equal.
func TestFirstRowsOfOrder(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 5))
	g := graph.New()
	pick := func(texts ...string) string { return texts[random.IntN(len(texts))] }
	for range 150 {
		query := pick("UNWIND range(1, 9000) AS a", "UNWIND range(1, 90) AS b UNWIND range(1, 100) AS a", "UNWIND range(0, 8999) AS i WITH i * 7919 % 9001 AS a") +
			pick("", " WITH a, a % 5 AS b", " WITH a WHERE a % 3 > 0") + pick(" RETURN *", " RETURN a, a % 13 AS c", " WITH a, a % 11 AS c RETURN *") +
			" ORDER BY " + pick("a % 7", "a % 7 DESC", "a % 2, a % 3 DESC", "a", "a DESC", "null")
		skip, limit := random.IntN(5), random.IntN([]int{3, 300, 7000}[random.IntN(3)])
		all := run(t, g, query).Rows
		limited := run(t, g, fmt.Sprintf("%s SKIP %d LIMIT %d", query, skip, limit)).Rows
		if got, want := fmt.Sprint(limited), fmt.Sprint(all[min(skip, len(all)):min(skip+limit, len(all))]); got != want {
			t.Fatalf("%s SKIP %d LIMIT %d returns %.200s, want %.200s", query, skip, limit, got, want)
		}
	}
	// These values would change if they were made twice.
	for range 5 {
		if got := run(t, g, "UNWIND range(1, 100000) AS a WITH rand() AS r ORDER BY r LIMIT 1 RETURN r < 0.01").Rows[0][0]; got != true {
			t.Fatal("the smallest of 100,000 random numbers is large")
		}
	}
}

// A limit returns rows that the query without it returns, and as many as it can.
func TestLimitsReturnSomeOfAllRows(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 9))
	g := graph.New()
	run(t, g, `UNWIND range(0, 39) AS i CREATE (n {id: i, k: i % 5}) FOREACH (x IN CASE WHEN i % 2 = 0 THEN [1] ELSE [] END | SET n:A)
		FOREACH (x IN CASE WHEN i % 3 = 0 THEN [1] ELSE [] END | SET n:B)`)
	run(t, g, "MATCH (a), (b) WHERE (a.id * 7 + b.id * 3) % 23 = 0 CREATE (a)-[:N {w: b.id}]->(b)")
	run(t, g, "MATCH (a:A), (b:B) WHERE (a.id + b.id) % 17 = 0 CREATE (a)-[:M {w: b.id}]->(b)")
	pick := func(texts ...string) string { return texts[random.IntN(len(texts))] }
	for range 1500 {
		query := "MATCH " + pick("", "p = ") + pick("(a)", "(a:A)", "(a:A&!B)", "(a:B {k: 3})", "(a WHERE a.k > 2)") +
			pick("", "-[r]->(b)", "<-[r:N]-(b:A)", "-[r:M]-(b)", "-[r:N|M]->(b:B)", "-[:N*0..2]->(b)", "-[r:N]->(a)", "-[r:M]-(b)-[q:N]->(c)")
		if strings.Contains(query, "p = (a") && !strings.Contains(query, "-") {
			continue
		}
		query += pick("", " WHERE a.id > 11", " WHERE a.k = 2 OR a:B") + pick("", " MATCH (d:A) WHERE d.k = a.k", " OPTIONAL MATCH (a)-[:M]->(e)", " WITH a, a.k AS k WHERE k < 3", " UNWIND [1, a.k] AS u")
		query += " RETURN " + pick("", "DISTINCT ") + pick("a.id AS id, a.k AS k", "a.k AS k", "a", "*")
		skip, limit := random.IntN(4), random.IntN(30)
		all := map[string]int{}
		rows := run(t, g, query).Rows
		for _, r := range rows {
			all[fmt.Sprint(r)]++
		}
		limited := run(t, g, fmt.Sprintf("%s SKIP %d LIMIT %d", query, skip, limit)).Rows
		if want := min(limit, max(0, len(rows)-skip)); len(limited) != want {
			t.Fatalf("%s SKIP %d LIMIT %d returns %d rows, want %d of %d", query, skip, limit, len(limited), want, len(rows))
		}
		for _, r := range limited {
			if all[fmt.Sprint(r)]--; all[fmt.Sprint(r)] < 0 {
				t.Fatalf("%s SKIP %d LIMIT %d returns %v too often", query, skip, limit, r)
			}
		}
	}
}
