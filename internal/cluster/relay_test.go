package cluster

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// routed returns a session with one server that routes for its client.
func (s *testServers) routed(i int, user, password, database string) neo4j.SessionWithContext {
	s.t.Helper()
	auth := neo4j.NoAuth()
	if user != "" {
		auth = neo4j.BasicAuth(user, password, "")
	}
	driver, err := neo4j.NewDriverWithContext("neo4j://"+s.addresses[i].Bolt, auth)
	if err != nil {
		s.t.Fatal(err)
	}
	session := driver.NewSession(context.Background(), neo4j.SessionConfig{DatabaseName: database})
	s.t.Cleanup(func() {
		_ = session.Close(context.Background())
		_ = driver.Close(context.Background())
	})
	return session
}

// serverSideRouting makes each server tell clients only its own address.
func serverSideRouting(t *testing.T) {
	t.Helper()
	if err := cypher.SetAtStartup("dbms.routing.default_router=SERVER"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cypher.SetAtStartup("dbms.routing.default_router=CLIENT") })
}

func values(t *testing.T, session neo4j.SessionWithContext, query string, params map[string]any) []any {
	t.Helper()
	var records []*neo4j.Record
	err := withLeader(func() error {
		result, err := session.Run(context.Background(), query, params)
		if err != nil {
			return err
		}
		records, err = result.Collect(context.Background())
		return err
	})
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var all []any
	for _, record := range records {
		all = append(all, record.Values[0])
	}
	return all
}

// Every server takes all queries of a client and passes those that it cannot
// run.
func TestServersPassTransactions(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE movies TOPOLOGY 1 PRIMARY WAIT`)
	s.leaderOf(3)
	ctx := context.Background()
	for i := range s.nodes {
		session := s.routed(i, "", "", "neo4j")
		n := map[string]any{"n": int64(i)}
		values(t, session, `CREATE (:Auto {n: $n})`, n)
		// The session reads what it has written, on whatever server.
		if got := values(t, session, `MATCH (a:Auto) RETURN a.n ORDER BY a.n`, nil); len(got) != i+1 {
			t.Errorf("server %d reads %v", i, got)
		}
		// Rows come in several parts.
		if got := values(t, session, `UNWIND range(1, 2500) AS x CREATE (r:Row {x: x}) RETURN r.x`, nil); len(got) != 2500 || got[2499] != int64(2500) {
			t.Errorf("server %d returns %d rows", i, len(got))
		}
		_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
			for range 2 {
				if _, err := tx.Run(ctx, `CREATE (:Managed {n: $n})`, n); err != nil {
					return nil, err
				}
			}
			return nil, nil
		})
		if err != nil {
			t.Errorf("server %d: managed transaction: %v", i, err)
		}
		tx, err := session.BeginTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Run(ctx, `CREATE (:Lost)`, nil); err != nil {
			t.Error(err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Error(err)
		}
		// An error leaves the connection usable.
		result, err := session.Run(ctx, `CREATE (:Lost) WITH 1 AS one RETURN one / 0`, nil)
		if err == nil {
			_, err = result.Consume(ctx)
		}
		if err == nil || !strings.Contains(err.Error(), "Neo.ClientError.Statement.ArithmeticError") {
			t.Errorf("server %d: error %v", i, err)
		}
		values(t, session, `USE movies CREATE (:Movie)`, nil)
		values(t, session, `CREATE ALIAS films`+string(rune('0'+i))+` FOR DATABASE movies`, nil)
		if got := values(t, session, `SHOW ALIASES FOR DATABASE YIELD name`, nil); len(got) != i+1 {
			t.Errorf("server %d: aliases %v", i, got)
		}
		if got := values(t, s.routed(i, "", "", "movies"), `MATCH (m:Movie) RETURN count(m)`, nil); !slices.Equal(got, []any{int64(i + 1)}) {
			t.Errorf("server %d: movies %v", i, got)
		}
	}
	if got := values(t, s.routed(0, "", "", "neo4j"), `MATCH (n) WHERE n:Lost OR n:Managed RETURN labels(n)[0] ORDER BY n.n`, nil); len(got) != 6 || slices.Contains(got, any("Lost")) {
		t.Errorf("transactions left %v", got)
	}
	// Without routing in the client, a server answers itself.
	for i := range s.nodes {
		if _, _, err := s.after(i, "neo4j", `CREATE (:Direct)`, nil); err != nil && !strings.Contains(err.Error(), "NotALeader") {
			t.Errorf("server %d: direct write: %v", i, err)
		}
	}
	if got := values(t, s.routed(0, "", "", "neo4j"), `MATCH (n:Direct) RETURN n`, nil); len(got) != 1 {
		t.Errorf("%d servers took a direct write, want 1", len(got))
	}
}

// Commands for aliases go to the leader of the catalogs, whatever database the
// session has.
func TestServersPassCommandsForAliases(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.leaderOf(3)
	for i, name := range []string{"one", "two", "three"} { // each on its own server
		s.command(`CREATE DATABASE ` + name + ` TOPOLOGY 1 PRIMARY WAIT`)
		session := s.routed(i, "", "", name)
		values(t, session, `CREATE ALIAS `+name+`s FOR DATABASE `+name, nil)
		values(t, session, `ALTER ALIAS `+name+`s SET DATABASE PROPERTIES {number: 1}`, nil)
		if got := values(t, session, `SHOW ALIASES FOR DATABASE YIELD properties RETURN properties.number`, nil); !slices.Equal(got, []any{int64(1)}) {
			t.Errorf("%s: %v", name, got)
		}
		values(t, session, `DROP ALIAS `+name+`s FOR DATABASE`, nil)
		if got := values(t, session, `SHOW ALIASES FOR DATABASE`, nil); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// So do the procedures that change the catalogs, if they stand alone.
func TestServersPassProceduresForTheCatalogs(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.leaderOf(3)
	id := s.command(`SHOW SERVERS YIELD name RETURN name LIMIT 1`)[0]
	for i, name := range []string{"one", "two", "three"} { // each on its own server
		s.command(`CREATE DATABASE ` + name + ` TOPOLOGY 1 PRIMARY WAIT`)
		session := s.routed(i, "", "", name)
		for _, change := range []struct{ procedure, state string }{{"cordonServer", "Cordoned"}, {"uncordonServer", "Enabled"}} {
			values(t, session, `CALL dbms.cluster.`+change.procedure+`($id)`, map[string]any{"id": id})
			if got := values(t, session, `SHOW SERVERS YIELD name, state WHERE name = '`+id+`' RETURN state`, nil); !slices.Equal(got, []any{change.state}) {
				t.Errorf("%s: %v after %s", name, got, change.procedure)
			}
		}
	}
}

// adminPassword returns the password of neo4j: the users of the first leader are
// those of all servers.
func (s *testServers) adminPassword() string {
	for i := range s.nodes {
		if one := "password" + string(rune('0'+i)); s.run(0, "neo4j", one, "system", `SHOW CURRENT USER`) == nil {
			return one
		}
	}
	s.t.Fatal("no administrator")
	return ""
}

// A passed transaction has the privileges of the client, and ends with it.
func TestPassedTransactionsBelongToTheClient(t *testing.T) {
	serverSideRouting(t)
	s := newTestServers(t, 3, 3)
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.leaderOf(3)
	password := s.adminPassword()
	admin := s.routed(0, "neo4j", password, "system")
	values(t, admin, `CREATE USER jane SET PASSWORD 'password-of-jane' CHANGE NOT REQUIRED`, nil)
	values(t, admin, `GRANT ROLE editor TO jane`, nil)
	values(t, s.routed(0, "neo4j", password, "neo4j"), `CREATE (:Movie {title: ''})`, nil)
	values(t, admin, `DENY SET PROPERTY {title} ON GRAPH neo4j NODES Movie TO editor`, nil)
	waitUntil(t, "user on all servers", func() bool {
		for i := range s.nodes {
			if s.run(i, "jane", "password-of-jane", "neo4j", `RETURN 1`) != nil {
				return false
			}
		}
		return true
	})
	ctx := context.Background()
	for i := range s.nodes {
		session := s.routed(i, "jane", "password-of-jane", "neo4j")
		if got := values(t, session, `SHOW CURRENT USER YIELD user`, nil); !slices.Equal(got, []any{"jane"}) {
			t.Errorf("server %d: user %v", i, got)
		}
		result, err := session.Run(ctx, `MATCH (m:Movie) SET m.title = 'x'`, nil)
		if err == nil {
			_, err = result.Consume(ctx)
		}
		if err == nil || !strings.Contains(err.Error(), "Neo.ClientError.Security.Forbidden") {
			t.Errorf("server %d: denied change: %v", i, err)
		}
		// A client that leaves does not leave locks behind.
		open := s.routed(i, "neo4j", password, "neo4j")
		tx, err := open.BeginTransaction(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Run(ctx, `MATCH (m:Movie) SET m.title = 'open'`, nil); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		_ = tx.Close(ctx)
		values(t, s.routed(i, "neo4j", password, "neo4j"), `MATCH (m:Movie) SET m.title = 'free'`, nil)
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("server %d: the lock stayed for %v", i, took)
		}
	}
}

// A query ends with its client.
func TestPassedQueryEndsWithTheClient(t *testing.T) {
	serverSideRouting(t)
	s := newTestClusterWithClients(t, 3)
	s.leaderOf(3)
	var followers []int
	for i := range s.nodes {
		if _, _, err := s.after(i, "neo4j", `CREATE (:Movie)`, nil); err != nil {
			followers = append(followers, i)
		}
	}
	if len(followers) != 2 {
		t.Fatalf("followers: %v", followers)
	}
	session := s.routed(followers[0], "", "", "neo4j")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	result, err := session.Run(ctx, `UNWIND range(1, 100000000000) AS x WITH max(x) AS last CREATE (:Late {last: last})`, nil)
	if err == nil {
		_, err = result.Consume(ctx)
	}
	if err == nil {
		t.Error("the long query finished")
	}
	waitUntil(t, "end of the long query", func() bool {
		for i := range s.nodes {
			rows, err := s.ask(i, "neo4j", `SHOW TRANSACTIONS YIELD currentQuery WHERE currentQuery CONTAINS 'last' AND NOT currentQuery STARTS WITH 'SHOW' RETURN currentQuery`)
			if err != nil || len(rows) != 0 {
				return false
			}
		}
		return true
	})
}
