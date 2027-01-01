package cypher

import "testing"

func TestUnusedSettings(t *testing.T) {
	want := `Unknown configuration setting "server.bolt.unix_socket"`
	if err := startWith(t, "server.bolt.unix_socket=true"); err == nil || err.Error() != want {
		t.Errorf("got %v\nwant %s", err, want)
	}
	for _, name := range []string{"db.format", "dbms.cypher.infer_schema_parts", "db.index.fulltext.eventually_consistent",
		"dbms.security.key.name", "dbms.security.keystore.password", "dbms.security.keystore.path",
		"dbms.ssl.policy.backup.enabled", "DBMS.ssl.policy.backup.private_key_password", "server.directories.neo4j_home", "dbms.integrations.cloud_storage.s3.target_throughput_gbps"} {
		if !UnusedSetting(name) {
			t.Errorf("a server with %s does not start", name)
		}
	}
	if UnusedSetting("dbms.ssl.policy.bolt.enabled") || UnusedSetting("dbms.ssl.policy.other.enabled") {
		t.Error("a server ignores the encryption of other connections")
	}
}
