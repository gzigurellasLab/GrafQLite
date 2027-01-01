package cypher

import (
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestSchemaTypeNameUsesCypherPropertyTypes(t *testing.T) {
	tests := []struct {
		name  string
		value any
		want  string
	}{
		{"string", "text", "STRING NOT NULL"},
		{"integer", int64(1), "INTEGER NOT NULL"},
		{"float", float64(1), "FLOAT NOT NULL"},
		{"boolean", true, "BOOLEAN NOT NULL"},
		{"date", DateValue{}, "DATE NOT NULL"},
		{"local time", LocalTimeValue{}, "LOCAL TIME NOT NULL"},
		{"zoned time", TimeValue{}, "ZONED TIME NOT NULL"},
		{"local datetime", LocalDateTimeValue{}, "LOCAL DATETIME NOT NULL"},
		{"zoned datetime", DateTimeValue{}, "ZONED DATETIME NOT NULL"},
		{"duration", DurationValue{}, "DURATION NOT NULL"},
		{"point", PointValue{}, "POINT NOT NULL"},
		{"integer list", []any{int64(1), int64(2)}, "LIST<INTEGER NOT NULL> NOT NULL"},
		{"float list", []any{float64(1), float64(2)}, "LIST<FLOAT NOT NULL> NOT NULL"},
		{"mixed numeric list", []any{int64(1), float64(2)}, "LIST<FLOAT NOT NULL> NOT NULL"},
		{"string list", []any{"a", "b"}, "LIST<STRING NOT NULL> NOT NULL"},
		{"empty list", []any{}, "LIST<ANY NOT NULL> NOT NULL"},
		{"float32 list", graph.Float32List{1, 2}, "LIST<FLOAT NOT NULL> NOT NULL"},
		{"vector", graph.NewVector("FLOAT32", []any{float32(1), float32(2)}), "VECTOR<FLOAT32 NOT NULL>(2) NOT NULL"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := schemaTypeName(test.value); got != test.want {
				t.Fatalf("schemaTypeName(%#v) = %q, want %q", test.value, got, test.want)
			}
		})
	}
}

func TestSchemaTypeNameForCypherVersions(t *testing.T) {
	vector32 := graph.NewVector("FLOAT32", []any{float32(1)})
	vector64 := graph.NewVector("FLOAT64", []any{float64(1)})
	vectorUnknown := graph.NewVector("INT32", []any{int32(1)})
	tests := []struct {
		name    string
		value   any
		version string
		want    string
	}{
		{"legacy null", nil, "5", "Null"},
		{"legacy string", "text", "5", "String"},
		{"legacy integer", int64(1), "5", "Long"},
		{"legacy float", float64(1), "5", "Double"},
		{"legacy float32", float32(1), "5", "Float"},
		{"legacy boolean", true, "5", "Boolean"},
		{"legacy date", DateValue{}, "5", "Date"},
		{"legacy local time", LocalTimeValue{}, "5", "LocalTime"},
		{"legacy zoned time", TimeValue{}, "5", "Time"},
		{"legacy local datetime", LocalDateTimeValue{}, "5", "LocalDateTime"},
		{"legacy zoned datetime", DateTimeValue{}, "5", "DateTime"},
		{"legacy duration", DurationValue{}, "5", "Duration"},
		{"legacy point", PointValue{}, "5", "Point"},
		{"legacy float32 array", graph.Float32List{1}, "5", "FloatArray"},
		{"legacy vector32", vector32, "5", "FloatArray"},
		{"legacy vector64", vector64, "5", "DoubleArray"},
		{"legacy unknown vector", vectorUnknown, "5", "Any"},
		{"legacy bytes", graph.ByteArray{1}, "5", "ByteArray"},
		{"legacy empty list", []any{}, "5", "Any"},
		{"legacy string array", []any{"a", "b"}, "5", "StringArray"},
		{"legacy double array", []any{float64(1), float64(2)}, "5", "DoubleArray"},
		{"legacy heterogeneous array", []any{"a", int64(1)}, "5", "Any"},
		{"legacy unknown", struct{}{}, "5", "Any"},
		{"Cypher 25 modern scalar", "text", "25", "STRING NOT NULL"},
		{"Cypher 25 modern list", []any{float64(1)}, "25", "LIST<FLOAT NOT NULL> NOT NULL"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := schemaTypeNameForVersion(test.value, test.version); got != test.want {
				t.Fatalf("schemaTypeNameForVersion(%#v, %q) = %q, want %q", test.value, test.version, got, test.want)
			}
		})
	}
}

func TestSchemaCypherVersionDefaultsToFive(t *testing.T) {
	if got := schemaCypherVersion(nil); got != "5" {
		t.Fatalf("schemaCypherVersion(nil) = %q, want 5", got)
	}
	if got := schemaCypherVersion(newTx(graph.New(), TxReadOnly, Params{CypherVersionParam: "25"})); got != "25" {
		t.Fatalf("schemaCypherVersion(Cypher 25 tx) = %q, want 25", got)
	}
}

func TestDerivedSchemaProcedureUsesCypherVersionTypeNames(t *testing.T) {
	g := graph.New()
	start, err := g.AddNode([]string{"Doc"}, graph.Properties{
		"name":      "Graph",
		"embedding": []any{float64(1), float64(2)},
	})
	if err != nil {
		t.Fatal(err)
	}
	end, err := g.AddNode([]string{"Doc"}, graph.Properties{"name": "Other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AddRel("LINK", start, end, graph.Properties{"weight": int64(1)}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		version      string
		nodeNameType string
		nodeListType string
		relType      string
	}{
		{"5", "String", "DoubleArray", "Long"},
		{"25", "STRING NOT NULL", "LIST<FLOAT NOT NULL> NOT NULL", "INTEGER NOT NULL"},
	} {
		t.Run("Cypher "+test.version, func(t *testing.T) {
			params := Params{CypherVersionParam: test.version}
			nodes, err := ExecParams(g, mustParse(t, "CALL db.schema.nodeTypeProperties()"), params)
			if err != nil {
				t.Fatal(err)
			}
			nodeTypes := map[string][]any{}
			for _, row := range nodes.Rows {
				nodeTypes[row[2].(string)] = row[3].([]any)
			}
			if !reflect.DeepEqual(nodeTypes["name"], []any{test.nodeNameType}) {
				t.Errorf("node name propertyTypes = %#v, want %#v", nodeTypes["name"], []any{test.nodeNameType})
			}
			if !reflect.DeepEqual(nodeTypes["embedding"], []any{test.nodeListType}) {
				t.Errorf("node embedding propertyTypes = %#v, want %#v", nodeTypes["embedding"], []any{test.nodeListType})
			}

			relationships, err := ExecParams(g, mustParse(t, "CALL db.schema.relTypeProperties()"), params)
			if err != nil {
				t.Fatal(err)
			}
			if len(relationships.Rows) != 1 || !reflect.DeepEqual(relationships.Rows[0][2], []any{test.relType}) {
				t.Errorf("relationship schema rows = %#v, want property type %q", relationships.Rows, test.relType)
			}
		})
	}
}
