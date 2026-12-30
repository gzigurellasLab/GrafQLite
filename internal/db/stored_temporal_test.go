package db

import (
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// 02:30 of 25 October 2020 is twice in Rome. The second one was read as a
// STRING when the database was opened again.
func TestRepeatedHourKeepsItsTypeInTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "times.gqlite")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (:Event {at: datetime('2020-10-25T00:30[Europe/Rome]') + duration('PT3H')})`); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(path); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	result, err := d.Query(`MATCH (e:Event) RETURN e.at, e.at.epochSeconds`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := result.RawRows[0][0].(cypher.DateTimeValue); !ok || result.RawRows[0][1] != int64(1603589400) {
		t.Fatalf("read %T %v", result.RawRows[0][0], result.RawRows[0])
	}
}
