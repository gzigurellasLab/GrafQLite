package cluster

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
)

// serveBolt gives each server a Bolt port. The password of the user neo4j is
// password0 for the first server, password1 for the second, and so on.
func (s *testServers) serveBolt() {
	s.ports, s.relays = make([]net.Listener, len(s.nodes)), make([]net.Listener, len(s.nodes))
	s.servers = make([]*boltserver.Server, len(s.nodes))
	s.prepare = func(i int, node *Node) {
		server := boltserver.NewServerWithManagerAndAuth(node.Manager(), "test", "neo4j", "password"+string(rune('0'+i)))
		if s.withoutUsers {
			server = boltserver.NewServerWithManager(node.Manager(), "test")
		}
		listener, err := net.Listen("tcp", s.addresses[i].Bolt)
		if err != nil {
			s.t.Fatal(err)
		}
		relays, err := net.Listen("tcp", s.addresses[i].Routing)
		if err != nil {
			s.t.Fatal(err)
		}
		server.RelayTo(nil, 5*time.Second)
		go func() { _ = server.Serve(listener) }()
		go func() { _ = server.ServeRelays(relays) }()
		s.relays[i], s.servers[i] = relays, server
		s.ports[i] = listener
	}
	for i := range s.addresses {
		s.addresses[i].Bolt = freeAddress(s.t)
	}
}

// run runs a query on one server.
func (s *testServers) run(i int, user, password, database, query string) error {
	s.t.Helper()
	driver, err := neo4j.NewDriverWithContext("bolt://"+s.addresses[i].Bolt, neo4j.BasicAuth(user, password, ""))
	if err != nil {
		s.t.Fatal(err)
	}
	ctx := context.Background()
	defer func() { _ = driver.Close(ctx) }()
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: database})
	defer func() { _ = session.Close(ctx) }()
	result, err := session.Run(ctx, query, nil)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

func (s *testServers) leaderIndex() int {
	leader := s.leader()
	for i, node := range s.nodes {
		if node == leader {
			return i
		}
	}
	return -1
}

func TestServersHaveTheSameUsers(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.serveBolt()
	s.startAll()
	// All servers take the password of the one that has founded the cluster.
	password := ""
	waitUntil(t, "common password", func() bool {
		for _, one := range []string{"password0", "password1", "password2"} {
			password = one
			if s.run(0, "neo4j", one, "system", `SHOW CURRENT USER`) == nil &&
				s.run(1, "neo4j", one, "system", `SHOW CURRENT USER`) == nil && s.run(2, "neo4j", one, "system", `SHOW CURRENT USER`) == nil {
				return true
			}
		}
		return false
	})
	s.expect("neo4j", 3, countNodes, "[[0]]")
	leader := s.leaderIndex()
	for _, command := range []string{
		`CREATE USER alice SET PASSWORD 'alicealice' CHANGE NOT REQUIRED`, `GRANT ROLE reader TO alice`,
	} {
		if err := s.run(leader, "neo4j", password, "system", command); err != nil {
			t.Fatal(err)
		}
	}
	for i := range s.nodes {
		waitUntil(t, "new user", func() bool { return s.run(i, "alice", "alicealice", "neo4j", countNodes) == nil })
	}
	if err := s.run(leader, "neo4j", password, "system", `DENY MATCH {*} ON GRAPH neo4j TO reader`); err != nil {
		t.Fatal(err)
	}
	if err := s.run(leader, "neo4j", password, "system", `DROP USER alice`); err != nil {
		t.Fatal(err)
	}
	for i := range s.nodes {
		waitUntil(t, "end of the user", func() bool { return s.run(i, "alice", "alicealice", "neo4j", countNodes) != nil })
	}
	// Another server does not change the users, also not in its memory.
	other := (leader + 1) % 3
	if err := s.run(other, "neo4j", password, "system", `CREATE USER bob SET PASSWORD 'bobbobbob' CHANGE NOT REQUIRED`); err == nil {
		t.Error("a server that is not the leader creates a user")
	}
	if err := s.run(other, "bob", "bobbobbob", "neo4j", countNodes); err == nil {
		t.Error("the refused user can log in")
	}
	// They are still there after a restart.
	s.stop(other)
	for i := range s.addresses {
		if i == other {
			s.mu.Lock()
			s.addresses[i].Bolt = freeAddress(t)
			s.mu.Unlock()
		}
	}
	s.start(other)
	if err := s.run(other, "neo4j", password, "system", `SHOW CURRENT USER`); err != nil {
		t.Error(err)
	}
}
