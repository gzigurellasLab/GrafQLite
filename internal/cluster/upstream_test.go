package cluster

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A server of another cluster reads a database, and then its changes.
func TestReadDatabasesOfAnotherCluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 1 PRIMARY WAIT 30 SECONDS`)
	s.write("films", `CREATE CONSTRAINT titles FOR (f:Film) REQUIRE f.title IS UNIQUE`)
	s.write("films", `CREATE (:Film {title: 'Heat'})`)

	other := newTestServers(t, 1, 1)
	other.start(0)
	node, ctx := other.nodes[0], context.Background()
	path := t.TempDir() + "/films.gqlite"
	holder := s.holders("films")[0]
	for i, address := range s.addresses { // also those without a copy
		source := db.ReplicaSource{Remote: "films", Addresses: []string{freeAddress(t), address.Cluster}}
		target := path
		if i != holder {
			target = t.TempDir() + "/films.gqlite"
		}
		// The others hear of the copy at their next poll.
		waitUntil(t, "the database", func() bool { return node.FetchUpstream(ctx, source, target) == nil })
	}
	database, err := db.OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close() //nolint:errcheck
	// A log that confirms all at once.
	var replica *db.Replica
	index := uint64(1)
	propose := func(command []byte) (any, error) {
		index++
		return replica.Apply(index, command)
	}
	if replica, err = database.Replicate(propose, nil); err != nil {
		t.Fatal(err)
	}
	pull := func(wantOutdated bool) {
		t.Helper()
		_, outdated, err := node.pull(ctx, db.ReplicaSource{Remote: "films", Addresses: []string{s.addresses[0].Cluster}}, replica, propose)
		if err != nil || outdated != wantOutdated {
			t.Fatalf("outdated %t, %v", outdated, err)
		}
	}
	count := func(want string) {
		t.Helper()
		waitUntil(t, want+" films", func() bool {
			result, err := database.Query(`MATCH (f:Film) RETURN count(f)`)
			return err == nil && fmt.Sprint(result.Rows) == "[["+want+"]]"
		})
	}
	pull(false)
	count("1")
	for _, title := range []string{"Speed", "Ronin"} {
		s.write("films", `CREATE (:Film {title: '`+title+`'})`)
	}
	if _, err := s.ask(holder, "films", `CREATE (:Film {title: 'Heat'})`); err == nil {
		t.Error("the constraint does not hold")
	}
	s.write("films", `MATCH (f:Film {title: 'Speed'}) DELETE f`)
	s.write("films", `CREATE INDEX years FOR (f:Film) ON (f.year)`)
	pull(false)
	count("2")
	waitUntil(t, "the index", func() bool {
		result, err := database.Query(`SHOW INDEXES YIELD name WHERE name = 'years' RETURN count(*)`)
		return err == nil && fmt.Sprint(result.Rows) == "[[1]]"
	})
	_, version := replica.Upstream()
	if state, _ := s.nodes[holder].ownCopy(s.id(holder, "films")); state.State.Version != version {
		t.Errorf("the version is %d, and the other cluster has %d", version, state.State.Version)
	}

	// A change of its own separates a database from the other one.
	if _, err := database.Query(`CREATE (:Film {title: 'Own'})`); err != nil {
		t.Fatal(err)
	}
	s.write("films", `CREATE (:Film {title: 'Alien'})`)
	pull(true)

	// Another database with the same name is not the same one.
	s.command(`CREATE OR REPLACE DATABASE films TOPOLOGY 1 PRIMARY WAIT 30 SECONDS`)
	waitUntil(t, "the error", func() bool {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		_, _, err := node.pull(ctx, db.ReplicaSource{Remote: "films", Addresses: []string{s.addresses[0].Cluster}}, replica, propose)
		return err != nil
	})
	if err := node.FetchUpstream(ctx, db.ReplicaSource{Remote: "nobody", Addresses: []string{s.addresses[0].Cluster}}, path+"2"); err == nil {
		t.Error("read a database that does not exist")
	}
}
