package boltserver

import (
	"os"
	"path/filepath"
	"testing"
)

func TestErrorOfMalformedCSV(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file.csv")
	if err := os.WriteFile(path, []byte("a,\"b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	defer driver.Close()
	err := runForError(t, driver, "", "LOAD CSV FROM '"+path+"' AS record RETURN record")
	if want := "Neo.DatabaseError.Statement.ExecutionFailed"; err.Code != want {
		t.Errorf("got the code %s, want %s", err.Code, want)
	}
	if want := "22NAD"; err.GqlStatus != want {
		t.Errorf("got the status %s, want %s", err.GqlStatus, want)
	}
}
