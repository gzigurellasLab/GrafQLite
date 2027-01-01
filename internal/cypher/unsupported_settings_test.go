package cypher

import "testing"

func TestSettingsThatGrafQLiteCannotFollow(t *testing.T) {
	for setting, want := range map[string]string{
		"server.bolt.unix_socket_enabled=true": `GrafQLite does not support the setting "server.bolt.unix_socket_enabled"`,
		"dbms.security.keystore.path=/keys":    `GrafQLite does not support the setting "dbms.security.keystore.path"`,
		"server.bolt.unix_socket=true":         `Unknown configuration setting "server.bolt.unix_socket"`,
	} {
		if err := startWith(t, setting); err == nil || err.Error() != want {
			t.Errorf("%s\n got %v\nwant %s", setting, err, want)
		}
	}
	for _, name := range []string{"db.format", "dbms.cypher.infer_schema_parts", "db.index.fulltext.eventually_consistent"} {
		if !UnusedSetting(name) {
			t.Errorf("a server with %s does not start", name)
		}
	}
}
