package db

import (
	"errors"
	"fmt"
	"testing"
)

// powerLossStore stops to work after some calls, as a computer without power.
type powerLossStore struct {
	schemaStore
	calls *int // that still work
}

var errNoPower = errors.New("no power")

func (s powerLossStore) on() error {
	if *s.calls == 0 {
		return errNoPower
	}
	*s.calls--
	return nil
}

func (s powerLossStore) Save(name string, data []byte) error {
	if err := s.on(); err != nil {
		return err
	}
	return s.schemaStore.Save(name, data)
}

func (s powerLossStore) Remove(name string) error {
	if err := s.on(); err != nil {
		return err
	}
	return s.schemaStore.Remove(name)
}

func TestSchemaTransactionIsSavedAsAWhole(t *testing.T) {
	for _, path := range []string{"directory", "file.gqlite"} {
		saved := false
		for calls := 0; !saved; calls++ {
			root := t.TempDir() + "/" + path
			d, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			mustQuery(t, d, "CREATE INDEX before FOR (n:T) ON (n.a)")
			left := calls
			d.schemaStore = powerLossStore{d.schemaStore, &left}
			txn := d.BeginWorking()
			runInTransaction(t, d, txn, "DROP INDEX before", "CREATE CONSTRAINT u FOR (n:T) REQUIRE n.u IS UNIQUE", "CREATE FULLTEXT INDEX f FOR (n:T) ON EACH [n.f]",
				"CREATE VECTOR INDEX v FOR (n:T) ON (n.v)")
			committed := d.CommitWorking(txn) == nil
			saved = left != 0
			d.Close()
			for range 2 {
				if d, err = Open(root); err != nil {
					t.Fatalf("%s, %d calls: %v", path, calls, err)
				}
				if got := schemaNames(t, d, nil); got != "before" && got != "f u v u" || committed && got == "before" {
					t.Errorf("%s, %d calls, committed %v: %q", path, calls, committed, got)
				}
				d.Close()
			}
			if calls > 50 {
				t.Fatal(fmt.Errorf("the commit does not end"))
			}
		}
	}
}
