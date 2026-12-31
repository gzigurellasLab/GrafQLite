package db

import "testing"

func TestStoredVectorEqualsItselfAfterReopening(t *testing.T) {
	path := t.TempDir() + "/vectors.db"
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query("CYPHER 25 CREATE (:A {p: vector([1.5, 0.1], 2, FLOAT32)})"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := d.Query("CYPHER 25 MATCH (n:A) WHERE n.p = vector([1.5, 0.1], 2, FLOAT32) RETURN count(n)")
		if err != nil || result.Rows[0][0] != int64(1) {
			t.Errorf("found %v, %v, want 1", result, err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if d, err = Open(path); err != nil {
			t.Fatal(err)
		}
	}
	d.Close()
}
