package cluster

import (
	"fmt"
	"strings"
	"testing"
)

// A program that reads captured changes can go on at any server, also if the
// one that it used is gone.
func TestCapturedChangesAreTheSameOnAllServers(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`ALTER DATABASE neo4j SET OPTION txLogEnrichment 'FULL' WAIT`)
	current := func(i int) string {
		t.Helper()
		rows, err := s.ask(i, "neo4j", "CALL db.cdc.current() YIELD id RETURN id")
		if err != nil {
			return err.Error()
		}
		return rows[0]
	}
	changes := func(i int, from string) string {
		t.Helper()
		rows, err := s.ask(i, "neo4j", fmt.Sprintf(`CALL db.cdc.query('%s', []) YIELD id, txId, seq, metadata, event
			RETURN id + ' ' + txId + ' ' + seq + ' ' + metadata.serverId + ' ' + metadata.txCommitTime + ' ' + event.operation + ' ' + event.state.after.properties.n`, from))
		if err != nil {
			return err.Error() // it is starting
		}
		return strings.Join(rows, "\n")
	}
	same := func(name string, want int, of func(i int) string) string {
		t.Helper()
		var all []string
		waitUntil(t, name+" on all servers", func() bool {
			all = nil
			for i, node := range s.nodes {
				if node != nil {
					all = append(all, of(i))
				}
			}
			for _, one := range all {
				if one != all[0] || len(strings.Split(one, "\n")) != want {
					return false
				}
			}
			return true
		})
		return all[0]
	}
	for i := range s.nodes { // as the command has waited for them
		if got := current(i); strings.Contains(got, "Disabled") {
			t.Errorf("server %d: %s", i, got)
		}
	}
	start := same("current", 1, current)
	s.write("neo4j", "CREATE (:A {n: 'one'}), (:A {n: 'two'})")
	s.write("neo4j", "CREATE (:A {n: 'three'})")
	first := same("changes", 3, func(i int) string { return changes(i, start) })
	middle, _, _ := strings.Cut(strings.Split(first, "\n")[1], " ")

	gone := s.leaderIndex()
	s.stop(gone)
	s.write("neo4j", "CREATE (:A {n: 'four'})")
	after := same("changes after the leader is gone", 2, func(i int) string { return changes(i, middle) })
	if !strings.HasPrefix(after, strings.Split(first, "\n")[2]) || !strings.HasSuffix(after, " c four") {
		t.Errorf("got %s\nafter %s", after, first)
	}
	s.start(gone)
	same("changes after it is back", 4, func(i int) string { return changes(i, start) })
}
