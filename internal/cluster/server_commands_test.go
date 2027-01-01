package cluster

import (
	"fmt"
	"strings"
	"testing"
)

// nameServers gives the servers the names one, two, three, and so on.
func (s *testServers) nameServers() {
	s.t.Helper()
	for i, name := range []string{"one", "two", "three", "four", "five"}[:len(s.nodes)] {
		s.command(fmt.Sprintf(`RENAME SERVER '%s' TO '%s'`, s.nodes[i].self.ID, name))
	}
}

func TestServersComeAndGo(t *testing.T) {
	s := newTestServers(t, 4, 3)
	s.withoutUsers = true
	s.serveBolt()
	for i := range 3 {
		s.start(i)
	}
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.write("neo4j", `CREATE (:Movie)`)
	s.start(3)
	id := s.nodes[3].self.ID
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD name, state, hosting WHERE state <> 'Enabled' RETURN name, state, hosting`, id+" Free [system]")

	// A server must be enabled to have a name and databases.
	s.refuse(`RENAME SERVER '`+id+`' TO 'four'`, "Could not rename server")
	s.refuse(`DEALLOCATE DATABASES FROM SERVER '`+s.nodes[0].self.ID+`'`, "Could not deallocate server(s)")
	s.command(`ENABLE SERVER '` + id + `' OPTIONS {tags: ['new']}`)
	s.nameServers()
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD name, tags WHERE name = 'four' RETURN name, tags`, "four [new]")

	// The databases of a server move to another one. This must also work for
	// the server that takes the writes.
	leader := s.leaderIndex()
	name := []string{"one", "two", "three", "four"}[leader]
	moves := `DEALLOCATE DATABASES FROM SERVER '` + name + `'`
	want := "neo4j " + name + " " + s.nodes[leader].self.ID + " four " + id + " primary"
	if got := strings.Join(s.command(`DRYRUN `+moves), "; "); got != want {
		t.Errorf("DRYRUN: %s, want %s", got, want)
	}
	s.show(leader, `SHOW SERVERS YIELD state RETURN DISTINCT state`, "Enabled")
	s.refuse(`DROP SERVER '`+name+`'`, "must be deallocated")
	if got := strings.Join(s.command(moves), "; "); got != want {
		t.Errorf("moves: %s, want %s", got, want)
	}
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD name, state, hosting, requestedHosting WHERE name IN ['four', '`+name+`'] RETURN name, state, hosting, requestedHosting`,
		"four Enabled [neo4j system] [neo4j system]", name+" Deallocated [system] [system]")
	s.expect("neo4j", 3, countNodes, "[[1]]")
	s.write("neo4j", `CREATE (:Movie)`)
	s.refuse(`ENABLE SERVER '`+name+`'`, "cannot be enabled")

	// A dropped server disappears after its end, and cannot come back.
	s.command(`DROP SERVER '` + name + `'`)
	s.dropped = s.nodes[leader]
	waitUntil(t, "another leader", func() bool { return s.leaderIndex() != leader })
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD name, state WHERE name = '`+name+`' RETURN name, state`, name+" Dropped")
	s.show(s.leaderIndex(), `SHOW DATABASE system YIELD role RETURN role`, "primary", "primary", "primary")
	s.stop(leader)
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD name, state WHERE name = '`+name+`' RETURN name, state`)
	s.dropped = s.start(leader)
	other := (leader + 1) % 4
	s.write("neo4j", `CREATE (:Movie)`)
	s.expect("neo4j", 3, countNodes, "[[3]]")
	s.show(other, `SHOW SERVERS YIELD state RETURN state`, "Enabled", "Enabled", "Enabled")
}

func TestDatabasesMoveBetweenServers(t *testing.T) {
	s := newTestClusterWithClients(t, 5)
	s.nameServers()
	s.command(`CREATE DATABASE movies TOPOLOGY 1 PRIMARY 1 SECONDARY WAIT 30 SECONDS`)
	s.write("movies", `CREATE (:Movie)`)
	hosts := func(database string) string {
		t.Helper()
		return strings.Join(s.command(`SHOW SERVERS YIELD name, requestedHosting WHERE '`+database+`' IN requestedHosting
			RETURN name ORDER BY name`), " ")
	}

	// The cluster does not move the only primary, and not a stopped database.
	primary := ""
	for i, name := range []string{"one", "two", "three", "four", "five"} {
		if member, here := s.nodes[s.leaderIndex()].Manager().ClusterDatabases()["movies"].On(s.nodes[i].self.ID); here && member.Primary {
			primary = name
		}
	}
	s.refuse(`DEALLOCATE DATABASES FROM SERVER '`+primary+`'`, "Can't move databases with only one primary: [movies]")
	s.refuse(`ALTER SERVER '`+primary+`' SET OPTIONS {deniedDatabases: ['movies']}`, "Could not alter server")
	before := hosts("neo4j")
	from := strings.Fields(before)[0]
	s.command(`STOP DATABASE neo4j WAIT 30 SECONDS`)
	s.refuse(`CALL dbms.cluster.deallocateDatabaseFromServer('`+from+`', 'neo4j')`, "offline")
	s.command(`START DATABASE neo4j WAIT 30 SECONDS`)

	// One database leaves one server, which can still get others.
	if rows := s.command(`CALL dbms.cluster.deallocateDatabaseFromServer('` + from + `', 'neo4j', true)`); len(rows) != 1 || !strings.HasPrefix(rows[0], "neo4j "+from+" ") {
		t.Errorf("dry run: %q", rows)
	}
	if after := hosts("neo4j"); after != before {
		t.Errorf("hosts after a dry run: %s", after)
	}
	s.command(`CALL dbms.cluster.deallocateDatabaseFromServer('` + from + `', 'neo4j')`)
	if after := hosts("neo4j"); strings.Contains(after, from) || len(strings.Fields(after)) != 3 {
		t.Errorf("hosts: %s", after)
	}
	s.expect("neo4j", 3, countNodes, "[[0]]")

	// New options move the databases that the server must not have anymore.
	server := strings.Fields(hosts("neo4j"))[0]
	s.command(`ALTER SERVER '` + server + `' SET OPTIONS {deniedDatabases: ['neo4j']}`)
	if after := hosts("neo4j"); strings.Contains(after, server) {
		t.Errorf("hosts after ALTER SERVER: %s", after)
	}
	s.command(`ALTER SERVER '` + server + `' SET OPTIONS {modeConstraint: 'NONE'}`)
	s.expect("neo4j", 3, countNodes, "[[0]]")

	// Databases on cordoned servers stay, and new ones go elsewhere.
	s.command(`CALL dbms.cluster.cordonServer('` + server + `')`)
	s.refuse(`CREATE DATABASE wide TOPOLOGY 5 PRIMARIES`, "needs 5 servers")
	s.command(`ENABLE SERVER '` + server + `'`)
	s.command(`CREATE DATABASE wide TOPOLOGY 5 PRIMARIES WAIT 30 SECONDS`)
	s.command(`DROP DATABASE wide WAIT 30 SECONDS`)
}

func TestReallocateDatabases(t *testing.T) {
	s := newTestServers(t, 4, 3)
	s.withoutUsers = true
	s.serveBolt()
	for i := range 3 {
		s.start(i)
	}
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.command(`CREATE DATABASE movies TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	s.command(`CREATE DATABASE people TOPOLOGY 2 PRIMARIES 1 SECONDARY WAIT 30 SECONDS`)
	s.command(`CALL dbms.cluster.setAutomaticallyEnableFreeServers(true)`)
	s.start(3)
	id := s.nodes[3].self.ID
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD serverId, state, requestedHosting WHERE serverId = '`+id+`' RETURN state, requestedHosting`, "Enabled [system]")
	if rows := s.command(`DRYRUN REALLOCATE DATABASES`); len(rows) != 2 {
		t.Errorf("dry run: %q", rows)
	}
	if rows := s.command(`CALL dbms.cluster.reallocateNumberOfDatabases(1)`); len(rows) != 1 || !strings.Contains(rows[0], " "+id+" ") {
		t.Errorf("one database: %q", rows)
	}
	if rows := s.command(`REALLOCATE DATABASES`); len(rows) != 1 {
		t.Errorf("the others: %q", rows)
	}
	if rows := s.command(`REALLOCATE DATABASES`); len(rows) != 0 {
		t.Errorf("balanced: %q", rows)
	}
	for _, name := range []string{"neo4j", "movies", "people"} {
		s.expect(name, 3, countNodes, "[[0]]")
	}
	s.show(s.leaderIndex(), `SHOW SERVERS YIELD serverId, hosting WHERE serverId = '`+id+`' RETURN size(hosting)`, "3")

	s.command(`CALL dbms.setDefaultAllocationNumbers(2, 1)`)
	s.command(`CREATE DATABASE more WAIT 30 SECONDS`)
	if got := s.copies("more"); got != "primary online, primary online, secondary online" {
		t.Errorf("copies of a database with the defaults: %s", got)
	}
	s.refuse(`CALL dbms.setDefaultAllocationNumbers(12, 1)`, "11")
}
