package boltserver

import "testing"

func TestErrorOfShortestPathToTheSameNode(t *testing.T) {
	uri, stop := startServer(t)
	defer stop()
	driver := newDriver(t, uri)
	defer driver.Close()
	err := runForError(t, driver, "", "CREATE (a) WITH a MATCH p = shortestPath((a)-[*]->(a)) RETURN p")
	if want := "Neo.DatabaseError.Statement.ExecutionFailed"; err.Code != want || err.GqlStatus != "51N23" {
		t.Errorf("got %s with the status %s, want %s with 51N23", err.Code, err.GqlStatus, want)
	}
}
