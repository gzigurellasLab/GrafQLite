package cluster

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
)

// testServers are servers that can be stopped and started again.
type testServers struct {
	servers      []*boltserver.Server
	balanced     bool // leaders move
	t            *testing.T
	roots        []string
	mu           sync.Mutex
	addresses    []addresses
	nodes        []*Node // nil for a stopped one
	minimum      int
	withoutUsers bool
	prepare      func(i int, node *Node) // before the start
	ports        []net.Listener          // for Bolt
	relays       []net.Listener          // for transactions of other servers
	poll         time.Duration           // or a short one
	dropped      *Node                   // does not have to be a member

	primaries, secondaries int // of the default database
}

func newTestServers(t *testing.T, count, minimum int) *testServers {
	t.Helper()
	s := &testServers{t: t, nodes: make([]*Node, count), minimum: minimum, primaries: 3}
	for range count {
		s.roots = append(s.roots, t.TempDir())
		s.addresses = append(s.addresses, addresses{Cluster: freeAddress(t), Raft: freeAddress(t), Routing: freeAddress(t)})
	}
	t.Cleanup(func() {
		for i := range s.nodes {
			s.stop(i)
		}
	})
	return s
}

var usedPorts sync.Map // of all tests, as they can be free for a moment

// freeAddress returns an address that nobody uses. The system does not give its
// port to a connection, as it takes those from 32768 on, so a stopped server
// can use it again.
//
// The tests of cmd/graphdb run at the same time, and use the ports from 21000
// on.
func freeAddress(t *testing.T) string {
	for range 100 {
		port := 10000 + rand.IntN(11000)
		if _, used := usedPorts.LoadOrStore(port, true); used {
			continue
		}
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err == nil {
			defer func() { _ = listener.Close() }()
			return listener.Addr().String()
		}
	}
	t.Fatal("no port is free")
	return ""
}

func (s *testServers) start(i int) *Node {
	s.t.Helper()
	listen := func(address string) net.Listener {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			s.t.Fatal(err)
		}
		return listener
	}
	own := s.addresses[i]
	node, err := Open(Config{
		Root: s.roots[i], BoltAddress: own.Bolt, ClusterAddress: own.Cluster, RaftAddress: own.Raft, RoutingAddress: own.Routing,
		ClusterListener: listen(own.Cluster), RaftListener: listen(own.Raft),
		Endpoints: func(context.Context) ([]string, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			var all []string
			for _, one := range s.addresses {
				all = append(all, one.Cluster)
			}
			return all, nil
		},
		MinimumPrimaries: s.minimum, DefaultPrimaries: s.primaries, DefaultSecondaries: s.secondaries, Primary: true, BalanceLeaders: s.balanced, Poll: cmp.Or(s.poll, 20*time.Millisecond), Tick: testTick,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	s.nodes[i] = node
	if s.prepare != nil {
		s.prepare(i, node)
	}
	node.Start()
	return node
}

// move gives a stopped server other addresses.
func (s *testServers) move(i int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.addresses[i] = addresses{Bolt: s.addresses[i].Bolt, Cluster: freeAddress(s.t), Raft: freeAddress(s.t), Routing: freeAddress(s.t)}
}

func (s *testServers) stop(i int) {
	if node := s.nodes[i]; node != nil {
		s.nodes[i] = nil
		if s.ports != nil {
			_ = s.ports[i].Close()
			_ = s.relays[i].Close()
		}
		if err := node.Close(); err != nil {
			s.t.Errorf("close server %d: %v", i, err)
		}
	}
}

// leader waits for a server that leads the catalogs, and that all running
// servers are members.
func (s *testServers) leader() *Node {
	s.t.Helper()
	var leader *Node
	waitUntil(s.t, "cluster of all servers", func() bool {
		leader = nil
		for _, node := range s.nodes {
			if node == nil || node == s.dropped {
				continue
			}
			system := node.systemMember()
			if system == nil || node.catalogs.Load().system == nil {
				return false
			}
			if system.group.Load().Members()[system.config.number] != consensus.Primary {
				return false
			}
			if system.leads() {
				leader = node
			}
		}
		return leader != nil
	})
	return leader
}

func (s *testServers) clusters() []string {
	found := map[string]bool{}
	for _, node := range s.nodes {
		if node != nil {
			found[node.currentState().Cluster] = true
		}
	}
	return slices.Sorted(maps.Keys(found))
}

func TestServersFormOneCluster(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.start(0)
	s.start(1)
	time.Sleep(300 * time.Millisecond)
	if got := s.clusters(); !slices.Equal(got, []string{""}) {
		t.Fatalf("two of three servers have founded %q", got)
	}
	s.start(2)
	leader := s.leader()
	if got := s.clusters(); len(got) != 1 || got[0] == "" {
		t.Fatalf("clusters = %q", got)
	}
	// The catalogs are the same everywhere.
	if err := leader.Manager().CreateComposite("library"); err != nil {
		t.Fatal(err)
	}
	for _, node := range s.nodes {
		waitUntil(t, "composite database", func() bool { return node.Manager().Exists("library") })
		if got := len(node.Manager().ClusterServers()); got != 3 {
			t.Errorf("a server knows %d servers", got)
		}
	}
}

func TestClusterSurvivesRestarts(t *testing.T) {
	s := newTestServers(t, 3, 3)
	for i := range s.nodes {
		s.start(i)
	}
	s.leader()
	before := s.clusters()
	for i := range s.nodes { // one after the other, with another address
		s.stop(i)
		s.move(i)
		name := fmt.Sprintf("without%d", i)
		if err := s.leaderOf(2).Manager().CreateComposite(name); err != nil {
			t.Fatal(err)
		}
		node := s.start(i)
		waitUntil(t, "change that was made meanwhile", func() bool { return node.Manager().Exists(name) })
	}
	for i := range s.nodes { // and all together
		s.stop(i)
	}
	for i := range s.nodes {
		s.start(i)
	}
	s.leader()
	if got := s.clusters(); !slices.Equal(got, before) {
		t.Errorf("clusters = %q, want %q", got, before)
	}
}

// leaderOf waits for a leader among the running servers.
func (s *testServers) leaderOf(running int) *Node {
	s.t.Helper()
	leader := s.leader()
	waitUntil(s.t, "majority", func() bool {
		leader = s.leader()
		return len(leader.livePeers()) >= running-1
	})
	return leader
}

func TestServerThatLostItsDiskJoinsAgain(t *testing.T) {
	s := newTestServers(t, 3, 3)
	for i := range s.nodes {
		s.start(i)
	}
	s.leader()
	s.stop(1)
	s.roots[1] = t.TempDir()
	s.start(1)
	s.leader()
	if got := s.clusters(); len(got) != 1 {
		t.Errorf("clusters = %q", got)
	}
}

func TestLaterServerJoins(t *testing.T) {
	s := newTestServers(t, 4, 3)
	for i := range 3 {
		s.start(i)
	}
	s.leader()
	node := s.start(3)
	s.leader()
	waitUntil(t, "four servers", func() bool { return len(node.Manager().ClusterServers()) == 4 })
	if got := s.clusters(); len(got) != 1 {
		t.Errorf("clusters = %q", got)
	}
}

// Servers start, stop, and come back at any moment while the cluster forms.
func TestServersNeverFormTwoClusters(t *testing.T) {
	for round := range 5 {
		seed := time.Now().UnixNano() + int64(round)
		random := rand.New(rand.NewPCG(uint64(seed), 0))
		s := newTestServers(t, 5, 3)
		for range 15 {
			i := random.IntN(len(s.nodes))
			if s.nodes[i] == nil {
				s.start(i)
			} else {
				s.stop(i)
			}
			time.Sleep(time.Duration(random.IntN(60)) * time.Millisecond)
		}
		for i, node := range s.nodes {
			if node == nil {
				s.start(i)
			}
		}
		s.leader()
		if got := s.clusters(); len(got) != 1 {
			t.Fatalf("seed %d: clusters = %q", seed, got)
		}
		for i := range s.nodes {
			s.stop(i)
		}
	}
}
