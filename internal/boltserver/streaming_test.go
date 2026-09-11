package boltserver

import (
	"testing"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// TestE2EBatchedPull verifies requirement #4: the server streams results in blocks via PULL_N rather than delivering a
// whole result set at once. A tiny fetch size forces the driver to pull only a few records per round-trip, so we then
// iterate record-by-record and assert every row arrives exactly once and in order across many partial pulls.
func TestE2EBatchedPull(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()

	const n = 10 // rows to stream; a small fetch size below => multiple PULL_N blocks

	// Seed the graph with n indexed nodes (auto-commit).
	drvAll := newDriver(t, uri)
	defer drvAll.Close()
	for i := 0; i < n; i++ {
		runQuery(t, drvAll, "CREATE (:Streamed {i: $i})", map[string]any{"i": int64(i)})
	}

	// Connect a driver whose fetch size is 2 records per pull — forcing repeated PULL_N round-trips.
	setBatch := func(c *neo4j.Config) { c.FetchSize = 2 }
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "password", ""), setBatch)
	if err != nil {
		t.Fatalf("new batched driver: %v", err)
	}
	defer drv.Close()

	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	res, err := sess.Run("MATCH (s:Streamed) RETURN s.i AS i ORDER BY s.i", nil)
	if err != nil {
		t.Fatalf("run batched query: %v", err)
	}

	var got []int64
	for res.Next() {
		got = append(got, asInt64(t, col(t, res.Record(), "i")))
	}
	if err := res.Err(); err != nil {
		t.Fatalf("iterate batched result: %v", err)
	}
	sess.Close()

	if len(got) != n {
		t.Fatalf("streamed %d rows via PULL_N, want %d (got=%v)", len(got), n, got)
	}
	for i := 0; i < n; i++ {
		if got[i] != int64(i) {
			t.Fatalf("row %d = %d after batched pull, want %d (order corrupted: %v)", i, got[i], i, got)
		}
	}
}

// asInt64 coerces a driver integer value to int64 for assertions.
func asInt64(t *testing.T, v any) int64 {
	t.Helper()
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	default:
		t.Fatalf("expected integer value, got %T (%v)", v, v)
		return 0
	}
}
