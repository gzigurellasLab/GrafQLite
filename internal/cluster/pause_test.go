package cluster

import (
	"fmt"
	"testing"
	"time"
)

func TestPauseOfASecondaryCopy(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 1 PRIMARY 2 SECONDARIES WAIT 30 SECONDS`)
	s.write("films", `CREATE ()`)
	s.expect("films", 3, countNodes, "[[1]]")
	var secondaries []int
	primary := 0
	for i := range s.nodes {
		if s.nodes[i].status().Copies[s.id(i, "films")].leads() {
			primary = i
		} else {
			secondaries = append(secondaries, i)
		}
	}
	pause := func(i int, call, want string) {
		t.Helper()
		if rows, err := s.ask(i, "films", `CYPHER 5 CALL dbms.cluster.`+call); err != nil || fmt.Sprint(rows) != want {
			t.Errorf("%s: got %q, %v, want %s", call, rows, err, want)
		}
	}
	count := func(i int, want string) {
		t.Helper()
		if rows, err := s.ask(i, "films", countNodes); err != nil || fmt.Sprint(rows) != want {
			t.Errorf("server %d: got %q, %v, want %s", i, rows, err, want)
		}
	}
	pause(secondaries[0], `secondaryReplicationDisable('films', true)`, "[Paused]")
	s.write("films", `CREATE ()`)
	waitUntil(t, "the other secondary", func() bool {
		rows, err := s.ask(secondaries[1], "films", countNodes)
		return err == nil && fmt.Sprint(rows) == "[2]"
	})
	time.Sleep(5 * s.nodes[0].config.Poll)
	count(primary, "[2]")
	count(secondaries[0], "[1]")
	pause(secondaries[0], `readReplicaToggle('films', false)`, "[Running]")
	s.expect("films", 3, countNodes, "[[2]]")

	for i, call := range map[int]string{primary: `('films', true)`, secondaries[0]: `('nobody', true)`, secondaries[1]: `('neo4j', true)`} {
		if rows, err := s.ask(i, "films", `CALL dbms.cluster.secondaryReplicationDisable`+call); err == nil {
			t.Errorf("%s: %q", call, rows)
		}
	}

	// A server that decides about changes cannot be paused.
	pause(secondaries[0], `secondaryReplicationDisable('films', true)`, "[Paused]")
	s.command(`ALTER DATABASE films SET TOPOLOGY 3 PRIMARIES`)
	waitUntil(t, "the primaries", func() bool { return s.copies("films") == "primary online, primary online, primary online" })
	s.write("films", `CREATE ()`)
	s.expect("films", 3, countNodes, "[[3]]")
}
