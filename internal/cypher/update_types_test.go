package cypher

import (
	"errors"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestUpdatesWithWrongTypes(t *testing.T) {
	const properties = "Map, Node, Relationship, Point, Duration, Date, Time, LocalTime, LocalDateTime or DateTime"
	for text, want := range map[string]string{
		"MATCH (n:A) SET n[1] = 2":                 "SyntaxError node or relationship property key must be given as String, but was Integer",
		"MATCH (n:A) SET n[[1]] = 2":               "SyntaxError node or relationship property key must be given as String, but was List<Integer>",
		"MATCH (n:A) SET n[n] = 2":                 "SyntaxError node or relationship property key must be given as String, but was Node",
		"MATCH (n:A) REMOVE n[true]":               "SyntaxError node or relationship property key must be given as String, but was Boolean",
		"MATCH (n:A) SET n[null] = 2":              "SyntaxError Null is not a valid token name",
		"MATCH (n:A) REMOVE n['']":                 "SyntaxError '' is not a valid token name",
		"MATCH (n:A) SET n.`` = 2":                 "SyntaxError '' is not a valid token name",
		"MATCH (n:A) REMOVE n.``":                  "SyntaxError '' is not a valid token name",
		"MATCH (n:A) WITH n, '' AS e SET n[e] = 1": "TokenNameError '' is not a valid token name",
		"MATCH (n:A) SET n[n.k] = 1":               "TypeError Expected Long(1) to be a STRING",
		"MATCH (n:A) REMOVE n[n.k]":                "TypeError Expected Long(1) to be a STRING",
		"MATCH (n:A) REMOVE n[n.none]":             "TypeError Expected NO_VALUE to be a STRING",
		"WITH 1 AS n SET n.a = 1":                  "SyntaxError expected " + properties + " but was Integer",
		"WITH 1 AS n REMOVE n.a":                   "SyntaxError expected " + properties + " but was Integer",
		"WITH 'a' AS n SET n['a'] = 1":             "SyntaxError expected Map, Node or Relationship but was String",
		"WITH [1] AS n SET n.a = 1":                "SyntaxError expected " + properties + " but was List<Integer>",
		"WITH [1] AS n SET n['a'] = 1":             "SyntaxError list index must be given as Integer, but was String",
		"MATCH p = (:A) SET p.a = 1":               "SyntaxError expected " + properties + " but was Path",
		"MATCH (n:A) SET (COUNT { (n) }).a = 1":    "SyntaxError expected " + properties + " but was Integer",
		"MATCH (n:A) SET (EXISTS { (n) }).a = 1":   "SyntaxError expected " + properties + " but was Boolean",
		"WITH {a: 1} AS n SET n.a = 1":             "SyntaxError expected Node or Relationship but was Map",
		"WITH {a: 1} AS n REMOVE n['a']":           "SyntaxError expected Node or Relationship but was Map",
		"WITH {a: 1} AS n REMOVE n.a":              "ArgumentError should have been a node or a relationship, but got Map{a -> Long(1)}",
		"WITH date() AS n SET n.a = 1":             "SyntaxError expected Node or Relationship but was Date",
		"UNWIND [1, 'a'] AS n SET n.a = 1":         "ArgumentError should have been a node or a relationship",
		"UNWIND [1, 'a'] AS n REMOVE n['a']":       "ArgumentError should have been a node or a relationship",
		"UNWIND [1, 'a'] AS n SET n += {a: 1}":     "ArgumentError should have been a node or a relationship",
		"UNWIND [1, 'a'] AS n SET n = {a: 1}":      "ArgumentError should have been a node or a relationship",
		"MATCH (n:A) SET n.k.b = 1":                "SyntaxError expected Node or Relationship but was Boolean, Float, Integer, Number",
		"MATCH (n:A) REMOVE n.k.b":                 "ArgumentError should have been a node or a relationship",
		"WITH 1 AS n SET n += {a: 1}":              "SyntaxError expected Node or Relationship but was Integer",
		"WITH 1 AS n SET n = {a: 1}":               "SyntaxError expected Node or Relationship but was Integer",
		"MATCH (n:A) SET n += 1":                   "SyntaxError expected Map, Node or Relationship but was Integer",
		"MATCH (n:A) SET n = 'a'":                  "SyntaxError expected Map, Node or Relationship but was String",
		"MATCH (n:A) SET n = null":                 "TypeError Expected a map",
		"MATCH (n:A) SET n += n.k":                 "TypeError Expected a map",
		"WITH 1 AS n SET n:A":                      "SyntaxError expected Node but was Integer",
		"WITH 1 AS n REMOVE n:A":                   "SyntaxError expected Node but was Integer",
		"MATCH (:A)-[r]->() SET r:B":               "SyntaxError expected Node but was Relationship",
		"MATCH (:A)-[r]->() REMOVE r:B":            "SyntaxError expected Node but was Relationship",
		"UNWIND [1, 'a'] AS n SET n:A":             "TypeError Expected Long(1) to be a NODE",
		"UNWIND [1, 'a'] AS n REMOVE n:A":          "TypeError Expected Long(1) to be a NODE",
		"MERGE (n:A {k: 1}) ON MATCH SET n[1] = 2": "SyntaxError node or relationship property key must be given as String",
		"MERGE (n:N) ON CREATE SET n = 1":          "SyntaxError expected Map, Node or Relationship but was Integer",
		"MATCH (n:Missing) SET n = 1":              "SyntaxError expected Map, Node or Relationship but was Integer",
		"MATCH (n:A) SET n.k = [n]":                "TypeError Property values can only be of primitive types",
		"WITH null AS n SET n.a = 1, n:B, n += {}": "",
		"WITH null AS n REMOVE n.a, n['a'], n:B":   "",
		"MATCH (n:A)-[r]->(m) SET n += r, m = r":   "",
		"UNWIND [null] AS n SET n.a = 1":           "",
		"MATCH (n:A) UNWIND [n] AS m SET m.a = 1":  "",
		"MATCH p = (:A) SET (nodes(p)[0]).a = 1":   "",
	} {
		g := graph.New()
		if _, err := Exec(g, mustParse(t, "CREATE (:A {k: 1})-[:R {x: 1}]->(:B)")); err != nil {
			t.Fatal(err)
		}
		query, err := Parse(text)
		if err == nil {
			_, err = Exec(g, query)
		}
		checkErrorKind(t, text, err, want)
	}
}

// checkErrorKind compares an error with "<kind> <part of the message>".
func checkErrorKind(t *testing.T, text string, err error, want string) {
	t.Helper()
	if want == "" {
		if err != nil {
			t.Errorf("%s: %v", text, err)
		}
		return
	}
	if err == nil {
		t.Errorf("%s: no error, want %s", text, want)
		return
	}
	kind := ""
	var syntax *SyntaxError
	var typ *TypeError
	var argument *ArgumentError
	var token *TokenNameError
	switch {
	case errors.As(err, &syntax):
		kind = "SyntaxError"
	case errors.As(err, &typ):
		kind = "TypeError"
	case errors.As(err, &argument):
		kind = "ArgumentError"
	case errors.As(err, &token):
		kind = "TokenNameError"
	}
	wantKind, message, _ := strings.Cut(want, " ")
	if kind != wantKind || !strings.Contains(err.Error(), message) {
		t.Errorf("%s: %s %v, want %s", text, kind, err, want)
	}
}
