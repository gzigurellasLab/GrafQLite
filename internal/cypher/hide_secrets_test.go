package cypher

import (
	"reflect"
	"testing"
)

func TestHidePasswords(t *testing.T) {
	for query, want := range map[string]string{
		"CREATE USER ann SET PASSWORD 'abc' CHANGE NOT REQUIRED":        "CREATE USER ann SET PASSWORD ****** CHANGE NOT REQUIRED",
		"create user ann if not exists set plaintext password \"a'b\"":  "create user ann if not exists set plaintext password ******",
		"ALTER CURRENT USER SET PASSWORD FROM 'old one' TO 'new'":       "ALTER CURRENT USER SET PASSWORD FROM ****** TO ******",
		"ALTER USER ann SET AUTH 'native' {SET PASSWORD 'abc'}":         "ALTER USER ann SET AUTH 'native' {SET PASSWORD ******}",
		"CREATE ALIAS a FOR DATABASE b AT 'c' USER d PASSWORD /**/ 'e'": "CREATE ALIAS a FOR DATABASE b AT 'c' USER d PASSWORD /**/ ******",
		"MATCH (n {password: 'a'}) WHERE n.password = 'b' RETURN 'c'":   "MATCH (n {password: 'a'}) WHERE n.password = 'b' RETURN 'c'",
		"@A('b') CREATE USER ann SET PASSWORD 'abc'":                    "@A('b') CREATE USER ann SET PASSWORD ******",
		"SET PASSWORD":             "SET PASSWORD",
		"SET PASSWORD FROM":        "SET PASSWORD FROM",
		"SET PASSWORD FROM 'a'":    "SET PASSWORD FROM ******",
		"SET PASSWORD FROM 'a' TO": "SET PASSWORD FROM ****** TO",
		"RETURN '":                 "RETURN '",
		"CREATE DATABASE a OPTIONS {seedURI: 's3://b/c', seedCredentials: 'd;e'}":   "CREATE DATABASE a OPTIONS {seedURI: 's3://b/c', seedCredentials: ******}",
		"CREATE DATABASE a OPTIONS {`SEEDCREDENTIALS`: 'd;e', seedURI: 's3://b/c'}": "CREATE DATABASE a OPTIONS {`SEEDCREDENTIALS`: ******, seedURI: 's3://b/c'}",
		"CREATE DATABASE a OPTIONS {seedCredentials":                                "CREATE DATABASE a OPTIONS {seedCredentials",
		"ALTER USER ann SET PASSWORD 'a":                                            "******",
	} {
		if got, _ := HidePasswords(query, nil); got != want {
			t.Errorf("%s\n got %s\nwant %s", query, got, want)
		}
	}

	options := map[string]any{"o": map[string]any{"seedURI": "s3://b/c", "seedCredentials": "d;e"}}
	if _, shown := HidePasswords("CREATE DATABASE a OPTIONS $o", options); !reflect.DeepEqual(shown, map[string]any{"o": map[string]any{"seedURI": "s3://b/c", "seedCredentials": "******"}}) {
		t.Errorf("got options %v", shown)
	}
	if options["o"].(map[string]any)["seedCredentials"] != "d;e" {
		t.Error("the options of the command changed")
	}

	parameters := map[string]any{"old": "a", "new": "b", "name": "ann"}
	got, shown := HidePasswords("ALTER CURRENT USER SET PASSWORD FROM $old TO $new", parameters)
	if want := "ALTER CURRENT USER SET PASSWORD FROM $old TO $new"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	if want := (map[string]any{"old": "******", "new": "******", "name": "ann"}); !reflect.DeepEqual(shown, want) {
		t.Errorf("got parameters %v, want %v", shown, want)
	}
	if parameters["old"] != "a" {
		t.Error("the parameters of the query changed")
	}
}
