package cluster

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// newTestClusterWithClients has a default database on all servers, and no
// users.
func newTestClusterWithClients(t *testing.T, count int) *testServers {
	t.Helper()
	s := newTestServers(t, count, count)
	s.withoutUsers = true
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", min(count, 3), countNodes, "[[0]]")
	return s
}

// command runs an administration command on the leader of the catalogs, and
// returns its rows.
func (s *testServers) command(query string) []string {
	s.t.Helper()
	var rows []string
	err := withLeader(func() (err error) {
		rows, err = s.ask(s.leaderIndex(), "system", query)
		return err
	})
	if err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}
	return rows
}

// withLeader repeats what no leader has taken. On a slow machine the leader can
// change at any time, and a server can hear late of a new database.
func withLeader(run func() error) error {
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		err := run()
		if err == nil || time.Now().After(end) {
			return err
		}
		again := func(code string) bool { return strings.Contains(err.Error(), code) }
		if !again("Cluster.NotALeader") && !again("Transaction.LeaderSwitch") && !again("General.DatabaseUnavailable") {
			return err
		}
	}
}

func (s *testServers) refuse(query, code string) {
	s.t.Helper()
	if _, err := s.ask(s.leaderIndex(), "system", query); err == nil || !strings.Contains(err.Error(), code) {
		s.t.Errorf("%s: got %v, want %s", query, err, code)
	}
}

// copies returns the roles of a database in order.
func (s *testServers) copies(database string) string {
	s.t.Helper()
	rows := s.command(`SHOW DATABASE ` + database + ` YIELD role, currentStatus RETURN role + ' ' + currentStatus`)
	slices.Sort(rows)
	return strings.Join(rows, ", ")
}

func TestDatabaseCommandsInACluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	rows := s.command(`CREATE DATABASE movies TOPOLOGY 2 PRIMARIES 1 SECONDARY WAIT 30 SECONDS`)
	if len(rows) != 3 || slices.ContainsFunc(rows, func(row string) bool { return !strings.HasSuffix(row, "CaughtUp caught up true") }) {
		t.Errorf("rows of WAIT: %q", rows)
	}
	if got := s.copies("movies"); got != "primary online, primary online, secondary online" {
		t.Errorf("new database: %s", got)
	}
	s.write("movies", `CREATE (:Movie)`)

	s.refuse(`CREATE DATABASE more TOPOLOGY 4 PRIMARIES`, "Neo.ClientError.General.InvalidArguments")
	s.refuse(`CREATE DATABASE more TOPOLOGY 12 PRIMARIES`, "Neo.ClientError.General.InvalidArguments")
	s.refuse(`ALTER DATABASE movies SET TOPOLOGY 1 PRIMARY`, "Neo.ClientError.General.InvalidArguments")
	s.command(`ALTER DATABASE movies SET TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	if got := s.copies("movies"); got != "primary online, primary online, primary online" {
		t.Errorf("more primaries: %s", got)
	}
	s.expect("movies", 3, countNodes, "[[1]]")

	// Others than the leader of the catalogs refuse the commands.
	other := (s.leaderIndex() + 1) % 3
	if _, err := s.ask(other, "system", `CREATE DATABASE more`); err == nil || !strings.Contains(err.Error(), "Neo.ClientError.Cluster.NotALeader") {
		t.Errorf("command on another server: %v", err)
	}

	s.command(`STOP DATABASE movies WAIT 30 SECONDS`)
	if got := s.copies("movies"); got != "unknown offline, unknown offline, unknown offline" {
		t.Errorf("stopped: %s", got)
	}
	s.command(`START DATABASE movies WAIT 30 SECONDS`)
	s.expect("movies", 3, countNodes, "[[1]]")

	s.command(`CREATE ALIAS films FOR DATABASE movies`)
	s.command(`CREATE OR REPLACE DATABASE movies TOPOLOGY 1 PRIMARY WAIT 30 SECONDS`)
	s.expect("movies", 1, countNodes, "[[0]]")
	if got := s.command(`SHOW ALIASES FOR DATABASE YIELD name`); len(got) != 0 {
		t.Errorf("aliases of a replaced database: %q", got)
	}
	s.command(`DROP DATABASE movies WAIT 30 SECONDS`)
	if got := s.copies("movies"); got != "" || s.files() != 3 {
		t.Errorf("dropped: %q, %d files", got, s.files())
	}
}

func TestDatabaseOptionsInACluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE movies TOPOLOGY 3 PRIMARIES OPTIONS {txLogEnrichment: 'FULL'} WAIT 30 SECONDS`)
	for i := range s.nodes {
		s.show(i, `SHOW DATABASE movies YIELD options RETURN DISTINCT options.txLogEnrichment`, "FULL")
		s.showIn(i, "movies", `SHOW SERVERS YIELD name RETURN count(*) = 3`, "true")
	}
	modes := func() (modes []string) {
		for _, i := range s.holders("movies") {
			if database, err := s.nodes[i].Manager().Get("movies"); err == nil {
				modes = append(modes, database.ChangeCaptureMode())
			}
		}
		return modes
	}
	waitUntil(t, "FULL on all servers", func() bool { return slices.Equal(modes(), []string{"FULL", "FULL", "FULL"}) })
	s.command(`ALTER DATABASE movies REMOVE OPTION txLogEnrichment`)
	waitUntil(t, "OFF on all servers", func() bool { return slices.Equal(modes(), []string{"OFF", "OFF", "OFF"}) })

	// Nobody can write to a read-only database, and drivers see it.
	s.command(`ALTER DATABASE movies SET ACCESS READ ONLY WAIT 30 SECONDS`)
	for i := range s.nodes {
		s.show(i, `SHOW DATABASE movies YIELD access, writer RETURN DISTINCT access, writer`, "read-only false")
		s.showIn(i, "neo4j", `CALL dbms.routing.getRoutingTable({}, 'movies') YIELD servers UNWIND servers AS server RETURN server.role, size(server.addresses)`,
			"READ 3", "ROUTE 3", "WRITE 0")
		waitUntil(t, "refused write", func() bool {
			_, err := s.ask(i, "movies", `CREATE (:Movie)`)
			return err != nil && strings.Contains(err.Error(), "Neo.ClientError.General.WriteOnReadOnlyAccessDatabase")
		})
	}
	s.command(`ALTER DATABASE movies SET ACCESS READ WRITE`)
	for i := range s.nodes {
		s.show(i, `SHOW DATABASE movies YIELD access RETURN DISTINCT access`, "read-write")
	}
	s.write("movies", `CREATE (:Movie)`)

	// Every server that had a copy keeps a dump of it.
	s.expect("movies", 3, countNodes, "[[1]]")
	s.command(`STOP DATABASE movies WAIT 30 SECONDS`) // a dump needs no open copy
	s.command(`DROP DATABASE movies DUMP DATA WAIT 30 SECONDS`)
	for i, root := range s.roots {
		if dumps, _ := filepath.Glob(filepath.Join(root, "dumps", "movies-*.gqlb")); len(dumps) != 1 {
			t.Errorf("dumps of server %d: %q", i, dumps)
		}
	}
}
