package db

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestShowIndexesAndConstraintsLikeNeo4j(t *testing.T) {
	database, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, command := range []string{
		"CREATE VECTOR INDEX v FOR (n:A) ON (n.v) OPTIONS {indexConfig: {`vector.dimensions`: 3}}",
		"CREATE FULLTEXT INDEX `f 1` FOR ()-[n:A|B]-() ON EACH [n.a, n.b]",
		"CREATE TEXT INDEX t FOR (n:A) ON (n.t)",
		"CREATE INDEX r FOR (n:A) ON (n.a, n.`b c`)",
		"CREATE CONSTRAINT u FOR (n:C) REQUIRE n.a IS UNIQUE",
		"CREATE CONSTRAINT k FOR ()-[n:C]-() REQUIRE n.a IS NOT NULL",
	} {
		if _, err := database.Query(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	for _, test := range []struct{ query, columns string }{
		{"SHOW INDEXES", "id name state populationPercent type entityType labelsOrTypes properties indexProvider owningConstraint lastRead readCount"},
		{"SHOW INDEXES WHERE true", "id name state populationPercent type entityType labelsOrTypes properties indexProvider owningConstraint lastRead readCount"},
		{"SHOW INDEXES YIELD *", "id name state populationPercent type entityType labelsOrTypes properties indexProvider owningConstraint lastRead readCount trackedSince options failureMessage createStatement"},
		{"SHOW CONSTRAINTS", "id name type entityType labelsOrTypes properties ownedIndex propertyType"},
		{"SHOW CONSTRAINTS WHERE true", "id name type entityType labelsOrTypes properties ownedIndex propertyType"},
		{"SHOW CONSTRAINTS YIELD *", "id name type entityType labelsOrTypes properties ownedIndex propertyType options createStatement"},
		{"CYPHER 25 SHOW CONSTRAINTS", "id name type entityType labelsOrTypes properties enforcedLabel ownedIndex propertyType"},
		{"CYPHER 25 SHOW CONSTRAINTS WHERE true", "id name type entityType labelsOrTypes properties enforcedLabel ownedIndex propertyType"},
		{"CYPHER 25 SHOW CONSTRAINTS YIELD *", "id name type entityType labelsOrTypes properties enforcedLabel classification ownedIndex propertyType options createStatement"},
	} {
		result, err := database.Query(test.query)
		if err != nil {
			t.Errorf("%s: %v", test.query, err)
		} else if got := strings.Join(result.Columns, " "); got != test.columns {
			t.Errorf("%s: got columns %s, want %s", test.query, got, test.columns)
		}
	}
	for query, want := range map[string][]string{
		"SHOW INDEXES YIELD name, type, options, createStatement WHERE type <> 'LOOKUP' RETURN name, options, createStatement": {
			"[f 1 map[indexConfig:map[fulltext.analyzer:standard-no-stop-words fulltext.eventually_consistent:false] indexProvider:fulltext-1.0] CREATE FULLTEXT INDEX `f 1` FOR ()-[r:`A`|`B`]-() ON EACH [r.`a`, r.`b`] OPTIONS {indexConfig: {`fulltext.analyzer`: 'standard-no-stop-words',`fulltext.eventually_consistent`: false}}]",
			"[r map[indexConfig:map[] indexProvider:range-1.0] CREATE RANGE INDEX `r` FOR (n:`A`) ON (n.`a`, n.`b c`)]",
			"[t map[indexConfig:map[] indexProvider:text-2.0] CREATE TEXT INDEX `t` FOR (n:`A`) ON (n.`t`)]",
			"[u map[indexConfig:map[] indexProvider:range-1.0] CREATE CONSTRAINT `u` FOR (n:`C`) REQUIRE (n.`a`) IS UNIQUE]",
			"[v map[indexConfig:map[vector.dimensions:3 vector.hnsw.ef_construction:100 vector.hnsw.m:16 vector.quantization.enabled:true vector.similarity_function:COSINE] indexProvider:vector-2.0] CREATE VECTOR INDEX `v` FOR (n:`A`) ON (n.`v`) OPTIONS {indexConfig: {`vector.dimensions`: 3,`vector.hnsw.ef_construction`: 100,`vector.hnsw.m`: 16,`vector.quantization.enabled`: true,`vector.similarity_function`: 'COSINE'}}]",
		},
		"SHOW CONSTRAINTS YIELD name, type, ownedIndex, options, createStatement": {
			"[k RELATIONSHIP_PROPERTY_EXISTENCE <nil> <nil> CREATE CONSTRAINT `k` FOR ()-[r:`C`]-() REQUIRE (r.`a`) IS NOT NULL]",
			"[u UNIQUENESS u map[indexConfig:map[] indexProvider:range-1.0] CREATE CONSTRAINT `u` FOR (n:`C`) REQUIRE (n.`a`) IS UNIQUE]",
		},
		"SHOW LOOKUP INDEXES YIELD createStatement RETURN split(createStatement, '`')[2] AS s ORDER BY s": {
			"[ FOR ()-[r]-() ON EACH type(r)]", "[ FOR (n) ON EACH labels(n)]",
		},
	} {
		result, err := database.Query(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		got := make([]string, len(result.Rows))
		for i, row := range result.Rows {
			got[i] = fmt.Sprint(row)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %s\nwant %s", query, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
		}
	}
}

// The statement of an index creates the same index again.
func TestShowCreateStatementsRun(t *testing.T) {
	source, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	target, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	for _, command := range []string{
		"CREATE VECTOR INDEX v FOR (n:A) ON (n.v) OPTIONS {indexConfig: {`vector.dimensions`: 3, `vector.similarity_function`: 'euclidean', `vector.hnsw.m`: 8, `vector.quantization.enabled`: false}}",
		"CREATE FULLTEXT INDEX f FOR (n:A|B) ON EACH [n.a] OPTIONS {indexConfig: {`fulltext.analyzer`: 'english', `fulltext.eventually_consistent`: true}}",
		"CREATE POINT INDEX p FOR (n:A) ON (n.p) OPTIONS {indexConfig: {`spatial.cartesian.min`: [0.0, 0.0]}}",
		"CREATE TEXT INDEX t FOR ()-[n:`a``b`]-() ON (n.`c``d`)",
		"CREATE CONSTRAINT u FOR (n:C) REQUIRE (n.a, n.b) IS UNIQUE",
		"CREATE CONSTRAINT k FOR (n:D) REQUIRE n.a IS NODE KEY",
		"CREATE CONSTRAINT x FOR ()-[n:D]-() REQUIRE n.a IS NOT NULL",
		"CREATE CONSTRAINT z FOR ()-[n:D]-() REQUIRE n.b IS UNIQUE",
		"CREATE CONSTRAINT y FOR (n:C) REQUIRE n.c IS :: INTEGER",
	} {
		if _, err := source.Query(command); err != nil {
			t.Fatalf("%s: %v", command, err)
		}
	}
	const indexes = "SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, options, createStatement WHERE type <> 'LOOKUP' RETURN *"
	const constraints = "SHOW CONSTRAINTS YIELD name, type, propertyType, options, createStatement"
	wantIndexes, err := source.Query(indexes)
	if err != nil {
		t.Fatal(err)
	}
	wantConstraints, err := source.Query(constraints)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"SHOW CONSTRAINTS YIELD createStatement",
		"SHOW INDEXES YIELD createStatement, type, owningConstraint WHERE type <> 'LOOKUP' AND owningConstraint IS NULL RETURN createStatement",
	} {
		statements, err := source.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range statements.Rows {
			if _, err := target.Query(row[0].(string)); err != nil {
				t.Errorf("%s: %v", row[0], err)
			}
		}
	}
	for query, want := range map[string]any{indexes: wantIndexes.Rows, constraints: wantConstraints.Rows} {
		if got, err := target.Query(query); err != nil || !reflect.DeepEqual(any(got.Rows), want) {
			t.Errorf("%s:\n got %v, %v\nwant %v", query, got.Rows, err, want)
		}
	}
}

// The results are those of Neo4j 2026.11.
func TestShowSchemaDependsOnTheCypherVersion(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, "CREATE CONSTRAINT n FOR (n:A) REQUIRE n.k IS UNIQUE")
	mustQuery(t, d, "CREATE CONSTRAINT r FOR ()-[r:A]-() REQUIRE r.k IS UNIQUE")
	mustQuery(t, d, "CREATE INDEX i FOR (n:A) ON (n.i)")
	for query, want := range map[string]string{
		"CYPHER 5 SHOW CONSTRAINTS YIELD name, type RETURN name, type":                           "[[n UNIQUENESS] [r RELATIONSHIP_UNIQUENESS]]",
		"CYPHER 25 SHOW CONSTRAINTS YIELD name, type RETURN name, type":                          "[[n NODE_PROPERTY_UNIQUENESS] [r RELATIONSHIP_PROPERTY_UNIQUENESS]]",
		"CYPHER 25 SHOW NODE PROPERTY UNIQUENESS CONSTRAINTS YIELD name, type RETURN name, type": "[[n NODE_PROPERTY_UNIQUENESS]]",
		"CYPHER 25 SHOW REL UNIQUE CONSTRAINTS YIELD name RETURN name":                           "[[r]]",
		"CYPHER 25 SHOW CONSTRAINTS YIELD name, type WHERE type = 'UNIQUENESS' RETURN name":      "[]",
		"CYPHER 25 SHOW CONSTRAINTS YIELD enforcedLabel, classification RETURN *":                "[[<nil> undesignated] [<nil> undesignated]]",
		"CYPHER 5 SHOW CONSTRAINTS YIELD name, options WHERE name = 'n' RETURN options":          "[[map[indexConfig:map[] indexProvider:range-1.0]]]",
		"CYPHER 25 SHOW CONSTRAINTS YIELD name, options WHERE name = 'n' RETURN options":         "[[map[indexConfig:map[]]]]",
		"CYPHER 5 SHOW INDEXES YIELD name, options WHERE name = 'i' RETURN options":              "[[map[indexConfig:map[] indexProvider:range-1.0]]]",
		"CYPHER 25 SHOW INDEXES YIELD name, options WHERE name = 'i' RETURN options":             "[[map[indexConfig:map[]]]]",
		"CYPHER 25 SHOW RANGE INDEXES YIELD name, options WHERE name = 'i' RETURN options":       "[[map[indexConfig:map[]]]]",
		"CYPHER 25 SHOW INDEXES YIELD name, indexProvider WHERE name = 'i' RETURN indexProvider": "[[range-1.0]]",
	} {
		result, err := d.Query(query)
		if err != nil {
			t.Errorf("%s: %v", query, err)
		} else if got := fmt.Sprint(result.Rows); got != want {
			t.Errorf("%s: got %s, want %s", query, got, want)
		}
	}
	if _, err := d.Query("CYPHER 5 SHOW CONSTRAINTS YIELD enforcedLabel"); err == nil {
		t.Error("CYPHER 5 has the column enforcedLabel")
	}
}
