package cluster

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// holders returns the indexes of the servers where queries find a database.
func (s *testServers) holders(name string) (found []int) {
	for i, node := range s.nodes {
		if node == nil {
			continue
		}
		if _, err := node.Manager().Get(name); err == nil {
			found = append(found, i)
		}
	}
	return found
}

// change changes the catalog. Servers on a busy computer can elect another
// leader at any time, and the leader can learn late which servers there are.
func (s *testServers) change(do func(*db.Manager) error) {
	s.t.Helper()
	var last error
	defer func() {
		if s.t.Failed() {
			s.t.Logf("the last error: %v", last)
		}
	}()
	waitUntil(s.t, "change of the catalog", func() bool {
		for _, node := range s.nodes {
			if node == nil {
				continue
			}
			err := do(node.Manager())
			if err == nil {
				return true
			}
			if !errors.Is(err, db.ErrNotLeader) {
				last = err
			}
		}
		return false
	})
}

// write runs a query on the leader of a database. The leader can take a moment
// to learn that the database is no replica any more.
func (s *testServers) write(name, query string) {
	s.t.Helper()
	var last error
	waitUntil(s.t, "leader of "+name, func() bool {
		for _, i := range s.holders(name) {
			database, err := s.nodes[i].Manager().Get(name)
			if err != nil {
				continue
			}
			if _, last = database.Query(query); last == nil {
				return true
			}
			switch codeOf(last) {
			case "Neo.ClientError.Cluster.NotALeader", "Neo.ClientError.General.WriteOnReadOnlyAccessDatabase", "Neo.TransientError.Transaction.LeaderSwitch":
			default:
				s.t.Fatal(last)
			}
		}
		return false
	})
}

// read returns what each server with the database answers.
func (s *testServers) read(name, query string) (answers []string) {
	for _, i := range s.holders(name) {
		database, err := s.nodes[i].Manager().Get(name)
		if err != nil {
			continue
		}
		result, err := database.Query(query)
		if err != nil {
			s.t.Error(err)
			continue
		}
		answers = append(answers, fmt.Sprint(result.Rows))
	}
	return answers
}

// expect waits until as many servers have the database and give this answer.
func (s *testServers) expect(name string, copies int, query, want string) {
	s.t.Helper()
	var got []string
	defer func() {
		if s.t.Failed() {
			s.t.Logf("answers: %q", got)
		}
	}()
	waitUntil(s.t, fmt.Sprintf("%d copies of %s with %s", copies, name, want), func() bool {
		got = s.read(name, query)
		return len(got) == copies && !slices.ContainsFunc(got, func(one string) bool { return one != want })
	})
}

func (s *testServers) startAll() {
	s.t.Helper()
	for i := range s.nodes {
		s.start(i)
	}
	s.leader()
}

// files returns how many files of databases the servers have.
func (s *testServers) files() int {
	total := 0
	for _, root := range s.roots {
		found, _ := filepath.Glob(filepath.Join(root, ".databases", "*.gqlite"))
		total += len(found)
	}
	return total
}

const countNodes = `MATCH (n) RETURN count(n)`

func TestClusterHasADefaultDatabase(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.write("neo4j", `CREATE (:Movie)`)
	s.expect("neo4j", 3, countNodes, "[[1]]")
	for i := range s.nodes {
		s.stop(i)
	}
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[1]]")
	s.write("neo4j", `CREATE (:Movie)`)
	s.expect("neo4j", 3, countNodes, "[[2]]")
}

func TestDatabasesComeAndGo(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.change(func(m *db.Manager) error {
		return m.CreateInCluster(db.ClusterCreation{Name: "movies", Primaries: 1, Secondaries: 1})
	})
	s.write("movies", `CREATE (:Movie)`)
	s.expect("movies", 2, countNodes, "[[1]]")
	if got := s.files(); got != 5 {
		t.Errorf("files = %d", got)
	}
	// More copies get what is there.
	s.change(func(m *db.Manager) error { return m.SetClusterTopology("movies", 2, 1) })
	s.expect("movies", 3, countNodes, "[[1]]")
	s.change(func(m *db.Manager) error { return m.Stop("movies") })
	waitUntil(t, "stop", func() bool { return len(s.holders("movies")) == 0 })
	s.change(func(m *db.Manager) error { return m.Start("movies") })
	s.expect("movies", 3, countNodes, "[[1]]")
	// A server that is gone removes its file when it is back.
	s.stop(1)
	s.change(func(m *db.Manager) error { return m.Drop("movies") })
	waitUntil(t, "removal of two files", func() bool { return s.files() == 4 })
	s.start(1)
	waitUntil(t, "removal of all files", func() bool { return s.files() == 3 })
	// A new database with the name has nothing of the old one.
	s.change(func(m *db.Manager) error { return m.CreateInCluster(db.ClusterCreation{Name: "movies", Primaries: 3}) })
	s.expect("movies", 3, countNodes, "[[0]]")
}

func TestDatabaseNeedsEnoughServers(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.startAll()
	manager := s.leader().Manager()
	for _, c := range []db.ClusterCreation{
		{Name: "a", Primaries: 4}, {Name: "b", Primaries: 2, Secondaries: 2}, {Name: "c"}, {Name: "d", Primaries: 12}, {Name: "e", Primaries: 1, Secondaries: 21},
	} {
		if err := manager.CreateInCluster(c); err == nil {
			t.Errorf("%+v is created", c)
		}
		if manager.Exists(c.Name) {
			t.Errorf("%s exists", c.Name)
		}
	}
	if err := manager.SetClusterTopology("neo4j", 1, 0); err == nil {
		t.Error("three primaries become one")
	}
}

// A copy moves to another server while the old one still votes.
func TestFewerPrimaries(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	s.write("neo4j", `CREATE (:Movie)`)
	if err := s.leader().Manager().SetClusterTopology("neo4j", 2, 0); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "two copies", func() bool { return s.files() == 2 })
	s.write("neo4j", `CREATE (:Movie)`)
	s.expect("neo4j", 2, countNodes, "[[2]]")
}

// Servers stop and start again at any moment. A confirmed write is on all of
// them in the end, and only once.
func TestConfirmedWritesSurviveFailures(t *testing.T) {
	s := newTestServers(t, 3, 3)
	s.startAll()
	s.expect("neo4j", 3, countNodes, "[[0]]")
	var confirmed []string
	next := 0
	for round := range 12 {
		for range 20 {
			s.writeOnce(fmt.Sprintf(`CREATE (:Number {value: %d})`, next), func() { confirmed = append(confirmed, fmt.Sprint(next)) })
			next++
		}
		i := round % 3
		if round%2 == 0 { // the one that leads
			for holder, node := range s.nodes {
				if one := node.openCopies()[s.id(holder, "neo4j")]; one != nil && one.member.leads() {
					i = holder
				}
			}
		}
		s.stop(i)
		for range 10 {
			s.writeOnce(fmt.Sprintf(`CREATE (:Number {value: %d})`, next), func() { confirmed = append(confirmed, fmt.Sprint(next)) })
			next++
		}
		s.start(i)
	}
	if len(confirmed) < 100 {
		t.Errorf("only %d of %d writes are confirmed", len(confirmed), next)
	}
	s.expect("neo4j", 3, fmt.Sprintf(`MATCH (n:Number) WHERE n.value IN [%s] RETURN count(n), count(DISTINCT n.value)`, strings.Join(confirmed, ",")),
		fmt.Sprintf("[[%d %d]]", len(confirmed), len(confirmed)))
	waitUntil(t, "equal copies", func() bool {
		answers := s.read("neo4j", `MATCH (n:Number) RETURN collect(n.value)`)
		return len(answers) == 3 && answers[0] == answers[1] && answers[1] == answers[2]
	})
}

func (s *testServers) id(server int, name string) string {
	return s.nodes[server].catalogs.Load().databases[name].ID
}

// writeOnce tries a write on the servers until one of them does not refuse it.
func (s *testServers) writeOnce(query string, done func()) {
	s.t.Helper()
	waitUntil(s.t, "leader", func() bool {
		for _, i := range s.holders("neo4j") {
			database, err := s.nodes[i].Manager().Get("neo4j")
			if err != nil {
				continue
			}
			_, err = database.Query(query)
			if err == nil {
				done()
				return true
			}
			if codeOf(err) != "Neo.ClientError.Cluster.NotALeader" {
				return true // it can be there or not
			}
		}
		return false
	})
}
