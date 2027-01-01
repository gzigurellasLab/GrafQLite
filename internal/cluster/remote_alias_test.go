package cluster

import (
	"fmt"
	"testing"
)

func TestRemoteAliasesInACluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	other := newTestServers(t, 1, 1)
	other.serveBolt()
	other.startAll()
	other.expect("neo4j", 1, countNodes, "[[0]]")
	s.command("CREATE ALIAS away FOR DATABASE neo4j AT 'bolt://" + other.addresses[0].Bolt + "' USER neo4j PASSWORD 'password0' DRIVER {ssl_enforced: false}")
	check := func() {
		t.Helper()
		for i := range s.nodes {
			waitUntil(t, "the remote database", func() bool {
				rows, err := s.ask(i, "away", countNodes)
				return err == nil && fmt.Sprint(rows) == "[0]"
			})
		}
	}
	check()
	s.stop(s.leaderIndex())
	s.command(`CREATE ALIAS here FOR DATABASE neo4j`) // on another server
	for i, node := range s.nodes {
		if node == nil {
			s.start(i)
		}
	}
	check()
	s.command("ALTER ALIAS away SET DATABASE PASSWORD 'wrong'")
	s.command("ALTER ALIAS away SET DATABASE PASSWORD 'password0'")
	check()
}
