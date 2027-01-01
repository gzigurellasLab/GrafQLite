package db

import (
	"fmt"
	"strings"
	"testing"
)

// The MATCH of a SEARCH decides which elements are searched, as since Neo4j
// 2026.12.
func TestSearchOnlyWhatMatches(t *testing.T) {
	d := openTestDB(t)
	for _, query := range []string{
		`CREATE (:Movie {title: 'Aladdin', released: date('1992-11-08')}),
			(:Movie {title: 'Cinderella', embedding: [1.0, 3.0, 4.0], released: date('1950-02-15')}),
			(f:Movie:Favorite {title: 'Frozen', embedding: [1.0, 3.0, 3.0], released: date('2013-11-10')}),
			(:Movie {title: 'Lilo', embedding: [1.0, 1.0, 3.0], released: date('2002-06-16')}),
			(l:Movie:Favorite {title: 'Lion King', embedding: [2.0, 5.0, 2.0], released: date('1994-06-12')}),
			(m:Movie:Favorite {title: 'Mulan', embedding: [2.0, 3.0, 3.0], released: date('1998-06-05')}),
			(:Movie {title: 'Snow White', embedding: [1.0, 2.0, 3.0], released: date('1937-12-21')}),
			(ann:User {name: 'Ann', taste: [2.0, 5.0, 2.0]})-[:LIKES {text: 'great songs'}]->(l),
			(bob:User {name: 'Bob', taste: [1.0, 2.0, 3.0]})-[:LIKES {text: 'great snow'}]->(f),
			(bob)-[:LIKES {text: 'songs'}]->(m), (bob)-[:LIKES {text: 'great'}]->(l), (ann)-[:KNOWS]->(bob)`,
		`CREATE VECTOR INDEX plots FOR (m:Movie) ON (m.embedding) OPTIONS {indexConfig: {` + "`vector.dimensions`: 3, `vector.similarity_function`: 'cosine'}}",
		`CREATE FULLTEXT INDEX titles FOR (m:Movie) ON EACH [m.title]`,
		`CREATE FULLTEXT INDEX texts FOR ()-[r:LIKES]-() ON EACH [r.text]`,
		`CALL db.awaitIndexes()`,
	} {
		mustQuery(t, d, query)
	}
	search := func(limit int) string {
		return fmt.Sprintf(" SEARCH m IN (VECTOR INDEX plots FOR [1, 2, 3] LIMIT %d) ", limit)
	}
	for query, want := range map[string]string{
		"MATCH (m:Movie)" + search(4) + "RETURN m.title":                                                                                        "Snow White, Cinderella, Frozen, Mulan",
		"MATCH (m:Movie&Favorite)" + search(4) + "RETURN m.title":                                                                               "Frozen, Mulan, Lion King",
		"MATCH (m:Movie {released: date('1994-06-12')})" + search(1) + "RETURN m.title":                                                         "Lion King",
		"MATCH (m:Movie) WHERE m.released > date('1990')" + search(4) + "RETURN m.title":                                                        "Frozen, Mulan, Lilo, Lion King",
		"MATCH (m:Movie)" + search(4) + "WHERE m.released > date('1990') RETURN m.title":                                                        "Frozen, Mulan, Lilo, Lion King",
		"MATCH (m:Movie WHERE m.title STARTS WITH 'L')" + search(1) + "RETURN m.title":                                                          "Lilo",
		"MATCH (m:Movie)" + strings.Replace(search(2), ") ", ") SCORE AS s ", 1) + "WHERE s < 0.995 AND m.title <> 'Snow White' RETURN m.title": "Frozen",
		"OPTIONAL MATCH (m:Movie {title: 'Lion King'})" + search(1) + "RETURN m.title":                                                          "Lion King",
		"OPTIONAL MATCH (m:Movie {title: 'Aladdin'})" + search(1) + "RETURN m.title":                                                            "<nil>",
		"OPTIONAL MATCH (m:Movie)" + search(3) + "WHERE m.title = 'Lion King' RETURN m.title":                                                   "Lion King",
		// Patterns with more than the searched element.
		"MATCH (u:User)-[l:LIKES]->(m:Movie)" + search(2) + "RETURN u.name + ' ' + m.title":                                  "Bob Frozen, Bob Mulan",
		"MATCH (u:User)-[:LIKES]->(m:Movie)" + search(3) + "RETURN u.name + ' ' + m.title":                                   "Bob Frozen, Bob Mulan, Ann Lion King, Bob Lion King",
		"MATCH p = (:User {name: 'Ann'})-[:KNOWS]->()-[:LIKES]->(m)" + search(1) + "RETURN length(p) + ' ' + m.title":        "2 Frozen",
		"MATCH (:User {name: 'Ann'})-[*1..2]->(m:Movie)" + search(2) + "RETURN m.title":                                      "Frozen, Mulan",
		"MATCH (:User {name: 'Ann'})-->+(m:Movie)" + search(1) + "RETURN m.title":                                            "Frozen",
		"MATCH (u:User), (m:Favorite) WHERE NOT (u)-[:LIKES]->(m)" + search(1) + "RETURN u.name + ' ' + m.title":             "Ann Frozen",
		"UNWIND ['Ann', 'Bob'] AS name MATCH ({name: name})-[:LIKES]->(m:Movie)" + search(1) + "RETURN name + ' ' + m.title": "Ann Lion King, Bob Frozen",
		// The vector can come from the pattern: one search for each of them.
		"MATCH (u:User), (m:Movie) SEARCH m IN (VECTOR INDEX plots FOR u.taste LIMIT 2) RETURN u.name + ' ' + m.title": "Ann Lion King, Ann Mulan, Bob Snow White, Bob Cinderella",
		// Full-text indexes.
		"MATCH (:User {name: 'Bob'})-[r:LIKES]->() SEARCH r IN (FULLTEXT INDEX texts FOR 'songs' LIMIT 1) RETURN r.text": "songs",
		"MATCH (:User {name: 'Ann'})-[r]->() SEARCH r IN (FULLTEXT INDEX texts FOR 'songs' LIMIT 1) RETURN r.text":       "great songs",
		"MATCH (m:!Favorite) SEARCH m IN (FULLTEXT INDEX titles FOR 'lion OR snow' LIMIT 1) RETURN m.title":              "Snow White",
		"MATCH (m) SEARCH m IN (FULLTEXT INDEX titles FOR 'lion OR snow' SKIP 2 LIMIT 1) RETURN m.title":                 "",
	} {
		var got []string
		for _, values := range rowsOf(t, d, "CYPHER 25 "+query) {
			got = append(got, fmt.Sprint(values...))
		}
		if text := strings.Join(got, ", "); text != want {
			t.Errorf("%s\n got %s\nwant %s", query, text, want)
		}
	}
}
