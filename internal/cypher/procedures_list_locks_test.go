package cypher

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestDatabaseListLocksProcedureContext(t *testing.T) {
	query := mustParse(t, `CALL db.listLocks() YIELD mode, resourceType, resourceId, transactionId RETURN mode, resourceType, resourceId, transactionId`)
	want := [][]any{{"EXCLUSIVE", "NODE", int64(17), "neo4j-transaction-writer"}}
	tests := []struct {
		name    string
		params  Params
		want    [][]any
		wantErr string
	}{
		{name: "missing context", wantErr: "db.listLocks requires a database lock context"},
		{name: "invalid context", params: Params{DatabaseListLocksParam: "not a callback"}, wantErr: "db.listLocks requires a database lock context"},
		{name: "callback error", params: Params{DatabaseListLocksParam: func() ([][]any, error) { return nil, errListLocksTest }}, wantErr: errListLocksTest.Error()},
		{name: "rows", params: Params{DatabaseListLocksParam: func() ([][]any, error) { return want, nil }}, want: want},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := ExecParams(graph.New(), query, test.params)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("result rows = %#v, err = %v; want %#v", result.Rows, err, test.want)
			}
		})
	}
}

func TestDatabaseListActiveLocksProcedureContext(t *testing.T) {
	query := mustParse(t, `CALL dbms.listActiveLocks('gql-query-writer') YIELD mode, resourceType, resourceId RETURN mode, resourceType, resourceId`)
	want := [][]any{{"EXCLUSIVE", "NODE", int64(17)}}
	tests := []struct {
		name    string
		params  Params
		want    [][]any
		wantErr string
	}{
		{name: "missing context", wantErr: "dbms.listActiveLocks requires a database lock context"},
		{name: "invalid context", params: Params{DatabaseListActiveLocksParam: "not a callback"}, wantErr: "dbms.listActiveLocks requires a database lock context"},
		{name: "callback error", params: Params{DatabaseListActiveLocksParam: func(string) ([][]any, error) { return nil, errListLocksTest }}, wantErr: errListLocksTest.Error()},
		{name: "rows", params: Params{DatabaseListActiveLocksParam: func(queryID string) ([][]any, error) {
			if queryID != "gql-query-writer" {
				t.Fatalf("query ID passed to callback = %q", queryID)
			}
			return want, nil
		}}, want: want},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, err := ExecParams(graph.New(), query, test.params)
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, test.wantErr)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(result.Rows, test.want) {
				t.Fatalf("result rows = %#v, err = %v; want %#v", result.Rows, err, test.want)
			}
		})
	}
	if _, err := ExecParams(graph.New(), mustParse(t, `CALL dbms.listActiveLocks(123) YIELD mode RETURN mode`), Params{
		DatabaseListActiveLocksParam: func(string) ([][]any, error) { return nil, nil },
	}); err == nil {
		t.Fatal("dbms.listActiveLocks accepted an INTEGER query ID")
	}
	procedure, ok := lookupProcedure("dbms.listActiveLocks")
	if !ok {
		t.Fatal("dbms.listActiveLocks is not registered")
	}
	if _, err := procedure.Fn(nil, []any{int64(123)}); err == nil || !strings.Contains(err.Error(), "queryId must be a string") {
		t.Fatalf("procedure accepted an invalid direct ABI query ID: %v", err)
	}
}

var errListLocksTest = listLocksTestError("test lock listing failure")

type listLocksTestError string

func (e listLocksTestError) Error() string { return string(e) }
