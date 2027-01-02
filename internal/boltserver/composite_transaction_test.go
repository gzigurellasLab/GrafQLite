package boltserver

import (
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A transaction on a composite database reads any of its graphs, sees its own
// changes, and can change one graph.
func TestTransactionsOnCompositeDatabases(t *testing.T) {
	run := compositeServer(t)
	const separateWrites = "Writing to more than one database per transaction is not allowed"
	for _, test := range []struct {
		name  string
		steps []string // "query => a part of the result"
		new   string   // titles in films.new after COMMIT, from a clean start
	}{
		{"reads", []string{
			"RETURN 1 AS one => 1",
			"USE films.old MATCH (m:Movie) RETURN m.title => Metropolis",
			"CALL { USE films.new MATCH (m:Movie) RETURN m.title AS t } RETURN t => Dune",
			"USE films.old MATCH (m:Movie) RETURN m.title AS t UNION USE films.new MATCH (m:Movie) RETURN m.title AS t => Metropolis, Dune",
			"UNWIND graph.names() AS g CALL (g) { USE graph.byName(g) MATCH (m:Movie) RETURN m.title AS t } RETURN t ORDER BY t => Dune, Metropolis",
			"RETURN COUNT { USE films.old MATCH (m:Movie) } AS n => 1",
			"USE films RETURN 1 AS x => 1",
		}, "[Dune]"},
		{"one written graph", []string{
			"USE films.new CREATE (:Movie {title: 'Dune 2'}) => ",
			"USE films.new MATCH (m:Movie) RETURN count(*) => 2",
			"CALL { USE films.new CREATE (m:Movie {title: 'Dune 3'}) RETURN m.title AS t } RETURN t => Dune 3",
			"UNWIND [4, 5] AS i CALL (i) { USE films.new CREATE (m:Movie {title: 'Dune ' + i}) RETURN m.title AS t } RETURN t => Dune 4, Dune 5",
			"CALL { USE films.new MATCH (m:Movie) RETURN count(*) AS n } RETURN n => 5",
			"USE films.old MATCH (m:Movie) RETURN count(*) => 1",
		}, "[Dune Dune 2 Dune 3 Dune 4 Dune 5]"},
		{"two written graphs", []string{
			"USE films.new CREATE (:Movie {title: 'Dune 2'}) => ",
			"USE films.old CREATE (:Movie {title: 'M'}) => " + separateWrites,
		}, "[Dune]"},
		{"two written graphs in a query", []string{
			"CALL { USE films.new CREATE (:Movie {title: 'Dune 2'}) } CALL { USE films.old CREATE (:Movie {title: 'M'}) } => " + separateWrites,
		}, "[Dune]"},
		{"nested", []string{
			"USE films.new CREATE (m:Movie {title: 'A'}) WITH m CALL (m) { USE films.old MATCH (o:Movie) RETURN o.title AS o } RETURN o => Metropolis",
			"USE films.new MATCH (m:Movie) RETURN count(*) => 2",
		}, "[A Dune]"},
		{"composite database itself", []string{
			"MATCH (m:Movie) RETURN count(*) => 0",
			"CREATE (:Movie) => A composite database stores no data",
		}, "[Dune]"},
		{"schema", []string{
			"USE films.new CREATE INDEX titles FOR (m:Movie) ON (m.title) => ",
			"USE films.new SHOW INDEXES YIELD name WHERE name = 'titles' RETURN name => titles",
			"USE films.new DROP INDEX titles => ",
		}, "[Dune]"},
		{"procedures", []string{
			"USE films.old CALL db.checkpoint() YIELD success RETURN success => true",
			"CALL { USE films.old CALL db.checkpoint() YIELD success RETURN success AS s } RETURN s => true",
			"CALL { USE films.old CALL db.info() YIELD name RETURN name AS n } RETURN n => old",
		}, "[Dune]"},
		{"other database", []string{"USE neo4j RETURN 1 => 1"}, "[Dune]"},
		{"administration", []string{"SHOW DATABASES YIELD name, type WHERE type = 'composite' RETURN name => films"}, "[Dune]"},
		{"in transactions", []string{"UNWIND [1] AS i CALL (i) { USE films.new CREATE (:X) } IN TRANSACTIONS => implicit transaction"}, "[Dune]"},
		{"limited user", []string{
			"ann> USE films.old MATCH (m:Movie) RETURN m.title => Metropolis",
			"USE films.new MATCH (m:Movie) RETURN m.title => films.new",
		}, "[Dune]"},
		{"limited user, indexes", []string{"ann> USE films.new SHOW INDEXES YIELD name => films.new"}, "[Dune]"},
		{"limited user, constraints", []string{"ann> USE films.new SHOW CONSTRAINTS YIELD name => films.new"}, "[Dune]"},
		{"schema of the composite database", []string{"CREATE INDEX titles FOR (m:Movie) ON (m.title) => A composite database stores no data"}, "[Dune]"},
		{"properties of a limited user", []string{
			"bob> USE films.old MATCH (m:Movie) RETURN m.title, m.year => <nil> 1927",
			"USE films.new MATCH (m:Movie) RETURN m.title, m.year => Dune <nil>",
			"USE films.old MATCH (m:Movie) RETURN m.year AS a UNION USE films.new MATCH (m:Movie) RETURN m.title AS a => 1927, Dune",
		}, "[Dune]"},
		{"reader", []string{"ann> USE films.old CREATE (:Movie) => Forbidden"}, "[Dune]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			run("new", "MATCH (m:Movie) WHERE m.title <> 'Dune' DELETE m")
			var queries, wanted []string
			for _, step := range test.steps {
				query, want, _ := strings.Cut(step, " => ")
				queries, wanted = append(queries, query), append(wanted, want)
			}
			query := strings.Join(queries, "; ")
			if user, rest := userOf(query); user != "neo4j" {
				query = user + "> BEGIN " + rest
			} else {
				query = "BEGIN " + query
			}
			results := strings.Split(run("films", query), "; ")
			if len(results) != len(wanted) {
				t.Errorf("%d results, want %d", len(results), len(wanted))
			}
			for i, got := range results[:min(len(results), len(wanted))] {
				want := wanted[i]
				if !strings.Contains(got, want) || want == "" && got != "" {
					t.Errorf("%s\n got %s", test.steps[i], got)
				}
			}
			if got := run("new", "MATCH (m:Movie) WITH m.title AS t ORDER BY t RETURN collect(t)"); got != test.new {
				t.Errorf("committed %s, want %s", got, test.new)
			}
			if got := run("old", "MATCH (m:Movie) RETURN count(*)"); got != "1" {
				t.Errorf("old has %s movies", got)
			}
		})
	}
}

// The changes of a remote graph are committed or lost with the transaction too.
func TestTransactionsOnRemoteGraphs(t *testing.T) {
	far, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer far.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go NewServerWithManager(far, "test").Serve(listener)
	near, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer near.Close()
	if err := near.CreateComposite("all"); err != nil {
		t.Fatal(err)
	}
	if err := near.CreateCompositeAlias("all.near", "neo4j"); err != nil {
		t.Fatal(err)
	}
	if err := near.CreateRemoteAliasWithOptions("all.far", "neo4j", "bolt://"+listener.Addr().String(), "", "", map[string]any{"ssl_enforced": false}, "", nil); err != nil {
		t.Fatal(err)
	}
	server := NewServerWithManager(near, "test")
	for _, commit := range []bool{false, true} {
		cs := &connState{database: "all"}
		if err := server.beginOnGraph(cs); err != nil {
			t.Fatal(err)
		}
		for _, test := range []struct{ query, want string }{
			{"USE all.far CREATE (:X {a: 1}) RETURN 1", "[[1]]"},
			{"CALL { USE all.near RETURN 2 AS i } CALL (i) { USE all.far CREATE (x:X {a: i}) RETURN x.a AS a } RETURN a", "[[2]]"},
			{"USE all.far MATCH (x:X) RETURN count(*)", "[[2]]"},
			{"USE all.near MATCH (x:X) RETURN count(*) AS n UNION ALL USE all.far MATCH (x:X) RETURN count(*) AS n", "[[0] [2]]"},
		} {
			result, err := server.executeQuery(cs, test.query, nil)
			if err != nil {
				t.Fatal(test.query, err)
			}
			if got := fmt.Sprint(result.Rows); got != test.want {
				t.Errorf("%s: %s, want %s", test.query, got, test.want)
			}
		}
		if _, err := server.executeQuery(cs, "USE all.near CREATE (:X)", nil); err == nil {
			t.Error("the transaction changed a second graph")
		}
		want := "[[0]]"
		if commit {
			want = "[[2]]"
			if name, err := server.commitOnGraph(cs); err != nil || name != "all.far" {
				t.Fatal(name, err)
			}
		} else {
			server.releaseGraph(cs)
		}
		result, err := far.QueryParams("neo4j", "MATCH (x:X) RETURN count(*)", nil)
		if err != nil || fmt.Sprint(result.Rows) != want {
			t.Errorf("commit %v: %v %v, want %s", commit, result, err, want)
		}
	}
}
