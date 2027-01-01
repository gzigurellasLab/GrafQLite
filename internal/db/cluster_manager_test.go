package db

import (
	"errors"
	"slices"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// clusterManagers returns managers that share their catalogs. The first is the
// leader.
func clusterManagers(t *testing.T, count int) (*sharedLog, []*Manager) {
	l := &sharedLog{t: t}
	var managers []*Manager
	for i := range count {
		m, err := OpenClusterManager(t.TempDir(), string(rune('a'+i)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = m.Close() })
		managers = append(managers, m)
		replica, err := m.ReplicateCatalogs(l.propose, l.mayWrite(i), func() {})
		if err != nil {
			t.Fatal(err)
		}
		l.copies = append(l.copies, replica)
	}
	return l, managers
}

// saveDatabase puts a database into the catalogs.
func saveDatabase(t *testing.T, m *Manager, name string, database *ClusterDatabase) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneTopology(m.topology)
	next.Databases[name] = database
	if err := m.saveTopologyLocked(next); err != nil {
		t.Fatal(err)
	}
}

func TestManagersOfAClusterShareTheirCatalogs(t *testing.T) {
	l, m := clusterManagers(t, 2)
	saveDatabase(t, m[0], "movies", &ClusterDatabase{ID: "m1", Members: []ClusterMember{{Number: 1, Server: "a", Primary: true}}})
	if err := m[0].CreateAlias("films", "movies"); err != nil {
		t.Fatal(err)
	}
	if err := m[0].SetDefaultLanguage("movies", "CYPHER 25"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "alias on the other server", func() bool {
		return m[1].CanonicalName("films") == "movies" && m[1].DefaultLanguage("movies") == "25"
	})
	if got := m[1].Names(); !slices.Equal(got, []string{"movies"}) {
		t.Errorf("databases = %v", got)
	}
	// The other server knows the database, but has no copy of it.
	var unavailable *CommandError
	if _, err := m[1].Get("films"); !errors.As(err, &unavailable) || unavailable.Code != "Neo.TransientError.General.DatabaseUnavailable" {
		t.Errorf("error for a database on another server = %v", err)
	}
	var missing *cypher.GraphNotFoundError
	if _, err := m[1].Get("books"); !errors.As(err, &missing) {
		t.Errorf("error for a database that does not exist = %v", err)
	}
	if err := m[1].CreateAlias("cinema", "movies"); !errors.Is(err, ErrNotLeader) {
		t.Errorf("a server that is not the leader changes the catalogs: %v", err)
	}
	// Later the other server leads, and begins with everything.
	l.lead(1)
	if err := m[1].CreateAlias("cinema", "movies"); err != nil {
		t.Fatal(err)
	}
	if err := m[1].DropAlias("films"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "change by the new leader", func() bool { return m[0].Exists("cinema") && !m[0].Exists("films") })
	// And the catalogs are still there after a restart.
	root := m[0].Root()
	if err := m[0].Close(); err != nil {
		t.Fatal(err)
	}
	again, err := OpenClusterManager(root, "a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = again.Close() }()
	if again.CanonicalName("cinema") != "movies" || again.ClusterDatabases()["movies"].Members[0].Server != "a" {
		t.Error("the restarted server has lost its catalogs")
	}
	if err := again.CreateAlias("late", "movies"); !errors.Is(err, ErrNotLeader) {
		t.Errorf("a server without a connection changes the catalogs: %v", err)
	}
}

func TestManagerShowsCopies(t *testing.T) {
	_, m := clusterManagers(t, 1)
	saveDatabase(t, m[0], "movies", &ClusterDatabase{ID: "m1"})
	copied, err := m[0].OpenCopy("m1")
	if err != nil {
		t.Fatal(err)
	}
	mustQuery(t, copied, `CREATE (:Movie)`)
	if _, err := m[0].Get("movies"); err == nil {
		t.Error("queries find a copy that is not ready")
	}
	m[0].ShowCopy("movies", copied)
	got, err := m[0].Get("MOVIES")
	if err != nil || got != copied {
		t.Fatalf("the copy is not there: %v", err)
	}
	m[0].HideCopy("movies", copied)
	if _, err := m[0].Get("movies"); err == nil {
		t.Error("queries still find the copy")
	}
	if err := copied.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m[0].RemoveCopy("m1"); err != nil {
		t.Fatal(err)
	}
	empty, err := m[0].OpenCopy("m1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = empty.Close() }()
	if got := textOf(t, empty, `MATCH (n) RETURN count(n)`); got != "[[0]]" {
		t.Errorf("the removed copy still has %s nodes", got)
	}
}

// copiesView has the states of the copies on the live servers.
type copiesView struct {
	ClusterView
	copies map[string]CopyState
}

func (v copiesView) Live(server string) bool { _, live := v.copies[server]; return live }

func (v copiesView) Copy(server, _ string) (CopyState, bool) {
	state, live := v.copies[server]
	return state, live
}

func (v copiesView) HasFiles(server, _ string) bool { return v.Live(server) }

// A copy that has the data is not a primary before the others count its vote.
// Until then, the database cannot lose a server.
func TestPrimaryWithoutAVote(t *testing.T) {
	_, m := clusterManagers(t, 1)
	m[0].mu.Lock()
	next := cloneTopology(m[0].topology)
	next.Servers = []ManagedServer{{ID: "a"}, {ID: "b"}}
	next.Databases["movies"] = &ClusterDatabase{ID: "m1", Members: []ClusterMember{{Number: 1, Server: "a", Primary: true}, {Number: 2, Server: "b", Primary: true}}}
	if err := m[0].saveTopologyLocked(next); err != nil {
		t.Fatal(err)
	}
	m[0].mu.Unlock()
	for _, votes := range []bool{false, true} {
		m[0].SetClusterView(copiesView{copies: map[string]CopyState{"a": {Online: true, Votes: true, Leads: true}, "b": {Online: true, Votes: votes}}})
		progress := m[0].ClusterProgress("m1")
		if !progress[0].Done || progress[1].Done != votes {
			t.Errorf("vote %v: the progress is %v", votes, progress)
		}
		m[0].mu.Lock()
		statuses := m[0].clusterStatusesLocked(DatabaseStatus{Name: "movies", CurrentStatus: "online"}, m[0].topology.Databases["movies"], "m1")
		m[0].mu.Unlock()
		status, primaries := "store copying", 1
		if votes {
			status, primaries = "online", 2
		}
		if got := statuses[1]; got.CurrentStatus != status || got.Primaries != primaries {
			t.Errorf("vote %v: %s with %d primaries", votes, got.CurrentStatus, got.Primaries)
		}
	}
}
