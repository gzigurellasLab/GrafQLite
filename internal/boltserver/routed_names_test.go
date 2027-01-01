package boltserver

import (
	"strings"
	"testing"
)

// A subquery on another database changes that database, so its new names are
// not looked for in the database of the session.
func TestNewNamesInOtherDatabases(t *testing.T) {
	run := compositeServer(t)
	for _, command := range []string{
		"CREATE ROLE setter", "GRANT ACCESS ON DATABASE * TO setter", "GRANT MATCH {*} ON GRAPH * TO setter",
		"GRANT SET PROPERTY {*} ON GRAPH * TO setter", "CREATE USER sam SET PASSWORD 'password' CHANGE NOT REQUIRED", "GRANT ROLE setter TO sam",
	} {
		if got := run("system", command); got != "" {
			t.Fatal(command, got)
		}
	}
	for query, want := range map[string]string{
		"CALL { USE films.new MATCH (m:Movie) SET m['year'] = 2022 RETURN 1 AS x } RETURN x":                     "1",
		"CALL { USE films.new MATCH (m:Movie) SET m['rare'] = 2022 RETURN 1 AS x } RETURN x":                     "Forbidden",
		"CALL { USE films.new MATCH (m:Movie) WITH m, 'ra' + 're' AS k SET m[k] = 2022 RETURN 1 AS x } RETURN x": "Forbidden",
		"CALL { USE films.new MATCH (m:Movie) WITH m, 'ye' + 'ar' AS k SET m[k] = 2022 RETURN 1 AS x } RETURN x": "1",
	} {
		for _, explicit := range []string{"", "BEGIN "} {
			if got := run("films", "sam> "+explicit+query); !strings.Contains(got, want) {
				t.Errorf("%s%s: %s; want %s", explicit, query, got, want)
			}
		}
	}
}
