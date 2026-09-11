package db

import (
	"path/filepath"
	"testing"
)

func TestQueryCreateAndRead(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	res, err := d.Query(`CREATE (a:Person {name:"Alice"}) -[:KNOWS]-> (b:Person {name:"Bob"})`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 0 {
		t.Fatalf("create without RETURN should be empty, got %d rows", res.RowCount())
	}

	res, err = d.Query(`MATCH (a:Person)-[:KNOWS]->(b) RETURN a.name, b.name`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" || res.Rows[0][1] != "Bob" {
		t.Fatalf("unexpected read result: %+v", res.Rows)
	}
}

func TestQueryErrorPropagates(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.Query(`MATCH (n`); err == nil {
		t.Fatal("expected parse error")
	}
	// Seed a row so the projection is evaluated and the undefined variable
	// errors rather than being skipped over an empty match.
	if _, err := d.Query(`CREATE (n:P {v:1})`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`MATCH (n) RETURN missing`); err == nil {
		t.Fatal("expected exec error")
	}
}

func TestQueryPersistenceAcrossReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	d, _ := Open(path)
	if _, err := d.Query(`CREATE (n:P {v:1})`); err != nil {
		t.Fatal(err)
	}
	d.Close()

	d2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	res, err := d2.Query(`MATCH (n:P) RETURN n.v`)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != int64(1) {
		t.Fatalf("persistence failed: %+v", res.Rows)
	}
}

func TestStats(t *testing.T) {
	d, _ := Open(filepath.Join(t.TempDir(), "t.db"))
	defer d.Close()
	if _, err := d.Query(`CREATE (a:A) -[:R]-> (b:B)`); err != nil {
		t.Fatal(err)
	}
	st := d.Stats()
	if st.Nodes != 2 || st.Relationships != 1 {
		t.Fatalf("stats counts: %+v", st)
	}
	if len(st.Labels) != 2 || len(st.Types) != 1 || st.Types[0] != "R" {
		t.Fatalf("stats schema: %+v", st)
	}
	if d.Path() == "" {
		t.Fatal("path should be set")
	}
}

func TestFailedWriteDoesNotPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	d, _ := Open(path)
	// Invalid property type: write must fail and not commit.
	if _, err := d.Query(`CREATE (n:P {v: []int{1}})`); err == nil {
		t.Fatal("expected error")
	}
	d.Close()
	d2, _ := Open(path)
	defer d2.Close()
	st := d2.Stats()
	if st.Nodes != 0 {
		t.Fatalf("failed write must not persist, got %d nodes", st.Nodes)
	}
}
