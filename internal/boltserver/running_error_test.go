package boltserver

import (
	"context"
	"slices"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// A query that fails while it runs has columns. The client gets them first, and
// the error when it asks for the rows.
func TestErrorsOfRunningQueriesComeWithTheRows(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	runQuery(t, newDriver(t, uri), "CREATE CONSTRAINT FOR (n:A) REQUIRE n.id IS UNIQUE", nil)
	ctx := context.Background()
	driver, err := neo4j.NewDriverWithContext(uri, neo4j.NoAuth())
	if err != nil {
		t.Fatal(err)
	}
	defer driver.Close(ctx)
	session := driver.NewSession(ctx, neo4j.SessionConfig{})
	defer session.Close(ctx)
	for _, test := range []struct {
		query, code string
		columns     []string // nil if running it is refused
	}{
		{"RETURN 1 AS a, 1/0 AS b", "Neo.ClientError.Statement.ArithmeticError", []string{"a", "b"}},
		{"RETURN toInteger([1])", "Neo.ClientError.Statement.TypeError", []string{"toInteger([1])"}},
		{"CREATE (:A {id: 1}), (:A {id: 1}) RETURN 1 AS x", "Neo.ClientError.Schema.ConstraintValidationFailed", []string{"x"}},
		{"CREATE (:A {id: 1}), (:A {id: 1})", "Neo.ClientError.Schema.ConstraintValidationFailed", nil},
		{"RETURN oops", "Neo.ClientError.Statement.SyntaxError", nil},
		{"RETURN $p", "Neo.ClientError.Statement.ParameterMissing", nil},
	} {
		check := func(place string, result neo4j.ResultWithContext, err error) {
			t.Helper()
			if (err != nil) != (test.columns == nil) {
				t.Errorf("%s: %s: error %v when it is run", test.query, place, err)
			}
			if err == nil {
				if columns, err := result.Keys(); err != nil || !slices.Equal(columns, test.columns) {
					t.Errorf("%s: %s: columns %q, %v", test.query, place, columns, err)
				}
				_, err = result.Consume(ctx)
			}
			if got := codeOf(err); got != test.code {
				t.Errorf("%s: %s: code %s, want %s", test.query, place, got, test.code)
			}
		}
		result, err := session.Run(ctx, test.query, nil)
		check("alone", result, err)
		if test.code == "Neo.ClientError.Schema.ConstraintValidationFailed" {
			continue // a transaction checks its constraints when it ends
		}
		transaction, err := session.BeginTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		result, err = transaction.Run(ctx, test.query, nil)
		check("in a transaction", result, err)
		if err := transaction.Rollback(ctx); err != nil {
			t.Error(err)
		}
	}
}

// A transaction with an error that the client has not read cannot go on.
func TestUnreadErrorsEndTransactions(t *testing.T) {
	client := dialBolt(t, newProtocolServer(t))
	none, all := map[string]any{}, map[string]any{"n": int64(-1)}
	const code, message = "Neo.ClientError.Statement.ArithmeticError", "/ by zero"
	for _, next := range []struct {
		tag    byte
		fields []any
	}{
		{msgRun, []any{"RETURN 1", none, none}},
		{msgCommit, nil},
		{msgPullAll, []any{all}},
		{msgDiscardAll, []any{all}},
	} {
		client.expect(msgSuccess, msgBegin, none)
		client.expect(msgSuccess, msgRun, "RETURN 1 / 0", none, none)
		client.wantFailure(code, message, next.tag, next.fields...)
		client.expect(msgSuccess, msgReset)
	}
	client.expect(msgSuccess, msgBegin, none)
	client.expect(msgSuccess, msgRun, "RETURN 1 / 0", none, none)
	client.expect(msgSuccess, msgRollback)
	client.run(msgSuccess, "RETURN 1")
}
