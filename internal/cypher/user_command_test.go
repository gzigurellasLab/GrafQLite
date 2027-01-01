package cypher

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func TestUserCommands(t *testing.T) {
	yes, no := true, false
	same := func(a, b *bool) bool { return a == b || a != nil && b != nil && *a == *b }
	for query, want := range map[string]UserCommand{
		"CREATE USER ann SET PASSWORD 'secret12'":                                                                                {Verb: "CREATE"},
		"CREATE USER ann SET PASSWORD 'secret12' CHANGE NOT REQUIRED":                                                            {Verb: "CREATE", ChangeRequired: &no},
		"CREATE OR REPLACE USER ann SET AUTH PROVIDER 'native' {SET PASSWORD CHANGE REQUIRED SET ENCRYPTED PASSWORD 'secret12'}": {Verb: "CREATE", Replace: true, ChangeRequired: &yes, Encrypted: true, NativeAuth: true},
		"CREATE USER ann IF NOT EXISTS SET HOME DATABASE db.one SET PLAINTEXT PASSWORD \"secret12\" SET STATUS SUSPENDED":        {Verb: "CREATE", Conditional: true, Suspended: &yes, HomeDatabase: &CommandText{text: "db.one"}},
		"ALTER USER ann\nIF EXISTS // note\nSET STATUS ACTIVE SET PASSWORD 'secret12';":                                          {Verb: "ALTER", Conditional: true, Suspended: &no},
		"ALTER CURRENT USER SET PASSWORD FROM 'old' TO 'secret12'":                                                               {Verb: "ALTER CURRENT"},
	} {
		got, err := ParseUserCommand(query)
		if err != nil || got == nil {
			t.Errorf("%s: %v, %v", query, got, err)
			continue
		}
		if got.Verb != want.Verb || got.Replace != want.Replace || got.Conditional != want.Conditional || got.Encrypted != want.Encrypted ||
			got.NativeAuth != want.NativeAuth || !same(got.ChangeRequired, want.ChangeRequired) || !same(got.Suspended, want.Suspended) {
			t.Errorf("%s = %+v", query, got)
		}
		if password, err := got.Password.Value(nil); password != "secret12" || err != nil {
			t.Errorf("%s: password %q, %v", query, password, err)
		}
		if want.HomeDatabase != nil && (got.HomeDatabase == nil || *got.HomeDatabase != *want.HomeDatabase) {
			t.Errorf("%s: home database %v", query, got.HomeDatabase)
		}
	}
	for _, query := range []string{"CREATE user = (a)-->(b)", "CREATE (user)", "CREATE ROLE user", "ALTER DATABASE a SET ACCESS READ ONLY", "SHOW USERS"} {
		if got, err := ParseUserCommand(query); got != nil || err != nil {
			t.Errorf("%s: %+v, %v", query, got, err)
		}
	}
}

func TestUserCommandChanges(t *testing.T) {
	command, err := ParseUserCommand("ALTER USER $who REMOVE AUTH 'oidc-a' REMOVE AUTH PROVIDERS ['oidc-b', 'x'] REMOVE ALL TAGS ADD TAG $tags SET TAGS ['REMOVE TAGS', toLower('SET TAG')] SET AUTH 'oidc-c' {SET ID $id}")
	if err != nil {
		t.Fatal(err)
	}
	params := Params{"who": "ann", "tags": []any{"one"}, "id": "subject"}
	name, _ := command.Names[0].Value(params)
	id, _ := command.Auth[0].ID.Value(params)
	if name != "ann" || command.Auth[0].Provider != "oidc-c" || id != "subject" {
		t.Errorf("name %q, auth %q with %q", name, command.Auth[0].Provider, id)
	}
	removed, err := command.RemovedAuth(params)
	if got := ValueText(removed); got != `List{String("oidc-a"), List{String("oidc-b"), String("x")}}` || err != nil {
		t.Errorf("removed %s, %v", got, err)
	}
	var tags []string
	for _, clause := range command.Tags {
		value, err := clause.Values(params)
		if err != nil {
			t.Fatal(err)
		}
		tags = append(tags, clause.Verb+" "+ValueText(value))
	}
	want := `REMOVE ALL List{}; ADD List{String("one")}; SET List{String("REMOVE TAGS"), String("set tag")}`
	if got := strings.Join(tags, "; "); got != want {
		t.Errorf("tags %s; want %s", got, want)
	}
}

// The texts, places and codes are those of Neo4j 2026.11.
func TestWrongUserCommands(t *testing.T) {
	const settings = "'AUTH', 'HOME DATABASE', 'ENCRYPTED', 'PASSWORD', 'PLAINTEXT', 'STATUS', 'TAG' or 'TAGS'"
	for _, test := range []struct {
		query, message string
		offset         int
		status         string
	}{
		{"CREATE USER t", "Invalid input '': expected 'IF NOT EXISTS' or 'SET'", 13, "42I06"},
		{"CREATE USER t SET", "Invalid input '': expected " + settings, 17, "42I06"},
		{"CREATE USER t IF EXISTS SET PASSWORD 'a'", "Invalid input 'EXISTS': expected 'NOT EXISTS'", 17, "42I06"},
		{"CREATE USER t SET PASSWORD abc", "Invalid input 'abc': expected a parameter, a string or 'CHANGE'", 27, "42I06"},
		{"CREATE USER t SET PASSWORD 'a' SET PASSWORD 'b'", "Duplicate `SET PASSWORD` clause.", 35, "42N19"},
		{"CREATE USER t SET PASSWORD 'a' CHANGE", "Invalid input '': expected 'NOT' or 'REQUIRED'", 37, "42I06"},
		{"CREATE USER t SET PASSWORD 'a' CHANGE REQUIRED SET PASSWORD CHANGE REQUIRED", "Duplicate `SET PASSWORD CHANGE [NOT] REQUIRED` clause.", 60, "42N19"},
		{"CREATE USER t SET PASSWORD CHANGE REQUIRED", "Clause `SET PASSWORD` is mandatory for auth provider `native`.", 27, "42N97"},
		{"CREATE USER t SET PASSWORD CHANGE REQUIRED CHANGE REQUIRED", "Invalid input 'CHANGE': expected 'SET' or <EOF>", 43, "42I06"},
		{"CREATE USER t SET STATUS ACTIVE SET STATUS SUSPENDED", "Duplicate SET STATUS {SUSPENDED|ACTIVE} clause", 36, "42N19"},
		{"CREATE USER t SET STATUS FOO", "Invalid input 'FOO': expected 'ACTIVE' or 'SUSPENDED'", 25, "42I06"},
		{"CREATE USER t SET HOME DATABASE a SET HOME DATABASE b", "Duplicate SET HOME DATABASE clause", 38, "42N19"},
		{"CREATE USER t SET HOME DATABASE 'x'", "Invalid input ''x'': expected a database name or a parameter", 32, "42I06"},
		{"CREATE USER t SET AUTH native {SET PASSWORD 'a'}", "Invalid input 'native': expected a string", 23, "42I06"},
		{"CREATE USER t SET AUTH '' {SET ID 'a'}", "Invalid input. Auth provider is not allowed to be an empty string.", 18, "22NB6"},
		{"CREATE USER t SET AUTH 'native' SET PASSWORD 'a'", "Invalid input 'SET': expected '{'", 32, "42I06"},
		{"CREATE USER t SET AUTH 'native' {}", "Invalid input '}': expected 'SET'", 33, "42I06"},
		{"CREATE USER t SET AUTH 'native' {SET PASSWORD 'a' SET ID 'x'}", "Auth provider `native` does not allow `SET ID` clause.", 54, "22N04"},
		{"CREATE USER t SET AUTH 'native' {SET FOO 'a'}", "Invalid input 'FOO': expected 'ENCRYPTED', 'ID', 'PASSWORD' or 'PLAINTEXT'", 37, "42I06"},
		{"CREATE USER t SET AUTH 'native' {SET PASSWORD CHANGE REQUIRED}", "Clause `SET PASSWORD` is mandatory for auth provider `native`.", 18, "42N97"},
		{"CREATE USER t SET AUTH 'foo' {SET PASSWORD 'a'}", "Clause `SET ID` is mandatory for auth provider `foo`.", 18, "42N97"},
		{"CREATE USER t SET AUTH 'foo' {SET ID 'a' SET ID 'b'}", "Duplicate `SET ID` clause.", 45, "42N19"},
		{"CREATE USER t SET AUTH 'foo' {SET ID 'a'} SET AUTH 'foo' {SET ID 'b'}", "Duplicate `SET AUTH 'foo'` clause.", 46, "42N19"},
		{"CREATE USER t SET TAG 'a' SET TAGS 'b'", "Duplicate SET TAGS clause", 30, "42N19"},
		{"CREATE USER t SET TAGS 'b'", "No auth given for user.", 0, "22N06"},
		{"CREATE USER t ADD TAGS 'b'", "Invalid input 'ADD': expected 'IF NOT EXISTS' or 'SET'", 14, "42I06"},
		{"CREATE USER t, u SET PASSWORD 'a'", "Invalid input ',': expected 'IF NOT EXISTS' or 'SET'", 13, "42I06"},
		{"CREATE OR REPLACE USER t IF NOT EXISTS SET PASSWORD 'a'", "Failed to create the specified user 't': cannot have both `OR REPLACE` and `IF NOT EXISTS`.", 0, "42N14"},
		{"ALTER USER t", "`ALTER USER` requires at least one clause.", 0, "42N94"},
		{"ALTER USER t FOO", "Invalid input 'FOO': expected 'ADD', 'IF EXISTS', 'REMOVE', 'SET' or <EOF>", 13, "42I06"},
		{"ALTER USER t REMOVE", "Invalid input '': expected 'AUTH', 'ALL AUTH', 'HOME DATABASE', 'TAG' or 'TAGS'", 19, "42I06"},
		{"ALTER USER t REMOVE ALL", "Invalid input '': expected 'AUTH', 'TAG' or 'TAGS'", 23, "42I06"},
		{"ALTER USER t ADD", "Invalid input '': expected 'TAG' or 'TAGS'", 16, "42I06"},
		{"ALTER USER t REMOVE AUTH 5", "Invalid input '5': expected a parameter, a string, 'PROVIDER', 'PROVIDERS' or '['", 25, "42I06"},
		{"ALTER USER t REMOVE AUTH []", "Expected a non-empty String, non-empty List of non-empty Strings, or Parameter.", 25, "22N04"},
		{"ALTER USER t REMOVE TAGS ''", "Expected a non-empty String, List of non-empty Strings, or Parameter.", 25, "22N04"},
		{"ALTER USER t SET TAGS 5", "Invalid input '5': expected a parameter, a string or '['", 22, "42I06"},
		{"CREATE USER 't' SET PASSWORD 'a'", "Invalid input ''t'': expected a graph pattern, a parameter or an identifier", 12, "42I06"},
		{"ALTER USER t SET AUTH 'native' {SET PASSWORD CHANGE NOT REQUIRED} SET PASSWORD 'a'", "Cannot combine old and new auth syntax for the same auth provider.", 70, "42N92"},
		{"ALTER USERS t, u SET STATUS ACTIVE", "Invalid input 'STATUS': expected 'TAG' or 'TAGS'", 21, "42I06"},
		{"ALTER USERS t, u SET TAGS 'a' REMOVE TAGS 'b'", "Invalid input 'REMOVE': expected 'SET' or <EOF>", 30, "42I06"},
		{"ALTER CURRENT USER SET PASSWORD 'a'", "Invalid input ''a'': expected 'FROM'", 32, "42I06"},
		{"ALTER CURRENT USER SET PASSWORD FROM 'a'", "Invalid input '': expected 'TO'", 40, "42I06"},
	} {
		_, err := ParseUserCommand(test.query)
		if err == nil || strings.TrimPrefix(err.Error(), "cypher: ") != test.message {
			t.Errorf("%s: %v; want %s", test.query, err, test.message)
			continue
		}
		if _, at := ErrorPlace(err, test.query); at == nil || at["offset"] != test.offset && at["offset"] != int64(test.offset) {
			t.Errorf("%s: at %v; want %d", test.query, at, test.offset)
		}
		status := gqlstatus.Of(err)
		for status != nil && status.Code != test.status {
			status = status.Cause
		}
		if status == nil || strings.Contains(status.Message, "%") {
			t.Errorf("%s: status %+v; want %s", test.query, gqlstatus.Of(err), test.status)
		}
	}
}
