package boltserver

import (
	"fmt"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Each name in a list counts, also if two differ only in case.
func TestPrivilegeNamesAreCaseSensitive(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connect := serveUsers(t, NewServerWithAuth(database, "test", "neo4j", "password"))
	for _, query := range []string{
		"CREATE (:Person {name: 1, Name: 2, NAME: 3})",
		"CREATE USER ann SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"CREATE ROLE r",
		"GRANT MATCH {*} ON GRAPH * TO r",
		"GRANT ACCESS ON DATABASE * TO r",
		"DENY READ {name, Name} ON GRAPH * TO r",
		"GRANT ROLE r TO ann",
	} {
		runQuery(t, connect("neo4j"), query, nil)
	}
	records := runQuery(t, connect("ann"), "MATCH (p:Person) RETURN p.name, p.Name, p.NAME", nil)
	if got := fmt.Sprint(records[0].Values); got != "[<nil> <nil> 3]" {
		t.Errorf("read %s", got)
	}
}

func TestDynamicLabelsAreCaseSensitiveForPrivileges(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	connect := serveUsers(t, NewServerWithAuth(database, "test", "neo4j", "password"))
	for _, query := range []string{
		"CREATE (:Person), (:draft)",
		"CREATE USER ann SET PASSWORD 'password' CHANGE NOT REQUIRED",
		"CREATE ROLE r",
		"GRANT MATCH {*} ON GRAPH * TO r",
		"GRANT ACCESS ON DATABASE * TO r",
		"GRANT NAME MANAGEMENT ON DATABASE * TO r",
		"GRANT SET LABEL draft ON GRAPH * TO r",
		"GRANT ROLE r TO ann",
	} {
		runQuery(t, connect("neo4j"), query, nil)
	}
	ann := connect("ann")
	runQuery(t, ann, "CYPHER 25 MATCH (p:Person) SET p:$(['draft'])", nil)
	for _, labels := range []string{"['draft', 'Draft']", "['Draft', 'draft']"} {
		runForError(t, ann, "", "CYPHER 25 MATCH (p:Person) SET p:$("+labels+")")
	}
}
