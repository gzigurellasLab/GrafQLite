package cluster

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Two of three servers with the catalogs are lost for good.
func TestClusterAfterTheLossOfItsCatalogs(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	s.command(`CREATE ALIAS cinema FOR DATABASE films`)
	s.write("films", `CREATE (:Film)`)
	s.expect("films", 3, countNodes, "[[1]]")
	survivor := (s.leaderIndex() + 1) % 3
	old := s.nodes[survivor].currentState()
	for i := range s.nodes {
		s.stop(i)
	}
	if _, err := UnbindCatalogs(t.TempDir()); err == nil {
		t.Error("an empty directory is no server")
	}
	first, err := UnbindCatalogs(s.roots[survivor])
	if err != nil {
		t.Fatal(err)
	}
	if again, err := UnbindCatalogs(s.roots[survivor]); err != nil || again != first || first.Index == 0 {
		t.Errorf("a second time: %v, %v, want %v", again, err, first)
	}
	lost := map[string]bool{}
	for i := range s.nodes { // two new servers
		if i != survivor {
			state, err := readState(s.roots[i])
			must(t, err)
			lost[state.Server] = true
			s.roots[i] = t.TempDir()
		}
	}
	s.startAll()
	waitUntil(t, "the alias on all servers", func() bool {
		for _, node := range s.nodes {
			if node.Manager().CanonicalName("cinema") != "films" {
				return false
			}
		}
		return true
	})
	if now := s.nodes[survivor].currentState(); now.Server != old.Server || now.Cluster == old.Cluster {
		t.Errorf("server %s in cluster %s, before %s in %s", now.Server, now.Cluster, old.Server, old.Cluster)
	}
	for _, server := range s.command(`SHOW SERVERS YIELD serverId, state RETURN serverId + ' ' + state`) {
		id, state, _ := strings.Cut(server, " ")
		switch {
		case lost[id]:
			s.command(`CALL dbms.cluster.cordonServer('` + id + `')`)
		case id != old.Server && state == "Free":
			s.command(`ENABLE SERVER '` + id + `'`)
		}
	}
	for _, name := range []string{"neo4j", "films"} {
		s.command(`CALL dbms.recreateDatabase('` + name + `', {seedingServers: []})`)
	}
	s.expect("films", 3, countNodes, "[[1]]")
	for id := range lost {
		s.command(`DEALLOCATE DATABASES FROM SERVER '` + id + `'`)
		waitUntil(t, "the end of a lost server", func() bool {
			_, err := s.ask(s.leaderIndex(), "system", `DROP SERVER '`+id+`'`)
			return err == nil
		})
	}
	s.write("films", `CREATE (:Film)`)
	s.expect("films", 3, countNodes, "[[2]]")
}

// All servers are still there, but one of them has older catalogs.
func TestNewestCatalogsFoundTheCluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	s.write("films", `CREATE (:Film)`)
	s.expect("films", 3, countNodes, "[[1]]")
	late := 0 // the one that would found it without catalogs
	for i := range s.nodes {
		if s.nodes[i].currentState().Server < s.nodes[late].currentState().Server {
			late = i
		}
	}
	s.stop(late)
	s.command(`CREATE ALIAS cinema FOR DATABASE films`)
	for i := range s.nodes {
		s.stop(i)
	}
	var ends []consensus.Position
	for i := range s.nodes {
		end, err := UnbindCatalogs(s.roots[i])
		must(t, err)
		ends = append(ends, end)
	}
	if !(origin{End: ends[(late+1)%3]}).before("", origin{End: ends[late]}, "") {
		t.Errorf("ends %v, and server %d was not there at the end", ends, late)
	}
	s.startAll()
	waitUntil(t, "the alias on all servers", func() bool {
		return !slices.ContainsFunc(s.nodes, func(node *Node) bool { return node.Manager().CanonicalName("cinema") != "films" })
	})
	// The databases go on without a change.
	s.expect("films", 3, countNodes, "[[1]]")
	s.write("films", `CREATE (:Film)`)
	s.expect("films", 3, countNodes, "[[2]]")
	if rows := s.command(`SHOW SERVERS YIELD state, health RETURN DISTINCT state + health`); fmt.Sprint(rows) != "[EnabledAvailable]" {
		t.Errorf("%q", rows)
	}
}

// The catalogs of the only server that is left do not know the last database.
func TestDatabaseThatOldCatalogsDoNotKnow(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.expect("neo4j", 3, countNodes, "[[0]]")
	late := (s.leaderIndex() + 1) % 3
	s.stop(late)
	s.command(`CREATE DATABASE films TOPOLOGY 1 PRIMARY WAIT 30 SECONDS`)
	s.write("films", `CREATE (:Film)`)
	holder := s.holders("films")[0]
	id := s.id(holder, "films")
	for i := range s.nodes {
		s.stop(i)
	}
	for _, i := range []int{late, holder} {
		_, err := UnbindCatalogs(s.roots[i])
		must(t, err)
	}
	// As if the newest catalogs could not be used.
	state, err := readState(s.roots[holder])
	must(t, err)
	state.Origin.End = consensus.Position{}
	must(t, state.save(s.roots[holder]))
	s.roots[3-late-holder] = t.TempDir()
	s.startAll()
	dump := ""
	waitUntil(t, "the dump", func() bool {
		if found, _ := filepath.Glob(filepath.Join(s.roots[holder], "dumps", id+"-*.gqlb")); len(found) == 1 {
			dump = found[0]
		}
		return dump != ""
	})
	s.command(`CREATE DATABASE films TOPOLOGY 1 PRIMARY OPTIONS {existingData: 'use', seedURI: '` + dump + `'}`)
	s.expect("films", 1, countNodes, "[[1]]")
}

func TestUnbindAServer(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	s.write("films", `CREATE (:Film)`)
	s.expect("films", 3, countNodes, "[[1]]")
	i := (s.leaderIndex() + 1) % 3
	old := s.nodes[i].currentState().Server
	s.stop(i)
	archives := t.TempDir()
	archive, err := ArchiveState(s.roots[i], archives)
	if err != nil || filepath.Dir(archive) != archives {
		t.Fatalf("archive %s: %v", archive, err)
	}
	if bound, err := Bound(s.roots[i]); err != nil || !bound {
		t.Errorf("bound %t, %v", bound, err)
	}
	directory, err := UnbindServer(s.roots[i])
	must(t, err)
	if bound, err := Bound(s.roots[i]); err != nil || bound {
		t.Errorf("still bound %t, %v", bound, err)
	}
	database, err := db.OpenSingleFile(filepath.Join(directory, "films.gqlite"))
	must(t, err)
	result, err := database.Query(countNodes)
	if err != nil || fmt.Sprint(result.Rows) != "[[1]]" {
		t.Errorf("%v, %v", result, err)
	}
	if _, err := database.Query(`CREATE (:Film)`); err != nil {
		t.Errorf("the database belongs to nobody now: %v", err)
	}
	must(t, database.Close())

	s.start(i)
	s.leader()
	if now := s.nodes[i].currentState().Server; now == old {
		t.Errorf("the server is still %s", now)
	}
	waitUntil(t, "the new server", func() bool {
		rows, err := s.ask(s.leaderIndex(), "system", `SHOW SERVERS YIELD state, health RETURN state + health AS all ORDER BY all`)
		return err == nil && fmt.Sprint(rows) == "[EnabledAvailable EnabledAvailable EnabledUnavailable FreeAvailable]"
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
