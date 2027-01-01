package cluster

import (
	"slices"
	"strings"
	"testing"
)

func TestConnectionsOfAServer(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.expect("neo4j", 3, countNodes, "[[0]]")
	check := func(arguments, returned string) []string {
		t.Helper()
		rows, err := s.ask(0, "neo4j", "CALL dbms.cluster.checkConnectivity("+arguments+") YIELD serverId, name, address, `mode-constraint` AS mode, `port-name` AS port, `port-address` AS at, result RETURN "+returned)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := check(``, `address, mode, port, at, result ORDER BY address, port`)
	var want []string
	for _, other := range s.addresses[1:] {
		want = append(want,
			other.Bolt+" NONE CLUSTER "+other.Cluster+" Success",
			other.Bolt+" NONE INTRA_BOLT "+other.Routing+" Success",
			other.Bolt+" NONE RAFT "+other.Raft+" Success")
	}
	slices.Sort(want)
	if !slices.Equal(rows, want) {
		t.Errorf("got %q, want %q", rows, want)
	}
	leader := s.leaderIndex()
	rows, err := s.ask(leader, "neo4j", `CALL dbms.cluster.protocols()`)
	if err != nil {
		t.Fatal(err)
	}
	for i, other := range s.addresses {
		if i == leader {
			continue // the others connect with the leader, and it with them
		}
		if !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "outbound "+other.Raft+" raft 1 ") }) {
			t.Errorf("no connection with %s: %q", other.Raft, rows)
		}
	}
	if !slices.ContainsFunc(rows, func(row string) bool { return strings.HasPrefix(row, "inbound 127.0.0.1:") }) {
		t.Errorf("nobody connects: %q", rows)
	}

	stopped := s.nodes[2].currentState().Server
	s.stop(2)
	for _, port := range []string{"CLUSTER", "raft", "INTRA_BOLT"} {
		rows := check(`'`+port+`', '`+stopped+`'`, `serverId, port, result`)
		if len(rows) != 1 || !strings.HasPrefix(rows[0], stopped+" "+strings.ToUpper(port)+" Failed: ") {
			t.Errorf("%s: %q", port, rows)
		}
	}
	if rows := check(`'RAFT'`, `result STARTS WITH 'Failed' AS failed ORDER BY failed`); !slices.Equal(rows, []string{"false", "true"}) {
		t.Errorf("%q", rows)
	}
	for _, arguments := range []string{`'DISCOVERY'`, `'RAFT', 'nobody'`} {
		if rows, err := s.ask(0, "neo4j", `CALL dbms.cluster.checkConnectivity(`+arguments+`)`); err == nil {
			t.Errorf("%s: %q", arguments, rows)
		}
	}
}
