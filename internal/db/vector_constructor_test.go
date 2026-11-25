package db

import (
	"reflect"
	"testing"
)

func TestVectorConstructorPersistsAndFeedsVectorFunctions(t *testing.T) {
	root := t.TempDir()
	database, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Query(`CYPHER 25 CREATE (:VectorDocument {embedding: vector("[1, 2, 3]", 3, FLOAT32)})`); err != nil {
		database.Close()
		t.Fatalf("create node with vector(): %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	result, err := database.Query(`CYPHER 25 MATCH (n:VectorDocument) RETURN vector_dimension_count(n.embedding), vector_distance(n.embedding, vector([1, 2, 2], 3, INTEGER16), EUCLIDEAN)`)
	if err != nil || !reflect.DeepEqual(result.Rows, [][]any{{int64(3), float64(1)}}) {
		t.Fatalf("reopened vector() value = %#v, err=%v", result.Rows, err)
	}
}
