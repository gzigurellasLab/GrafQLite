package cypher

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func TestCallOutputsForCatalogProcedures(t *testing.T) {
	tests := map[string][]string{
		"db.labels":            {"label"},
		"db.relationshipTypes": {"relationshipType"},
		"db.propertyKeys":      {"propertyKey"},
		"test.unknown":         nil,
	}
	for proc, want := range tests {
		got := callOutputs(proc)
		if len(got) != len(want) {
			t.Fatalf("callOutputs(%q) = %v, want %v", proc, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("callOutputs(%q) = %v, want %v", proc, got, want)
			}
		}
	}
}

// registerMyProc installs a canonical test procedure used across the CALL tests.
func registerMyProc(t *testing.T) {
	t.Helper()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.my.proc",
		Args: []ProcParam{{Name: "name", Type: "STRING"}, {Name: "id", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "city", Type: "STRING"}, {Name: "code", Type: "INTEGER"}},
		Rows: [][]any{
			{"Stefan", int64(1), "Berlin", int64(49)},
			{"Petra", int64(1), "London", int64(44)},
		},
	})
}

func TestCallExplicitArgs(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := run(t, g, `CALL test.my.proc('Stefan', 1) YIELD city, code RETURN city, code`)
	if got := col(res, 0); len(got) != 1 || got[0] != "Berlin" {
		t.Fatalf("expected Berlin, got %v", got)
	}
	res = run(t, g, `CALL test.my.proc('Petra', 1) YIELD city RETURN city`)
	if got := col(res, 0); len(got) != 1 || got[0] != "London" {
		t.Fatalf("expected London, got %v", got)
	}
}

func TestOperationalBuiltinsAndExplicitEmptyArgs(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	res := run(t, g, `CALL db.ping() YIELD success RETURN success`)
	if got := col(res, 0); len(got) != 1 || got[0] != true {
		t.Fatalf("db.ping() = %v, want [true]", got)
	}
	// An explicit empty argument list must not be treated as an implicit
	// parameter call; Neo4j permits the optional timeout to be omitted.
	if _, err := Parse(`CALL db.awaitIndexes()`); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, mustParse(t, `CALL db.awaitIndexes()`), nil); err != nil {
		t.Fatalf("db.awaitIndexes() = %v", err)
	}
	if _, err := ExecParams(g, mustParse(t, `CALL db.awaitIndex('missing', 0)`), nil); err != nil {
		t.Fatalf("db.awaitIndex() = %v", err)
	}
	config := run(t, g, `CALL dbms.listConfig('db.checkpoint') YIELD name, value, dynamic RETURN name, value, dynamic ORDER BY name`)
	if config.RowCount() != 5 || config.Rows[0][0] != "db.checkpoint" || config.Rows[0][1] != "PERIODIC" {
		t.Fatalf("dbms.listConfig() = %v, want checkpoint configuration rows", config.Rows)
	}
}

func TestQueryJmxRejectsMalformedObjectNamePattern(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	if err := runErr(t, g, `CALL dbms.queryJmx('*')`); err == nil {
		t.Fatal("malformed JMX object-name pattern should fail")
	}
	res := run(t, g, `CALL dbms.queryJmx('gql.compatibility.no_such_domain:*')`)
	if res.RowCount() != 0 {
		t.Fatalf("unknown JMX domain returned rows: %v", res.Rows)
	}
}

func TestStatisticsProceduresExposeGraphAndCollectorContracts(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	if _, err := ExecParams(g, mustParse(t, `CREATE (a:Alpha {value: 1})-[:LINKS]->(b:Beta)`), nil); err != nil {
		t.Fatal(err)
	}
	counts := run(t, g, `CALL db.stats.retrieve('GRAPH COUNTS') YIELD section, data RETURN section, data`)
	if counts.RowCount() != 1 || counts.Rows[0][0] != "GRAPH COUNTS" {
		t.Fatalf("unexpected graph statistics: %#v", counts.Rows)
	}
	data, ok := counts.Rows[0][1].(map[string]any)
	if !ok || len(data["nodes"].([]any)) != 3 || len(data["relationships"].([]any)) != 2 {
		t.Fatalf("graph statistics data=%#v", counts.Rows[0][1])
	}
	status := run(t, g, `CALL db.stats.status() YIELD section, status, data RETURN section, status, data`)
	if status.RowCount() != 1 || status.Rows[0][0] != "QUERIES" {
		t.Fatalf("unexpected statistics status: %#v", status.Rows)
	}
	stopped := run(t, g, `CALL db.stats.stop('QUERIES') YIELD success RETURN success`)
	if stopped.Rows[0][0] != true {
		t.Fatalf("stop result=%#v", stopped.Rows)
	}
	cleared := run(t, g, `CALL db.stats.clear('QUERIES') YIELD success RETURN success`)
	if cleared.Rows[0][0] != true {
		t.Fatalf("clear result=%#v", cleared.Rows)
	}
	if _, err := ExecParams(g, mustParse(t, `CALL db.stats.collect('QUERIES')`), nil); err != nil {
		t.Fatal(err)
	}
	withSchema, err := ExecParams(g, mustParse(t, `CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data`), Params{
		"__gql.statsIndexes":     []any{map[string]any{"indexType": "RANGE"}},
		"__gql.statsConstraints": []any{map[string]any{"type": "UNIQUENESS"}},
	})
	if err != nil || withSchema.RowCount() != 1 {
		t.Fatalf("schema graph statistics = %#v err=%v", withSchema, err)
	}
	dataWithSchema := withSchema.Rows[0][0].(map[string]any)
	if len(dataWithSchema["indexes"].([]any)) != 1 || len(dataWithSchema["constraints"].([]any)) != 1 {
		t.Fatalf("schema graph statistics data=%#v", dataWithSchema)
	}
	lookup, err := ExecParams(g, mustParse(t, `CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data`), Params{
		"__gql.statsIndexes": []any{map[string]any{
			"indexType": "LOOKUP", "properties": []any{}, "labels": []any{},
		}},
	})
	if err != nil || lookup.RowCount() != 1 {
		t.Fatalf("lookup graph statistics = %#v err=%v", lookup.Rows, err)
	}
}

func TestCallImplicitArgs(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := runP(t, g, `CALL test.my.proc YIELD city RETURN city`, Params{"name": "Stefan", "id": int64(1)})
	if got := col(res, 0); len(got) != 1 || got[0] != "Berlin" {
		t.Fatalf("expected Berlin via implicit args, got %v", got)
	}
}

func TestCallNullArg(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.nulp", Args: []ProcParam{{Name: "in", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "out", Type: "STRING"}}, Rows: [][]any{{nil, "nix"}},
	})
	res := run(t, g, `CALL test.nulp(null) YIELD out RETURN out`)
	if got := col(res, 0); len(got) != 1 || got[0] != "nix" {
		t.Fatalf("expected nix for null arg, got %v", got)
	}
}

func TestCallArgErrors(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	cases := []string{
		`CALL test.my.proc('Dobby')`, // too few args
		`CALL test.my.proc(1, 2, 3)`, // too many args
		`CALL test.my.proc(true, 1)`, // wrong type for name::STRING
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
	// Missing implicit parameter.
	qp, _ := Parse(`CALL test.my.proc`)
	if _, err := ExecParams(g, qp, Params{}); err == nil {
		t.Fatal("expected missing-parameter error")
	}
}

func TestCallYieldRename(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.ren", Args: []ProcParam{{Name: "in", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "a", Type: "INTEGER"}, {Name: "b", Type: "INTEGER"}},
		Rows: [][]any{{nil, int64(1), int64(2)}},
	})
	res := run(t, g, `CALL test.ren(null) YIELD a AS c, b AS d RETURN c, d`)
	c0, c1 := col(res, 0), col(res, 1)
	if len(c0) != 1 || c0[0] != int64(1) || c1[0] != int64(2) {
		t.Fatalf("expected (1,2), got (%v,%v)", c0, c1)
	}
}

func TestCallYieldStarStandalone(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := run(t, g, `CALL test.my.proc('Stefan', 1) YIELD *`)
	if res.RowCount() != 1 || len(res.Columns) != 2 {
		t.Fatalf("expected one row of two columns, got %d rows / cols=%v", res.RowCount(), res.Columns)
	}
}

func TestCallZeroOutputPassThrough(t *testing.T) {
	g := fixture(t)
	ResetProcedures()
	RegisterProcedure(&ProcSpec{Name: "test.noop"}) // no args, no outputs
	res := runP(t, g, `MATCH (n) CALL test.noop RETURN n.name AS name ORDER BY name`, nil)
	if res.RowCount() == 0 {
		t.Fatal("zero-output in-query call should preserve input rows")
	}
}

func TestCallSemanticErrors(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	cases := []string{
		`CALL test.my.proc(1) RETURN city`,                   // in-query, no YIELD, has outputs
		`CALL test.my.proc('Stefan', 1) YIELD * RETURN city`, // in-query + YIELD *
		`CALL test.nope()`,                                   // unknown procedure
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
}

func TestCallBuiltinYield(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `CALL db.labels() YIELD label RETURN count(label) AS c`)
	if got := col(res, 0); len(got) != 1 || got[0] == nil {
		t.Fatalf("db.labels count: %v", got)
	}
}

func TestCallNumericCoercion(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.num", Args: []ProcParam{{Name: "in", Type: "FLOAT"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{1.0, int64(7)}},
	})
	res := run(t, g, `CALL test.num(1) YIELD out RETURN out`) // INTEGER literal vs FLOAT param
	if got := col(res, 0); len(got) != 1 || got[0] != int64(7) {
		t.Fatalf("expected numeric coercion to match, got %v", got)
	}
	// BOOLEAN arg against a STRING param is rejected.
	RegisterProcedure(&ProcSpec{
		Name: "test.boolchk", Args: []ProcParam{{Name: "s", Type: "STRING"}},
		Outs: []ProcOut{{Name: "o", Type: "INTEGER"}}, Rows: [][]any{{"x", int64(1)}},
	})
	if err := runErr(t, g, `CALL test.boolchk(true)`); err == nil {
		t.Fatal("expected boolean-vs-string type error")
	}
	// BOOLEAN param matched by a boolean literal.
	RegisterProcedure(&ProcSpec{
		Name: "test.b", Args: []ProcParam{{Name: "flag", Type: "BOOLEAN"}},
		Outs: []ProcOut{{Name: "o", Type: "INTEGER"}}, Rows: [][]any{{true, int64(3)}},
	})
	res = run(t, g, `CALL test.b(true) YIELD o RETURN o`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(3) {
		t.Fatalf("expected boolean match, got %v", got)
	}
}

func TestCallStandaloneSingleOutput(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := run(t, g, `CALL test.my.proc('Stefan', 1) YIELD city`)
	if res.RowCount() != 1 || len(res.Columns) != 1 || res.Columns[0] != "city" {
		t.Fatalf("standalone single yield: cols=%v rows=%d", res.Columns, res.RowCount())
	}
}

func TestCallResetIsolation(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	if err := runErr(t, g, `CALL test.my.proc('Stefan', 1)`); err != nil {
		t.Fatalf("expected valid call before reset, got %v", err)
	}
	ResetProcedures()
	if err := runErr(t, g, `CALL test.my.proc('Stefan', 1)`); err == nil {
		t.Fatal("expected unknown procedure after reset")
	}
}

func TestCallStandaloneNoYield(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	// A standalone call with no YIELD exposes every declared output column in order.
	res := run(t, g, `CALL test.my.proc('Stefan', 1)`)
	if res.RowCount() != 1 || len(res.Columns) != 2 {
		t.Fatalf("standalone no-yield: cols=%v rows=%d", res.Columns, res.RowCount())
	}
	if col(res, 0)[0] != "Berlin" || col(res, 1)[0] != int64(49) {
		t.Fatalf("unexpected standalone values: %v / %v", col(res, 0), col(res, 1))
	}
}

func TestCallFloatLiteral(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.f", Args: []ProcParam{{Name: "in", Type: "FLOAT"}},
		Outs: []ProcOut{{Name: "out", Type: "FLOAT"}}, Rows: [][]any{{2.5, 9.0}},
	})
	res := run(t, g, `CALL test.f(2.5) YIELD out RETURN out`) // FLOAT literal vs FLOAT param
	if got := col(res, 0); len(got) != 1 {
		t.Fatalf("expected float match, got %v", got)
	}
	// INTEGER param matched by a whole-number FLOAT literal (coercion).
	RegisterProcedure(&ProcSpec{
		Name: "test.i", Args: []ProcParam{{Name: "in", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{4, int64(5)}},
	})
	res = run(t, g, `CALL test.i(4.0) YIELD out RETURN out`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(5) {
		t.Fatalf("expected whole-float to match integer param, got %v", got)
	}
}

func TestCallRegistryGuards(t *testing.T) {
	// nil and empty-name registrations are ignored without panicking.
	RegisterProcedure(nil)
	RegisterProcedure(&ProcSpec{Name: ""})
	g := graph.New()
	registerMyProc(t)
	if err := runErr(t, g, `CALL test.my.proc('Stefan', 1)`); err != nil {
		t.Fatalf("guard calls must not clear existing procs; got %v", err)
	}
}

func TestCallUnknownTypeCoercion(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	// An unrecognized declared type is treated as a numeric match when both sides are numbers.
	RegisterProcedure(&ProcSpec{
		Name: "test.custom", Args: []ProcParam{{Name: "in", Type: "CUSTOM"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{5, int64(10)}},
	})
	res := run(t, g, `CALL test.custom(5) YIELD out RETURN out`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(10) {
		t.Fatalf("expected numeric default match, got %v", got)
	}
	// A non-numeric value against a numeric expectation falls back to string comparison.
	RegisterProcedure(&ProcSpec{
		Name: "test.custom2", Args: []ProcParam{{Name: "in", Type: "CUSTOM"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{"five", int64(1)}},
	})
	if err := runErr(t, g, `CALL test.custom2(true)`); err != nil {
		t.Fatalf("expected no-match (empty) not error; got %v", err)
	} else {
		res = runP(t, g, `CALL test.custom2('five') YIELD out RETURN count(out) AS c`, nil)
		if got := col(res, 0); len(got) != 1 || got[0] != int64(1) {
			t.Fatalf("expected string-fallback match, got %v", got)
		}
	}
}
