package boltserver

import (
	"strings"
	"testing"
)

// A transaction can use other databases than the one of its session, and change
// one of them.
func TestUseOfOtherDatabasesInTransactions(t *testing.T) {
	const separateWrites = "Writing to more than one database per transaction is not allowed"
	for _, test := range []struct {
		name, session string
		steps         []string // "query => a part of the result"
		old, new      string   // titles after COMMIT
	}{
		{"read", "old", []string{
			"USE new MATCH (m:Movie) RETURN m.title => Dune",
			"MATCH (m:Movie) RETURN m.title => Metropolis",
			"USE old MATCH (m:Movie) RETURN m.title => Metropolis",
			"USE old MATCH (m:Movie) RETURN m.title AS t UNION USE new MATCH (m:Movie) RETURN m.title AS t => Metropolis, Dune",
		}, "[Metropolis]", "[Dune]"},
		{"union", "old", []string{
			"USE old MATCH (m:Movie) RETURN m.title AS t UNION USE new MATCH (m:Movie) RETURN m.title AS t => Metropolis, Dune",
		}, "[Metropolis]", "[Dune]"},
		{"change before", "old", []string{
			"CREATE (:Movie {title: 'M'}) => ",
			"USE new MATCH (m:Movie) RETURN m.title => Dune",
			"MATCH (m:Movie) RETURN count(*) => 2",
			"CREATE (:Movie {title: 'N'}) => ",
		}, "[M Metropolis N]", "[Dune]"},
		{"change after", "old", []string{
			"USE new MATCH (m:Movie) RETURN m.title => Dune",
			"CREATE (:Movie {title: 'M'}) => ",
		}, "[M Metropolis]", "[Dune]"},
		{"change there", "old", []string{
			"USE new CREATE (:Movie {title: 'A'}) => ",
			"USE new MATCH (m:Movie) RETURN count(*) => 2",
			"MATCH (m:Movie) RETURN count(*) => 1",
		}, "[Metropolis]", "[A Dune]"},
		{"two changes", "old", []string{
			"CREATE (:Movie {title: 'M'}) => ",
			"USE new CREATE (:Movie {title: 'A'}) => " + separateWrites,
		}, "[Metropolis]", "[Dune]"},
		{"two changes, there first", "old", []string{
			"USE new CREATE (:Movie {title: 'A'}) => ",
			"CREATE (:Movie {title: 'M'}) => " + separateWrites,
		}, "[Metropolis]", "[Dune]"},
		{"schema there", "old", []string{
			"USE new CREATE INDEX titles FOR (m:Movie) ON (m.title) => ",
			"USE new SHOW INDEXES YIELD name WHERE name = 'titles' RETURN name => titles",
			"SHOW INDEXES YIELD name WHERE name = 'titles' RETURN count(*) => 0",
			"CREATE INDEX years FOR (m:Movie) ON (m.year) => " + separateWrites,
		}, "[Metropolis]", "[Dune]"},
		{"schema before", "old", []string{
			"CREATE INDEX years FOR (m:Movie) ON (m.year) => ",
			"USE new CREATE INDEX titles FOR (m:Movie) ON (m.title) => " + separateWrites,
		}, "[Metropolis]", "[Dune]"},
		{"system", "system", []string{
			"USE old MATCH (m:Movie) RETURN m.title => Metropolis",
			"USE new CREATE (:Movie {title: 'A'}) => ",
			"USE new SHOW INDEXES YIELD name WHERE name = 'titles' RETURN count(*) => 0",
			"USE old MATCH (m:Movie) RETURN count(*) => 1",
			"USE new MATCH (m:Movie) RETURN count(*) => 2",
		}, "[Metropolis]", "[A Dune]"},
		{"administration after a change there", "system", []string{
			"USE old MATCH (m:Movie) RETURN m.title => Metropolis",
			"USE new CREATE (:Movie {title: 'A'}) => ",
			"SHOW USERS => Tried to execute Administration command after executing Write query",
		}, "[Metropolis]", "[Dune]"},
		{"unknown", "old", []string{"USE nowhere RETURN 1 => Graph not found: nowhere"}, "[Metropolis]", "[Dune]"},
		{"limited user", "old", []string{
			"ann> MATCH (m:Movie) RETURN m.title => Metropolis",
			"USE new MATCH (m:Movie) RETURN m.title => new",
		}, "[Metropolis]", "[Dune]"},
		{"limited user, schema", "old", []string{"ann> USE new SHOW INDEXES YIELD name => new"}, "[Metropolis]", "[Dune]"},
		{"properties of a limited user", "old", []string{
			"bob> MATCH (m:Movie) RETURN m.title, m.year => <nil> 1927",
			"USE new MATCH (m:Movie) RETURN m.title, m.year => Dune <nil>",
			"MATCH (m:Movie) RETURN m.title, m.year => <nil> 1927",
		}, "[Metropolis]", "[Dune]"},
		{"reader", "new", []string{"ann> USE old CREATE (:Movie) => Forbidden"}, "[Metropolis]", "[Dune]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := compositeServer(t)
			var queries []string
			for _, step := range test.steps {
				query, _, _ := strings.Cut(step, " => ")
				queries = append(queries, query)
			}
			query := "BEGIN " + strings.Join(queries, "; ")
			if user, rest := userOf(strings.Join(queries, "; ")); user != "neo4j" {
				query = user + "> BEGIN " + rest
			}
			results := strings.Split(run(test.session, query), "; ")
			if len(results) != len(test.steps) {
				t.Errorf("%d results, want %d", len(results), len(test.steps))
			}
			for i, got := range results[:min(len(results), len(test.steps))] {
				_, want, _ := strings.Cut(test.steps[i], " => ")
				if !strings.Contains(got, want) || want == "" && got != "" {
					t.Errorf("%s\n got %s", test.steps[i], got)
				}
			}
			for database, want := range map[string]string{"old": test.old, "new": test.new} {
				if got := run(database, "MATCH (m:Movie) WITH m.title AS t ORDER BY t RETURN collect(t)"); got != want {
					t.Errorf("%s has %s, want %s", database, got, want)
				}
			}
		})
	}
}
