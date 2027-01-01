package cluster

import (
	"testing"
	"time"
)

// A new database takes several steps of several servers. They do not wait for
// the next poll after each of them.
func TestChangesDoNotWaitForPolls(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.poll = 3 * time.Second
	s.serveBolt()
	start := time.Now()
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	if took := time.Since(start); took > 12*time.Second {
		t.Errorf("the cluster took %v", took)
	}
	start = time.Now()
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT`)
	s.expect("films", 3, countNodes, "[[0]]")
	if took := time.Since(start); took > 9*time.Second {
		t.Errorf("the database took %v", took)
	}
}
