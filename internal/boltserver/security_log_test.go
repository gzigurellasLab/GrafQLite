package boltserver

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestSecurityLog(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	directory := t.TempDir()
	if err := server.OpenLogs(directory); err != nil {
		t.Fatal(err)
	}
	time := regexp.MustCompile(`(?m)^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}\+0000 `)
	read := 0
	want := func(want ...string) {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(directory, "security.log"))
		if err != nil {
			t.Fatal(err)
		}
		entries := strings.Split(strings.TrimSuffix(time.ReplaceAllString(string(content[read:]), ""), "\n"), "\n")
		read = len(content)
		if len(want) == 0 {
			want = []string{""}
		}
		if !slices.Equal(entries, want) {
			t.Errorf("entries\n%q, want\n%q", entries, want)
		}
	}
	login := func(name, password string, answer byte) *boltClient {
		t.Helper()
		client := connectBolt(t, server, 4)
		client.expect(msgSuccess, msgHello, map[string]any{"user_agent": "test/1"})
		client.expect(answer, msgLogon, map[string]any{"scheme": "basic", "principal": name, "credentials": password})
		return client
	}
	run := func(client *boltClient, answer byte, query string, parameters, options map[string]any) {
		t.Helper()
		client.expect(answer, msgRun, query, parameters, options)
		client.expect(msgSuccess, msgReset)
	}
	none := map[string]any{}

	admin := login("neo4j", "password", msgSuccess)
	want("INFO  [neo4j]: logged in")
	login("neo4j", "secret", msgFailure)
	want("ERROR [neo4j]: failed to log in: invalid principal or credentials")
	login("a\nb", "secret", msgFailure)
	want(`ERROR [a\nb]: failed to log in: invalid principal or credentials`)

	run(admin, msgSuccess, "CREATE USER ann SET PASSWORD 'top secret' CHANGE NOT REQUIRED", none, none)
	want("INFO  [neo4j]: CREATE USER ann SET PASSWORD ****** CHANGE NOT REQUIRED")
	run(admin, msgSuccess, "CREATE USER $name SET PASSWORD $password", map[string]any{"name": "bob", "password": "top secret"}, none)
	want("INFO  [neo4j]: CREATE USER $name SET PASSWORD $password {name: 'bob', password: '******'}")
	run(admin, msgFailure, "DROP ROLE nobody", none, none)
	want("ERROR [neo4j]: DROP ROLE nobody: Failed to delete the specified role 'nobody': Role does not exist.")
	run(admin, msgFailure, "CREATE USER c SET PASSWORD 'top secret' NOPE", none, none)
	want("ERROR [neo4j]: CREATE USER c SET PASSWORD ****** NOPE: ******")
	run(admin, msgSuccess, "CREATE (:A)", none, none)
	run(admin, msgSuccess, "RETURN 1 / 0", none, none)
	want()

	ann := login("ann", "top secret", msgSuccess)
	want("INFO  [ann]: logged in")
	run(ann, msgFailure, "CREATE (:B)", none, none)
	want("ERROR [ann]: write query requires writer role")
	run(admin, msgSuccess, "SHOW CURRENT USER", none, map[string]any{"imp_user": "ann"})
	want("INFO  [neo4j:ann]: SHOW CURRENT USER")

	if err := cypher.SetAtStartup("dbms.security.log_successful_authentication=false"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cypher.SetAtStartup("dbms.security.log_successful_authentication=true") })
	login("neo4j", "password", msgSuccess)
	login("neo4j", "secret", msgFailure)
	want("ERROR [neo4j]: failed to log in: invalid principal or credentials")
}

// A server without users has nothing to write.
func TestNoSecurityLogWithoutUsers(t *testing.T) {
	directory := t.TempDir()
	if err := newProtocolServer(t).OpenLogs(directory); err != nil {
		t.Fatal(err)
	}
	if files, _ := filepath.Glob(filepath.Join(directory, "*")); len(files) != 1 || filepath.Base(files[0]) != "query.log" {
		t.Errorf("files %q", files)
	}
}
