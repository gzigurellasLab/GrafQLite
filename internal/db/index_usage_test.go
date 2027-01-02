package db

import (
	"fmt"
	"testing"
	"time"
)

// usageOf returns readCount, lastRead, and trackedSince of an index.
func usageOf(t *testing.T, database *DB, name string) (int64, any, any) {
	t.Helper()
	rows := rowsOf(t, database, fmt.Sprintf(`SHOW INDEXES YIELD * WHERE name = '%s' RETURN readCount, lastRead, trackedSince`, name))
	if len(rows) != 1 {
		t.Fatalf("index %s: %v", name, rows)
	}
	return rows[0][0].(int64), rows[0][1], rows[0][2]
}

// The numbers are those of Neo4j 2026.11.
func TestReadsOfIndexes(t *testing.T) {
	const (
		ranged       = `INDEX x FOR (n:A) ON (n.a)`
		composite    = `INDEX x FOR (n:A) ON (n.a, n.b)`
		text         = `TEXT INDEX x FOR (n:A) ON (n.t)`
		point        = `POINT INDEX x FOR (n:A) ON (n.p)`
		relationship = `INDEX x FOR ()-[r:R]-() ON (r.a)`
	)
	for _, test := range []struct {
		index, query string
		want         int64
	}{
		{ranged, `RETURN 1`, 0},
		{ranged, `MATCH (n:A {a: 1}) RETURN n`, 1},
		{ranged, `MATCH (n:A {a: -1}) RETURN n`, 1},
		{ranged, `MATCH (n:A {a: 1}) RETURN n LIMIT 1`, 1},
		{ranged, `MATCH (n:A) WHERE n.a IN [1, 2, 3] RETURN n`, 3},
		{ranged, `UNWIND range(1, 10) AS i MATCH (n:A {a: i}) RETURN n`, 10},
		{ranged, `EXPLAIN MATCH (n:A {a: 1}) RETURN n`, 0},
		{ranged, `PROFILE MATCH (n:A {a: 1}) RETURN n`, 1},
		{ranged, `MATCH (n:A) WHERE n.a > 290 RETURN n`, 1},
		{ranged, `MATCH (n:A) WHERE n.a > 290 RETURN n LIMIT 1`, 1},
		{ranged, `MATCH (n:A) WHERE n.a > 290 RETURN n ORDER BY n.a LIMIT 1`, 1},
		{ranged, `MATCH (n:A) WHERE n.a > 2 AND n.a < 6 RETURN n`, 1},
		{ranged, `MATCH (n:A {a: 1}) MATCH (m:A {a: 2}) RETURN n, m`, 2},
		{ranged, `MATCH (n:A {a: null}) RETURN n`, 0},
		{ranged, `MATCH (n:A) WHERE n.a IN [] RETURN n`, 0},
		{ranged, `MATCH (n:A {a: 1})-[:R]->(m) RETURN m`, 1},
		{ranged, `MERGE (n:A {a: 1}) RETURN n`, 1},
		{ranged, `MATCH (n:A {a: 1}) SET n.c = 1`, 1},
		{composite, `MATCH (n:A {a: 1, b: 1}) RETURN n`, 1},
		{composite, `MATCH (n:A {a: 1}) WHERE n.b > 0 RETURN n`, 1},
		{text, `MATCH (n:A) WHERE n.t CONTAINS 'xt77' RETURN n`, 1},
		{point, `MATCH (n:A) WHERE point.distance(n.p, point({x: 1, y: 1})) < 2 RETURN n`, 1},
		{relationship, `MATCH ()-[r:R {a: 1}]->() RETURN r`, 1},
		{relationship, `MATCH ()-[r:R {a: 1}]-() RETURN r`, 1},
		{relationship, `MATCH ()-[r:R]->() WHERE r.a IN [1, 2] RETURN r`, 2},
		{relationship, `MATCH ()-[r:R]->() WHERE r.a > 290 RETURN r`, 1},
		{`FULLTEXT INDEX x FOR (n:A) ON EACH [n.t]`, `CALL db.index.fulltext.queryNodes('x', 'text1') YIELD node RETURN node`, 1},
		{`VECTOR INDEX x FOR (n:A) ON n.v OPTIONS {indexConfig: {` + "`vector.dimensions`: 2, `vector.similarity_function`: 'cosine'}}", `CALL db.index.vector.queryNodes('x', 3, [1.0, 2.0]) YIELD node RETURN node`, 1},
		{`CONSTRAINT x FOR (n:A) REQUIRE n.a IS UNIQUE`, `MATCH (n:A {a: 5}) RETURN n`, 1},
		{`CONSTRAINT x FOR (n:A) REQUIRE n.a IS UNIQUE`, `CREATE (n:A {a: 5000})`, 1},
		{`CONSTRAINT x FOR (n:A) REQUIRE n.a IS UNIQUE`, `MERGE (n:A {a: 5000})`, 2},
	} {
		t.Run(test.index+" "+test.query, func(t *testing.T) {
			database := openTestDB(t)
			mustQuery(t, database, `UNWIND range(1, 300) AS i CREATE (:A {a: i, b: i, t: 'text' + i, v: [1.0, i], p: point({x: i, y: i})})-[:R {a: i}]->()`)
			before := time.Now()
			mustQuery(t, database, `CREATE `+test.index)
			reads, last, since := usageOf(t, database, "x")
			if at, err := time.Parse(time.RFC3339, fmt.Sprint(since)); err != nil || reads != 0 || last != nil || at.Before(before.Add(-time.Second)) {
				t.Fatalf("new index: %v %v %v", reads, last, since)
			}
			mustQuery(t, database, test.query)
			reads, last, _ = usageOf(t, database, "x")
			if reads != test.want || (last != nil) != (test.want != 0) {
				t.Errorf("%d reads, last %v, want %d", reads, last, test.want)
			}
		})
	}
}

func TestReadsOfLookupIndexes(t *testing.T) {
	database := openTestDB(t)
	reads := func(entity string) int64 {
		return rowsOf(t, database, `SHOW LOOKUP INDEXES YIELD * WHERE entityType = '`+entity+`' RETURN readCount`)[0][0].(int64)
	}
	mustQuery(t, database, `CREATE (:A)-[:R]->(:B)`)
	nodes := reads("NODE")
	mustQuery(t, database, `MATCH (n:A) RETURN n`)
	if got := reads("NODE"); got != nodes+1 {
		t.Errorf("%d reads, want %d", got, nodes+1)
	}
}

// What is known of an index ends with it, and survives other changes.
func TestUsageAfterSchemaChanges(t *testing.T) {
	database := openTestDB(t)
	mustQuery(t, database, `CREATE (:A {a: 1})`)
	mustQuery(t, database, `CREATE INDEX x FOR (n:A) ON (n.a)`)
	mustQuery(t, database, `MATCH (n:A {a: 1}) RETURN n`)
	mustQuery(t, database, `CREATE INDEX y FOR (n:A) ON (n.b)`)
	if reads, _, _ := usageOf(t, database, "x"); reads != 1 {
		t.Errorf("%d reads after another index, want 1", reads)
	}
	mustQuery(t, database, `DROP INDEX x`)
	mustQuery(t, database, `CREATE INDEX x FOR (n:A) ON (n.a)`)
	if reads, last, _ := usageOf(t, database, "x"); reads != 0 || last != nil {
		t.Errorf("a new index with an old name: %d reads, last %v", reads, last)
	}
}
