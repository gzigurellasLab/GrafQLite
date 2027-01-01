package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

func TestHomeDatabaseThatDoesNotExist(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	connect := serveUsers(t, NewServerWithManagerUsers(manager, "test", map[string]User{"neo4j": {Password: "password", Roles: []string{"admin"}}}))
	admin := connect("neo4j")
	notes := func(query string) string {
		t.Helper()
		session := admin.NewSession(neo4j.SessionConfig{DatabaseName: "system"})
		defer session.Close()
		result, err := session.Run(query, nil)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		summary, err := result.Consume()
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		var found []string
		for _, note := range summary.Notifications() {
			found = append(found, note.Code()+": "+note.Description())
		}
		return strings.Join(found, "; ")
	}
	const want = "Neo.ClientNotification.Database.HomeDatabaseNotFound: The home database provided does not currently exist in the DBMS. " +
		"This command will not take effect until this database is created. (HOME DATABASE: `later`)"
	if got := notes("CREATE USER zoe SET PASSWORD 'password' CHANGE NOT REQUIRED SET HOME DATABASE later"); got != want {
		t.Errorf("CREATE USER: %s", got)
	}
	if got := notes("ALTER USER zoe SET HOME DATABASE later"); got != want {
		t.Errorf("ALTER USER: %s", got)
	}
	if got := notes("ALTER USER zoe SET HOME DATABASE neo4j"); got != "" {
		t.Errorf("a database that exists: %s", got)
	}
	notes("ALTER USER zoe SET HOME DATABASE later")
	notes("GRANT ROLE editor TO zoe")

	// The user can still log in, and use a database by its name.
	zoe := connect("zoe")
	if err := runForErrorOrNil(t, zoe, "", "RETURN 1"); err == nil || !strings.Contains(err.Error(), "DatabaseNotFound") {
		t.Errorf("without the home database: %v", err)
	}
	if err := runForErrorOrNil(t, zoe, "neo4j", "RETURN 1"); err != nil {
		t.Errorf("another database: %v", err)
	}
	notes("CREATE DATABASE later WAIT")
	if err := runForErrorOrNil(t, zoe, "", "RETURN 1"); err != nil {
		t.Errorf("after CREATE DATABASE: %v", err)
	}
}
