package webserver

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

const typedProperties = `{name: 'Ada', born: date('1815-12-10'), t: localtime('10:00'), at: datetime('2020-01-01T10:00[Europe/Rome]'),
	d: duration('P1D'), w: 1.0, big: 9007199254740993, p: point({x: 1, y: 2}), l: [1.0, 2.5], n: 0.0/0.0, days: [date('2020-01-01')], i: 7}`

// typesOf returns the types and the texts of the properties.
func typesOf(t *testing.T, database *db.DB, match string) string {
	t.Helper()
	result, err := database.Query("MATCH " + match + " UNWIND keys(e) AS k WITH e, k ORDER BY k RETURN collect(k + ' ' + valueType(e[k]) + ' ' + coalesce(toStringOrNull(e[k]), 'of a list'))")
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(result.Rows[0][0])
}

func TestEditsKeepTypes(t *testing.T) {
	database := webDatabase(t, "CREATE (:A "+typedProperties+")-[:R "+typedProperties+"]->(:B)")
	// What a browser sends after its own JSON.parse and JSON.stringify.
	same := `"born": "1815-12-10", "t": "10:00:00", "at": "2020-01-01T10:00:00+01:00[Europe/Rome]", "d": "P1D", "w": 1,
		"big": 9007199254740992, "p": "point({x: 1.0, y: 2.0, crs: 'cartesian'})", "l": [1, 2.5], "n": "NaN", "days": ["2020-01-01"], "i": 7`
	for match, request := range map[string]string{
		"(e:A)":        `/api/nodes/0 {"labels": ["A"], "properties": {%s}}`,
		"()-[e:R]->()": `/api/relationships/0 {"properties": {%s}}`,
	} {
		path, body, _ := strings.Cut(request, " ")
		before := typesOf(t, database, match)
		if got := answer(t, database, "PATCH", path, fmt.Sprintf(body, `"name": "Ada L.", `+same)); !strings.Contains(got, `"ok":true`) {
			t.Fatal(got)
		}
		if got, want := typesOf(t, database, match), strings.Replace(before, "Ada", "Ada L.", 1); got != want {
			t.Errorf("%s:\n got %s\nwant %s", match, got, want)
		}
		changed := `"born": "1815-12-11", "w": 2, "l": [1, 2, 3], "n": 3, "days": ["2020-01-01", "2021-01-01"], "i": 8.5, "big": 5, "d": "one day", "at": "2021-01-01T10:00Z", "new": 1`
		if got := answer(t, database, "PATCH", path, fmt.Sprintf(body, changed)); !strings.Contains(got, `"ok":true`) {
			t.Fatal(got)
		}
		got := typesOf(t, database, match)
		for _, want := range []string{"born DATE NOT NULL 1815-12-11", "w FLOAT NOT NULL 2.0", "l LIST<FLOAT NOT NULL> NOT NULL", "n FLOAT NOT NULL 3.0", "days LIST<DATE NOT NULL> NOT NULL",
			"i FLOAT NOT NULL 8.5", "big INTEGER NOT NULL 5", "d STRING NOT NULL one day", "at ZONED DATETIME NOT NULL 2021-01-01T10:00:00Z", "new INTEGER NOT NULL 1"} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %s in %s", match, want, got)
			}
		}
		if strings.Contains(got, "name") {
			t.Errorf("%s: a property that the request leaves out stays: %s", match, got)
		}
	}
}
