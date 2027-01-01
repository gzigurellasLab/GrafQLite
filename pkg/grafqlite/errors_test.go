package grafqlite_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/pkg/grafqlite"
)

func open(t *testing.T) *grafqlite.DB {
	t.Helper()
	database, err := grafqlite.Open(filepath.Join(t.TempDir(), "test.gqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

func TestErrorsHaveCodeStatusAndPlace(t *testing.T) {
	database := open(t)
	for _, query := range []string{"CREATE CONSTRAINT FOR (n:P) REQUIRE n.k IS UNIQUE", "CREATE (:P {k: 1})"} {
		if _, err := database.Query(query); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		query, code, status string
		line, column        int
	}{
		{"RETURN 1,\n  n", "Neo.ClientError.Statement.SyntaxError", "42001", 2, 3},
		{"RETURN 1/0", "Neo.ClientError.Statement.ArithmeticError", "22012", 0, 0},
		{"RETURN $p", "Neo.ClientError.Statement.ParameterMissing", "42001", 0, 0},
		{"CREATE (:P {k: 1})", "Neo.ClientError.Schema.ConstraintValidationFailed", "22N79", 0, 0},
		{"CALL nothing()", "Neo.ClientError.Procedure.ProcedureNotFound", "42001", 0, 0},
	} {
		_, err := database.Query(test.query)
		var got *grafqlite.Error
		if !errors.As(err, &got) {
			t.Errorf("%s: %T %v", test.query, err, err)
			continue
		}
		if got.Code != test.code || got.GQLStatus != test.status || got.Line != test.line || got.Column != test.column {
			t.Errorf("%s: %+v", test.query, *got)
		}
		if got.Message == "" || got.Error() == "" || got.Retryable() {
			t.Errorf("%s: %q, retryable %v", test.query, got.Message, got.Retryable())
		}
	}
	_, err := database.Query("RETURN $p")
	var got *grafqlite.Error
	if !errors.As(err, &got) || len(got.Causes) != 1 || got.Causes[0].Code != "42N81" || !strings.Contains(got.Causes[0].Description, "Expected $`p`") {
		t.Errorf("causes: %+v", got)
	}
}
