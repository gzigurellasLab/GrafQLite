package boltserver

import (
	"fmt"
	"net"
	"testing"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"graphdb/internal/db"
)

// startServer opens a fresh database, starts the Bolt server on an ephemeral localhost
// port, and returns the connectable bolt:// URI plus a cleanup function. It lets us drive a
// real neo4j driver against the in-process server for genuine wire-protocol interop.
func startServer(t *testing.T) (string, func()) {
	t.Helper()
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	srv := NewServer(d, "graphdb 1.0")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go srv.Serve(ln)
	cleanup := func() { _ = ln.Close(); d.Close() }
	return fmt.Sprintf("bolt://127.0.0.1:%d", ln.Addr().(*net.TCPAddr).Port), cleanup
}

// newDriver connects a real neo4j driver and forces the handshake + HELLO now, so any setup
// failure surfaces here rather than mid-query.
func newDriver(t *testing.T, uri string) neo4j.Driver {
	t.Helper()
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	if err := drv.VerifyConnectivity(); err != nil {
		t.Fatalf("connect (handshake/HELLO failed): %v", err)
	}
	return drv
}

// runQuery executes an auto-commit statement and collects all records.
func runQuery(t *testing.T, drv neo4j.Driver, q string, params map[string]any) []*neo4j.Record {
	t.Helper()
	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer sess.Close()
	res, err := sess.Run(q, params)
	if err != nil {
		t.Fatalf("run %q: %v", q, err)
	}
	recs, err := res.Collect()
	if err != nil {
		t.Fatalf("collect for %q: %v", q, err)
	}
	return recs
}

// col returns the named column's value from a record, failing if it is absent.
func col(t *testing.T, r *neo4j.Record, key string) any {
	t.Helper()
	v, ok := r.Get(key)
	if !ok {
		t.Fatalf("column %q not found in result keys", key)
	}
	return v
}

// TestE2EScalars roundtrips every scalar value type and query parameters through a real driver.
func TestE2EScalars(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	recs := runQuery(t, drv, `RETURN 42 AS i, -7 AS neg, 3.5 AS f, "hello" AS s, true AS b, false AS bf`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 record, got %d", len(recs))
	}
	r := recs[0]
	assertVal(t, col(t, r, "i"), int64(42))
	assertVal(t, col(t, r, "neg"), int64(-7))
	assertFloat(t, col(t, r, "f"), 3.5)
	assertVal(t, col(t, r, "s"), "hello")
	assertVal(t, col(t, r, "b"), true)
	assertVal(t, col(t, r, "bf"), false)

	// Parameters roundtrip in both directions (client -> server -> client).
	recs = runQuery(t, drv, `RETURN $a AS a, $b AS b, $c AS c`, map[string]any{"a": int64(123), "b": "world", "c": true})
	assertVal(t, col(t, recs[0], "a"), int64(123))
	assertVal(t, col(t, recs[0], "b"), "world")
	assertVal(t, col(t, recs[0], "c"), true)
}

// TestE2ECollections roundtrips lists and maps.
func TestE2ECollections(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	recs := runQuery(t, drv, `RETURN [10, 20, "x"] AS l, {a: 1, b: "y"} AS m`, nil)
	lst, ok := col(t, recs[0], "l").([]any)
	if !ok || len(lst) != 3 {
		t.Fatalf("want list of 3, got %#v", col(t, recs[0], "l"))
	}
	assertVal(t, lst[0], int64(10))
	assertVal(t, lst[2], "x")

	mp, ok := col(t, recs[0], "m").(map[string]any)
	if !ok || len(mp) != 2 {
		t.Fatalf("want map of 2, got %#v", col(t, recs[0], "m"))
	}
	assertVal(t, mp["a"], int64(1))
	assertVal(t, mp["b"], "y")
}

// TestE2ENodesRelsPaths exercises node creation (with params), relationship traversal, and
// path construction — the graph-specific value types.
func TestE2ENodesRelsPaths(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	runQuery(t, drv, `CREATE (p:Person {name: $n}) RETURN p.name AS name`, map[string]any{"n": "Alice"})
	runQuery(t, drv, `CREATE (:Person {name: "Bob"})`, nil)
	runQuery(t, drv, `MATCH (a:Person {name:"Alice"}), (b:Person {name:"Bob"}) CREATE (a)-[:KNOWS {since: 2020}]->(b)`, nil)

	// Read a node back as a full Node value.
	recs := runQuery(t, drv, `MATCH (p:Person {name:"Alice"}) RETURN p`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 person, got %d", len(recs))
	}
	nv, ok := col(t, recs[0], "p").(neo4j.Node)
	if !ok {
		t.Fatalf("want neo4j.Node, got %T", col(t, recs[0], "p"))
	}
	foundLabel := false
	for _, l := range nv.Labels {
		if l == "Person" {
			foundLabel = true
		}
	}
	if !foundLabel {
		t.Errorf("node missing Person label; got %v", nv.Labels)
	}
	assertVal(t, nv.Props["name"], "Alice")

	// Relationship traversal.
	recs = runQuery(t, drv, `MATCH (a:Person)-[r:KNOWS]->(b:Person) RETURN a.name AS an, b.name AS bn, type(r) AS t`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 traversal row, got %d", len(recs))
	}
	assertVal(t, col(t, recs[0], "an"), "Alice")
	assertVal(t, col(t, recs[0], "bn"), "Bob")
	assertVal(t, col(t, recs[0], "t"), "KNOWS")

	// Standalone relationship value roundtrip (including its properties).
	recs = runQuery(t, drv, `MATCH ()-[r:KNOWS]->() RETURN r`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 rel row, got %d", len(recs))
	}
	rv, ok := col(t, recs[0], "r").(neo4j.Relationship)
	if !ok {
		t.Fatalf("want neo4j.Relationship, got %T", col(t, recs[0], "r"))
	}
	assertVal(t, rv.Type, "KNOWS")
	assertVal(t, rv.Props["since"], int64(2020))

	// Path value roundtrip (2 nodes, 1 relationship).
	recs = runQuery(t, drv, `MATCH p=()-[:KNOWS]->() RETURN p`, nil)
	if len(recs) != 1 {
		t.Fatalf("want 1 path row, got %d", len(recs))
	}
	pv, ok := col(t, recs[0], "p").(neo4j.Path)
	if !ok {
		t.Fatalf("want neo4j.Path, got %T", col(t, recs[0], "p"))
	}
	if len(pv.Nodes) != 2 || len(pv.Relationships) != 1 {
		t.Errorf("path shape: want 2 nodes / 1 rel, got %d nodes / %d rels", len(pv.Nodes), len(pv.Relationships))
	}
}

// TestE2EMultiRow verifies that a multi-row result streams back completely and in order.
func TestE2EMultiRow(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()

	const N = 50 // more than one chunk's worth of small records
	recs := runQuery(t, drv, `UNWIND range(1, `+fmt.Sprint(N)+`) AS x RETURN x`, nil)
	if len(recs) != N {
		t.Fatalf("want %d rows, got %d", N, len(recs))
	}
	for i := 0; i < N; i++ {
		assertVal(t, recs[i].Values[0], int64(i+1))
	}
}

func assertVal(t *testing.T, got any, want any) {
	t.Helper()
	if got != want {
		t.Errorf("value mismatch: got %#v (%T), want %#v (%T)", got, got, want, want)
	}
}

func assertFloat(t *testing.T, got any, want float64) {
	t.Helper()
	f, ok := got.(float64)
	if !ok || f != want {
		t.Errorf("float mismatch: got %#v (%T), want %v", got, got, want)
	}
}
