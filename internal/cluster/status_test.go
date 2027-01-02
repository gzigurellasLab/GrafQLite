package cluster

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// ask runs a query on one server as the administrator, and returns the rows as
// texts.
func (s *testServers) ask(i int, database, query string) ([]string, error) {
	s.t.Helper()
	driver, err := neo4j.NewDriverWithContext("bolt://"+s.addresses[i].Bolt, neo4j.NoAuth())
	if err != nil {
		s.t.Fatal(err)
	}
	ctx := context.Background()
	defer func() { _ = driver.Close(ctx) }()
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database})
	defer func() { _ = session.Close(ctx) }()
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		return nil, err
	}
	records, err := result.Collect(ctx)
	if err != nil {
		return nil, err
	}
	var rows []string
	for _, record := range records {
		rows = append(rows, strings.TrimSuffix(strings.TrimPrefix(fmt.Sprint(record.Values), "["), "]"))
	}
	return rows, nil
}

// show waits until a server answers with these rows. Each server has the name
// server0, server1, and so on in place of its address.
func (s *testServers) show(i int, query string, want ...string) {
	s.t.Helper()
	s.showIn(i, "system", query, want...)
}

func (s *testServers) showIn(i int, database, query string, want ...string) {
	s.t.Helper()
	var got []string
	defer func() {
		if s.t.Failed() {
			s.t.Logf("rows:\n%s", strings.Join(got, "\n"))
		}
	}()
	waitUntil(s.t, "rows "+strings.Join(want, ", "), func() bool {
		var err error
		if got, err = s.ask(i, database, query); err != nil {
			s.t.Fatal(err)
		}
		for row := range got {
			for server, address := range s.addresses {
				got[row] = strings.ReplaceAll(got[row], address.Bolt, fmt.Sprintf("server%d", server))
			}
		}
		slices.Sort(got)
		return slices.Equal(got, want)
	})
}

func TestStatusOfTheCluster(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.write("neo4j", `CREATE (:Movie)`)
	for i := range s.nodes {
		s.show(i, `SHOW DATABASES YIELD name, address, role, currentStatus, currentPrimariesCount, requestedPrimariesCount, replicationLag RETURN name, address, role, currentStatus, currentPrimariesCount, requestedPrimariesCount, replicationLag`,
			"neo4j server0 primary online 3 3 0", "neo4j server1 primary online 3 3 0", "neo4j server2 primary online 3 3 0",
			"system server0 primary online 3 3 0", "system server1 primary online 3 3 0", "system server2 primary online 3 3 0")
		s.show(i, `SHOW DATABASES YIELD name, writer WHERE writer RETURN name`, "neo4j", "system")
		s.show(i, `SHOW SERVERS YIELD address, state, health, hosting RETURN address, state, health, hosting`,
			"server0 Enabled Available [neo4j system]", "server1 Enabled Available [neo4j system]", "server2 Enabled Available [neo4j system]")
		s.show(i, `SHOW DATABASE neo4j YIELD databaseID RETURN count(DISTINCT databaseID)`, "1")
	}
	// One of the others does not answer anymore.
	s.stop(1)
	s.show(0, `SHOW DATABASES YIELD name, address, role, currentStatus, statusMessage WHERE currentStatus <> 'online' RETURN name, address, role, currentStatus, statusMessage`,
		"neo4j <nil> unknown unknown Server is unavailable", "system <nil> unknown unknown Server is unavailable")
	s.show(0, `SHOW SERVERS YIELD address, health, hosting, requestedHosting RETURN address, health, hosting, requestedHosting`,
		"server0 Available [neo4j system] [neo4j system]", "server1 Unavailable [] [neo4j system]", "server2 Available [neo4j system] [neo4j system]")
}

func TestRoutingTablesOfTheCluster(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.primaries, s.secondaries = 2, 1
	s.withoutUsers = true
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	for _, database := range []string{"neo4j", "system"} {
		table := `CALL dbms.routing.getRoutingTable({}, '` + database + `') YIELD servers UNWIND servers AS server UNWIND server.addresses AS address RETURN server.role, address`
		leader := ""
		waitUntil(t, "leader", func() bool {
			rows, err := s.ask(0, "system", `SHOW DATABASES YIELD name, address, writer WHERE writer AND name = '`+database+`' RETURN address`)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) == 1 {
				leader = rows[0]
			}
			return len(rows) == 1
		})
		var want []string
		for i, address := range s.addresses {
			want = append(want, fmt.Sprintf("ROUTE server%d", i))
			if address.Bolt == leader {
				want = append(want, fmt.Sprintf("WRITE server%d", i))
			} else {
				want = append(want, fmt.Sprintf("READ server%d", i))
			}
		}
		slices.Sort(want)
		for i := range s.nodes {
			s.showIn(i, "neo4j", table, want...)
		}
	}
	// A client with a routing driver writes without knowing the leader.
	for i := range s.nodes {
		driver, err := neo4j.NewDriverWithContext("neo4j://"+s.addresses[i].Bolt, neo4j.NoAuth())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := neo4j.ExecuteQuery(t.Context(), driver, `CREATE (:Movie)`, nil, neo4j.EagerResultTransformer); err != nil {
			t.Errorf("write through server %d: %v", i, err)
		}
		_ = driver.Close(t.Context())
	}
	s.expect("neo4j", 3, countNodes, "[[3]]")
}

func TestRoutingPoliciesOfTheCluster(t *testing.T) {
	for _, setting := range []string{"north=tags(north)->min(2); halt()", "North=tags(south)", "west=tags(west); halt()"} {
		must(t, cypher.SetAtStartup("dbms.routing.load_balancing.config.server_policies."+setting))
	}
	if err := cypher.SetAtStartup("dbms.routing.load_balancing.config.server_policies.bad=near(a)"); err == nil {
		t.Error("a wrong policy")
	}
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	for i, tag := range []string{"south", "north", "north"} {
		s.command(fmt.Sprintf(`ALTER SERVER '%s' SET OPTIONS {tags: ['%s']}`, s.nodes[i].self.ID, tag))
	}
	table := func(policy string) string {
		return `CALL dbms.routing.getRoutingTable(` + policy + `, 'neo4j') YIELD servers UNWIND servers AS server WITH server WHERE server.role = 'READ' UNWIND server.addresses AS address RETURN address`
	}
	for i := range s.nodes {
		s.showIn(i, "system", `SHOW SERVERS YIELD tags RETURN tags[0]`, "north", "north", "south")
		s.showIn(i, "neo4j", table(`{policy: 'builtin_all'}`), "server0", "server1", "server2")
		s.showIn(i, "neo4j", table(`{policy: 'north'}`), "server1", "server2")
		s.showIn(i, "neo4j", table(`{policy: 'North'}`), "server0")
	}
	for policy, want := range map[string]string{"west": "allows none of its servers", "nope": `there is no routing policy named "nope"`} {
		if _, err := s.ask(0, "neo4j", table(`{policy: '`+policy+`'}`)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", policy, err)
		}
	}
}

// A server that has stopped counts as live for some time. Until then, the
// others must not say that it still takes the writes, as they have a new leader.
func TestOnlyOneServerTakesTheWrites(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.poll = 2 * time.Second
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	writers := `SHOW DATABASES YIELD name, address, writer WHERE writer AND name = 'neo4j' RETURN address`
	var old []string
	waitUntil(t, "writer", func() bool {
		old, _ = s.ask(0, "system", writers)
		return len(old) == 1
	})
	lost := slices.IndexFunc(s.addresses, func(a addresses) bool { return a.Bolt == old[0] })
	s.stop(lost)
	start := time.Now()
	waitUntil(t, "another writer", func() bool {
		now, err := s.ask((lost+1)%3, "system", writers)
		return err == nil && len(now) == 1 && now[0] != old[0]
	})
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the old writer is there for %v", took)
	}
}
