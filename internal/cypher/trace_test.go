package cypher

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

// TestQueryTracerEmitsClauseAndQueryRecords verifies the lightweight executor tracing: when a logger is installed, running a
// multi-clause query yields one structured "cypher clause" record per executed clause (with its kind and row counts) plus one
// overall "cypher query" record. When no logger is installed it stays silent. This guards the observability seam against
// silently regressing into dead code.
func TestQueryTracerEmitsClauseAndQueryRecords(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	SetQueryLogger(logger)
	defer SetQueryLogger(nil) // restore the default (disabled) tracer so other tests are unaffected.

	g := fixture(t)
	res := run(t, g, `MATCH (n) WHERE n.age > 26 RETURN count(n)`)
	if res == nil || len(res.Rows) != 1 {
		t.Fatalf("query returned unexpected rows: %+v", res)
	}

	out := buf.String()
	for _, want := range []string{"cypher clause", "MATCH", "RETURN", "cypher query"} {
		if !strings.Contains(out, want) {
			t.Fatalf("trace output missing %q; got:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "cypher clause"); n < 2 {
		t.Fatalf("expected at least 2 per-clause records, got %d:\n%s", n, out)
	}

	// Off path: with no logger installed, a query produces no tracing output.
	buf.Reset()
	SetQueryLogger(nil)
	_ = run(t, g, `MATCH (n) RETURN count(n)`)
	if buf.Len() != 0 {
		t.Fatalf("expected no tracing output when the logger is disabled, got:\n%s", buf.String())
	}
}
