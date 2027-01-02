package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func addNode(t *testing.T, s *SingleFileStore, id uint64) {
	t.Helper()
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: id, Props: graph.Properties{}}}); err != nil {
		t.Fatal(err)
	}
}

func logAfter(s *SingleFileStore, position Position) ([]byte, error) {
	s.mu.Lock()
	log, err := s.openLogLocked(position)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return log.read()
}

// wantLog checks the transactions that the log has after a position.
func wantLog(t *testing.T, s *SingleFileStore, after Position, want ...uint64) {
	t.Helper()
	log, err := logAfter(s, after)
	if err != nil {
		t.Fatal(err)
	}
	records, err := ReadLog(log)
	if err != nil {
		t.Fatal(err)
	}
	var got []uint64
	for _, record := range records {
		if record.kind != singleMetadataKind {
			got = append(got, record.LSN)
		}
		if age := time.Since(record.Time); age < 0 || age > time.Hour {
			t.Errorf("the transaction %d has the time %s", record.LSN, record.Time)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("after %d: got %v, want %v", after.LSN, got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("after %d: got %v, want %v", after.LSN, got, want)
		}
	}
}

func wantNoLog(t *testing.T, s *SingleFileStore, after Position) {
	t.Helper()
	if log, err := logAfter(s, after); err == nil {
		t.Errorf("after %+v there is a log of %d bytes", after, len(log))
	}
}

func TestTransactionLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	s := openSmallFile(t, path)
	addNode(t, s, 1)
	wantNoLog(t, s, s.Position())
	if err := s.KeepLog(); err != nil {
		t.Fatal(err)
	}
	first := s.Position()
	wantLog(t, s, first)
	addNode(t, s, 2)
	second := s.Position()
	addNode(t, s, 3)
	wantLog(t, s, first, first.LSN+1, first.LSN+2)

	// It survives checkpoints, and the end of the program.
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	addNode(t, s, 4)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openSmallFile(t, path)
	addNode(t, s, 5)
	wantLog(t, s, second, second.LSN+1, second.LSN+2, second.LSN+3)
	last := s.Position()
	wantLog(t, s, last)

	// Other positions are not of this history.
	wantNoLog(t, s, Position{ID: first.ID, LSN: first.LSN - 1})
	wantNoLog(t, s, Position{ID: last.ID, LSN: last.LSN + 1})
	wantNoLog(t, s, Position{ID: "another", LSN: second.LSN})
	wantNoLog(t, s, Position{ID: second.ID, LSN: second.LSN, Checksum: second.Checksum + 1})
	wantNoLog(t, s, Position{ID: last.ID, LSN: last.LSN, Checksum: last.Checksum + 1})
}

// After a loss of power, the log can have less than the database.
func TestTransactionLogIsCompletedAtOpening(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	s := openSmallFile(t, path)
	if err := s.KeepLog(); err != nil {
		t.Fatal(err)
	}
	first := s.Position()
	for number := range 3 {
		addNode(t, s, uint64(number)+10)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	segments, err := filepath.Glob(filepath.Join(logDirectory(path), "*.log"))
	if err != nil || len(segments) != 1 {
		t.Fatalf("segments %q, %v", segments, err)
	}
	information, err := os.Stat(segments[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{information.Size() - 3, information.Size() / 2, 0} {
		if err := os.Truncate(segments[0], size); err != nil {
			t.Fatal(err)
		}
		s = openSmallFile(t, path)
		wantLog(t, s, first, 1, 2, 3)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Another file can take the place of the database. Then the old log is not the
// one of its changes.
func TestTransactionLogOfAnotherHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	s := openSmallFile(t, path)
	if err := s.KeepLog(); err != nil {
		t.Fatal(err)
	}
	first := s.Position()
	addNode(t, s, 1)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s = openSmallFile(t, path)
	addNode(t, s, 2)
	lost := s.Position()
	addNode(t, s, 3)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	s = openSmallFile(t, path)
	addNode(t, s, 20)
	addNode(t, s, 30)
	wantNoLog(t, s, lost)
	wantNoLog(t, s, first)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// A new database has no log.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s = openSmallFile(t, path)
	wantNoLog(t, s, s.Position())
	if _, err := os.Stat(logDirectory(path)); !os.IsNotExist(err) {
		t.Errorf("the old log is there: %v", err)
	}
}

func TestTransactionLogForgets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	s := openSmallFile(t, path)
	s.LimitLog(func() int64 { return 1 }, func(newer LogAmount) bool { return newer.Transactions >= 2 })
	if err := s.KeepLog(); err != nil {
		t.Fatal(err)
	}
	var positions []Position
	for number := range 5 {
		positions = append(positions, s.Position())
		addNode(t, s, uint64(number)+10)
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	wantNoLog(t, s, positions[2])
	wantLog(t, s, positions[3], 4, 5)
}

// A restored database has a history of its own.
func TestRestoredDatabaseForgetsTheLog(t *testing.T) {
	folder := t.TempDir()
	s := openSmallFile(t, filepath.Join(folder, "a.gqlite"))
	if err := s.KeepLog(); err != nil {
		t.Fatal(err)
	}
	id := s.Position().ID
	if err := s.ForgetReplication(); err != nil {
		t.Fatal(err)
	}
	if now := s.Position().ID; now != "" || id == "" {
		t.Errorf("the ID was %q and is %q", id, now)
	}
	wantNoLog(t, s, s.Position())
}

// The copies of a cluster have the same positions, so that a backup of one can
// continue the backup of another.
func TestTransactionLogOfCopies(t *testing.T) {
	l := newCommonLog(t, 2)
	for _, store := range l.stores {
		if err := store.KeepLog(); err != nil {
			t.Fatal(err)
		}
	}
	first := l.stores[0].Position()
	addNode(t, l.stores[0], 7)
	addNode(t, l.stores[1], 8)
	if a, b := l.stores[0].Position(), l.stores[1].Position(); a != b || a.ID == "" || a.Checksum == 0 {
		t.Errorf("positions %+v and %+v", a, b)
	}
	for i := range l.stores {
		wantLog(t, l.stores[i], first, first.LSN+1, first.LSN+2)
		l.open(i)
		wantLog(t, l.stores[i], first, first.LSN+1, first.LSN+2)
	}
}

// The metadata has the schema. Its changes have no number of their own.
func TestTransactionLogHasMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.gqlite")
	s := openSmallFile(t, path)
	put := func(value string) {
		t.Helper()
		if err := s.PutMetadata("indexes.json", []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	want := func(after Position, wanted ...string) {
		t.Helper()
		log, err := logAfter(s, after)
		if err != nil {
			t.Fatal(err)
		}
		records, err := ReadLog(log)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, record := range records {
			if record.kind != singleMetadataKind {
				got = append(got, fmt.Sprint(record.LSN))
				continue
			}
			name, value, err := decodeSingleMetadata(record.payload)
			if err != nil || name != "indexes.json" {
				t.Errorf("metadata %q, %v", name, err)
			}
			got = append(got, string(value))
		}
		if !slices.Equal(got, wanted) {
			t.Errorf("after %d: got %q, want %q", after.LSN, got, wanted)
		}
	}
	put("a")
	if err := s.KeepLog(); err != nil {
		t.Fatal(err)
	}
	first := s.Position()
	put("b")
	want(first, "b")
	addNode(t, s, 1)
	second := s.Position()
	put("c")
	addNode(t, s, 2)
	put("d")
	want(first, "b", "1", "c", "2", "d")
	want(second, "c", "2", "d")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openSmallFile(t, path)
	want(first, "b", "1", "c", "2", "d")

	// A loss of power
	segment := filepath.Join(logDirectory(path), fmt.Sprintf("%020d.log", 0))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(segment, 0); err != nil {
		t.Fatal(err)
	}
	s = openSmallFile(t, path)
	log, err := logAfter(s, second)
	if err != nil {
		t.Fatal(err)
	}
	records, err := ReadLog(log)
	if last := len(records) - 1; err != nil || last < 1 || string(records[last].payload[4+len("indexes.json"):]) != "d" {
		t.Errorf("%v, %v", records, err)
	}
}
