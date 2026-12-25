package cypher

import (
	"encoding/hex"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCypher25UUIDFunctionsAndPersistence(t *testing.T) {
	const canonical = "550e8400-e29b-41d4-a716-446655440000"
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN uuid('`+canonical+`'), uuid(6128981282234515924, -6406858213580079104), uuid.mostSignificantBits(uuid('`+canonical+`')), uuid.leastSignificantBits(uuid('`+canonical+`')), toString(uuid('`+canonical+`')), valueType(uuid('`+canonical+`')), uuid('`+canonical+`') IS :: UUID`))
	if err != nil {
		t.Fatal(err)
	}
	value, ok := result.Rows[0][0].(UUIDValue)
	if !ok || value.String() != canonical {
		t.Fatalf("uuid parse = %#v (%T), want %s", result.Rows[0][0], result.Rows[0][0], canonical)
	}
	if got := result.Rows[0][1]; got != value {
		t.Fatalf("two-half UUID = %#v, want %#v", got, value)
	}
	if got := result.Rows[0][2]; got != int64(6128981282234515924) {
		t.Fatalf("most significant bits = %#v", got)
	}
	if got := result.Rows[0][3]; got != int64(-6406858213580079104) {
		t.Fatalf("least significant bits = %#v", got)
	}
	if got := result.Rows[0][4:]; !reflect.DeepEqual(got, []any{canonical, "UUID NOT NULL", true}) {
		t.Fatalf("UUID string/type = %#v", got)
	}

	encoded := graph.AppendValue(nil, value)
	decoded, used, err := graph.DecodeValue(encoded)
	if err != nil || used != len(encoded) || decoded != value {
		t.Fatalf("UUID graph codec roundtrip = %#v, %d, %v", decoded, used, err)
	}

	generated, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN uuid()`))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := generated.Rows[0][0].(UUIDValue); !ok {
		t.Fatalf("uuid() result type = %T", generated.Rows[0][0])
	}
}

func TestUUIDFunctionsAreCypher25OnlyAndValidateInputs(t *testing.T) {
	for _, query := range []string{
		`RETURN uuid()`,
		`CYPHER 25 RETURN uuid('invalid')`,
		`CYPHER 25 RETURN uuid(1)`,
		`CYPHER 25 RETURN uuid.mostSignificantBits('550e8400-e29b-41d4-a716-446655440000')`,
	} {
		if _, err := Exec(graph.New(), mustParse(t, query)); err == nil {
			t.Errorf("expected query to fail: %s", query)
		}
	}
}

func TestUUIDValueUsesCanonicalHex(t *testing.T) {
	var value UUIDValue
	if _, err := hex.Decode(value[:], []byte("550e8400e29b41d4a716446655440000")); err != nil {
		t.Fatal(err)
	}
	if got := value.String(); got != "550e8400-e29b-41d4-a716-446655440000" {
		t.Fatalf("UUID string = %q", got)
	}
}
