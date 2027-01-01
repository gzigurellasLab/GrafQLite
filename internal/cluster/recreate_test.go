package cluster

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestRecreateDatabasesInACluster(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	_, archive := writeFilms(t)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	s.command(`CREATE ALIAS cinema FOR DATABASE films`)
	s.command(`ALTER DATABASE neo4j SET OPTION txLogEnrichment 'FULL'`)
	s.write("films", `CREATE INDEX olds FOR (o:Old) ON (o.name)`)
	for range 10 {
		s.write("films", `CREATE (:Old)`)
	}
	const olds = `MATCH (o:Old) RETURN count(o)`

	// The same content on other roles, also if the database is stopped.
	s.command(`CALL dbms.recreateDatabase('films', {seedingServers: [], primaries: 2, secondaries: 1})`)
	s.expect("films", 3, olds, "[[10]]")
	waitUntil(t, "the new roles", func() bool { return s.copies("films") == "primary online, primary online, secondary online" })
	s.write("films", `CREATE (:Old)`)
	s.command(`STOP DATABASE films WAIT 30 SECONDS`)
	s.command(`CALL dbms.recreateDatabase('cinema', {seedingServers: [], primaries: 3})`)
	s.expect("films", 3, olds, "[[11]]")
	s.expect("films", 3, `SHOW INDEXES YIELD name WHERE name = 'olds'`, "[[olds]]")
	s.write("films", `CREATE (:Old)`)
	s.expect("films", 3, olds, "[[12]]")

	for options, want := range map[string]string{
		`{seedingServers: ['nobody']}`:                    "'nobody' does not exist",
		`{seedingServers: [], primaries: 1}`:              "is larger than the desired number of `total` allocations `1`",
		`{clearData: true, primaries: 3, secondaries: 1}`: "picking allocations",
		`{}`: "'seedingServers' and/or 'seedURI'",
	} {
		s.refuse(`CALL dbms.recreateDatabase('films', `+options+`)`, want)
	}
	s.expect("films", 3, olds, "[[12]]")

	s.command(`CREATE COMPOSITE DATABASE everything`)
	for name, want := range map[string]string{"nobody": "No database exists", "everything": "omposite", "system": "ystem"} {
		s.refuse(`CALL dbms.recreateDatabase('`+name+`', {seedingServers: []})`, want)
	}

	// An archive that is not there leaves the old content in reserve.
	s.command(`CALL dbms.recreateDatabase('films', {seedURI: '/no/such/file.gqlb'})`)
	waitUntil(t, "the error", func() bool { return strings.Contains(s.copies("films"), "unknown offline") })
	s.command(`CALL dbms.recreateDatabase('films', {seedingServers: []})`)
	s.expect("films", 3, olds, "[[12]]")

	s.command(`CALL dbms.recreateDatabase('films', {seedURI: '` + archive + `'})`)
	s.expect("films", 3, filmsQuery, "[[Heat 2]]")
	s.command(`CALL dbms.cluster.recreateDatabase('films', {clearData: true, primaries: 1})`)
	s.expect("films", 1, `MATCH (n) RETURN count(n)`, "[[0]]")
	s.write("films", `CREATE (:Old)`)
	s.expect("films", 1, olds, "[[1]]")

	// Nothing stays of the old copies.
	waitUntil(t, "the files of the last copies", func() bool { return s.files() == 3+1 }) // neo4j and films
}

// Most servers of a database are lost, but not most of the cluster.
func TestRecreateADatabaseFromTheLastServer(t *testing.T) {
	s := newTestClusterWithClients(t, 5)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	const films = `MATCH (f:Film) RETURN count(f)`
	for range 20 {
		s.write("films", `CREATE (:Film)`)
	}
	s.expect("films", 3, films, "[[20]]")
	holders := s.holders("films")
	if len(holders) != 3 {
		t.Fatalf("copies on %v", holders)
	}
	// The leader is one of the two servers that stop.
	leader := slices.IndexFunc(holders, func(i int) bool {
		return s.nodes[i].status().Copies[s.id(i, "films")].leads()
	})
	holders[0], holders[leader] = holders[leader], holders[0]
	ids := s.command(`SHOW SERVERS YIELD serverId, address RETURN address + ' ' + serverId`)
	for _, i := range holders[:2] {
		s.stop(i)
	}
	s.leaderIndex()
	waitUntil(t, "the loss", func() bool {
		rows, err := s.ask(s.leaderIndex(), "system", `SHOW SERVERS YIELD health WHERE health = 'Unavailable' RETURN count(*)`)
		return err == nil && fmt.Sprint(rows) == "[2]"
	})
	s.refuse(`CALL dbms.recreateDatabase('films', {seedingServers: []})`, "cordon")
	for _, i := range holders[:2] {
		for _, row := range ids {
			if address, id, _ := strings.Cut(row, " "); address == s.addresses[i].Bolt {
				s.command(`CALL dbms.cluster.cordonServer('` + id + `')`)
			}
		}
	}
	s.command(`CALL dbms.recreateDatabase('films', {seedingServers: []})`)
	s.expect("films", 3, films, "[[20]]")
	s.write("films", `CREATE (:Film)`)
	s.expect("films", 3, films, "[[21]]")

	// The lost servers come back and remove their old copies.
	for _, i := range holders[:2] {
		s.start(i)
	}
	waitUntil(t, "the end of the old copies", func() bool { return s.files() == 3+3 })
	s.expect("films", 3, films, "[[21]]")
}
