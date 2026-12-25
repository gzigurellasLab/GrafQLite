package cypher

import (
	"math"
	"reflect"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestFunctionCatalogPreservesNeo4jAliasNames(t *testing.T) {
	want := map[string]string{
		"stDev":                     "Aggregating",
		"stDevP":                    "Aggregating",
		"uuid.mostSignificantBits":  "UUID",
		"uuid.leastSignificantBits": "UUID",
	}
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		if category, ok := want[function.Name]; ok {
			if function.Category != category {
				t.Errorf("%s category = %q, want %q", function.Name, function.Category, category)
			}
			delete(want, function.Name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("function catalog is missing canonical Neo4j names: %v", want)
	}
}

func TestStandardDeviationCatalogNamesAreVersioned(t *testing.T) {
	for _, test := range []struct {
		version string
		want    map[string]bool
	}{
		{version: "5", want: map[string]bool{"stdev": true, "stdevp": true, "stDev": true, "stDevP": true}},
		{version: "25", want: map[string]bool{"stDev": true, "stDevP": true}},
	} {
		found := map[string]bool{}
		for _, function := range RegisteredFunctionsForCypherVersion(test.version) {
			found[function.Name] = true
		}
		for name := range test.want {
			if !found[name] {
				t.Errorf("Cypher %s function catalog is missing %q", test.version, name)
			}
		}
	}
}

func TestCypher5EnterpriseGraphFunctionCatalogMetadata(t *testing.T) {
	want := map[string]FunctionInfo{
		"graph.names": {
			Name: "graph.names", Description: "Lists the names of graphs in the current database.",
		},
		"graph.propertiesByName": {
			Name: "graph.propertiesByName", Signature: "graph.propertiesByName(graphName :: STRING) :: MAP",
			Description:       "Returns the `MAP` of properties associated with a graph.",
			ReturnDescription: "MAP", ArgumentDescription: []any{map[string]any{
				"name": "graphName", "type": "STRING",
				"description":  "The name of the graph from which all associated properties will be returned.",
				"isDeprecated": false,
			}},
		},
		"db.nameFromElementId": {
			Name: "db.nameFromElementId", Description: "Resolves the database name for the given element id",
			ArgumentDescription: []any{map[string]any{
				"name": "elementId", "type": "STRING",
				"description":  "An element id of a node or relationship.",
				"isDeprecated": false,
			}},
		},
	}
	for _, function := range RegisteredFunctionsForCypherVersion("5") {
		expected, ok := want[function.Name]
		if !ok {
			continue
		}
		if expected.Description != "" && function.Description != expected.Description {
			t.Errorf("%s description = %q, want %q", function.Name, function.Description, expected.Description)
		}
		if expected.Signature != "" && function.Signature != expected.Signature {
			t.Errorf("%s signature = %q, want %q", function.Name, function.Signature, expected.Signature)
		}
		if expected.ReturnDescription != "" && function.ReturnDescription != expected.ReturnDescription {
			t.Errorf("%s return description = %q, want %q", function.Name, function.ReturnDescription, expected.ReturnDescription)
		}
		if expected.ArgumentDescription != nil && !reflect.DeepEqual(function.ArgumentDescription, expected.ArgumentDescription) {
			t.Errorf("%s argument metadata = %#v, want %#v", function.Name, function.ArgumentDescription, expected.ArgumentDescription)
		}
		delete(want, function.Name)
	}
	if len(want) != 0 {
		t.Fatalf("Cypher 5 function catalog is missing metadata entries: %v", want)
	}
}

func TestAllReduceFunctionCatalogMatchesNeo4j25(t *testing.T) {
	const signature = "allReduce(accumulator :: VARIABLE = initial :: ANY, variable :: VARIABLE IN list :: LIST<ANY> | reducer :: ANY, predicate :: BOOLEAN) :: BOOLEAN"
	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		if function.Name != "allReduce" {
			continue
		}
		if function.Signature != signature {
			t.Fatalf("allReduce signature = %q, want %q", function.Signature, signature)
		}
		const description = "Evaluates `expression` against each element of `LIST<ANY>`, with the result stored in `accumulator`. Returns true if `predicate` holds for each iteration of `accumulator`."
		if function.Description != description {
			t.Fatalf("allReduce description = %q, want %q", function.Description, description)
		}
		want := []any{
			map[string]any{"name": "accumulator = initial", "type": "ANY", "description": "The variable holding the result of reducer for each iteration, set to the value initial.", "isDeprecated": false},
			map[string]any{"name": "variable IN list | reducer", "type": "ANY", "description": "The iteration over a list that binds each list element to var and evaluates reducer to update the accumulator.", "isDeprecated": false},
			map[string]any{"name": "predicate", "type": "BOOLEAN", "description": "The predicate applied to the accumulator value for each element in the list.", "isDeprecated": false},
		}
		if !reflect.DeepEqual(function.ArgumentDescription, want) {
			t.Fatalf("allReduce argument metadata = %#v, want %#v", function.ArgumentDescription, want)
		}
		return
	}
	t.Fatal("allReduce is missing from the Cypher 25 function catalog")
}

func TestCanonicalCypher25FunctionAliasesExecute(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 UNWIND [1.0, 2.0, 3.0] AS n RETURN stDev(n), stDevP(n)`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) != 2 {
		t.Fatalf("standard deviation aliases returned %#v", result.Rows)
	}
	if result.Rows[0][0] != float64(1) || math.Abs(result.Rows[0][1].(float64)-0.816496580927726) > 1e-15 {
		t.Fatalf("standard deviation aliases returned %#v", result.Rows[0])
	}

	const id = "550e8400-e29b-41d4-a716-446655440000"
	uuidResult, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN uuid.mostSignificantBits(uuid('`+id+`')), uuid.leastSignificantBits(uuid('`+id+`'))`))
	if err != nil {
		t.Fatal(err)
	}
	if got := uuidResult.Rows[0]; got[0] != int64(6128981282234515924) || got[1] != int64(-6406858213580079104) {
		t.Fatalf("UUID bit accessors returned %#v", got)
	}
}

func TestCanonicalStandardDeviationAliasesExecuteInCypher5(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 5 UNWIND [1.0, 2.0, 3.0] AS n RETURN stDev(n), stDevP(n)`))
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Rows) != 1 || len(result.Rows[0]) != 2 {
		t.Fatalf("Cypher 5 standard deviation aliases returned %#v", result.Rows)
	}
	if result.Rows[0][0] != float64(1) || math.Abs(result.Rows[0][1].(float64)-0.816496580927726) > 1e-15 {
		t.Fatalf("Cypher 5 standard deviation aliases returned %#v", result.Rows[0])
	}
}

func TestCypher25VectorListConversions(t *testing.T) {
	result, err := Exec(graph.New(), mustParse(t, `CYPHER 25 RETURN toFloatList(vector([1, 2], 2, INTEGER8)), toIntegerList(vector([3.0, 4.0], 2, FLOAT32))`))
	if err != nil {
		t.Fatal(err)
	}
	want := []any{[]any{float64(1), float64(2)}, []any{int64(3), int64(4)}}
	if len(result.Rows) != 1 || !reflect.DeepEqual(result.Rows[0], want) {
		t.Fatalf("vector list conversions = %#v, want %#v", result.Rows, want)
	}

	for _, function := range RegisteredFunctionsForCypherVersion("25") {
		switch function.Name {
		case "toFloatList":
			if function.Signature != "toFloatList(input :: VECTOR | LIST<ANY>) :: LIST<FLOAT>" {
				t.Errorf("toFloatList Cypher 25 signature = %q", function.Signature)
			}
		case "toIntegerList":
			if function.Signature != "toIntegerList(input :: VECTOR | LIST<ANY>) :: LIST<INTEGER>" {
				t.Errorf("toIntegerList Cypher 25 signature = %q", function.Signature)
			}
		case "vector.similarity.cosine", "vector.similarity.euclidean":
			wantSignature := function.Name + "(a :: VECTOR | LIST<INTEGER | FLOAT>, b :: VECTOR | LIST<INTEGER | FLOAT>) :: FLOAT"
			if function.Signature != wantSignature {
				t.Errorf("%s Cypher 25 signature = %q, want %q", function.Name, function.Signature, wantSignature)
			}
			for _, argument := range function.ArgumentDescription {
				metadata, ok := argument.(map[string]any)
				if !ok || metadata["type"] != "VECTOR | LIST<INTEGER | FLOAT>" {
					t.Errorf("%s argument metadata = %#v", function.Name, argument)
				}
			}
		}
	}
}
