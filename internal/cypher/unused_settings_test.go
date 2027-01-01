package cypher

import "testing"

func TestUnusedSettings(t *testing.T) {
	want := `Unknown configuration setting "server.bolt.unix_socket"`
	if err := startWith(t, "server.bolt.unix_socket=true"); err == nil || err.Error() != want {
		t.Errorf("got %v\nwant %s", err, want)
	}
	for _, name := range []string{"db.format", "dbms.cypher.infer_schema_parts", "db.index.fulltext.eventually_consistent",
		"dbms.security.key.name", "dbms.security.keystore.password", "dbms.security.keystore.path"} {
		if !UnusedSetting(name) {
			t.Errorf("a server with %s does not start", name)
		}
	}
}
