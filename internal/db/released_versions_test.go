package db

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// Version 0.1.1 wrote the databases in testdata/0.1.1 with the queries of
// setup.cypher. Every later version opens them and changes nothing in them.
func TestDatabasesOfReleasedVersions(t *testing.T) {
	const released = "testdata/0.1.1/"
	for _, name := range []string{"single.gqlite", "directory.db", "copy.gqlb"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), name)
			if name == "copy.gqlb" {
				path += ".gqlite"
				if err := RestoreArchive(released+name, path); err != nil {
					t.Fatal(err)
				}
			} else {
				copyOf(t, released+name, path)
			}
			for _, opening := range []string{"first", "second"} { // the first one can write the current format
				d, err := Open(path)
				if err != nil {
					t.Fatalf("%s opening: %v", opening, err)
				}
				checkReleasedDatabase(t, d)
				if err := d.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func copyOf(t *testing.T, source, destination string) {
	t.Helper()
	err := filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := filepath.Join(destination, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func checkReleasedDatabase(t *testing.T, d *DB) {
	t.Helper()
	read := func(query string) []any {
		result, err := d.Query(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return result.Rows[0]
	}
	values := map[string]string{
		"null text": `''`, "text": `'Grüße 😀 \'"\\ end'`, "true": `true`, "integer": `-9223372036854775808`, "float": `0.1`, "NaN": `0.0/0.0`, "infinity": `-1.0/0.0`,
		"date": `date('2024-02-29')`, "local time": `localtime('23:59:59.123456789')`, "time": `time('12:00:00+05:30')`, "local datetime": `localdatetime('1900-01-01T00:00:00')`,
		"datetime with offset": `datetime('2024-01-01T00:00:00-08:00')`, "datetime with zone": `datetime('2024-07-01T00:00:00[Europe/Rome]')`, "duration": `duration('P1Y2M3DT4H5M6.789S')`,
		"point 2d": `point({x: 1.5, y: -2})`, "wgs-84": `point({longitude: 12.5, latitude: 41.9})`,
		"integers": `[1, 2, 3]`, "texts": `['a', '']`, "empty": `[]`, "dates": `[date('2024-01-01')]`, "floats": `[1.0, 2.5]`, "booleans": `[true, false]`, "points": `[point({x: 1, y: 2})]`,
		"vector": `vector([1, 2, 3], 3, FLOAT32)`, "vector of integers": `vector([1, -2], 2, INTEGER8)`,
	}
	if got := read("MATCH (n:Value) RETURN count(n)")[0]; got != int64(len(values)) {
		t.Errorf("%v values, want %d", got, len(values))
	}
	for key, value := range values {
		query := fmt.Sprintf("CYPHER 25 MATCH (n:Value {k: '%s'}) RETURN n.v, valueType(n.v), %s, valueType(%[2]s)", key, value)
		row := read(query)
		if cypher.ValueText(row[0]) != cypher.ValueText(row[2]) || row[1] != row[3] {
			t.Errorf("%s: %s %v, want %s %v", key, cypher.ValueText(row[0]), row[1], cypher.ValueText(row[2]), row[3])
		}
	}
	for query, want := range map[string]string{
		"MATCH (n) WHERE NOT n:Value UNWIND labels(n) AS l WITH l ORDER BY l RETURN collect(l)":                                          "[Admin Doc Doc Odd label Person Person Person]",
		"MATCH (n:`Odd label`) RETURN n.`odd key`":                                                                                       "1",
		"MATCH (a)-[r]->(b) WITH a, r, b ORDER BY type(r) RETURN collect(a.name + ' ' + type(r) + ' ' + b.name)":                         "[Ada KNOWS Charles Ada SELF Ada Mary TEACHES Ada]",
		"SHOW INDEXES YIELD name, type, state ORDER BY name RETURN collect(name + ' ' + type + ' ' + state)":                             "[bios FULLTEXT ONLINE docs VECTOR ONLINE gql_lookup_node LOOKUP ONLINE gql_lookup_relationship LOOKUP ONLINE knows_since RANGE ONLINE person_age RANGE ONLINE person_bio TEXT ONLINE person_key RANGE ONLINE person_name RANGE ONLINE person_two RANGE ONLINE value_point POINT ONLINE]",
		"SHOW CONSTRAINTS YIELD name, type, properties ORDER BY name UNWIND properties AS p RETURN collect(name + ' ' + type + ' ' + p)": "[doc_title NODE_PROPERTY_EXISTENCE title doc_type NODE_PROPERTY_TYPE title person_key NODE_KEY name person_key NODE_KEY age person_name UNIQUENESS name]",
		"MATCH (n:Person) WHERE n.age = 44 RETURN n.name":                                                                                "Charles",
		"MATCH (n:Person) WHERE n.bio CONTAINS 'engines' WITH n.name AS name ORDER BY name RETURN collect(name)":                         "[Ada Charles]",
		"CALL db.index.fulltext.queryNodes('bios', 'engines') YIELD node WITH node.name AS name ORDER BY name RETURN collect(name)":      "[Ada Charles]",
		"CALL db.index.vector.queryNodes('docs', 1, [1.0, 0.1, 0.0]) YIELD node RETURN node.title":                                       "one",
		"MATCH ()-[r:KNOWS]->() WHERE r.since = 1833 RETURN r.note":                                                                      "letters",
		"MATCH (n:Gone) RETURN count(n)": "0",
	} {
		if got := fmt.Sprint(read(query)[0]); got != want {
			t.Errorf("%s:\n got %s\nwant %s", query, got, want)
		}
	}
	for _, query := range []string{"CREATE (:Person {name: 'Ada'})", "CREATE (:Doc {title: 1})", "CREATE (:Doc)"} {
		if _, err := d.Query(query); err == nil {
			t.Errorf("%s: a constraint is lost", query)
		}
	}
	mustQuery(t, d, "CREATE (n:Person {name: 'New', bio: 'engines'}) DELETE n")
}
