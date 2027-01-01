package boltserver

import (
	"os"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Version 0.1.1 wrote testdata/0.1.1/root with `gql serve-root`: two databases,
// an alias, and the user ada with the role watcher, who can read movies.
func TestServerDirectoryOfReleasedVersion(t *testing.T) {
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/0.1.1/root")); err != nil {
		t.Fatal(err)
	}
	manager, err := db.OpenManager(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { manager.Close() })
	login := serveUsers(t, NewServerWithManagerUsers(manager, "test", map[string]User{"neo4j": {Password: "password", Roles: []string{"admin"}}}))
	for _, test := range []struct{ user, database, query, want string }{
		{"neo4j", "gql", "MATCH (a:A {k: 1})-[:R]->(b) RETURN b.k", "[[2]]"},
		{"neo4j", "neo4j", "MATCH (a:A {k: 1})-[:R]->(b) RETURN b.k", "[[2]]"},
		{"neo4j", "gql", "SHOW INDEXES YIELD name WHERE name = 'a_k'", "[[a_k]]"},
		{"neo4j", "movies", "SHOW CONSTRAINTS YIELD name", "[[movie_title]]"},
		{"neo4j", "films", "MATCH (n:Movie) RETURN n.title", "[[Alien]]"},
		{"neo4j", "system", "SHOW ALIASES FOR DATABASE YIELD name, database", "[[films movies]]"},
		{"neo4j", "system", "SHOW USERS YIELD user, roles, home ORDER BY user", "[[ada [watcher PUBLIC] movies] [neo4j [admin PUBLIC] <nil>]]"},
		{"neo4j", "system", "SHOW ROLE watcher PRIVILEGES AS COMMANDS YIELD command ORDER BY command", "[[GRANT ACCESS ON DATABASE `movies` TO `watcher`] [GRANT MATCH {*} ON GRAPH `movies` NODE Movie TO `watcher`]]"},
		{"ada", "", "MATCH (n:Movie) RETURN n.title", "[[Alien]]"},
	} {
		session := login(test.user).NewSession(neo4j.SessionConfig{DatabaseName: test.database})
		got := textOfRun(func(query string) (neo4j.Result, error) { return session.Run(query, nil) }, test.query)
		if got != test.want {
			t.Errorf("%s on %q: %s: %s, want %s", test.user, test.database, test.query, got, test.want)
		}
		session.Close()
	}
	session := login("ada").NewSession(neo4j.SessionConfig{DatabaseName: "movies"})
	defer session.Close()
	result, err := session.Run("CREATE (:Movie {title: 'Aliens'})", nil)
	if err == nil {
		_, err = result.Consume()
	}
	if err == nil {
		t.Error("ada can write to movies")
	}
}
