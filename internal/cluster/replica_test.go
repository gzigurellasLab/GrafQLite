package cluster

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// twoClusters starts a cluster with the database films on one server, and
// another one. The text has the cluster ports of the first as a Cypher list.
func twoClusters(t *testing.T) (main, other *testServers, addresses string) {
	t.Helper()
	main, other = newTestClusterWithClients(t, 3), newTestClusterWithClients(t, 3)
	main.command(`CREATE DATABASE films TOPOLOGY 1 PRIMARY WAIT 30 SECONDS`)
	main.write("films", `CREATE CONSTRAINT titles FOR (f:Film) REQUIRE f.title IS UNIQUE`)
	main.write("films", `UNWIND range(1, 10) AS i CREATE (:Film {title: 'Film ' + i})`)
	var all []string
	for _, one := range main.addresses {
		all = append(all, "'"+one.Cluster+"'")
	}
	return main, other, "[" + strings.Join(all, ", ") + "]"
}

// leaderOfCopy returns the server that leads the group of a database.
func (s *testServers) leaderOfCopy(name string) (leader int) {
	s.t.Helper()
	waitUntil(s.t, "the leader of "+name, func() bool {
		leader = slices.IndexFunc(s.nodes, func(node *Node) bool {
			return node != nil && node.status().Copies[node.manager.CopiesOf(name)].leads()
		})
		return leader >= 0
	})
	return leader
}

const countFilms = `MATCH (f:Film) RETURN count(f)`

func TestReplicaDatabases(t *testing.T) {
	main, other, addresses := twoClusters(t)
	config := `{replicaConfig: {remote: 'films', addresses: ` + addresses + `}}`
	other.command(`CYPHER 25 CREATE REPLICA DATABASE copy TOPOLOGY 2 PRIMARIES 1 SECONDARY OPTIONS ` + config + ` WAIT 30 SECONDS`)
	other.expect("copy", 3, countFilms, "[[10]]")
	main.write("films", `CREATE (:Film {title: 'Heat'})`)
	main.write("films", `MATCH (f:Film {title: 'Film 1'}) SET f.title = 'Speed'`)
	main.write("films", `CREATE INDEX years FOR (f:Film) ON (f.year)`)
	other.expect("copy", 3, countFilms, "[[11]]")
	other.expect("copy", 3, `SHOW INDEXES YIELD name WHERE name = 'years'`, "[[years]]")
	other.expect("copy", 3, `MATCH (f:Film {title: 'Speed'}) RETURN f.title`, "[[Speed]]")

	other.show(0, `SHOW DATABASE copy YIELD type, access, role, writer, options
		RETURN type + ' ' + access + ' ' + role + ' ' + writer + ' ' + options.replicaConfig.remote + ' ' + size(options.replicaConfig.addresses)`,
		"replica read-only primary false films 3", "replica read-only primary false films 3", "replica read-only secondary false films 3")
	version := main.command(`SHOW DATABASE films YIELD lastCommittedTxn`)[0]
	other.show(0, `SHOW DATABASE copy YIELD lastCommittedTxn RETURN DISTINCT lastCommittedTxn`, version)
	other.show(0, `CALL dbms.routing.getRoutingTable({}, 'copy') YIELD servers
		RETURN reduce(text = '', s IN servers | text + s.role + ' ' + size(s.addresses) + ' ')`, "WRITE 0 READ 3 ROUTE 3 ")
	for i := range other.nodes {
		if _, err := other.ask(i, "copy", `CREATE (:Film)`); err == nil || !strings.Contains(err.Error(), "read-only") {
			t.Errorf("a write on server %d: %v", i, err)
		}
	}

	// It can be changed like others, except for what comes from the other
	// cluster.
	other.command(`ALTER DATABASE copy SET ACCESS READ WRITE`)
	other.command(`ALTER DATABASE copy SET TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	other.command(`ALTER DATABASE copy SET DEFAULT LANGUAGE CYPHER 25`)
	other.refuse(`ALTER DATABASE copy SET OPTION txLogEnrichment 'FULL'`, "replica")
	waitUntil(t, "the new roles", func() bool { return other.copies("copy") == "primary online, primary online, primary online" })
	if _, err := other.ask(0, "copy", `CREATE (:Film)`); err == nil {
		t.Error("the access mode makes a replica writable")
	}
	other.command(`STOP DATABASE copy WAIT 30 SECONDS`)
	main.write("films", `CREATE (:Film {title: 'Ronin'})`)
	other.command(`START DATABASE copy WAIT 30 SECONDS`)
	other.expect("copy", 3, countFilms, "[[12]]")

	// Another server goes on after the one that reads the changes.
	other.stop(other.leaderOfCopy("copy"))
	main.write("films", `CREATE (:Film {title: 'Alien'})`)
	other.expect("copy", 2, countFilms, "[[13]]")
}

func TestReplicaDatabaseErrors(t *testing.T) {
	_, other, addresses := twoClusters(t)
	create := func(options string) string { return `CYPHER 25 CREATE REPLICA DATABASE copy OPTIONS ` + options }
	for options, want := range map[string]string{
		`{}`:                                    "replicaConfig",
		`{replicaConfig: 1}`:                    "replicaConfig",
		`{replicaConfig: {remote: 'films'}}`:    "addresses",
		`{replicaConfig: {addresses: ['a:1']}}`: "remote",
		`{replicaConfig: {remote: 'films', addresses: []}}`:                                  "addresses",
		`{replicaConfig: {remote: 'films', addresses: ['a:1'], other: 1}}`:                   "other",
		`{replicaConfig: {remote: 'films', addresses: ['` + freeAddress(t) + `']}}`:          "refused",
		`{replicaConfig: {remote: 'nobody', addresses: ` + addresses + `}}`:                  "nobody",
		`{replicaConfig: {remote: 'films', addresses: ` + addresses + `}, storeFormat: 'a'}`: "storeFormat",
	} {
		other.refuse(create(options), want)
	}
	valid := `{replicaConfig: {remote: 'films', addresses: ` + addresses + `}}`
	other.refuse(`CYPHER 25 CREATE REPLICA DATABASE copy`, "OPTIONS")
	other.refuse(`CYPHER 5 CREATE REPLICA DATABASE copy OPTIONS `+valid, "Cypher 25")
	other.refuse(`CYPHER 25 CREATE DATABASE copy OPTIONS `+valid, "replicaConfig")
	other.refuse(`CYPHER 25 CREATE OR REPLACE REPLICA DATABASE copy OPTIONS `+valid, "REPLICA")
	other.command(create(valid) + ` WAIT 30 SECONDS`)
	other.refuse(create(valid), "exists")
	other.command(`CYPHER 25 CREATE REPLICA DATABASE copy IF NOT EXISTS OPTIONS ` + valid)
}

// The servers of a replica are away for so long that the other cluster has
// forgotten the changes.
func TestReplicaThatIsFarBehind(t *testing.T) {
	main, other, addresses := twoClusters(t)
	main.write("films", `CREATE (:Film {title: 'x'})`)
	other.command(`CYPHER 25 CREATE REPLICA DATABASE copy TOPOLOGY 3 PRIMARIES OPTIONS {replicaConfig: {remote: 'films', addresses: ` + addresses + `}} WAIT 30 SECONDS`)
	other.expect("copy", 3, countFilms, "[[11]]")
	// A change that the other cluster never had.
	id := other.id(0, "copy")
	one := other.nodes[other.leaderOfCopy("copy")].openCopies()[id]
	_, version := one.replica.Upstream()
	empty := binary.BigEndian.AppendUint64(make([]byte, 16), version)
	command, err := one.replica.Follow([]storage.UpstreamCommand{{Index: version + 1, Data: empty}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := one.member.propose(command); err != nil {
		t.Fatal(err)
	}
	main.write("films", `CREATE (:Film {title: 'w'})`)
	main.write("films", `CREATE (:Film {title: 'y'})`)
	waitUntil(t, "a new copy", func() bool { return other.id(0, "copy") != id })
	other.expect("copy", 3, countFilms, "[[13]]")
	main.write("films", `CREATE (:Film {title: 'z'})`)
	other.expect("copy", 3, countFilms, "[[14]]")
	waitUntil(t, "the files of the old copies", func() bool { return fmt.Sprint(other.files()) == "6" }) // neo4j and copy
}

func TestPromoteAReplica(t *testing.T) {
	main, other, addresses := twoClusters(t)
	config := `{replicaConfig: {remote: 'films', addresses: ` + addresses + `}}`
	for _, name := range []string{"copy", "second"} {
		other.command(`CYPHER 25 CREATE REPLICA DATABASE ` + name + ` TOPOLOGY 2 PRIMARIES OPTIONS ` + config + ` WAIT 30 SECONDS`)
		other.expect(name, 2, countFilms, "[[10]]")
	}
	other.refuse(`CALL dbms.promoteReplicaDatabase('nobody', {})`, "nobody")
	other.refuse(`CALL dbms.promoteReplicaDatabase('neo4j', {})`, "not a replica")
	other.refuse(`CALL dbms.promoteReplicaDatabase('copy', {primaries: 4})`, "4")
	other.refuse(`CALL dbms.promoteReplicaDatabase('copy', {servers: 4})`, "servers")
	other.refuse(`CALL dbms.promoteReplicaDatabase('copy', {primaries: 'a'})`, "primaries")

	other.command(`CALL dbms.promoteReplicaDatabase('copy', {})`)
	other.command(`CALL dbms.promoteReplicaDatabase('second', {primaries: 2, secondaries: 1})`)
	other.write("copy", `CREATE (:Film {title: 'Own'})`)
	main.write("films", `CREATE (:Film {title: 'Heat'})`)
	main.write("films", `CREATE (:Film {title: 'Ronin'})`)
	other.expect("copy", 2, countFilms, "[[11]]")
	other.expect("second", 3, countFilms, "[[10]]")
	other.expect("copy", 2, `MATCH (f:Film {title: 'Own'}) RETURN count(f)`, "[[1]]")
	other.show(0, `SHOW DATABASE copy YIELD type, access, options RETURN DISTINCT type + ' ' + access + ' ' + size(keys(options))`, "standard read-write 0")
	other.command(`ALTER DATABASE copy SET OPTION txLogEnrichment 'FULL'`)
	other.refuse(`CALL dbms.promoteReplicaDatabase('copy', {})`, "not a replica")

	// The main cluster comes back: it follows the promoted database.
	var back []string
	for _, one := range other.addresses {
		back = append(back, "'"+one.Cluster+"'")
	}
	main.command(`DROP DATABASE films WAIT 30 SECONDS`)
	main.command(`CYPHER 25 CREATE REPLICA DATABASE films OPTIONS {replicaConfig: {remote: 'copy', addresses: [` + strings.Join(back, ", ") + `]}} WAIT 30 SECONDS`)
	main.expect("films", 3, countFilms, "[[11]]")
	other.write("copy", `CREATE (:Film {title: 'Alien'})`)
	main.expect("films", 3, countFilms, "[[12]]")
}

// A large database can come from an archive. Only the changes after it go over
// the network then.
func TestReplicaFromAnArchive(t *testing.T) {
	main, other, addresses := twoClusters(t)
	films := main.nodes[main.leaderOfCopy("films")]
	archive, strange := filepath.Join(t.TempDir(), "films.backup"), filepath.Join(t.TempDir(), "strange.backup")
	if err := films.openCopies()[films.manager.CopiesOf("films")].database.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	_, alone := writeFilms(t)
	if err := os.Rename(alone, strange); err != nil {
		t.Fatal(err)
	}
	main.write("films", `CREATE (:Film {title: 'Heat'})`)
	config := `replicaConfig: {remote: 'films', addresses: ` + addresses + `}`
	// It has to be made from the archive, and not from the other cluster.
	wasRead := func() (read bool) {
		for _, node := range other.nodes {
			read = read || node.statesRead.Load() != 0
		}
		return read
	}
	other.command(`CYPHER 25 CREATE REPLICA DATABASE copy OPTIONS {seedURI: '` + archive + `', ` + config + `} WAIT 30 SECONDS`)
	other.expect("copy", 3, countFilms, "[[11]]")
	if wasRead() {
		t.Error("the servers did not use the archive")
	}
	other.show(0, `SHOW DATABASE copy YIELD options RETURN DISTINCT keys(options)[0] + size(keys(options))`, "replicaConfig1")

	// An archive of another database cannot be continued.
	other.command(`CYPHER 25 CREATE REPLICA DATABASE wrong OPTIONS {seedURI: '` + strange + `', ` + config + `}`)
	waitUntil(t, "the error", func() bool { return strings.Contains(other.copies("wrong"), "unknown offline") })

	other.command(`CYPHER 25 CALL dbms.recreateDatabase('copy', {seedURI: '` + archive + `', ` + config + `})`)
	other.expect("copy", 3, countFilms, "[[11]]")
	main.write("films", `CREATE (:Film {title: 'Ronin'})`)
	other.expect("copy", 3, countFilms, "[[12]]")
	if wasRead() {
		t.Error("the servers did not use the archive")
	}
	other.show(0, `SHOW DATABASE copy YIELD type RETURN DISTINCT type`, "replica")
	// An extension: without an archive, the other cluster sends everything.
	id := other.id(0, "copy")
	other.command(`CYPHER 25 CALL dbms.recreateDatabase('copy', {` + config + `})`)
	waitUntil(t, "a new copy", func() bool { return other.id(0, "copy") != id })
	other.expect("copy", 3, countFilms, "[[12]]")

	for options, want := range map[string]string{
		`{}`:                                         "replicaConfig",
		`{seedURI: '` + archive + `'}`:               "replicaConfig",
		`{clearData: true}`:                          "clearData",
		`{seedingServers: []}`:                       "seedingServers",
		`{primaries: 1, ` + config + `}`:             "primaries",
		`{replicaConfig: {remote: 'x'}}`:             "addresses",
		`{seedURI: 'nothing://x/y', ` + config + `}`: "seedURI",
	} {
		other.refuse(`CYPHER 25 CALL dbms.recreateDatabase('copy', `+options+`)`, want)
	}
	other.refuse(`CYPHER 25 CALL dbms.recreateDatabase('neo4j', {`+config+`})`, "not a replica")
}

// A folder with archives can take the place of a connection between the
// clusters.
func TestReplicaFromAFolder(t *testing.T) {
	must(t, cypher.SetAtStartup("db.cluster.backup.pull_interval=50ms"))
	t.Cleanup(func() { _ = cypher.SetAtStartup("db.cluster.backup.pull_interval=1m") })
	main, other, _ := twoClusters(t)
	folder := t.TempDir()
	backUp := func(name string) {
		t.Helper()
		films := main.nodes[main.leaderOfCopy("films")]
		// It has its name only once it is complete.
		part := filepath.Join(t.TempDir(), "part")
		must(t, films.openCopies()[films.manager.CopiesOf("films")].database.BackupArchive(part))
		must(t, os.Rename(part, filepath.Join(folder, name)))
	}
	create := `CYPHER 25 CREATE REPLICA DATABASE copy OPTIONS {replicaConfig: {remote: 'films', pullURI: 'file://` + folder + `/'}}`
	other.refuse(create, "no archive of database films")
	backUp("films-2027-01-01T10-00-00.backup")
	other.command(create + ` WAIT 30 SECONDS`)
	other.expect("copy", 3, countFilms, "[[10]]")
	other.show(0, `SHOW DATABASE copy YIELD type, options RETURN DISTINCT type + options.replicaConfig.pullURI`, "replicafile://"+folder+"/")

	main.write("films", `CREATE (:Film {title: 'Heat'})`)
	id := other.id(0, "copy")
	backUp("filmstrips-2027-01-01T11-00-00.backup") // of another database
	must(t, os.WriteFile(filepath.Join(folder, "films-2027-01-01T11-00-00.backup"), []byte("damaged"), 0o600))
	time.Sleep(300 * time.Millisecond)
	if got := other.id(0, "copy"); got != id {
		t.Error("the replica was made again from a damaged archive")
	}
	backUp("films-2027-01-01T12-00-00.backup")
	waitUntil(t, "the newer archive", func() bool { return other.id(0, "copy") != id })
	other.expect("copy", 3, countFilms, "[[11]]")

	// An older archive that comes late changes nothing.
	id = other.id(0, "copy")
	older, err := os.ReadFile(filepath.Join(folder, "films-2027-01-01T10-00-00.backup"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(folder, "films-2027-01-01T09-00-00.backup.part"), older, 0o600))
	must(t, os.Rename(filepath.Join(folder, "films-2027-01-01T09-00-00.backup.part"), filepath.Join(folder, "films-2027-01-01T09-00-00.backup")))
	time.Sleep(300 * time.Millisecond)
	if got := other.id(0, "copy"); got != id {
		t.Error("the replica was made again from an older archive")
	}
	for config, want := range map[string]string{
		`{remote: 'films'}`: "either",
		`{remote: 'films', pullURI: '/x', addresses: ['a:1']}`: "either",
		`{remote: 'films', pullURI: 'server://a/'}`:            "server:",
		`{remote: 'films', pullURI: 'backups'}`:                "folder",
		`{remote: 'films', pullURI: 's3://'}`:                  "no bucket",
	} {
		other.refuse(`CYPHER 25 CREATE REPLICA DATABASE wrong OPTIONS {replicaConfig: `+config+`}`, want)
	}
}
