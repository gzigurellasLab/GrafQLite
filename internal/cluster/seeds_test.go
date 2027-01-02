package cluster

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// writeFilms makes a database with two films in a file, and an archive of it.
func writeFilms(t *testing.T) (file, archive string) {
	t.Helper()
	file, archive = filepath.Join(t.TempDir(), "films.gqlite"), filepath.Join(t.TempDir(), "films.backup")
	films, err := db.OpenSingleFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`CREATE INDEX titles FOR (f:Film) ON (f.title)`, `CREATE (:Film {title: 'Speed'})-[:BEFORE]->(:Film {title: 'Heat'})`} {
		if _, err := films.Query(query); err != nil {
			t.Fatal(err)
		}
	}
	if err := films.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	if err := films.Close(); err != nil {
		t.Fatal(err)
	}
	return file, archive
}

const filmsQuery = `MATCH (a:Film {title: 'Speed'})-[:BEFORE]->(b) RETURN b.title, COUNT { MATCH (f:Film) }`

func TestSeedsOfDatabases(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	file, archive := writeFilms(t)
	s.command(`CYPHER 5 CREATE DATABASE films TOPOLOGY 2 PRIMARIES 1 SECONDARY OPTIONS {existingData: 'use', seedURI: '` + archive + `'} WAIT 30 SECONDS`)
	s.expect("films", 3, filmsQuery, "[[Heat 2]]")
	s.show(0, `SHOW DATABASE films YIELD currentStatus, statusMessage RETURN DISTINCT currentStatus + statusMessage`, "online")
	s.write("films", `CREATE (:Film {title: 'Ronin'})`)
	s.expect("films", 3, `SHOW INDEXES YIELD name WHERE name = 'titles'`, "[[titles]]")
	// The servers do not need the archive again.
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	s.command(`STOP DATABASE films WAIT 30 SECONDS`)
	s.command(`START DATABASE films WAIT 30 SECONDS`)
	s.expect("films", 3, `MATCH (f:Film) RETURN count(f)`, "[[3]]")

	// Without the archive, the database does not start.
	s.command(`CREATE DATABASE lost TOPOLOGY 1 PRIMARY OPTIONS {seedURI: '` + archive + `'}`)
	waitUntil(t, "the error", func() bool {
		rows, err := s.ask(0, "system", `SHOW DATABASE lost YIELD role, currentStatus, statusMessage RETURN role + ' ' + currentStatus + ' ' + statusMessage`)
		return err == nil && len(rows) == 1 && strings.HasPrefix(rows[0], "unknown offline Unable to start database `DatabaseId{")
	})
	// Once it is there, a new start reads it.
	if _, again := writeFilms(t); os.Rename(again, archive) != nil {
		t.Fatal("cannot move the archive")
	}
	s.command(`STOP DATABASE lost WAIT 30 SECONDS`)
	s.command(`START DATABASE lost WAIT 30 SECONDS`)
	s.expect("lost", 1, filmsQuery, "[[Heat 2]]")
	s.command(`DROP DATABASE lost WAIT 30 SECONDS`)
	s.command(`CREATE OR REPLACE DATABASE films OPTIONS {seedURI: 'file://` + archive + `'} WAIT 30 SECONDS`)
	s.expect("films", 3, `MATCH (f:Film) RETURN count(f)`, "[[2]]")

	// One server can have the file already.
	for i, selector := range []string{"serverId", "name"} {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name := "ready" + selector[:4]
		if err := os.WriteFile(filepath.Join(s.roots[i], ".databases", name+".gqlite"), content, 0o600); err != nil {
			t.Fatal(err)
		}
		server := s.command(`SHOW SERVERS YIELD * WHERE address = '` + s.addresses[i].Bolt + `' RETURN ` + selector)[0]
		s.command(`CREATE DATABASE ` + name + ` TOPOLOGY 3 PRIMARIES OPTIONS {existingDataSeedServer: '` + server + `'} WAIT 30 SECONDS`)
		s.expect(name, 3, filmsQuery, "[[Heat 2]]")
	}
	s.refuse(`CREATE DATABASE more OPTIONS {existingDataSeedServer: 'nobody'}`, "nobody")
	s.refuse(`CREATE OR REPLACE DATABASE films OPTIONS {existingDataSeedServer: 'nobody'}`, "CREATE OR REPLACE")
}

func TestSeedsInTheDirectoryOfAServer(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	_, archive := writeFilms(t)
	content, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	for i := range s.roots { // every one has another database
		seeds := filepath.Join(s.roots[i], "seeds")
		if err := os.Mkdir(seeds, 0o700); err != nil {
			t.Fatal(err)
		}
		name := []string{"first", "second", "third"}[i]
		if err := os.WriteFile(filepath.Join(seeds, name+".backup"), content, 0o600); err != nil {
			t.Fatal(err)
		}
		server := s.command(`SHOW SERVERS YIELD * WHERE address = '` + s.addresses[i].Bolt + `' RETURN serverId`)[0]
		s.command(`CREATE DATABASE ` + name + ` TOPOLOGY 2 PRIMARIES OPTIONS {seedURI: 'server://` + server + `/'} WAIT 30 SECONDS`)
		s.expect(name, 2, filmsQuery, "[[Heat 2]]")
	}
	s.refuse(`CYPHER 5 CREATE DATABASE more OPTIONS {seedURI: 's3://bands/a.backup', seedCredentials: 'KEY;secret'}`, "not possible in a cluster")
}

// writeChain writes a full archive of a database of a cluster, and then one with
// another film.
func writeChain(t *testing.T, s *testServers, name string, folders ...string) {
	t.Helper()
	var parent *storage.BackupInformation
	for day := 1; day < 3; day++ {
		s.write(name, `CREATE (:Film)`)
		leader := s.nodes[s.leaderOfCopy(name)]
		archive, err := leader.openCopies()[leader.manager.CopiesOf(name)].database.OnlineBackup(true, parent)
		must(t, err)
		for _, folder := range folders {
			file := filepath.Join(folder, fmt.Sprintf("%s-2027-01-0%dT10-00-00.backup", name, day))
			must(t, os.WriteFile(file+".part", archive, 0o600))
			must(t, os.Rename(file+".part", file))
			information, err := storage.ReadBackupInformation(file)
			must(t, err)
			parent = &information
		}
	}
}

func TestSeedFromAChainOfAnotherServer(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	seeds := filepath.Join(s.roots[2], "seeds")
	must(t, os.Mkdir(seeds, 0o700))
	writeChain(t, s, "films", seeds)
	server := s.command(`SHOW SERVERS YIELD * WHERE address = '` + s.addresses[2].Bolt + `' RETURN serverId`)[0]
	for i, file := range []string{"", "films-2027-01-02T10-00-00.backup"} {
		name := fmt.Sprintf("new%d", i)
		s.command(`CYPHER 25 CREATE DATABASE ` + name + ` TOPOLOGY 3 PRIMARIES OPTIONS {seedURI: 'server://` + server + `/` + file + `'` +
			[]string{`, seedSourceDatabase: 'films'`, ``}[i] + `} WAIT 30 SECONDS`)
		s.write(name, `CREATE (:Film)`)
		s.expect(name, 3, `MATCH (f:Film) RETURN count(f)`, "[[3]]")
	}
}

func TestSeedsFromAClusterBeginANewHistory(t *testing.T) {
	s := newTestClusterWithClients(t, 3)
	s.command(`CREATE DATABASE films TOPOLOGY 3 PRIMARIES WAIT 30 SECONDS`)
	for range 20 {
		s.write("films", `CREATE (:Film)`)
	}
	s.expect("films", 3, `MATCH (f:Film) RETURN count(f)`, "[[20]]")
	s.command(`DROP DATABASE films DUMP DATA`)
	var dumps []string
	waitUntil(t, "the dump", func() bool {
		dumps, _ = filepath.Glob(filepath.Join(s.roots[0], "dumps", "films-*.gqlb"))
		return len(dumps) == 1
	})
	s.command(`CREATE DATABASE again TOPOLOGY 3 PRIMARIES OPTIONS {seedURI: '` + dumps[0] + `'} WAIT 30 SECONDS`)
	s.write("again", `CREATE (:Film)`)
	s.expect("again", 3, `MATCH (f:Film) RETURN count(f)`, "[[21]]")

	// It can also be used without a cluster.
	alone := filepath.Join(t.TempDir(), "alone.gqlite")
	if err := db.RestoreArchive(dumps[0], alone); err != nil {
		t.Fatal(err)
	}
	films, err := db.OpenSingleFile(alone)
	if err != nil {
		t.Fatal(err)
	}
	defer films.Close() //nolint:errcheck
	for _, query := range []string{`CREATE (:Film {title: 'Heat'})`, `CREATE INDEX titles FOR (f:Film) ON (f.title)`} {
		if _, err := films.Query(query); err != nil {
			t.Error(err)
		}
	}
}
