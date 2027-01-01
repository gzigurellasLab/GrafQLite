package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// A rolling restart stops one server after the other. Nobody should have to
// wait until the others notice that their leader is gone.
func TestLeaderOfClusterStops(t *testing.T) {
	processes := newTestProcesses(t, 3, "initial.dbms.default_primaries_count=3")
	for _, process := range processes {
		process.start()
	}
	processes[0].waitFor("system", "SHOW DATABASE neo4j YIELD currentPrimariesCount RETURN DISTINCT currentPrimariesCount", int64(3))
	writer := processes[0].run("bolt", "system", "SHOW DATABASE neo4j YIELD address, writer WHERE writer RETURN address")
	leader := slices.IndexFunc(processes, func(process *testProcess) bool {
		return len(writer) == 1 && strings.HasSuffix(writer[0].(string), ":"+process.ports[0])
	})
	if leader < 0 {
		t.Fatalf("no process has the address %v", writer)
	}
	ended := processes[leader].stop()
	ends(t, ended, 5*time.Second)
	began := time.Now()
	processes[(leader+1)%3].run("neo4j", "neo4j", "CREATE (:Next)")
	if waited := time.Since(began); waited > 2*time.Second {
		t.Errorf("the next write took %s", waited)
	}
}
