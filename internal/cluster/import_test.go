package cluster

import (
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// standalone fills the directory of a server that has no cluster.
func standalone(t *testing.T, root string) {
	t.Helper()
	films, err := db.Open(filepath.Join(root, "films")) // with the layout of old versions
	must(t, err)
	_, err = films.Query(`CREATE (:Film)`)
	must(t, err)
	must(t, films.Close())
	manager, err := db.OpenManager(root)
	must(t, err)
	_ = boltserver.NewServerWithManagerAndAuth(manager, "test", "neo4j", "password0")
	must(t, manager.Create("quiet"))
	quiet, err := manager.Get("quiet")
	must(t, err)
	_, err = quiet.Query(`CREATE (), ()`)
	must(t, err)
	must(t, manager.SetAccess("quiet", true))
	must(t, manager.Create("stopped"))
	must(t, manager.Stop("stopped"))
	must(t, manager.CreateAlias("cinema", "films"))
	first, err := manager.Get("neo4j")
	must(t, err)
	for range 3 {
		_, err = first.Query(`CREATE (:Node)`)
		must(t, err)
	}
	must(t, manager.Close())
}

func TestStandaloneServerBecomesACluster(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.serveBolt()
	standalone(t, s.roots[2])
	s.startAll()
	waitUntil(t, "the databases", func() bool {
		rows, err := s.ask(s.leaderIndex(), "system", `SHOW DATABASES YIELD name, currentStatus, access WHERE name <> 'system' RETURN name + ' ' + currentStatus + ' ' + access AS one ORDER BY one`)
		return err == nil && fmt.Sprint(rows) == "[films online read-write neo4j online read-write quiet online read-only stopped offline read-write]"
	})
	rows := s.command(`SHOW SERVERS YIELD state, hosting RETURN state + ' ' + size(hosting) AS one ORDER BY one`)
	if want := `["Enabled 4" "Free 1" "Free 1"]`; fmt.Sprintf("%q", rows) != want {
		t.Errorf("got %q, want %s", rows, want)
	}
	for _, row := range s.command(`SHOW SERVERS YIELD serverId, state WHERE state = 'Free' RETURN serverId`) {
		s.command(`ENABLE SERVER '` + row + `'`)
	}
	s.command(`START DATABASE stopped WAIT 30 SECONDS`)
	for name, count := range map[string]int{"cinema": 1, "neo4j": 3, "stopped": 0} {
		s.command(`ALTER DATABASE ` + strings.Replace(name, "cinema", "films", 1) + ` SET TOPOLOGY 3 PRIMARIES`)
		for i := range s.nodes {
			waitUntil(t, "the nodes of "+name, func() bool {
				rows, err := s.ask(i, name, countNodes)
				return err == nil && fmt.Sprint(rows) == fmt.Sprintf("[%d]", count)
			})
		}
	}
	s.command(`ALTER DATABASE quiet SET TOPOLOGY 3 PRIMARIES`)
	s.expect("quiet", 3, countNodes, "[[2]]")

	for i := range s.nodes {
		s.stop(i)
	}
	s.startAll()
	s.expect("films", 3, countNodes, "[[1]]")
}

func TestUsersOfAStandaloneServer(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.serveBolt()
	manager, err := db.OpenManager(s.roots[1])
	must(t, err)
	server := boltserver.NewServerWithManagerAndAuth(manager, "test", "neo4j", "password1")
	listener, err := net.Listen("tcp", s.addresses[1].Bolt)
	must(t, err)
	go func() { _ = server.Serve(listener) }()
	must(t, s.run(1, "neo4j", "password1", "system", `CREATE USER ada SET PASSWORD 'love-of-numbers' CHANGE NOT REQUIRED`))
	must(t, listener.Close())
	must(t, manager.Close())
	s.startAll()
	for i := range s.nodes {
		waitUntil(t, "the user", func() bool { return s.run(i, "ada", "love-of-numbers", "system", `SHOW CURRENT USER`) == nil })
	}
}

// Two servers with databases cannot be one cluster, as one of them would lose
// its own.
func TestTwoStandaloneServers(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.withoutUsers = true
	s.serveBolt()
	standalone(t, s.roots[0])
	standalone(t, s.roots[1])
	for i := range s.nodes {
		s.start(i)
	}
	waitUntil(t, "the error", func() bool {
		return strings.Contains(lastError(s.nodes[0]), "has other databases") && strings.Contains(lastError(s.nodes[1]), "has other databases")
	})
	for i, node := range s.nodes {
		if node.currentState().Cluster != "" {
			t.Errorf("server %d is in a cluster", i)
		}
	}

	// One of them gives up its databases.
	s.stop(0)
	if _, err := db.OpenManager(s.roots[0]); err == nil || !strings.Contains(err.Error(), "unbind-server") {
		t.Errorf("as a server on its own: %v", err)
	}
	directory, err := UnbindServer(s.roots[0])
	must(t, err)
	films, err := db.OpenSingleFile(filepath.Join(directory, "films.gqlite"))
	must(t, err)
	result, err := films.Query(countNodes)
	if err != nil || fmt.Sprint(result.Rows) != "[[1]]" {
		t.Errorf("%v, %v", result, err)
	}
	must(t, films.Close())
	s.start(0)
	s.leader()
	s.expect("films", 1, countNodes, "[[1]]")
}

func TestOldDatabaseInTheDirectoryOfTheCluster(t *testing.T) {
	root := t.TempDir()
	old, err := db.Open(filepath.Join(root, "cluster"))
	must(t, err)
	_, err = old.Query(`CREATE ()`)
	must(t, err)
	must(t, old.Close())
	if _, err := Open(Config{Root: root, ClusterAddress: "localhost:1", RaftAddress: "localhost:2"}); err == nil || !strings.Contains(err.Error(), "gql convert") {
		t.Errorf("got %v", err)
	}
	manager, err := db.OpenManager(root)
	must(t, err)
	if names := manager.Names(); !slices.Equal(names, []string{"cluster", "neo4j"}) {
		t.Errorf("%q", names)
	}
	must(t, manager.Close())
}

// A server that stops in the middle goes on at the next start.
func TestImportThatIsInterrupted(t *testing.T) {
	complete := t.TempDir()
	standalone(t, complete)
	for _, step := range []string{"before the catalogs", "before the files", "between the files", "before the end"} {
		root := filepath.Join(t.TempDir(), "root")
		must(t, os.CopyFS(root, os.DirFS(complete)))
		importStep = func(now string) error {
			if now == step {
				return fmt.Errorf("stopped %s", step)
			}
			return nil
		}
		config := Config{Root: root, ClusterAddress: "localhost:1", RaftAddress: "localhost:2"}
		_, err := Open(config)
		importStep = func(string) error { return nil }
		if err == nil || !strings.Contains(err.Error(), step) {
			t.Fatalf("%s: %v", step, err)
		}
		node, err := Open(config)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		databases := node.Manager().ClusterDatabases()
		for _, name := range []string{"films", "neo4j", "quiet", "stopped"} {
			if databases[name] == nil || !node.Manager().HasCopy(databases[name].ID) {
				t.Errorf("%s: no %s", step, name)
			}
		}
		if len(databases) != 4 || node.currentState().Importing != nil {
			t.Errorf("%s: %v, %v", step, slices.Sorted(maps.Keys(databases)), node.currentState().Importing)
		}
		must(t, node.Close())
		if _, err := os.Stat(filepath.Join(root, "topology.json")); err == nil {
			t.Errorf("%s: the old catalogs are still there", step)
		}
	}
}

func lastError(n *Node) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lastError
}
