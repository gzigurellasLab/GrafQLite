package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestStartWithAConfigurationFileOfNeo4j(t *testing.T) {
	file := filepath.Join(t.TempDir(), "neo4j.conf")
	if err := os.WriteFile(file, []byte(`#********
# The file that comes with Neo4j, with a few changes
#********
server.directories.import=import
#server.directories.data=data

server.bolt.enabled=true
server.https.enabled=false
db.tx_log.rotation.retention_policy=3 days 1G
server.jvm.additional=-XX:+UseG1GC
server.jvm.additional=-XX:+AlwaysPreTouch
server.memory.pagecache.size=512M
db.transaction.timeout = 33s
dbms.security.authentication_providers=\
    native
dbms.security.ldap.authorization.system_password=$(printf 'two words')
db.transaction.concurrent.maximum=7
`), 0o600); err != nil {
		t.Fatal(err)
	}
	server := newTestProcesses(t, 1)[0]
	server.args = []string{"serve-root", server.root, "--port", server.ports[0], "--user", "neo4j", "--password", "secret-of-all", "--config", file, "--expand-commands", "--setting", "db.transaction.concurrent.maximum=8"}
	server.start()
	for name, want := range map[string]string{"db.transaction.timeout": "33s", "db.transaction.concurrent.maximum": "8", "db.tx_log.rotation.retention_policy": "3 days 1G"} {
		if got := server.run("bolt", "system", `SHOW SETTING '`+name+`' YIELD value`); !reflect.DeepEqual(got, []any{want}) {
			t.Errorf("%s is %v, want %s", name, got, want)
		}
	}
	if output := server.output.String(); !strings.Contains(output, "GrafQLite has no use for these settings and ignores them: server.jvm.additional, server.memory.pagecache.size\n") {
		t.Errorf("the output is %s", output)
	}
}

func TestReadConfigurationFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "neo4j.conf")
	for _, test := range []struct {
		name, text string
		mode       os.FileMode
		commands   bool
		want       any // the settings, or the error
	}{
		{"one setting", "a.b = c=d \r\n", 0o644, false, []string{"a.b=c=d"}},
		{"lines that go on", "a=x, \\\n  # no comment\\\n y\nb=\\\\n", 0o644, false, []string{"a=x, # no commenty", `b=\n`}},
		{"Latin-1", "a=caff\xe8", 0o644, false, []string{"a=caffè"}},
		{"UTF-8", "a=caffè", 0o644, false, []string{"a=caffè"}},
		{"no value", "a=b\n\nabc\n", 0o644, false, "line 3: expected NAME=VALUE"},
		{"twice", "a=1\nA=2", 0o644, false, "line 2: a has a value already in line 1"},
		{"a command", "a=$(echo one; echo two)", 0o640, true, []string{"a=one\ntwo"}},
		{"a command that is not allowed", "a=$(echo one)", 0o640, false, "line 1: a has a command, which needs --expand-commands"},
		{"a command in a file of everybody", "a=$(echo one)", 0o644, true, "line 1: others can read the file, so that it cannot have commands: use chmod 640"},
		{"a command that fails", "a=$(exit 3)", 0o600, true, "line 1: the command of a: exit status 3"},
	} {
		if err := os.WriteFile(file, []byte(test.text), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(file, test.mode); err != nil {
			t.Fatal(err)
		}
		var got any
		got, err := readConfiguration(file, test.commands)
		if err != nil {
			got = strings.TrimPrefix(err.Error(), file+", ")
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

func TestFirstDatabaseOfACluster(t *testing.T) {
	servers := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3", "initial.dbms.default_database=movies")
	for _, server := range servers {
		server.start()
	}
	servers[0].waitFor("system", `SHOW DEFAULT DATABASE YIELD name RETURN DISTINCT name`, "movies")
	servers[1].waitFor("system", `SHOW DEFAULT DATABASE YIELD name RETURN DISTINCT name`, "movies")
	for _, server := range servers {
		server.kill()
	}
	for _, server := range servers { // the name stays, without the setting too
		for at, argument := range server.args {
			if strings.HasPrefix(argument, "initial.dbms.default_database=") {
				server.args[at] = "initial.dbms.default_database=books"
			}
		}
		server.start()
	}
	servers[1].waitFor("system", `SHOW DEFAULT DATABASE YIELD name RETURN DISTINCT name`, "movies")
}
