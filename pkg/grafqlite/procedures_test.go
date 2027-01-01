package grafqlite_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

// register registers a procedure until the end of the test.
func register(t *testing.T, procedure grafqlite.Procedure, implementation func(*grafqlite.ProcedureCall, []any) ([][]any, error)) {
	t.Helper()
	if err := grafqlite.RegisterProcedure(procedure, implementation); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { grafqlite.UnregisterProcedure(procedure.Name) })
}

var greet = grafqlite.Procedure{
	Name: "app.greet", Description: "Greets people.",
	Arguments: []grafqlite.ProcedureArgument{{Name: "names", Type: "LIST<STRING>"}, {Name: "times", Type: "FLOAT", Optional: true, Default: 1.5}},
	Results:   []grafqlite.ProcedureResult{{Name: "greeting", Type: "STRING"}, {Name: "times"}},
}

func TestProcedure(t *testing.T) {
	database := open(t)
	register(t, greet, func(_ *grafqlite.ProcedureCall, args []any) (rows [][]any, err error) {
		for _, name := range args[0].([]any) {
			rows = append(rows, []any{"Hello " + name.(string), args[1].(float64)})
		}
		return rows, nil
	})
	for query, want := range map[string]string{
		"CALL app.greet(['Ada', 'Bob'])":                                          "[[Hello Ada 1.5] [Hello Bob 1.5]]",
		"CALL app.greet(['Ada'], 2) YIELD greeting, times":                        "[[Hello Ada 2]]",
		"UNWIND ['x', 'y'] AS n CALL app.greet([n]) YIELD greeting AS g RETURN g": "[[Hello x] [Hello y]]",
		"CALL app.greet([]) YIELD greeting RETURN count(*)":                       "[[0]]",
		"CALL app.greet($names)":                                                  "[[Hello $ 1.5]]",
		"SHOW PROCEDURES YIELD name, description, mode, signature WHERE name STARTS WITH 'app.' RETURN description, mode, signature": "[[Greets people. READ app.greet(names :: LIST<STRING>, times = 1.5 :: FLOAT) :: (greeting :: STRING, times :: ANY)]]",
	} {
		result, err := database.QueryParams(query, grafqlite.Params{"names": []string{"$"}})
		if err != nil || fmt.Sprint(result.Rows) != want {
			t.Errorf("%s: %v, %v; want %s", query, result.Rows, err, want)
		}
	}
	for _, query := range []string{"CALL app.greet()", "CALL app.greet(['a'], 1, 2)", "CALL app.greet('Ada')", "CALL app.greet([1])", "UNWIND [1] AS x CALL app.greet(x) YIELD times RETURN 1", "CALL app.greet(['a'], 'x')"} {
		if _, err := database.Query(query); err == nil {
			t.Errorf("%s: no error", query)
		}
	}
	if !grafqlite.UnregisterProcedure("app.greet") || grafqlite.UnregisterProcedure("app.greet") || grafqlite.UnregisterProcedure("db.labels") {
		t.Error("UnregisterProcedure")
	}
	if _, err := database.Query("CALL app.greet([])"); err == nil {
		t.Error("the procedure is still there")
	}
}

func TestProcedureRunsQueries(t *testing.T) {
	database := open(t)
	register(t, grafqlite.Procedure{Name: "app.copy", Writes: true,
		Arguments: []grafqlite.ProcedureArgument{{Name: "node", Type: "NODE"}, {Name: "label", Type: "STRING"}},
		Results:   []grafqlite.ProcedureResult{{Name: "copy", Type: "NODE"}, {Name: "found", Type: "INTEGER"}},
	}, func(call *grafqlite.ProcedureCall, args []any) ([][]any, error) {
		found, err := call.Query("MATCH (n) RETURN count(*)", nil)
		if err != nil {
			return nil, err
		}
		made, err := call.Query("MATCH (n) WHERE id(n) = $id SET n.copied = true CREATE (c:$($label)) SET c = properties(n) RETURN c",
			grafqlite.Params{"id": args[0].(grafqlite.Node).ID, "label": args[1]})
		if err != nil {
			return nil, err
		}
		return [][]any{{made.Rows[0][0], found.Rows[0][0]}}, nil
	})
	result, err := database.Query("CREATE (a:A {x: 1}) WITH a CALL app.copy(a, 'B') YIELD copy, found SET copy.y = 2 RETURN a.copied, labels(copy), copy.x, found")
	if err != nil || fmt.Sprint(result.Rows) != "[[true [B] 1 1]]" {
		t.Fatalf("%v, %v", result.Rows, err)
	}
	if want := (grafqlite.Changes{NodesCreated: 2, LabelsAdded: 2, PropertiesSet: 5}); result.Changes != want {
		t.Errorf("%+v", result.Changes)
	}
	if got := rowOf(t, database, "MATCH (n:B) RETURN n.x, n.y, n.copied", nil); fmt.Sprint(got) != "[1 2 true]" {
		t.Errorf("stored: %v", got)
	}

	// All or nothing.
	if _, err := database.Query("MATCH (a:A) CALL app.copy(a, 'C') YIELD copy RETURN 1 / 0"); err == nil {
		t.Error("no error")
	}
	if n := count(t, database, "C"); n != int64(0) {
		t.Errorf("%d nodes of a failed query", n)
	}
}

func TestProcedureFails(t *testing.T) {
	database := open(t)
	mine := errors.New("no greeting today")
	fail := func(*grafqlite.ProcedureCall, []any) ([][]any, error) { return nil, mine }
	run := func(writes bool, query string) error {
		t.Helper()
		register(t, grafqlite.Procedure{Name: "app.run", Writes: writes, Results: []grafqlite.ProcedureResult{{Name: "x", Type: "INTEGER"}}},
			func(call *grafqlite.ProcedureCall, _ []any) ([][]any, error) {
				result, _ := call.Query(query, nil) // it ignores the error
				return result.Rows, nil
			})
		defer grafqlite.UnregisterProcedure("app.run")
		_, err := database.Query("CREATE (:Before) WITH 1 AS one CALL app.run() YIELD x RETURN x")
		return err
	}
	register(t, grafqlite.Procedure{Name: "app.fail"}, fail)
	_, err := database.Query("CALL app.fail()")
	var got *grafqlite.Error
	if !errors.Is(err, mine) || !errors.As(err, &got) || got.Code != "Neo.ClientError.Procedure.ProcedureCallFailed" || got.GQLStatus != "52N37" ||
		got.Message != "Failed to invoke procedure `app.fail`: Caused by: no greeting today" {
		t.Errorf("%v: %+v", err, got)
	}
	if err := run(true, "CREATE (n:Inner {x: 1}) RETURN n.x AS x"); err != nil {
		t.Error(err)
	}
	for query, want := range map[string]string{
		"CREATE (:Inner) RETURN 1 / 0":    "/ by zero",
		"CREATE (:Inner) RETURN\n 1 +":    "Invalid input",
		"RETURN 'x'":                      "INTEGER",
		"RETURN 1, 2":                     "2 values",
		"CREATE INDEX FOR (n:A) ON (n.x)": "schema command",
		"UNWIND [1] AS x CALL (x) { CREATE (:Inner) } IN TRANSACTIONS": "IN TRANSACTIONS",
	} {
		if err := run(true, query); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "line") {
			t.Errorf("%s: %v", query, err)
		}
	}
	if err := run(false, "CREATE (n:Inner) RETURN 1"); err == nil || !strings.Contains(err.Error(), "read") {
		t.Errorf("a write in a procedure that only reads: %v", err)
	}
	if before, inner := count(t, database, "Before"), count(t, database, "Inner"); before != int64(1) || inner != int64(1) {
		t.Errorf("%d and %d nodes, want those of the first query", before, inner)
	}
	for _, wrong := range []grafqlite.Procedure{
		{}, {Name: "app."}, {Name: "db.labels"}, {Name: "app.fail"}, {Name: "a.b", Arguments: []grafqlite.ProcedureArgument{{Name: "x", Type: "LIST<"}}},
		{Name: "a.b", Results: []grafqlite.ProcedureResult{{}}}, {Name: "a.b", Results: []grafqlite.ProcedureResult{{Name: "x"}, {Name: "x"}}},
		{Name: "a.b", Arguments: []grafqlite.ProcedureArgument{{Name: "x", Optional: true}, {Name: "y"}}},
		{Name: "a.b", Arguments: []grafqlite.ProcedureArgument{{Name: "x", Type: "STRING", Optional: true, Default: 1}}},
	} {
		if err := grafqlite.RegisterProcedure(wrong, fail); err == nil {
			t.Errorf("registered: %+v", wrong)
		}
	}
	if err := grafqlite.RegisterProcedure(grafqlite.Procedure{Name: "a.b"}, nil); err == nil {
		t.Error("registered without an implementation")
	}
}

func TestProcedureStopsWithTheQuery(t *testing.T) {
	database := open(t)
	register(t, grafqlite.Procedure{Name: "app.wait"}, func(call *grafqlite.ProcedureCall, _ []any) ([][]any, error) {
		<-call.Context().Done()
		return nil, call.Context().Err()
	})
	register(t, grafqlite.Procedure{Name: "app.long"}, func(call *grafqlite.ProcedureCall, _ []any) ([][]any, error) {
		_, err := call.Query("UNWIND range(1, 100000000) AS i RETURN count(i)", nil)
		return nil, err
	})
	for _, query := range []string{"CALL app.wait()", "CALL app.long()"} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := database.QueryContext(ctx, query, nil)
		var got *grafqlite.Error
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &got) || got.Code != "Neo.ClientError.Transaction.TransactionTimedOutClientConfiguration" {
			t.Errorf("%s: %v", query, err)
		}
	}
}
