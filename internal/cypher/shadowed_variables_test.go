package cypher

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestShadowedVariablesOfSubqueries(t *testing.T) {
	for query, want := range map[string]string{
		"MATCH (n) CALL () { MATCH (n)--(m) RETURN m } RETURN *":                                    "n 27",
		"MATCH (n) OPTIONAL CALL () { MATCH (n)--(m) RETURN m } RETURN *":                           "n 36",
		"MATCH (n), (m) CALL (m) { MATCH (m)-->(n) RETURN 1 AS o } RETURN o":                        "n 39",
		"MATCH (n), (m) CALL () { MATCH (n)-->(m) RETURN 1 AS o } RETURN o":                         "n 32, m 38",
		"MATCH (n) CALL () { WITH 1 AS n WITH n + 1 AS n RETURN n AS q } RETURN q":                  "n 30",
		"MATCH (n) CALL () { UNWIND [1] AS n RETURN n AS q } RETURN q":                              "n 34",
		"MATCH (n) CALL () { RETURN [n IN [1] | n] AS x } RETURN x":                                 "n 28",
		"MATCH (n) CALL () { MATCH (x) RETURN [(x)-->(n) | n] AS o } RETURN o":                      "n 45",
		"MATCH (n) CALL () { RETURN EXISTS { MATCH (n) } AS o } RETURN o":                           "n 43",
		"MATCH (n) CALL () { MATCH (n) RETURN n AS y UNION MATCH (n) RETURN n AS y } RETURN y":      "n 27, n 57",
		"MATCH (n) CALL () { CALL () { MATCH (n) RETURN 1 AS o } RETURN o } RETURN o":               "n 37",
		"MATCH (n) CALL () { MATCH (n) CALL () { MATCH (n) RETURN 1 AS o } RETURN o } RETURN o":     "n 27, n 47",
		"MATCH (label) CALL () { CALL db.labels() YIELD label RETURN 1 AS o } RETURN o":             "label 47",
		"CYPHER 5 MATCH (n), (m) CALL { WITH m MATCH (m)-->(n) RETURN 1 AS o } RETURN o":            "n 51",
		"MATCH (`a b`) CALL () { MATCH (`a b`) RETURN 1 AS o } RETURN o":                            "a b 31",
		"CYPHER 5 MATCH (n) CALL { WITH n WITH 1 AS o MATCH (n) RETURN o } RETURN o":                "",
		"MATCH (n) CALL (*) { MATCH (n)--(m) RETURN m } RETURN *":                                   "",
		"MATCH (n) CALL (n) { CALL () { MATCH (n) RETURN 1 AS o } RETURN o } RETURN o":              "",
		"MATCH (n) WITH n AS m CALL () { MATCH (n) RETURN 1 AS o } RETURN o":                        "",
		"MATCH (n) CALL () { MATCH (x:n {n: 1})-[:n]->() RETURN {n: x.n, a: x{.n}} AS o } RETURN o": "",
		"CYPHER 25 MATCH (n) RETURN 1 AS o NEXT CALL () { MATCH (n) RETURN 1 AS z } RETURN z":       "",
	} {
		var got []string
		for _, warning := range DeprecationWarnings(mustParse(t, query), "25") {
			status := warning.(map[string]any)
			if status["gql_status"] != "03N60" {
				continue
			}
			record := status["diagnostic_record"].(map[string]any)
			if record["_classification"] != "GENERIC" || record["_severity"] != "INFORMATION" {
				t.Errorf("%s: record %v", query, record)
			}
			text := status["status_description"].(string)
			name := strings.Split(text, "`")[1]
			if strings.Contains(query, "OPTIONAL") != strings.Contains(text, "Use 'OPTIONAL CALL (`"+name+"`)'") {
				t.Errorf("%s: %s", query, text)
			}
			got = append(got, fmt.Sprint(name, " ", record["_position"].(map[string]any)["offset"]))
		}
		if !slices.Equal(got, strings.FieldsFunc(strings.ReplaceAll(want, ", ", ","), func(r rune) bool { return r == ',' })) {
			t.Errorf("%s: got %v, want %s", query, got, want)
		}
	}
}

func TestIndexNameOfVariable(t *testing.T) {
	const search = " MATCH (m) SEARCH m IN (VECTOR INDEX i FOR [1.0] LIMIT 5) "
	for query, want := range map[string]string{
		"WITH 1 AS i" + search + "RETURN m":                                      "`i` in the VECTOR INDEX clause",
		"WITH 1 AS i CALL (*) {" + search + "RETURN m } RETURN m":                "`i` in the VECTOR INDEX clause",
		"WITH 1 AS i RETURN EXISTS {" + search + "} AS found":                    "`i` in the VECTOR INDEX clause",
		"MATCH (i) SEARCH i IN (FULLTEXT INDEX i FOR 'a' LIMIT 5) RETURN 1 AS x": "`i` in the FULLTEXT INDEX clause",
		"WITH 1 AS i CALL () {" + search + "RETURN m } RETURN m":                 "",
		"WITH 1 AS I" + search + "RETURN m":                                      "",
		search + "RETURN m":                                                      "",
		"MATCH (m) SEARCH m IN (FULLTEXT INDEX $i FOR 'a' LIMIT 5) RETURN m":     "",
	} {
		got := ""
		for _, warning := range DeprecationWarnings(mustParse(t, "CYPHER 25 "+query), "25") {
			status := warning.(map[string]any)
			if status["gql_status"] != "03N63" {
				continue
			}
			text, _, _ := strings.Cut(strings.TrimPrefix(status["status_description"].(string), "info: identifier shadowing variable. The identifier "), " has the same")
			got += text
			position := status["diagnostic_record"].(map[string]any)["_position"].(map[string]any)
			if at := int64(strings.Index("CYPHER 25 "+query, "INDEX i") + len("INDEX ")); position["offset"] != at {
				t.Errorf("%s: position %v, want offset %d", query, position, at)
			}
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", query, got, want)
		}
	}
}
