package boltserver

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestBoltErrorCode(t *testing.T) {
	cases := []struct {
		name string
		err  string
		want string
	}{
		{"arithmetic", "cypher: division by zero", "Neo.ClientError.Statement.ArithmeticError"},
		{"duration overflow", "cypher: invalid value for duration, will cause overflow", "Neo.ClientError.Statement.ArgumentError"},
		{"unknown point index setting", `unsupported point index configuration key "spatial.unknown.min"`, "Neo.ClientError.Statement.ArgumentError"},
		{"invalid point index bound", `point index configuration "spatial.cartesian.min" requires 2 coordinates`, "Neo.ClientError.Statement.ArgumentError"},
		{"invalid point index provider syntax", "invalid point index provider option", "Neo.ClientError.Statement.SyntaxError"},
		{"unsupported point index provider", `unsupported point index provider "range-1.0"`, "Neo.ClientError.Statement.ArgumentError"},
		{"removed Cypher 25 point provider option", "indexProvider is not supported in Cypher 25 POINT index OPTIONS; specify indexConfig only", "Neo.ClientError.Statement.SyntaxError"},
		{"auth rule CREATE OR REPLACE conflicts with IF NOT EXISTS", "CREATE OR REPLACE AUTH RULE cannot be combined with IF NOT EXISTS", "Neo.ClientError.Statement.SyntaxError"},
		{"cannot deallocate with a single primary", `Could not deallocate server(s) 'local'. Can't move databases with only one primary: [gql].`, "Neo.ClientError.Statement.ArgumentError"},
		{"query terminated", "query terminated by client", "Neo.ClientError.Transaction.Terminated"},
		{"lock acquisition timeout", "The transaction has not acquired all locks within the configured timeout of 100ms.", "Neo.TransientError.Transaction.LockAcquisitionTimeout"},
		{"invalid temporal zone", "cypher: unknown timezone \"Not/AZone\"", "Neo.ClientError.Statement.SyntaxError"},
		{"grouped projection inaccessible variable", `cypher: inaccessible variable "prior" after GROUP BY projection`, "Neo.ClientError.Statement.SyntaxError"},
		{"label predicate operand type mismatch", "cypher: Type mismatch: expected Node or Relationship but was Integer", "Neo.ClientError.Statement.SyntaxError"},
		{"map addition type mismatch", "cypher: Type mismatch: expected List<T> but was Map", "Neo.ClientError.Statement.SyntaxError"},
		{"invalid addition type mismatch", "cypher: Type mismatch: expected String or List<T> but was Integer", "Neo.ClientError.Statement.SyntaxError"},
		{"GQL concatenation type mismatch", "cypher: type mismatch for operator ||: expected compatible strings or lists but got LIST<INTEGER> and INTEGER", "Neo.ClientError.Statement.SyntaxError"},
		{"GQL concatenation parameter type mismatch", "cypher: type mismatch for parameter \"value\": expected String or List<T> but was Integer", "Neo.ClientError.Statement.SyntaxError"},
		{"invalid type predicate", "cypher: invalid type predicate: unknown or unsupported type \"TIMESTAMP\"", "Neo.ClientError.Statement.SyntaxError"},
		{"invalid calendar date", "cypher: invalid date \"2020-02-30\"", "Neo.ClientError.Statement.SyntaxError"},
		{"temporal pattern input mismatch", "cypher: cannot parse datetime \"1986-11-18 12:34:56 UTC-08:00\" with pattern \"yyyy-MM-dd HH:mm:ss O\"", "Neo.ClientError.Statement.SyntaxError"},
		{"localtime temporal pattern input mismatch", "cypher: cannot parse localtime \"86400000000000\" with pattern \"N\": temporal N field is outside the range of one day", "Neo.ClientError.Statement.SyntaxError"},
		{"localdatetime temporal pattern input mismatch", "cypher: cannot parse localdatetime \"2024-01-02 12:34:56 0\" with pattern \"yyyy-MM-dd HH:mm:ss N\": temporal A/N field does not match the other time fields", "Neo.ClientError.Statement.SyntaxError"},
		{"week-based temporal date mismatch", "cypher: cannot parse date \"2020-W01\" with pattern \"YYYY-'W'ww\": ISO week date patterns must include a day-of-week", "Neo.ClientError.Statement.SyntaxError"},
		{"modified-Julian-day range", "cypher: modified-Julian-day value 9223372036854775807 is outside the supported date range", "Neo.ClientError.Statement.SyntaxError"},
		{"malformed modified-Julian-day", "cypher: invalid modified-Julian-day value \"not-a-day\"", "Neo.ClientError.Statement.SyntaxError"},
		{"temporal pattern weekday mismatch", "cypher: cannot parse date \"Monday, 2024-01-02\" with pattern \"EEEE, yyyy-MM-dd\": day-of-week does not match the parsed date", "Neo.ClientError.Statement.SyntaxError"},
		{"temporal time padding mismatch", "cypher: cannot parse time \"12:04\" with pattern \"pH:mm\": temporal field exceeds pad width", "Neo.ClientError.Statement.SyntaxError"},
		{"unsupported temporal pattern field", "cypher: unsupported date() pattern field \"cc\"", "Neo.ClientError.Statement.SyntaxError"},
		{"unquoted reserved temporal pattern character", "cypher: unsupported date() pattern field \"#\"", "Neo.ClientError.Statement.SyntaxError"},
		{"unsupported format weekday width", "cypher: unsupported format() day-of-week field \"EEEEEE\"", "Neo.ClientError.Statement.ArgumentError"},
		{"unsupported format localized weekday width", "cypher: unsupported format() localized day-of-week field \"cc\"", "Neo.ClientError.Statement.ArgumentError"},
		{"unsupported format flexible-period width", "cypher: format() period-of-day field supports one, four, or five letters", "Neo.ClientError.Statement.ArgumentError"},
		{"unsupported format field", `cypher: format() pattern contains unsupported field "b"`, "Neo.ClientError.Statement.ArgumentError"},
		{"unsupported format narrow timezone-name width", `cypher: format() pattern field "zzzzz" has invalid width 5`, "Neo.ClientError.Statement.ArgumentError"},
		{"format field exceeds pad width", "cypher: format() field \"EEEE\" exceeds pad width 2", "Neo.ClientError.Statement.ArgumentError"},
		{"unquoted reserved format character", "cypher: format() pattern contains unquoted reserved character '#'", "Neo.ClientError.Statement.ArgumentError"},
		{"duration pattern mismatch", "cypher: duration pattern \"h\" does not match input \"one hour\"", "Neo.ClientError.Statement.SyntaxError"},
		{"temporal offset mismatch", "cypher: timezone and offset do not match", "Neo.ClientError.Statement.ArgumentError"},
		{"mutually exclusive temporal arguments", "temporal fields are mutually exclusive", "Neo.ClientError.Statement.ArgumentError"},
		{"temporal missing field", "No such field: seconds", "Neo.ClientError.Statement.ArgumentError"},
		{"unsupported temporal constructor", "cypher: Not supported: epochSeconds", "Neo.ClientError.Statement.TypeError"},
		{"dynamic token type", "dynamic label must evaluate to a string or list", "Neo.ClientError.Statement.TypeError"},
		{"integer overflow", "cypher: integer overflow", "Neo.ClientError.Statement.ArithmeticError"},
		{"duration unknown field", "cypher: Unknown field: foo", "Neo.DatabaseError.Statement.ExecutionFailed"},
		{"unsupported property value type", "unsupported property value type: channel", "Neo.ClientError.Statement.TypeError"},
		{"heterogeneous property array", "list element 1: property arrays must contain values of the same type", "Neo.ClientError.Statement.TypeError"},
		{"toInteger oversized string", "cypher: toInteger() InvalidArgumentValue: integer, 9223372036854775808, is too large", "Neo.ClientError.Statement.TypeError"},
		{"unsupported graph type property type", "unsupported graph type property type \"FROBNICATE\"", "Neo.ClientError.Statement.SyntaxError"},
		{"unsupported graph type constraint type", "unsupported graph type constraint type \"FROBNICATE\"", "Neo.ClientError.Statement.SyntaxError"},
		{"nullable graph type list constraint", "Failed to create graph type constraint: Invalid property type `LIST<UUID>`. Lists cannot have nullable inner types.", "Neo.ClientError.Statement.SyntaxError"},
		{"malformed graph type node declaration", "invalid graph type declaration \"(:Person => :Resident&&:Employee)\"", "Neo.ClientError.Statement.SyntaxError"},
		{"malformed graph type relationship declaration", "invalid graph type relationship declaration \"()-[:KNOWS => :OTHER]->()\"", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type node declaration without implied type", "node element type requires an implied label or property declaration", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type relationship declaration without implied type", "relationship element type requires a typed endpoint or property declaration", "Neo.ClientError.Statement.SyntaxError"},
		{"legacy variable-length relationship in quantified path", "cypher: variable-length relationships cannot be part of a quantified path pattern", "Neo.ClientError.Statement.SyntaxError"},
		{"multiple patterns with selective path selector", "cypher: multiple path patterns cannot be used in the same clause with a selective path selector", "Neo.ClientError.Statement.SyntaxError"},
		{"unbounded REPEATABLE ELEMENTS quantifier", "cypher: REPEATABLE ELEMENTS requires every quantified pattern to have an upper bound", "Neo.ClientError.Statement.SyntaxError"},
		{"Cypher 25-only syntax under Cypher 5", "cypher: this syntax requires Cypher 25", "Neo.ClientError.Statement.SyntaxError"},
		{"parameterized vector SEARCH index", "cypher: vector SEARCH index name cannot be a parameter", "Neo.ClientError.Statement.SyntaxError"},
		{"path mode with legacy variable-length relationship", "cypher: explicit path modes cannot be used with variable-length relationships", "Neo.ClientError.Statement.SyntaxError"},
		{"incompatible vector SEARCH filters", "cypher: invalid SEARCH vector WHERE predicate combination", "Neo.ClientError.Statement.SyntaxError"},
		{"invalid spatial argument", "cypher: SRID 4326 does not support 3D points", "Neo.ClientError.Statement.ArgumentError"},
		{"point without coordinates", "cypher: a point must contain either 'x' and 'y' or 'latitude' and 'longitude'", "Neo.ClientError.Statement.ArgumentError"},
		{"point field type", "cypher: cannot assign string to point field x", "Neo.ClientError.Statement.ArgumentError"},
		{"point latitude", "cypher: cannot create point: latitude 91 is outside [-90, 90]", "Neo.ClientError.Statement.ArgumentError"},
		{"unknown reference system", "cypher: unknown coordinate reference system: nope", "Neo.ClientError.Statement.ArgumentError"},
		{"aggregate list type mismatch", "cypher: sum/avg require numeric values, got list", "Neo.ClientError.Statement.SyntaxError"},
		{"syntax", "cypher: unexpected keyword RETURN", "Neo.ClientError.Statement.SyntaxError"},
		{"undefined variable", "cypher: variable n not defined", "Neo.ClientError.Statement.SyntaxError"},
		{"transaction batch-size variable restriction", "cypher: transaction batch size expression cannot reference variables", "Neo.ClientError.Statement.SyntaxError"},
		{"transaction retry-duration variable restriction", "cypher: retry duration expression cannot reference variables", "Neo.ClientError.Statement.SyntaxError"},
		{"constraint", "unique constraint `person_email` violated", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"constraint creation validation", "constraint validation during schema creation: unique constraint `person_email` violated", "Neo.DatabaseError.Schema.ConstraintCreationFailed"},
		{"existence-constraint", "constraint `person_name` violated: property `name` is required", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"type-constraint", "constraint `person_age` violated: property `age` must be INTEGER", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"graph-type validation", "graph type violation: node :TypedUuid property `value` expects UUID", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"graph-type property value mismatch", "Node(13) with label `Person` required the property `name` to be of type `STRING`, but was of type `INTEGER`.", "Neo.ClientError.Schema.ConstraintValidationFailed"},
		{"constraint-already-exists", "constraint `person_email` already exists", "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"},
		{"constraint-not-found", "constraint `person_email` does not exist", "Neo.DatabaseError.Schema.ConstraintDropFailed"},
		{"index-already-exists", "index `person_name` already exists", "Neo.ClientError.Schema.EquivalentSchemaRuleAlreadyExists"},
		{"index-no-such-index", "no such index: person_name", "Neo.ClientError.Schema.IndexNotFound"},
		{"index-not-found", "index `person_name` does not exist", "Neo.DatabaseError.Schema.IndexDropFailed"},
		{"database not found", "database does not exist: analytics", "Neo.ClientError.Database.DatabaseNotFound"},
		{"database ACCESS denied", "ACCESS on database 'analytics' is not allowed for user 'alice' with roles [PUBLIC, analyst]", "Neo.ClientError.Security.Forbidden"},
		{"read-only database", "database is read-only", "Neo.ClientError.General.ForbiddenOnReadOnlyDatabase"},
		{"read without reader role", "read query requires reader role", "Neo.ClientError.Security.Forbidden"},
		{"editor token privilege", "editor role cannot create label \"New\"; publisher role required", "Neo.ClientError.Security.Forbidden"},
		{"password change required", "password change required", "Neo.ClientError.Security.Forbidden"},
		{"user suspended", "user is suspended", "Neo.ClientError.Security.Forbidden"},
		{"invalid current password", "invalid current password", "Neo.ClientError.Security.Unauthorized"},
		{"recreate database missing target", `dbms.recreateDatabase: database "missing" does not exist`, "Neo.ClientError.Procedure.ProcedureCallFailed"},
		{"recreate database missing target Neo4j message", "An unexpected error has occurred: Failed to recreate the specified database 'missing': No database exists with that name or alias.", "Neo.ClientError.Procedure.ProcedureCallFailed"},
		{"recreate database invalid clearData", "An unexpected error has occurred: Could not recreate database 'analytics'. OPTIONS specify 'existingData' expecting 'seedingServers' and/or 'seedURI' to be present.", "Neo.ClientError.Procedure.ProcedureCallFailed"},
		{"unchanged user password", "Old password and new password cannot be the same.", "Neo.ClientError.Statement.ArgumentError"},
		{"fallback", "cypher: unsupported feature", "Neo.ClientError.Statement.ExecutionFailed"},
		{"invalid JMX object name", "dbms.queryJmx: invalid JMX name pattern \"*\"", "Neo.ClientError.Procedure.ProcedureCallFailed"},
		{"unsupported administration command", "unsupported administration command: SHOW ROLES", "Neo.ClientError.Statement.UnsupportedAdministrationCommand"},
		{"LOAD CSV missing HTTP resource", "cypher: LOAD CSV: HTTP status 404 Not Found", "Neo.ClientError.Statement.ExternalResourceFailed"},
		{"LOAD CSV missing local resource", "cypher: LOAD CSV: open /missing.csv: no such file or directory", "Neo.ClientError.Statement.ExternalResourceFailed"},
		{"LOAD CSV malformed input", "cypher: LOAD CSV: parse error on line 2, column 1: extraneous quote", "Neo.DatabaseError.Statement.ExecutionFailed"},
		{"LOAD CSV invalid field terminator", "cypher: FIELDTERMINATOR must be a single character", "Neo.ClientError.Statement.SyntaxError"},
		{"unsupported schema syntax", "unsupported index syntax; only single-property node or relationship range indexes are supported", "Neo.ClientError.Statement.SyntaxError"},
		{"unknown function", "unknown function: missing()", "Neo.ClientError.Statement.SyntaxError"},
		{"semantic cannot use", "cannot use aggregate in this context", "Neo.ClientError.Statement.SemanticError"},
		{"graph type ALTER cannot add key constraint", "graph type ALTER cannot define key or uniqueness constraints for node element :City", "Neo.ClientError.Statement.SyntaxError"},
		{"independent node constraint conflicts with graph type element", "Independent constraints cannot be defined on label `Account`", "Neo.ClientError.Statement.SyntaxError"},
		{"independent relationship constraint conflicts with graph type element", "Independent constraints cannot be defined on relationship type `LINKS`", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type ALTER constraint definition is a syntax error", "Constraint definitions are not supported in the ALTER CURRENT GRAPH TYPE ALTER operation.", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type ADD duplicate element", "graph type ADD cannot alter existing node element :Person", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type DROP rejects partial element definition", "partial or mismatched definition cannot be used to drop node graph type :Person", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type DROP rejects case-mismatched element", "node graph type :CASEPROBE does not exist", "Neo.ClientError.Statement.SyntaxError"},
		{"graph type DROP rejects referenced node element", "The node element type identified by the label `Person` is referenced in a relationship type and cannot be dropped.", "Neo.ClientError.Statement.SyntaxError"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := boltErrorCode(errors.New(tc.err)); got != tc.want {
				t.Fatalf("boltErrorCode(%q) = %q, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestAuthRuleCreateOptionConflictUsesSyntaxGQLStatus(t *testing.T) {
	message := "CREATE OR REPLACE AUTH RULE cannot be combined with IF NOT EXISTS"
	metadata := boltFailureGQLMetadata(boltErrorCode(errors.New(message)), message)
	if metadata["neo4j_code"] != "Neo.ClientError.Statement.SyntaxError" ||
		metadata["gql_status"] != "42001" ||
		metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("auth-rule CREATE option conflict metadata = %#v; want SyntaxError/42001", metadata)
	}
}

func TestBoltRecreateDatabaseFailureUsesNeo4jProcedureStatus(t *testing.T) {
	for _, message := range []string{
		`dbms.recreateDatabase: database "missing" does not exist`,
		`An unexpected error has occurred: Could not recreate database 'analytics'. OPTIONS specify 'existingData' expecting 'seedingServers' and/or 'seedURI' to be present.`,
		`An unexpected error has occurred: Failed to recreate the specified database 'missing': No database exists with that name or alias.`,
	} {
		metadata := boltFailureGQLMetadata("Neo.ClientError.Procedure.ProcedureCallFailed", message)
		if metadata["gql_status"] != "52N02" {
			t.Errorf("recreate failure metadata for %q = %#v, want GQL status 52N02", message, metadata)
		}
	}
}

func TestBoltFormatFlexiblePeriodWidthUsesSyntaxGQLStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", "cypher: format() period-of-day field supports one, four, or five letters")
	if metadata["gql_status"] != "42001" || metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("flexible-period width metadata = %#v", metadata)
	}
}

func TestBoltUnsupportedFormatFieldUsesSyntaxGQLStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", `cypher: format() pattern contains unsupported field "b"`)
	if metadata["gql_status"] != "42001" || metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("unsupported format field metadata = %#v", metadata)
	}
}

func TestBoltUnsupportedTimeConstructorFieldUsesTemporalGQLStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", `cypher: unsupported time() pattern field "b"`)
	if metadata["gql_status"] != "22007" || metadata["description"] != "error: data exception - invalid date, time, or datetime format" {
		t.Fatalf("unsupported time constructor field metadata = %#v", metadata)
	}
}

func TestBoltFormatWeekdayWidthsUseSyntaxGQLStatus(t *testing.T) {
	for _, message := range []string{
		`cypher: unsupported format() day-of-week field "EEEEEE"`,
		`cypher: unsupported format() localized day-of-week field "cccccc"`,
		`cypher: format() field "EEEE" exceeds pad width 2`,
	} {
		metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", message)
		if metadata["gql_status"] != "42001" || metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
			t.Errorf("weekday width %q metadata = %#v; want syntax GQLSTATUS", message, metadata)
		}
	}
}

func TestBoltFormatNarrowTimezoneNameWidthUsesSyntaxGQLStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", `cypher: format() pattern field "zzzzz" has invalid width 5`)
	if metadata["gql_status"] != "42001" || metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("narrow timezone-name width metadata = %#v", metadata)
	}
}

func TestBoltFormatReservedPatternCharacterUsesSyntaxGQLStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", "cypher: format() pattern contains unquoted reserved character '#'")
	if metadata["gql_status"] != "42001" || metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("unquoted reserved format character metadata = %#v", metadata)
	}
}

func TestBoltFailureGQLMetadataForSinglePrimaryDeallocation(t *testing.T) {
	message := "Could not deallocate server(s) 'local'. Can't move databases with only one primary: [gql]."
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", message)
	want := map[string]any{
		"neo4j_code": "Neo.ClientError.Statement.ArgumentError",
		"gql_status": "51N41",
		"description": "error: system configuration or operation exception - admin operation failed. " +
			"Server or database admin operation not possible. Reason: Can't move databases with only one primary: [gql].",
		"diagnostic_record": map[string]any{
			"_classification": "CLIENT_ERROR",
			"OPERATION":       "",
			"OPERATION_CODE":  "0",
			"CURRENT_SCHEMA":  "/",
		},
	}
	if !reflect.DeepEqual(metadata, want) {
		t.Fatalf("single-primary error metadata = %#v, want %#v", metadata, want)
	}
	generic := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", message)
	if generic["neo4j_code"] != "Neo.ClientError.Statement.SyntaxError" || generic["gql_status"] != "42001" {
		t.Fatalf("syntax error metadata = %#v", generic)
	}
	if got := boltFailureGQLMetadata("Neo.ClientError.Statement.ArgumentError", "invalid argument"); got["gql_status"] != "50N42" {
		t.Fatalf("unmapped argument error metadata = %#v", got)
	}
	forbidden := boltFailureGQLMetadata("Neo.ClientError.Security.Forbidden", "permission denied")
	if forbidden["gql_status"] != "42NFF" || forbidden["description"] != "error: syntax error or access rule violation - permission/access denied. Access denied, see the security logs for details." {
		t.Fatalf("forbidden error metadata = %#v", forbidden)
	}
}

// Neo4j 5.x raises an internal error for an unknown duration() component, but a
// client ArgumentError for the other temporal constructors.
func TestBoltTemporalUnknownFieldErrorCodesOverWire(t *testing.T) {
	uri, cleanup := startServer(t)
	defer cleanup()
	drv := newDriver(t, uri)
	defer drv.Close()
	for _, tc := range []struct{ expression, want string }{
		{"duration({days: 1, foo: 1})", "Neo.DatabaseError.Statement.ExecutionFailed"},
		{"date({year: 2024, month: 2, day: 29, foo: 1})", "Neo.ClientError.Statement.ArgumentError"},
		{"time({hour: 12, seconds: 14})", "Neo.ClientError.Statement.ArgumentError"},
		{"localtime({hour: 12, seconds: 14})", "Neo.ClientError.Statement.ArgumentError"},
		{"datetime({year: 2024, month: 2, day: 29, foo: 1})", "Neo.ClientError.Statement.ArgumentError"},
		{"localdatetime({year: 2024, month: 2, day: 29, foo: 1})", "Neo.ClientError.Statement.ArgumentError"},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			session := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
			defer session.Close()
			result, err := session.Run("RETURN "+tc.expression+" AS invalid", nil)
			if err == nil {
				_, err = result.Consume()
			}
			if !hasNeo4jCode(err, tc.want) {
				t.Fatalf("error = %v; want %s", err, tc.want)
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
	if err := run("CREATE CONSTRAINT FOR (n:WireUnnamed) REQUIRE n.email IS UNIQUE"); err != nil {
		t.Fatalf("create unnamed constraint over Bolt: %v", err)
	}
	if err := run("CREATE CONSTRAINT IF NOT EXISTS FOR (n:WireUnnamed) REQUIRE n.email IS UNIQUE"); err != nil {
		t.Fatalf("IF NOT EXISTS for unnamed constraint over Bolt: %v", err)
	}
	if err := run("CREATE (:WireUnnamed {email: 'same@example.com'})"); err != nil {
		t.Fatalf("first write under unnamed constraint: %v", err)
	}
	if err := run("CREATE (:WireUnnamed {email: 'same@example.com'})"); !hasNeo4jCode(err, "Neo.ClientError.Schema.ConstraintValidationFailed") {
		t.Fatalf("unnamed constraint enforcement over Bolt = %v", err)
	}
	if err := run("CREATE RANGE INDEX FOR (n:WireUnnamedIndex) ON (n.tenant, n.name)"); err != nil {
		t.Fatalf("create unnamed composite index over Bolt: %v", err)
	}
	showSession := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
	indexResult, err := showSession.Run("SHOW INDEXES", nil)
	if err != nil {
		t.Fatalf("SHOW INDEXES over Bolt: %v", err)
	}
	generatedIndexFound := false
	for indexResult.Next() {
		name, _ := indexResult.Record().Get("name")
		if indexName, ok := name.(string); ok && strings.HasPrefix(indexName, "index_") {
			generatedIndexFound = true
			break
		}
	}
	if err := indexResult.Err(); err != nil {
		t.Fatalf("iterate SHOW INDEXES over Bolt: %v", err)
	}
	if err := showSession.Close(); err != nil {
		t.Fatal(err)
	}
	if !generatedIndexFound {
		t.Fatal("SHOW INDEXES over Bolt did not expose the generated index name")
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
	if err := run("CREATE POINT INDEX wire_point_composite FOR (n:WireProbe) ON (n.location, n.backupLocation)"); !hasNeo4jCode(err, "Neo.ClientError.Statement.SyntaxError") {
		t.Fatalf("composite point index error = %v; want Neo.ClientError.Statement.SyntaxError", err)
	}
	if err := run("CREATE (:WireDuplicate {email: 'same'}), (:WireDuplicate {email: 'same'})"); err != nil {
		t.Fatalf("seed duplicate nodes for constraint creation = %v", err)
	}
	collectConstraints := func() [][]any {
		t.Helper()
		session := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeRead})
		defer session.Close()
		result, err := session.Run("SHOW CONSTRAINTS", nil)
		if err != nil {
			t.Fatal(err)
		}
		records, err := result.Collect()
		if err != nil {
			t.Fatal(err)
		}
		rows := make([][]any, len(records))
		for index, record := range records {
			rows[index] = record.Values
		}
		return rows
	}
	constraintsBefore := collectConstraints()
	if err := run("CREATE CONSTRAINT wire_duplicate_email FOR (n:WireDuplicate) REQUIRE n.email IS UNIQUE"); !hasNeo4jCode(err, "Neo.DatabaseError.Schema.ConstraintCreationFailed") {
		t.Fatalf("constraint creation on duplicate data = %v; want Neo.DatabaseError.Schema.ConstraintCreationFailed", err)
	}
	if constraintsAfter := collectConstraints(); !reflect.DeepEqual(constraintsBefore, constraintsAfter) {
		t.Fatalf("failed constraint creation changed catalog: before=%#v after=%#v", constraintsBefore, constraintsAfter)
	}
}

func hasNeo4jCode(err error, want string) bool {
	neoErr, ok := err.(*neo4j.Neo4jError)
	return ok && neoErr.Code == want
}

func TestSyntaxErrorAboutSomethingNotSupported(t *testing.T) {
	_, err := cypher.Parse("MATCH p = shortestPath((a)-->+(b)) RETURN p")
	if code := boltErrorCode(err); code != "Neo.ClientError.Statement.SyntaxError" {
		t.Errorf("%v has the code %s", err, code)
	}
}
