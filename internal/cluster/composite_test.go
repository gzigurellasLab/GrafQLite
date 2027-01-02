package cluster

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// splitFilms makes a composite database whose three graphs are on three
// servers.
func (s *testServers) splitFilms(ask func(query string)) {
	ask(`CREATE COMPOSITE DATABASE films WAIT`)
	for _, name := range []string{"old", "new", "other"} {
		ask(`CREATE DATABASE ` + name + ` TOPOLOGY 1 PRIMARY WAIT`)
		ask(`CREATE ALIAS films.` + name + ` FOR DATABASE ` + name)
	}
}

// waitForAlias waits until every server knows an alias, and what was made before.
func (s *testServers) waitForAlias(name string) {
	s.t.Helper()
	for i := range s.nodes {
		s.show(i, `SHOW ALIAS `+name+` FOR DATABASE YIELD name`, name)
	}
}

// Each server runs all queries on a composite database, and asks the others for
// the graphs that it does not have.
func TestCompositeDatabaseOnSeveralServers(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.leaderOf(3)
	s.splitFilms(func(query string) { s.command(query) })
	s.waitForAlias("films.other")
	ctx := context.Background()
	for i := range s.nodes {
		session := s.routed(i, "", "", "films")
		n := map[string]any{"n": int64(i)}
		for _, name := range []string{"old", "new", "other"} {
			if got := values(t, session, `USE films.`+name+` CREATE (m:Movie {n: $n, of: '`+name+`'}) RETURN m.n`, n); !slices.Equal(got, []any{int64(i)}) {
				t.Errorf("server %d: wrote %v to %s", i, got, name)
			}
			values(t, session, `UNWIND [1, 2] AS x CALL (x) { USE films.`+name+` CREATE (:Part {n: $n, x: x}) }`, n)
			values(t, session, `UNWIND [1, 2] AS x CALL (x) { USE films.`+name+` CREATE (:Batch {n: $n, x: x}) } IN TRANSACTIONS OF 1 ROW`, n)
		}
		for query, want := range map[string]string{
			`UNWIND graph.names() AS name CALL (name) { USE graph.byName(name) MATCH (m:Movie {n: $n}) RETURN m } RETURN name + ' ' + m.of ORDER BY name`:                           "[films.new new films.old old films.other other]",
			`UNWIND graph.names() AS name CALL (name) { USE graph.byName(name) MATCH (m:Part|Batch {n: $n}) RETURN m } RETURN count(DISTINCT m)`:                                    "[12]",
			`USE films.old MATCH (m:Movie {n: $n}) RETURN m.of AS of UNION USE films.new MATCH (m:Movie {n: $n}) RETURN m.of AS of`:                                                 "[old new]",
			`CALL () { USE films.old MATCH (m:Movie {n: $n}) RETURN elementId(m) AS id } CALL (id) { USE films.old MATCH (m) WHERE elementId(m) = id RETURN m.of AS of } RETURN of`: "[old]",
		} {
			if got := fmt.Sprint(values(t, session, query, n)); got != want {
				t.Errorf("server %d: %s: %s, want %s", i, query, got, want)
			}
		}

		// A transaction reads all graphs, sees its own changes, and can change one.
		for _, commit := range []bool{false, true} {
			tx, err := session.BeginTransaction(ctx)
			if err != nil {
				t.Fatal(err)
			}
			run := func(query string) string {
				result, err := tx.Run(ctx, query, n)
				if err != nil {
					return err.Error()
				}
				records, err := result.Collect(ctx)
				if err != nil {
					return err.Error()
				}
				var rows []string
				for _, record := range records {
					rows = append(rows, fmt.Sprint(record.Values...))
				}
				return strings.Join(rows, ", ")
			}
			count := `CALL () { USE films.old MATCH (m:Movie) RETURN count(m) AS old } CALL () { USE films.new MATCH (m:Movie) RETURN count(m) AS new } RETURN old, new`
			before := run(count)
			if got := run(`USE films.new CREATE (m:Movie {n: -1}) RETURN m.n`); got != "-1" {
				t.Errorf("server %d: %s", i, got)
			}
			if got, want := run(count), fmt.Sprintf("%d %d", 2*i+1-i, 2*i+2); got != want {
				t.Errorf("server %d: %s movies after %s, want %s", i, got, before, want)
			}
			if got := run(`USE films.old CREATE (:Movie)`); !strings.Contains(got, "more than one database") {
				t.Errorf("server %d: a change of a second graph: %s", i, got)
			}
			if !commit {
				_ = tx.Rollback(ctx)
				continue
			}
			// The error ended the transaction, so make the change once more.
			_ = tx.Close(ctx)
			if tx, err = session.BeginTransaction(ctx); err != nil {
				t.Fatal(err)
			}
			run(`CALL () { USE films.old MATCH (m:Movie) RETURN count(m) AS old } RETURN old`)
			run(`USE films.new CREATE (:Movie {n: -1})`)
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("server %d: commit: %v", i, err)
			}
		}
	}
}

// The parts on other servers have the privileges of the client too.
func TestPrivilegesOnACompositeDatabaseOnSeveralServers(t *testing.T) {
	serverSideRouting(t)
	s := newTestServers(t, 3, 3)
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.leaderOf(3)
	password := s.adminPassword()
	admin := s.routed(0, "neo4j", password, "system")
	s.splitFilms(func(query string) { values(t, admin, query, nil) })
	for _, command := range []string{
		`CREATE USER jane SET PASSWORD 'password-of-jane' CHANGE NOT REQUIRED`, `CREATE ROLE viewer`, `GRANT ROLE viewer TO jane`,
		`GRANT ACCESS ON DATABASE * TO viewer`, `GRANT MATCH {*} ON GRAPH * TO viewer`, `DENY READ {secret} ON GRAPH new TO viewer`,
		`DENY TRAVERSE ON GRAPH other NODES Hidden TO viewer`, `GRANT CREATE ON GRAPH old TO viewer`, `DENY ACCESS ON DATABASE neo4j TO viewer`,
	} {
		values(t, admin, command, nil)
	}
	films := s.routed(0, "neo4j", password, "films")
	for _, name := range []string{"old", "new", "other"} {
		values(t, films, `USE films.`+name+` CREATE (:Movie {secret: 1}), (:Hidden)`, nil)
	}
	ctx := context.Background()
	for i := range s.nodes {
		waitUntil(t, "user on all servers", func() bool {
			return s.run(i, "jane", "password-of-jane", "films", `RETURN 1`) == nil
		})
		asAdmin, err := neo4j.NewDriverWithContext("neo4j://"+s.addresses[i].Bolt, neo4j.BasicAuth("neo4j", password, ""))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = asAdmin.Close(ctx) }()
		impersonating := asAdmin.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "films", ImpersonatedUser: "jane"})
		defer func() { _ = impersonating.Close(ctx) }()
		for user, session := range map[string]neo4j.SessionWithContext{"jane": s.routed(i, "jane", "password-of-jane", "films"), "impersonated": impersonating} {
			query := `UNWIND graph.names() AS name CALL (name) { USE graph.byName(name) MATCH (n) RETURN count(n) AS nodes, count(n.secret) AS secrets }
				RETURN name + ' ' + nodes + ' ' + secrets ORDER BY name`
			if got, want := fmt.Sprint(values(t, session, query, nil)), "[films.new 2 0 films.old 2 1 films.other 1 1]"; got != want {
				t.Errorf("server %d: %s sees %s, want %s", i, user, got, want)
			}
			for query, code := range map[string]string{
				`USE films.new CREATE (:Movie)`:                                                 "Neo.ClientError.Security.Forbidden",
				`CALL () { USE films.new CREATE (:Movie) }`:                                     "Neo.ClientError.Security.Forbidden",
				`CALL () { USE films.other MATCH (m:Movie) RETURN m.secret / 0 AS x } RETURN x`: "Neo.ClientError.Statement.ArithmeticError",
				`CALL () { USE films.old CREATE (:Movie) } FINISH`:                              "", // rolled back below
			} {
				tx, err := session.BeginTransaction(ctx)
				if err != nil {
					t.Fatal(err)
				}
				result, err := tx.Run(ctx, query, nil)
				if err == nil {
					_, err = result.Consume(ctx)
				}
				if code == "" && err != nil || code != "" && (err == nil || !strings.Contains(err.Error(), code)) {
					t.Errorf("server %d: %s: %s: %v, want %q", i, user, query, err, code)
				}
				_ = tx.Close(ctx)
			}
		}
		// In the access mode READ, no part writes.
		reading := asAdmin.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "films", AccessMode: neo4j.AccessModeRead})
		defer func() { _ = reading.Close(ctx) }()
		for query, allowed := range map[string]bool{
			`CALL () { USE films.old MATCH (m:Movie) RETURN count(m) AS n } CALL () { USE films.new MATCH (m:Movie) RETURN count(m) AS k } RETURN n, k`: true,
			`UNWIND graph.names() AS name CALL (name) { USE graph.byName(name) CREATE (:Movie) }`:                                                       false,
		} {
			result, err := reading.Run(ctx, query, nil)
			if err == nil {
				_, err = result.Consume(ctx)
			}
			if allowed && err != nil || !allowed && (err == nil || !strings.Contains(err.Error(), "AccessMode")) {
				t.Errorf("server %d: reading: %s: %v", i, query, err)
			}
		}
	}
}

// A transaction on one database can use others, wherever they are.
func TestTransactionOnDatabasesOfSeveralServers(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.leaderOf(3)
	s.splitFilms(func(query string) { s.command(query) })
	s.waitForAlias("films.other")
	ctx := context.Background()
	for i := range s.nodes {
		for _, name := range []string{"old", "new", "other"} {
			session := s.routed(i, "", "", name)
			for _, written := range []string{"old", "new", "other"} {
				_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
					for _, query := range []string{
						`MATCH (n) RETURN count(n)`, `USE ` + written + ` CREATE (:Movie)`, `USE old MATCH (n) RETURN count(n)`,
						`USE new MATCH (n) RETURN count(n)`, `USE other MATCH (n) RETURN count(n)`,
					} {
						result, err := tx.Run(ctx, query, nil)
						if err != nil {
							return nil, fmt.Errorf("%s: %w", query, err)
						}
						if _, err := result.Consume(ctx); err != nil {
							return nil, fmt.Errorf("%s: %w", query, err)
						}
					}
					return nil, nil
				})
				if err != nil {
					t.Errorf("server %d: transaction on %s that writes to %s: %v", i, name, written, err)
				}
				if got := values(t, session, `USE `+written+` MATCH (n) RETURN count(n)`, nil); got[0].(int64) < 1 {
					t.Errorf("server %d: %s has %v nodes", i, written, got)
				}
			}
		}
	}
	for _, name := range []string{"old", "new", "other"} {
		if got := values(t, s.routed(0, "", "", name), `MATCH (n) RETURN count(n)`, nil); !slices.Equal(got, []any{int64(9)}) {
			t.Errorf("%s has %v nodes, want 9", name, got)
		}
	}
	// Without routing in the client, only the graphs of the server are there.
	missing := 0
	for _, name := range []string{"old", "new", "other"} {
		if _, _, err := s.after(0, "films", `CALL () { USE films.`+name+` MATCH (n) RETURN count(n) AS n } RETURN n`, nil); err != nil {
			missing++
			if !strings.Contains(err.Error(), "DatabaseUnavailable") {
				t.Error(err)
			}
		}
	}
	if missing != 2 {
		t.Errorf("%d graphs are missing, want 2", missing)
	}
}

// Whoever passes on bookmarks sees on all servers what the parts have written.
func TestBookmarksOfACompositeDatabaseOnSeveralServers(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.leaderOf(3)
	s.command(`CREATE COMPOSITE DATABASE films WAIT`)
	s.command(`CREATE DATABASE old TOPOLOGY 3 PRIMARIES WAIT`)
	s.command(`CREATE ALIAS films.old FOR DATABASE old`)
	s.waitForAlias("films.old")
	ctx := context.Background()
	drivers := make([]neo4j.DriverWithContext, len(s.nodes))
	for i := range drivers {
		driver, err := neo4j.NewDriverWithContext("neo4j://"+s.addresses[i].Bolt, neo4j.NoAuth())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = driver.Close(ctx) }()
		drivers[i] = driver
	}
	wanted, n := int64(0), map[string]any{}
	var bookmarks neo4j.Bookmarks
	// session runs a query, in a transaction or not, with the bookmarks so far.
	session := func(i int, mode neo4j.AccessMode, transaction bool, query string) any {
		one := drivers[i].NewSession(ctx, neo4j.SessionConfig{DatabaseName: "films", AccessMode: mode, Bookmarks: bookmarks})
		defer func() { _ = one.Close(ctx) }()
		var value any
		work := func(run func(string, map[string]any) (neo4j.ResultWithContext, error)) error {
			result, err := run(query, n)
			if err != nil {
				return err
			}
			record, err := result.Single(ctx)
			if err == nil {
				value = record.Values[0]
			}
			return err
		}
		var err error
		if transaction {
			var tx neo4j.ExplicitTransaction
			if tx, err = one.BeginTransaction(ctx); err == nil {
				if err = work(func(query string, n map[string]any) (neo4j.ResultWithContext, error) { return tx.Run(ctx, query, n) }); err == nil {
					err = tx.Commit(ctx)
				}
			}
		} else {
			err = work(func(query string, n map[string]any) (neo4j.ResultWithContext, error) { return one.Run(ctx, query, n) })
		}
		if err != nil {
			t.Fatalf("server %d: %s: %v", i, query, err)
		}
		bookmarks = one.LastBookmarks()
		return value
	}
	for round := range 60 {
		for _, transaction := range []bool{false, true} {
			session(round%3, neo4j.AccessModeWrite, transaction, `CALL () { USE films.old CREATE (:Movie) } RETURN 1`)
			wanted++
			for i := range s.nodes {
				if got := session(i, neo4j.AccessModeRead, transaction, `CALL () { USE films.old MATCH (m:Movie) RETURN count(m) AS n } RETURN n`); got != wanted {
					t.Fatalf("round %d, server %d, transaction %v: %v movies, want %d", round, i, transaction, got, wanted)
				}
			}
		}
	}
}
