package cluster

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// notifications runs a command on the leader of the catalogs, and returns the
// status and the text of each notification, in order.
func (s *testServers) notifications(query string) (found []string) {
	s.t.Helper()
	ctx := context.Background()
	driver, err := neo4j.NewDriverWithContext("bolt://"+s.addresses[s.leaderIndex()].Bolt, neo4j.NoAuth())
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = driver.Close(ctx) }()
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system"})
	defer func() { _ = session.Close(ctx) }()
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}
	summary, err := result.Consume(ctx)
	if err != nil {
		s.t.Fatalf("%s: %v", query, err)
	}
	for _, status := range summary.GqlStatusObjects() {
		if status.IsNotification() {
			found = append(found, status.GqlStatus()+" "+status.StatusDescription())
		}
	}
	slices.Sort(found)
	return found
}

func TestNotificationsAboutServers(t *testing.T) {
	s := newTestClusterWithClients(t, 4)
	ids := s.command(`SHOW SERVERS YIELD serverId ORDER BY serverId`)
	check := func(query string, want ...string) {
		t.Helper()
		if got := s.notifications(query); !slices.Equal(got, want) {
			t.Errorf("%s:\ngot  %s\nwant %s", query, strings.Join(got, "\n     "), strings.Join(want, "\n     "))
		}
	}
	check(`ENABLE SERVER '`+ids[0]+`'`, "00N80 note: successful completion - server already enabled. The command 'ENABLE SERVER' has no effect. Server '"+ids[0]+"' is already enabled. Verify that this is the intended server.")
	check(`REALLOCATE DATABASES`, "00N82 note: successful completion - no databases reallocated. The command 'REALLOCATE DATABASES' has no effect. No databases were reallocated. No better allocation is currently possible.")
	got := s.notifications(`CREATE DATABASE films TOPOLOGY 2 PRIMARIES 1 SECONDARY WAIT`)
	var caughtUp []string
	for _, row := range s.command(`SHOW DATABASE films YIELD serverID, address RETURN serverID + "' at address '" + address AS server ORDER BY server`) {
		caughtUp = append(caughtUp, "03N85 info: server has caught up. Server '"+row+"' has caught up.")
	}
	if len(got) != 3 || !slices.Equal(got, caughtUp) {
		t.Errorf("WAIT: got %q, want %q", got, caughtUp)
	}
	const sameTopology = "00N84 note: successful completion - requested topology matched current topology. The command 'ALTER DATABASE' has no effect. The requested topology matched the current topology. No allocations were changed."
	check(`ALTER DATABASE films SET TOPOLOGY 2 PRIMARIES 1 SECONDARY`, sameTopology)
	check(`ALTER DATABASE films SET TOPOLOGY 2 PRIMARIES 1 SECONDARY SET OPTION txLogEnrichment 'DIFF'`)

	check(`CALL dbms.cluster.cordonServer('` + ids[2] + `')`)
	check(`CALL dbms.cluster.cordonServer('`+ids[2]+`')`, "00N81 note: successful completion - server already cordoned. The command 'CORDON SERVER' has no effect. Server '"+ids[2]+"' is already cordoned. Verify that this is the intended server.")
	cordoned := "00N83 note: successful completion - cordoned servers existed during allocation. Cordoned servers existed when making an allocation decision. Server(s) '" + ids[2] + "' are cordoned. This can impact allocation decisions."
	check(`CREATE DATABASE songs TOPOLOGY 1 PRIMARY`, cordoned)
	check(`CREATE DATABASE songs IF NOT EXISTS TOPOLOGY 1 PRIMARY`)
	check(`ALTER DATABASE songs SET TOPOLOGY 1 PRIMARY 1 SECONDARY`, cordoned)
	check(`DEALLOCATE DATABASES FROM SERVER '`+ids[2]+`'`, cordoned)
}

func TestNotificationsAboutSlowServers(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	lost := (s.leaderIndex() + 1) % 3
	s.stop(lost)
	found := s.notifications(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 6 SECONDS`)
	slices.Sort(found)
	if len(found) != 3 || !strings.HasPrefix(found[0], "01N82 warn: server is not available. Server '") || !strings.HasPrefix(found[1], "03N85 ") || !strings.HasPrefix(found[2], "03N85 ") {
		t.Errorf("got %q", found)
	}
}
