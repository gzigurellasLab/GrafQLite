package cluster

import (
	"fmt"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

func TestNextLeader(t *testing.T) {
	servers := func(own leaderCandidate, others ...leaderCandidate) []leaderCandidate {
		return append([]leaderCandidate{own}, others...)
	}
	for name, test := range map[string]struct {
		servers  []leaderCandidate
		tag      string
		balanced bool
		want     string
	}{
		"fewest":             {servers(leaderCandidate{leads: 3}, leaderCandidate{id: "b", leads: 1}, leaderCandidate{id: "c"}), "", true, "c"},
		"difference of one":  {servers(leaderCandidate{leads: 2}, leaderCandidate{id: "b", leads: 1}), "", true, ""},
		"no balancing":       {servers(leaderCandidate{leads: 9}, leaderCandidate{id: "b"}), "", false, ""},
		"read-only target":   {servers(leaderCandidate{leads: 9}, leaderCandidate{id: "b", readOnly: true}), "", true, ""},
		"read-only leader":   {servers(leaderCandidate{readOnly: true}, leaderCandidate{id: "b", readOnly: true}, leaderCandidate{id: "c", leads: 9}), "", false, "c"},
		"all read-only":      {servers(leaderCandidate{readOnly: true}, leaderCandidate{id: "b", readOnly: true}), "", false, ""},
		"tag":                {servers(leaderCandidate{}, leaderCandidate{id: "b"}, leaderCandidate{id: "c", tags: []string{"West", "gpu"}, leads: 9}), "west", false, "c"},
		"leader has the tag": {servers(leaderCandidate{tags: []string{"west"}, leads: 9}, leaderCandidate{id: "b", tags: []string{"west"}}), "west", true, ""},
		"nobody has the tag": {servers(leaderCandidate{leads: 9}, leaderCandidate{id: "b"}), "west", true, ""},
		"read-only with tag": {servers(leaderCandidate{readOnly: true}, leaderCandidate{id: "b"}, leaderCandidate{id: "c", leads: 9, tags: []string{"west"}}), "west", true, "c"},
	} {
		if got := nextLeader(test.servers[0], test.servers[1:], test.tag, test.balanced); got != test.want {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
}

func TestLeadersAreBalanced(t *testing.T) {
	must(t, cypher.SetAtStartup("db.cluster.raft.leader_transfer.priority_tag.films1=west"))
	s := newTestServers(t, 3, 3)
	s.withoutUsers, s.balanced = true, true
	s.serveBolt()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	command := func(query string) { // again if the leader changes meanwhile
		waitUntil(t, query, func() bool {
			_, err := s.ask(s.leaderIndex(), "system", query)
			return err == nil
		})
	}
	for i := range 4 {
		command(fmt.Sprintf(`CREATE DATABASE films%d IF NOT EXISTS TOPOLOGY 3 PRIMARIES WAIT`, i))
	}
	// With system and neo4j, there are six databases.
	s.show(0, `SHOW DATABASES YIELD address, writer WHERE writer RETURN address`, "server0", "server0", "server1", "server1", "server2", "server2")

	// The leader of this database stays on a server with the tag of the setting.
	for i, tag := range []string{"east", "west", "east"} {
		command(fmt.Sprintf(`ALTER SERVER '%s' SET OPTIONS {tags: ['%s']}`, s.nodes[i].self.ID, tag))
	}
	s.show(0, `SHOW DATABASE films1 YIELD address, writer WHERE writer RETURN address`, "server1")
}

func TestLeaderHandsOver(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT`)
	s.show(0, `SHOW DATABASES YIELD currentPrimariesCount AS copies WHERE copies <> 3 RETURN copies`)
	leading := s.leaderIndex()
	before := s.nodes[leading]
	led := before.ledGroups()
	if len(led) == 0 {
		t.Fatal("the leader of the catalogs leads nothing")
	}
	before.HandOver(5 * time.Second)
	if now := before.ledGroups(); len(now) != 0 {
		t.Errorf("the server still leads %d groups of %d", len(now), len(led))
	}
	s.stop(leading)
	s.write("films", "CREATE (:Film)")
}

func TestServerAloneDoesNotWaitToHandOver(t *testing.T) {
	s := newTestClusterWithClients(t, 1)
	began := time.Now()
	s.nodes[0].HandOver(5 * time.Second)
	if waited := time.Since(began); waited > time.Second {
		t.Errorf("waited %s", waited)
	}
}
