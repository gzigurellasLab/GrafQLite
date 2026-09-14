package db

import (
	"path/filepath"
	"reflect"
	"testing"
)

func TestRepeatedOrderedQueryResultsAreDeterministic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "determinism.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := d.Query(`UNWIND range(0, 4095) AS i CREATE (:Deterministic {bucket: i % 7, value: i, payload: [i, i + 1]})`); err != nil {
		d.Close()
		t.Fatal(err)
	}

	query := `MATCH (n:Deterministic) RETURN n.bucket, n.value, n.payload ORDER BY n.bucket, n.value`
	var want [][]any
	for i := 0; i < 8; i++ {
		res, err := d.Query(query)
		if err != nil {
			d.Close()
			t.Fatal(err)
		}
		if i == 0 {
			want = res.Rows
			continue
		}
		if !reflect.DeepEqual(want, res.Rows) {
			d.Close()
			t.Fatalf("repeated query %d returned different rows", i)
		}
	}
	if len(want) != 4096 {
		d.Close()
		t.Fatalf("expected 4096 deterministic rows, got %d", len(want))
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	// Determinism must survive checkpoint/reopen, not only repeated reads from
	// one in-memory graph snapshot.
	d, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	res, err := d.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, res.Rows) {
		t.Fatal("reopened database returned different ordered rows")
	}

	// GrafQLite's embedded product contract also keeps the natural scan order
	// stable when the caller does not request an ORDER BY. This is a product
	// determinism guarantee, not a claim that Neo4j assigns meaning to such
	// ordering.
	unorderedQuery := `MATCH (n:Deterministic) RETURN n.bucket, n.value, n.payload`
	var unorderedWant [][]any
	for i := 0; i < 4; i++ {
		res, err := d.Query(unorderedQuery)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			unorderedWant = res.Rows
			continue
		}
		if !reflect.DeepEqual(unorderedWant, res.Rows) {
			t.Fatalf("unordered query %d returned different rows", i)
		}
	}
}

func TestDeterministicResultsCoverGraphAndTypedValues(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "typed-determinism.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if _, err := d.Query(`CREATE (a:Typed {name: "a"})-[:LINK {weight: 3}]->(b:Typed {name: "b"})`); err != nil {
		t.Fatal(err)
	}
	query := `MATCH p=(a:Typed)-[r:LINK]->(b:Typed)
		RETURN a, r, b, p, date("2024-02-29"), point({cartesian: {x: 1.5, y: -2.25}}),
			[null, {nested: [1, 2, 3]}]`
	var want [][]any
	for i := 0; i < 6; i++ {
		res, err := d.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Rows) != 1 {
			t.Fatalf("query returned %d rows, want 1", len(res.Rows))
		}
		if i == 0 {
			want = res.Rows
			continue
		}
		if !reflect.DeepEqual(want, res.Rows) {
			t.Fatalf("typed/graph query %d returned different rows", i)
		}
	}
}
