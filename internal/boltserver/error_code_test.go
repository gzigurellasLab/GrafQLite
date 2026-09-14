package boltserver

import (
	"errors"
	"testing"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestBoltErrorCode(t *testing.T) {
	cases := []struct {
		name string
		err  string
		want string
	}{
		{"arithmetic", "cypher: division by zero", "Neo.ClientError.Statement.ArithmeticError"},
		{"invalid temporal zone", "cypher: unknown timezone \"Not/AZone\"", "Neo.ClientError.Statement.SyntaxError"},
		{"invalid calendar date", "cypher: invalid date \"2020-02-30\"", "Neo.ClientError.Statement.SyntaxError"},
		{"temporal offset mismatch", "cypher: timezone and offset do not match", "Neo.ClientError.Statement.ArgumentError"},
		{"unsupported temporal constructor", "cypher: Not supported: epochSeconds", "Neo.ClientError.Statement.TypeError"},
		{"invalid spatial argument", "cypher: SRID 4326 does not support 3D points", "Neo.ClientError.Statement.ArgumentError"},
		{"aggregate list type mismatch", "cypher: sum/avg require numeric values, got list", "Neo.ClientError.Statement.SyntaxError"},
		{"syntax", "cypher: unexpected keyword RETURN", "Neo.ClientError.Statement.SyntaxError"},
		{"semantic", "cypher: variable n not defined", "Neo.ClientError.Statement.SemanticError"},
		{"constraint", "unique constraint `person_email` violated", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"existence-constraint", "constraint `person_name` violated: property `name` is required", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"type-constraint", "constraint `person_age` violated: property `age` must be INTEGER", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"constraint-already-exists", "constraint `person_email` already exists", "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"},
		{"constraint-not-found", "constraint `person_email` does not exist", "Neo.DatabaseError.Schema.ConstraintDropFailed"},
		{"index-already-exists", "index `person_name` already exists", "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"},
		{"index-not-found", "index `person_name` does not exist", "Neo.DatabaseError.Schema.IndexDropFailed"},
		{"read-only database", "database is read-only", "Neo.ClientError.General.ForbiddenOnReadOnlyDatabase"},
		{"editor token privilege", "editor role cannot create label \"New\"; publisher role required", "Neo.ClientError.Security.Forbidden"},
		{"fallback", "cypher: unsupported feature", "Neo.ClientError.Statement.ExecutionFailed"},
		{"invalid JMX object name", "dbms.queryJmx: invalid JMX name pattern \"*\"", "Neo.ClientError.Procedure.ProcedureCallFailed"},
		{"unsupported administration command", "unsupported administration command: SHOW ROLES", "Neo.ClientError.Statement.UnsupportedAdministrationCommand"},
		{"unsupported schema syntax", "unsupported index syntax; only single-property node or relationship range indexes are supported", "Neo.ClientError.Statement.SyntaxError"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := boltErrorCode(errors.New(tc.err)); got != tc.want {
				t.Fatalf("boltErrorCode(%q) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestBoltSchemaErrorCodesOverWire(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	run := func(query string) error {
		sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
		defer sess.Close()
		result, err := sess.Run(query, nil)
		if err == nil {
			_, err = result.Consume()
		}
		return err
	}
	if err := run("CREATE CONSTRAINT wire_email FOR (n:WireProbe) REQUIRE n.email IS UNIQUE"); err != nil {
		t.Fatalf("create constraint: %v", err)
	}
	if err := run("CREATE CONSTRAINT wire_email FOR (n:WireProbe) REQUIRE n.email IS UNIQUE"); !hasNeo4jCode(err, "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists") {
		t.Fatalf("duplicate constraint error = %v", err)
	}
	if err := run("DROP CONSTRAINT missing_wire_constraint"); !hasNeo4jCode(err, "Neo.DatabaseError.Schema.ConstraintDropFailed") {
		t.Fatalf("missing constraint error = %v", err)
	}
	if err := run("CREATE INDEX wire_name FOR (n:WireProbe) ON (n.name)"); err != nil {
		t.Fatalf("create index: %v", err)
	}
	if err := run("CREATE INDEX wire_name FOR (n:WireProbe) ON (n.name)"); !hasNeo4jCode(err, "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists") {
		t.Fatalf("duplicate index error = %v", err)
	}
	if err := run("DROP INDEX missing_wire_index"); !hasNeo4jCode(err, "Neo.DatabaseError.Schema.IndexDropFailed") {
		t.Fatalf("missing index error = %v", err)
	}
	if err := run("CREATE INDEX wire_multi FOR ()-[r:KNOWS|LIKES]-() ON (r.email)"); !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
		t.Fatalf("unsupported multi-type range index error = %v", err)
	}
}

func hasNeo4jCode(err error, want string) bool {
	neoErr, ok := err.(*neo4j.Neo4jError)
	return ok && neoErr.Code == want
}
