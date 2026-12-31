package boltserver

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestBoltFailureGQLMetadata(t *testing.T) {
	tests := []struct {
		name, code, message, status, description string
	}{
		{"other validation failure", "Neo.ClientError.Schema.ConstraintValidationFailed", "graph type violation: value violates closed type", "50N42", "unexpected error."},
		{"security forbidden", "Neo.ClientError.Security.Forbidden", "access denied", "42NFF", "permission/access denied."},
		{"admin operation", "Neo.ClientError.Statement.ArgumentError", "Could not deallocate server(s) 'local'. Can't move databases with only one primary: [neo4j].", "51N41", "admin operation failed."},
		{"duration field overflow", "Neo.ClientError.Statement.ArgumentError", "cypher: invalid value for duration, will cause overflow", "22015", "interval field overflow"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			metadata := boltFailureGQLMetadata(test.code, test.message)
			if metadata["gql_status"] != test.status || !strings.Contains(metadata["description"].(string), test.description) {
				t.Fatalf("GQL failure metadata = %#v, want status %s and description containing %q", metadata, test.status, test.description)
			}
			diagnostic, ok := metadata["diagnostic_record"].(map[string]any)
			if !ok || diagnostic["_classification"] != "CLIENT_ERROR" {
				t.Fatalf("GQL failure diagnostic record = %#v", metadata["diagnostic_record"])
			}
		})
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
	got := runForError(t, driver, "neo4j", "RETURN )")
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
	uri, cleanup := startServer(t)
	defer cleanup()
	driver := newDriver(t, uri)
	defer driver.Close()
	got := runForError(t, driver, "neo4j", "RETURN 1 / 0")
	if got.Code != "Neo.ClientError.Statement.ArithmeticError" || got.GqlStatus != "22012" ||
		got.GqlStatusDescription != "error: data exception - division by zero" || !strings.HasSuffix(got.Error(), "(/ by zero)") {
		t.Fatalf("Bolt arithmetic error = (code=%q, status=%q, description=%q)", got.Code, got.GqlStatus, got.GqlStatusDescription)
	}
}

// The choices are those of Neo4j 5.26.31, and those of 2026.11 for Bolt 6.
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
		{[]byte{0, 0, 0, 6}, boltVersion{6, 0}},
		{[]byte{0, 1, 1, 6}, boltVersion{6, 1}},
		{[]byte{0, 0, 2, 6}, none},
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
		{[]byte{0, 0, 1, 6, 0}, boltVersion{6, 1}, true},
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
		want := []byte{0, 0, 1, 255, 4, 0, 4, 4, 4, 0, 4, 4, 5, 0, 2, 8, 5, 0, 1, 1, 6, 0}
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
	for minor, database := range map[byte]any{3: "neo4j", 4: map[string]any{"db": "neo4j"}} {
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
	all, named := map[string]any{"n": int64(-1)}, map[string]any{"db": "neo4j"}
	if answer := client.run(msgSuccess, "RETURN 1"); answer.meta["db"] != "neo4j" {
		t.Errorf("RUN without a database: %v", answer.meta)
	}
	client.expect(msgSuccess, msgPullAll, all)
	if answer := client.expect(msgSuccess, msgRun, "RETURN 1", map[string]any{}, named); answer.meta["db"] != nil {
		t.Errorf("RUN with a database: %v", answer.meta)
	}
	client.expect(msgSuccess, msgPullAll, all)
	if answer := client.expect(msgSuccess, msgBegin, map[string]any{}); answer.meta["db"] != "neo4j" {
		t.Errorf("BEGIN without a database: %v", answer.meta)
	}
	if answer := client.run(msgSuccess, "RETURN 1"); answer.meta["db"] != nil {
		t.Errorf("RUN in a transaction: %v", answer.meta)
	}
}

// The statuses are those of Neo4j 2026.11.
func TestStatusOfMalformedRequests(t *testing.T) {
	server := newProtocolServer(t)
	for _, test := range []struct {
		status  string
		tag     byte
		payload []any
	}{
		{"08N06", msgCommit, nil},
		{"08N11", msgRun, []any{"RETURN 1"}},
		{"08N06", msgBegin, []any{map[string]any{"tx_timeout": "a"}}},
		{"08N06", msgBegin, []any{map[string]any{"bookmarks": int64(1)}}},
	} {
		client := connectBolt(t, server, 7)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
		client.expect(msgSuccess, msgLogon, map[string]any{"scheme": "none"})
		if answer := client.expect(msgFailure, test.tag, test.payload...); answer.meta["gql_status"] != test.status {
			t.Errorf("0x%02X %v: %v", test.tag, test.payload, answer.meta)
		}
	}
}
