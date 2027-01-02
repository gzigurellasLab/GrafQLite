package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// testBackups makes backups of a database in a folder.
type testBackups struct {
	t      *testing.T
	s      *SingleFileStore
	folder string
	minute int
}

func newTestBackups(t *testing.T) *testBackups {
	folder := t.TempDir()
	return &testBackups{t: t, s: openSmallFile(t, filepath.Join(folder, "a.gqlite")), folder: filepath.Join(folder, "backups")}
}

// take writes a full backup, or one with the changes after another one.
func (b *testBackups) take(name, after string) BackupInformation {
	b.t.Helper()
	request := BackupRequest{Database: "films", DatabaseID: "1", Compress: b.minute%2 == 0}
	if after != "" {
		parent := b.read(after)
		request.After, request.Metadata = &parent.Position, parent.Metadata
	}
	archive, err := b.s.OnlineBackup(request)
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.MkdirAll(b.folder, 0o700); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(b.path(name), archive, 0o600); err != nil {
		b.t.Fatal(err)
	}
	b.minute++
	return b.read(name)
}

func (b *testBackups) path(name string) string { return filepath.Join(b.folder, name+".backup") }

func (b *testBackups) read(name string) BackupInformation {
	b.t.Helper()
	information, err := ReadBackupInformation(b.path(name))
	if err != nil {
		b.t.Fatal(err)
	}
	return information
}

// restore returns the IDs of the nodes and the schema of a restored database.
func (b *testBackups) restore(name string, until Until) (string, error) {
	b.t.Helper()
	destination := filepath.Join(b.t.TempDir(), "restored.gqlite")
	if err := RestoreNativeArchiveUntil(b.path(name), destination, until); err != nil {
		if _, statErr := os.Stat(destination); statErr == nil {
			b.t.Errorf("%s: a file is there after the error %v", name, err)
		}
		return "", err
	}
	restored := openSmallFile(b.t, destination)
	defer restored.Close() //nolint:errcheck
	ids := restored.Graph().AllNodeIDs()
	slices.Sort(ids)
	schema, _ := restored.Metadata("indexes.json")
	return strings.TrimSpace(fmt.Sprint(ids, string(schema))), nil
}

func (b *testBackups) want(name, content string) {
	b.t.Helper()
	if got, err := b.restore(name, Until{}); err != nil || got != content {
		b.t.Errorf("%s: %q, %v; want %q", name, got, err, content)
	}
}

func (b *testBackups) schema(value string) {
	b.t.Helper()
	if err := b.s.PutMetadata("indexes.json", []byte(value)); err != nil {
		b.t.Fatal(err)
	}
}

func TestDifferentialBackups(t *testing.T) {
	b := newTestBackups(t)
	addNode(t, b.s, 1)
	b.schema("a")
	full := b.take("full", "")
	if !full.Full || !full.Recovered || full.LowestTransaction != 1 || full.HighestTransaction != 1 || full.Database != "films" || full.DatabaseID != "1" {
		t.Errorf("full: %+v", full)
	}
	addNode(t, b.s, 2)
	addNode(t, b.s, 3)
	second := b.take("second", "full")
	if second.Full || second.Empty || second.LowestTransaction != 2 || second.HighestTransaction != 3 {
		t.Errorf("second: %+v", second)
	}
	empty := b.take("empty", "second")
	if !empty.Empty || empty.LowestTransaction != 0 || empty.HighestTransaction != 0 {
		t.Errorf("empty: %+v", empty)
	}
	b.schema("b")
	if schema := b.take("schema", "second"); schema.Empty || schema.LowestTransaction != 0 {
		t.Errorf("schema: %+v", schema)
	}
	if err := b.s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	addNode(t, b.s, 4)
	b.take("last", "empty")

	b.want("full", "[1]a")
	b.want("second", "[1 2 3]a")
	b.want("empty", "[1 2 3]a")
	b.want("schema", "[1 2 3]b")
	b.want("last", "[1 2 3 4]b")

	// The archive does not depend on the order of the log: the first
	// differential backup can overlap with a full one.
	b.take("later", "")
	if err := os.Remove(b.path("full")); err != nil {
		t.Fatal(err)
	}
	addNode(t, b.s, 5)
	b.take("overlap", "second")
	b.want("overlap", "[1 2 3 4 5]b")
	if _, err := b.restore("second", Until{}); err == nil || !strings.Contains(err.Error(), "second.backup") {
		t.Errorf("without the full backup: %v", err)
	}
}

func TestDifferentialBackupOfAnotherHistory(t *testing.T) {
	b := newTestBackups(t)
	addNode(t, b.s, 1)
	b.take("full", "")
	other := newTestBackups(t)
	addNode(t, other.s, 1)
	other.take("full", "")
	position := b.read("full").Position
	if _, err := other.s.OnlineBackup(BackupRequest{After: &position}); err == nil {
		t.Error("the backup of another database has been continued")
	}
	// A full backup does not stop the chain of the former ones.
	addNode(t, b.s, 2)
	b.take("another", "")
	addNode(t, b.s, 3)
	if second := b.take("second", "full"); second.LowestTransaction != 2 {
		t.Errorf("%+v", second)
	}
}

func TestRestoreUntil(t *testing.T) {
	b := newTestBackups(t)
	addNode(t, b.s, 1)
	b.take("full", "")
	b.schema("a")
	addNode(t, b.s, 2)
	time.Sleep(5 * time.Millisecond)
	between := time.Now()
	time.Sleep(5 * time.Millisecond)
	b.schema("b")
	addNode(t, b.s, 3)
	b.take("newer", "")
	b.take("last", "full")
	for _, test := range []struct {
		until Until
		want  string
	}{
		{Until{}, "[1 2 3]b"},
		{Until{Transaction: 4}, "[1 2 3]b"},
		{Until{Transaction: 3}, "[1 2]b"},
		{Until{Transaction: 2}, "[1]a"},
		{Until{Time: between}, "[1 2]a"},
	} {
		if got, err := b.restore("last", test.until); err != nil || got != test.want {
			t.Errorf("until %+v: %q, %v; want %q", test.until, got, err, test.want)
		}
	}
	for _, until := range []Until{{Transaction: 1}, {Time: time.Now().Add(-time.Hour)}} {
		if got, err := b.restore("last", until); err == nil {
			t.Errorf("until %+v: %q", until, got)
		}
	}
}

func TestDamagedDifferentialBackup(t *testing.T) {
	b := newTestBackups(t)
	b.take("full", "")
	addNode(t, b.s, 1)
	b.take("second", "full") // not compressed
	whole, err := os.ReadFile(b.path("second"))
	if err != nil {
		t.Fatal(err)
	}
	accepted := 0
	for at := 0; at < len(whole); at += 3 {
		damaged := slices.Clone(whole)
		damaged[at] ^= 0x10
		if err := os.WriteFile(b.path("second"), damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := b.restore("second", Until{}); err == nil {
			accepted++ // such as the time of an entry
			if got != "[1]" {
				t.Errorf("byte %d: %q", at, got)
			}
		}
	}
	if accepted > len(whole)/6 {
		t.Errorf("%d damaged archives were accepted", accepted)
	}
}

// The result of an aggregation takes the place of its archives: later ones can
// continue it.
func TestAggregateChain(t *testing.T) {
	b := newTestBackups(t)
	addNode(t, b.s, 1)
	b.take("first", "")
	addNode(t, b.s, 2)
	b.take("second", "first")
	b.schema("a")
	third := b.take("third", "second")
	files, _, err := BackupsIn(b.folder)
	if err != nil {
		t.Fatal(err)
	}
	chain, err := BackupChain(BackupFile{b.path("third"), third}, files, Until{})
	if err != nil || len(chain) != 3 {
		t.Fatalf("%v, %v", chain, err)
	}
	archive, err := AggregateChain(chain, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second", "third"} {
		if err := os.Remove(b.path(name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(b.path("all"), archive, 0o600); err != nil {
		t.Fatal(err)
	}
	all := b.read("all")
	if !all.Full || !all.Recovered || all.LowestTransaction != 1 || all.HighestTransaction != 2 || all.After != nil || all.Empty ||
		all.Position != third.Position || all.Metadata != third.Metadata || !all.Time.Equal(third.Time) || all.DatabaseID != "1" {
		t.Errorf("%+v\n%+v", all, third)
	}
	addNode(t, b.s, 3)
	b.take("fourth", "all")
	b.want("all", "[1 2]a")
	b.want("fourth", "[1 2 3]a")
}

func TestCommandsInAnArchive(t *testing.T) {
	b := newTestBackups(t)
	addNode(t, b.s, 1)
	b.take("first", "")
	path := b.path("first")
	if commands, err := ReadCommands(path); err != nil || commands != "" {
		t.Errorf("without commands: %q, %v", commands, err)
	}
	before := b.read("first")
	if err := AddCommands(path, "CREATE ROLE a;\n"); err != nil {
		t.Fatal(err)
	}
	if commands, err := ReadCommands(path); err != nil || commands != "CREATE ROLE a;\n" {
		t.Errorf("commands: %q, %v", commands, err)
	}
	if after := b.read("first"); after != before {
		t.Errorf("%+v\n%+v", before, after)
	}
	addNode(t, b.s, 2)
	b.take("second", "first")
	b.want("first", "[1]")
	b.want("second", "[1 2]")
}
