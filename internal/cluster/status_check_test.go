package cluster

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestStatusCheck(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	s.command(`CREATE DATABASE alone TOPOLOGY 1 PRIMARY WAIT 30 SECONDS`)
	check := func(i int, databases, returned string) []string {
		t.Helper()
		current := "neo4j"
		if strings.HasPrefix(databases, "['films'") {
			current = "system"
		}
		rows, err := s.ask(i, current, `CALL dbms.cluster.statusCheck(`+databases+`) YIELD database, serverId, serverName, address, replicationSuccessful, memberStatus, recognisedLeader, recognisedLeaderTerm, requester, error RETURN `+returned)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	for i := range s.nodes { // also those that do not lead
		rows := check(i, `[]`, `DISTINCT database, replicationSuccessful, memberStatus, recognisedLeaderTerm > 0, error ORDER BY database`)
		if want := []string{"films true APPLYING true <nil>", "neo4j true APPLYING true <nil>", "system true APPLYING true <nil>"}; !slices.Equal(rows, want) {
			t.Errorf("server %d: %q", i, rows)
		}
		rows = check(i, `['films'], 5000`, `address, requester, serverId = serverName, count(DISTINCT recognisedLeader)`)
		if own := s.addresses[i].Bolt + " true true 1"; len(rows) != 3 || !slices.Contains(rows, own) {
			t.Errorf("server %d: %q", i, rows)
		}
	}
	for name, want := range map[string]string{"nobody": "does not exist", "alone": "one primary"} {
		rows := check(0, `['`+name+`']`, `database, requester, error`)
		if len(rows) != 1 || !strings.HasPrefix(rows[0], name+" true ") || !strings.Contains(rows[0], want) {
			t.Errorf("%s: %q", name, rows)
		}
	}

	s.stop(2)
	counts := `memberStatus, replicationSuccessful, count(*) ORDER BY memberStatus`
	waitUntil(t, "another leader", func() bool {
		return fmt.Sprint(check(0, `['films', 'system'], 2000`, counts)) == "[APPLYING true 4 UNAVAILABLE true 2]"
	})
	s.stop(1)
	waitUntil(t, "the loss of the majority", func() bool {
		rows := check(0, `['films', 'system'], 200`, `DISTINCT replicationSuccessful`)
		return fmt.Sprint(rows) == "[false]"
	})
}
