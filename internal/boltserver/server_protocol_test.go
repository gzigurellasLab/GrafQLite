package boltserver

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestBoltFailureGQLMetadataClassifiesConstraintViolations(t *testing.T) {
	tests := []struct {
		name, code, message, status, description string
	}{
		{"relationship key missing", "Neo.ClientError.Schema.ConstraintValidationFailed", "relationship key constraint `owns_key` violated: properties are required on :OWNS", "22N77", "property presence verification failed."},
		{"property existence missing", "Neo.ClientError.Schema.ConstraintValidationFailed", "constraint `required_name` violated: property `name` is required", "22N77", "property presence verification failed."},
		{"relationship property type", "Neo.ClientError.Schema.ConstraintValidationFailed", "constraint `weight_type` violated: property `weight` must be INTEGER", "22N78", "property type verification failed."},
		{"relationship key duplicate", "Neo.ClientError.Schema.ConstraintValidationFailed", "relationship key constraint `owns_key` violated for type :OWNS", "22N79", "property uniqueness constraint violated."},
		{"node unique duplicate", "Neo.ClientError.Schema.ConstraintValidationFailed", "unique constraint `email_key` violated", "22N79", "property uniqueness constraint violated."},
		{"other validation failure", "Neo.ClientError.Schema.ConstraintValidationFailed", "graph type violation: value violates closed type", "50N42", "unexpected error."},
		{"security forbidden", "Neo.ClientError.Security.Forbidden", "access denied", "42NFF", "permission/access denied."},
		{"admin operation", "Neo.ClientError.Statement.ArgumentError", "Could not deallocate server(s) 'local'. Can't move databases with only one primary: [gql].", "51N41", "admin operation failed."},
		{"duration field overflow", "Neo.ClientError.Statement.ArgumentError", "cypher: invalid value for duration, will cause overflow", "22015", "interval field overflow"},
		{"unknown point index setting", "Neo.ClientError.Statement.ArgumentError", `unsupported point index configuration key "spatial.unknown.min"`, "22G03", "invalid value type"},
		{"invalid point index bounds", "Neo.ClientError.Statement.ArgumentError", `point index configuration "spatial.cartesian.min" requires 2 coordinates`, "22000", "invalid data"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			metadata := boltFailureGQLMetadata(test.code, test.message)
			if metadata["gql_status"] != test.status || !strings.Contains(metadata["description"].(string), test.description) {
				t.Fatalf("constraint GQL failure metadata = %#v, want status %s and description containing %q", metadata, test.status, test.description)
			}
			diagnostic, ok := metadata["diagnostic_record"].(map[string]any)
			if !ok || diagnostic["_classification"] != "CLIENT_ERROR" {
				t.Fatalf("constraint GQL failure diagnostic record = %#v", metadata["diagnostic_record"])
			}
		})
	}
}

func TestBoltVectorIndexOptionErrorMetadata(t *testing.T) {
	tests := []struct {
		name, code, message, status, description string
	}{
		{
			name:        "quantization disabled conflicts with expansion factor",
			code:        "Neo.ClientError.Statement.ArgumentError",
			message:     `vector.default_search_expansion_factor conflicts with vector.quantization.enabled because vector.quantization.type is "none"`,
			status:      "22N05",
			description: "Invalid input 'Optional[true]' for vector.quantization.enabled.",
		},
		{
			name:        "quantization enabled conflicts with expansion factor",
			code:        "Neo.ClientError.Statement.ArgumentError",
			message:     `vector.default_search_expansion_factor conflicts with vector.quantization.enabled`,
			status:      "22N05",
			description: "Invalid input 'Optional[false]' for vector.quantization.enabled.",
		},
		{
			name:        "numeric value outside vector option range",
			code:        "Neo.ClientError.General.InvalidArguments",
			message:     `vector.dimensions must be between 1 and 4096; numeric value 4097 is outside the required range`,
			status:      "22003",
			description: "The numeric value 4097 is outside the required range.",
		},
		{
			name:        "malformed numeric range message",
			code:        "Neo.ClientError.General.InvalidArguments",
			message:     `vector.dimensions must be between 1 and 4096; numeric value`,
			status:      "22003",
			description: "The numeric value ? is outside the required range.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			metadata := boltFailureGQLMetadata(test.code, test.message)
			if metadata["gql_status"] != test.status || !strings.Contains(metadata["description"].(string), test.description) {
				t.Fatalf("vector-index option metadata = %#v, want GQLSTATUS %s and description containing %q", metadata, test.status, test.description)
			}
		})
	}
}

func TestConstraintPropertyTypeGQLDescription(t *testing.T) {
	tests := []struct{ message, want string }{
		{
			"Node(13) with label `Person` required the property `name` to be of type `STRING`, but was of type `INTEGER`.",
			"error: data exception - property type verification failed. NODE (13) with label 'Person' must have the property `name` with value type STRING.",
		},
		{
			"Relationship(7) with type `KNOWS` required the property `since` to be of type `INTEGER`, but was of type `STRING`.",
			"error: data exception - property type verification failed. RELATIONSHIP (7) with type 'KNOWS' must have the property `since` with value type INTEGER.",
		},
		{
			"constraint `weight_type` violated: property `weight` must be INTEGER",
			"error: data exception - property type verification failed. constraint `weight_type` violated: property `weight` must be INTEGER",
		},
	}
	for _, test := range tests {
		if got := constraintPropertyTypeGQLDescription(test.message); got != test.want {
			t.Errorf("constraintPropertyTypeGQLDescription(%q) = %q, want %q", test.message, got, test.want)
		}
	}
}

func TestBoltSyntaxErrorUsesNeo4jGQLStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", "invalid syntax")
	if metadata["gql_status"] != "42001" || metadata["description"] != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("syntax failure metadata = %#v", metadata)
	}
	diagnostic, ok := metadata["diagnostic_record"].(map[string]any)
	if !ok || diagnostic["_classification"] != "CLIENT_ERROR" {
		t.Fatalf("syntax failure diagnostic record = %#v", metadata["diagnostic_record"])
	}

	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	got := runForError(t, driver, "gql", "RETURN )")
	if got.Code != "Neo.ClientError.Statement.SyntaxError" || got.GqlStatus != "42001" ||
		got.GqlStatusDescription != "error: syntax error or access rule violation - invalid syntax" {
		t.Fatalf("Bolt syntax error = (code=%q, status=%q, description=%q)", got.Code, got.GqlStatus, got.GqlStatusDescription)
	}
	if got.GqlDiagnosticRecord["_classification"] != "CLIENT_ERROR" {
		t.Fatalf("Bolt syntax error diagnostic record = %#v", got.GqlDiagnosticRecord)
	}
}

func TestBoltEntityParameterTypeMismatchUsesDataExceptionStatus(t *testing.T) {
	message := `Type mismatch for parameter 'entity': expected Node or Relationship but was String`
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", message)
	if metadata["gql_status"] != "22G03" || metadata["description"] != "error: data exception - invalid value type" {
		t.Fatalf("entity parameter mismatch metadata = %#v", metadata)
	}
}

func TestBoltConcatParameterTypeMismatchUsesDataExceptionStatus(t *testing.T) {
	message := `Type mismatch for parameter 'value': expected String or List<T> but was Integer`
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", message)
	if metadata["gql_status"] != "22G03" || metadata["description"] != "error: data exception - invalid value type" {
		t.Fatalf("concatenation parameter mismatch metadata = %#v", metadata)
	}
}

func TestBoltToStringTypedListMismatchUsesDataExceptionStatus(t *testing.T) {
	message := `cypher: Type mismatch: expected Boolean, Float, Integer, Point, String, UUID, Duration, Date, Time, LocalTime, LocalDateTime, DateTime, Vector, List<Any>, Map, Node, Relationship or Path but was List<Integer>`
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", message)
	if metadata["gql_status"] != "22G03" || metadata["description"] != "error: data exception - invalid value type" {
		t.Fatalf("toString list type mismatch metadata = %#v", metadata)
	}
}

func TestBoltTemporalPatternFailureUsesDataExceptionStatus(t *testing.T) {
	for _, message := range []string{
		`cypher: cannot parse date "2020-W01" with pattern "YYYY-'W'ww": ISO week date patterns must include a day-of-week`,
		`cypher: cannot parse localtime "86400000000000" with pattern "N": temporal N field is outside the range of one day`,
		`cypher: cannot parse localdatetime "2024-01-02 12:34:56 0" with pattern "yyyy-MM-dd HH:mm:ss N": temporal A/N field does not match the other time fields`,
	} {
		metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.SyntaxError", message)
		if metadata["gql_status"] != "22007" || metadata["description"] != "error: data exception - invalid date, time, or datetime format" {
			t.Errorf("temporal-pattern failure metadata for %q = %#v", message, metadata)
		}
		diagnostic, ok := metadata["diagnostic_record"].(map[string]any)
		if !ok || diagnostic["_classification"] != "CLIENT_ERROR" {
			t.Errorf("temporal-pattern diagnostic record for %q = %#v", message, metadata["diagnostic_record"])
		}
	}
}

func TestBoltArithmeticFailureUsesDataExceptionStatus(t *testing.T) {
	metadata := boltFailureGQLMetadata("Neo.ClientError.Statement.ArithmeticError", "/ by zero")
	if metadata["gql_status"] != "22012" || metadata["description"] != "error: data exception - division by zero" {
		t.Fatalf("arithmetic failure metadata = %#v", metadata)
	}
	if got := boltFailureMessage("Neo.ClientError.Statement.ArithmeticError", "cypher: division by zero"); got != "/ by zero" {
		t.Fatalf("Bolt arithmetic message = %q, want Neo4j's / by zero", got)
	}
	wrapped := "Transactions committed: 1: cypher: division by zero"
	if got := boltFailureMessage("Neo.ClientError.Statement.ArithmeticError", wrapped); got != wrapped {
		t.Fatalf("transactional error context was rewritten: %q", got)
	}
	if got := boltFailureMessage("Neo.ClientError.Statement.ArgumentError", "cypher: division by zero"); got != "cypher: division by zero" {
		t.Fatalf("non-arithmetic message was rewritten: %q", got)
	}

	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	got := runForError(t, driver, "gql", "RETURN 1 / 0")
	if got.Code != "Neo.ClientError.Statement.ArithmeticError" || got.GqlStatus != "22012" ||
		got.GqlStatusDescription != "error: data exception - division by zero" || !strings.HasSuffix(got.Error(), "(/ by zero)") {
		t.Fatalf("Bolt arithmetic error = (code=%q, status=%q, description=%q)", got.Code, got.GqlStatus, got.GqlStatusDescription)
	}
}

func TestBoltFailureGQLMetadataClassifiesConstraintCreationFailures(t *testing.T) {
	tests := []struct {
		name, message, wantDescription string
	}{
		{
			name:            "named uniqueness constraint",
			message:         "constraint validation during schema creation: Unable to create 'person_email_unique'. existing duplicate values",
			wantDescription: "error: general processing exception - constraint creation failed. Unable to create 'person_email_unique'.",
		},
		{
			name:            "escaped quote in constraint name",
			message:         "constraint validation during schema creation: Unable to create 'person''s_email_unique'. existing duplicate values",
			wantDescription: "error: general processing exception - constraint creation failed. Unable to create 'person's_email_unique'.",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			metadata := boltFailureGQLMetadata("Neo.DatabaseError.Schema.ConstraintCreationFailed", test.message)
			if metadata["gql_status"] != "50N11" || metadata["description"] != test.wantDescription {
				t.Fatalf("constraint creation metadata = %#v, want status 50N11 and description %q", metadata, test.wantDescription)
			}
			diagnostic, ok := metadata["diagnostic_record"].(map[string]any)
			if !ok || diagnostic["_classification"] != "DATABASE_ERROR" {
				t.Fatalf("constraint creation diagnostic record = %#v", metadata["diagnostic_record"])
			}
		})
	}
}

func TestConstraintCreationFailureNameParsing(t *testing.T) {
	tests := []struct {
		name, message, want string
		wantOK              bool
	}{
		{"missing marker", "unrelated validation error", "", false},
		{"missing terminator", "constraint validation during schema creation: Unable to create 'key'", "", false},
		{"empty name", "constraint validation during schema creation: Unable to create ''. failure", "", false},
		{"escaped quote", "constraint validation during schema creation: Unable to create 'person''s_key'. failure", "person's_key", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := constraintCreationFailureName(test.message)
			if got != test.want || ok != test.wantOK {
				t.Fatalf("constraintCreationFailureName(%q) = (%q, %v), want (%q, %v)", test.message, got, ok, test.want, test.wantOK)
			}
		})
	}
}

// The choices are those of Neo4j 5.26.31.
func TestNegotiate(t *testing.T) {
	none := boltVersion{}
	for _, test := range []struct {
		offers []byte
		want   boltVersion
	}{
		{[]byte{0, 0, 4, 4}, boltVersion{4, 4}},
		{[]byte{0, 0, 2, 4}, boltVersion{4, 2}},
		{[]byte{0, 0, 0, 4}, boltVersion{4, 0}},
		{[]byte{0, 0, 0, 3}, none},
		{[]byte{0, 0, 9, 9}, none},
		{[]byte{0, 0, 0, 0}, none},
		{[]byte{0, 0, 8, 5}, boltVersion{5, 8}},
		{[]byte{0, 8, 8, 5}, boltVersion{5, 8}},
		{[]byte{0, 0, 5, 5}, none},
		{[]byte{0, 1, 5, 5}, boltVersion{5, 4}},
		{[]byte{0, 0, 9, 5}, none},
		{[]byte{0, 3, 9, 5}, boltVersion{5, 8}},
		{[]byte{0, 0, 0, 3, 0, 0, 0, 5}, boltVersion{5, 0}},
		{[]byte{0, 0, 4, 4, 0, 0, 3, 5}, boltVersion{4, 4}},
		{[]byte{0, 0, 1, 255, 0, 8, 8, 5}, manifestVersion},
	} {
		if got, ok := negotiate(test.offers); got != test.want || ok != (test.want != none) {
			t.Errorf("negotiate(%v) = %v, %v; want %v", test.offers, got, ok, test.want)
		}
	}
}

func TestHandshakeWithManifest(t *testing.T) {
	for _, test := range []struct {
		choice []byte
		want   boltVersion
		ok     bool
	}{
		{[]byte{0, 0, 8, 5, 0}, boltVersion{5, 8}, true},
		{[]byte{0, 0, 4, 4, 0}, boltVersion{4, 4}, true},
		{[]byte{0, 0, 5, 5, 0}, boltVersion{5, 5}, false},
		{[]byte{0, 0, 8, 5, 1}, boltVersion{5, 8}, false},
	} {
		request := append(append(handshakeMagic[:], 0, 0, 1, 255, 0, 8, 8, 5, 0, 0, 0, 0, 0, 0, 0, 0), test.choice...)
		var answer bytes.Buffer
		got, ok := handshake(bytes.NewReader(request), bufio.NewWriter(&answer))
		if got != test.want || ok != test.ok {
			t.Errorf("choice %v: %v, %v; want %v, %v", test.choice, got, ok, test.want, test.ok)
		}
		want := []byte{0, 0, 1, 255, 3, 0, 4, 4, 4, 0, 4, 4, 5, 0, 2, 8, 5, 0}
		if !bytes.Equal(answer.Bytes(), want) {
			t.Errorf("answer %v; want %v", answer.Bytes(), want)
		}
	}
	var answer bytes.Buffer
	request := append(handshakeMagic[:], 0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	if _, ok := handshake(bytes.NewReader(request), bufio.NewWriter(&answer)); ok || !bytes.Equal(answer.Bytes(), make([]byte, 4)) {
		t.Errorf("Bolt 3: %v, answer %v; want no version", ok, answer.Bytes())
	}
}

func TestRouteOfBolt43(t *testing.T) {
	server := newProtocolServer(t)
	for minor, database := range map[byte]any{3: "gql", 4: map[string]any{"db": "gql"}} {
		client := connectBoltVersion(t, server, boltVersion{4, minor})
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1", "scheme": "none"})
		answer := client.expect(msgSuccess, msgRoute, map[string]any{}, []any{}, database)
		if _, named := answer.meta["rt"].(map[string]any)["db"]; named != (minor == 4) {
			t.Errorf("Bolt 4.%d: %v", minor, answer.meta)
		}
	}
}

// Version 4.3 of the Python driver fails if the counters contain this key.
func TestCountersOfBolt4(t *testing.T) {
	server := newProtocolServer(t)
	for _, version := range []boltVersion{{4, 4}, {5, 0}} {
		client := connectBoltVersion(t, server, version)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1", "scheme": "none"})
		client.run(msgSuccess, "CREATE ()")
		answer := client.expect(msgSuccess, msgPullAll, map[string]any{"n": int64(-1)})
		if _, found := answer.meta["stats"].(map[string]any)["contains-updates"]; found != (version.major == 5) {
			t.Errorf("Bolt %v: %v", version, answer.meta)
		}
	}
}

func TestServerNamesTheHomeDatabase(t *testing.T) {
	server := newProtocolServer(t)
	client := connectBolt(t, server, 8)
	client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
	client.expect(msgSuccess, msgLogon, map[string]any{"scheme": "none"})
	all, named := map[string]any{"n": int64(-1)}, map[string]any{"db": "gql"}
	if answer := client.run(msgSuccess, "RETURN 1"); answer.meta["db"] != "gql" {
		t.Errorf("RUN without a database: %v", answer.meta)
	}
	client.expect(msgSuccess, msgPullAll, all)
	if answer := client.expect(msgSuccess, msgRun, "RETURN 1", map[string]any{}, named); answer.meta["db"] != nil {
		t.Errorf("RUN with a database: %v", answer.meta)
	}
	client.expect(msgSuccess, msgPullAll, all)
	if answer := client.expect(msgSuccess, msgBegin, map[string]any{}); answer.meta["db"] != "gql" {
		t.Errorf("BEGIN without a database: %v", answer.meta)
	}
	if answer := client.run(msgSuccess, "RETURN 1"); answer.meta["db"] != nil {
		t.Errorf("RUN in a transaction: %v", answer.meta)
	}
}
