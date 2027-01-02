package storage

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// commonLog gives the changes of each store to all stores, in one order.
type commonLog struct {
	t        *testing.T
	commands [][]byte
	stores   []*SingleFileStore
	paths    []string
	changed  []int // how often a store was told to read its schema again
	lose     error // is returned to the writer, although the change is there
}

func newCommonLog(t *testing.T, stores int) *commonLog {
	l := &commonLog{t: t, changed: make([]int, stores)}
	for i := range stores {
		l.paths = append(l.paths, filepath.Join(t.TempDir(), "copy.gqlite"))
		l.stores = append(l.stores, nil)
		l.open(i)
	}
	return l
}

func (l *commonLog) open(i int) {
	l.t.Helper()
	if l.stores[i] != nil {
		if err := l.stores[i].Close(); err != nil {
			l.t.Fatal(err)
		}
	}
	store, err := OpenSingleFile(l.paths[i], 0)
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { _ = store.Close() })
	l.stores[i] = store
	noError(l.t, store.ReplicateWith("copies", l.propose, func(f Foreign) {
		if f.Metadata {
			l.changed[i]++
		}
	}))
	for index, command := range l.commands {
		if uint64(index+1) > store.Applied() {
			if _, err := store.ApplyReplicated(uint64(index+1), command); err != nil {
				l.t.Fatal(err)
			}
		}
	}
}

func (l *commonLog) propose(command []byte) (any, error) {
	l.commands = append(l.commands, bytes.Clone(command))
	index := uint64(len(l.commands))
	results := map[string]bool{}
	var result any
	for _, store := range l.stores {
		refused, err := store.ApplyReplicated(index, command)
		if err != nil {
			return nil, err
		}
		if result = nil; refused != nil {
			result = refused
		}
		results[fmt.Sprint(result)] = true
	}
	if len(results) != 1 {
		l.t.Errorf("the copies answer differently: %v", results)
	}
	return result, l.lose
}

func contentOf(s *SingleFileStore) string {
	lsn, g := s.Snapshot()
	text := fmt.Sprintf("lsn %d mode %s %s", lsn, s.ChangeCaptureMode(), s.ChangeCaptureEpoch())
	for _, node := range g.Nodes() {
		text += fmt.Sprintf(" (%d %v %v)", node.ID, node.Labels, node.Props)
	}
	for _, name := range []string{"a", "b"} {
		if value, found := s.Metadata(name); found {
			text += fmt.Sprintf(" %s=%s", name, value)
		}
	}
	for _, batch := range s.ChangeBatchesAfter(0) {
		text += fmt.Sprintf(" change %d %s", batch.LSN, batch.Data)
	}
	return text
}

func (l *commonLog) wantEqual() string {
	l.t.Helper()
	want := contentOf(l.stores[0])
	for i, store := range l.stores {
		if got := contentOf(store); got != want {
			l.t.Errorf("copy %d has %s\nand not      %s", i, got, want)
		}
	}
	return want
}

// create commits a node in one store.
func (l *commonLog) create(i int, name string) error {
	lsn, before := l.stores[i].Snapshot()
	after := graph.Clone(before)
	_, err := after.AddNode([]string{"Person"}, map[string]any{"name": name})
	if err != nil {
		panic(err)
	}
	return l.stores[i].CommitTx(lsn, DiffGraphs(before, after))
}

func noError(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestReplicatedStoresStayEqual(t *testing.T) {
	l := newCommonLog(t, 3)
	noError(t, l.create(0, "Ann"))
	noError(t, l.stores[0].PutMetadata("a", []byte("1")))
	noError(t, l.stores[0].SetChangeCaptureMode("FULL"))
	lsn, before := l.stores[0].Snapshot()
	after := graph.Clone(before)
	_, err := after.AddNode(nil, map[string]any{"name": "Bob"})
	if err != nil {
		panic(err)
	}
	noError(t, l.stores[0].CommitTxWithChanges(lsn, DiffGraphs(before, after), []byte("Bob is new")))
	want := l.wantEqual()
	if want[:10] != "lsn 2 mode" || !bytes.Contains([]byte(want), []byte("change 2 Bob is new")) {
		t.Errorf("content = %s", want)
	}
	// One is checkpointed, and all are opened again.
	noError(t, l.stores[1].Checkpoint())
	for i := range l.stores {
		l.open(i)
		if got := l.stores[i].Applied(); got != 4 {
			t.Errorf("copy %d has applied %d of 4 changes", i, got)
		}
	}
	if got := l.wantEqual(); got != want {
		t.Errorf("content after a restart = %s\nwant %s", got, want)
	}
	noError(t, l.stores[2].SetChangeCaptureMode("OFF"))
	noError(t, l.create(2, "Cid"))
	l.wantEqual()
}

// A change and the note that it is applied are one record.
func TestReplicatedStoreAfterAnInterruptedWrite(t *testing.T) {
	l := newCommonLog(t, 1)
	noError(t, l.create(0, "Ann"))
	before, err := os.ReadFile(l.paths[0])
	noError(t, err)
	noError(t, l.stores[0].PutMetadataTogether([]MetadataEntry{{"a", []byte("1")}, {"b", []byte("2")}}))
	want := l.wantEqual()
	after, err := os.ReadFile(l.paths[0])
	noError(t, err)
	for length := len(before); length < len(after); length++ {
		path := filepath.Join(t.TempDir(), "cut.gqlite")
		noError(t, os.WriteFile(path, after[:length], 0o600))
		store, err := OpenSingleFile(path, 0)
		noError(t, err)
		if store.Applied() != 1 {
			t.Fatalf("with %d of %d bytes, %d changes are applied", length, len(after), store.Applied())
		}
		refused, err := store.ApplyReplicated(2, l.commands[1])
		if refused != nil || err != nil || contentOf(store) != want {
			t.Fatalf("with %d bytes: %v %v %s", length, refused, err, contentOf(store))
		}
		noError(t, store.Close())
	}
}

func TestReplicatedStoreRefusesAStaleChange(t *testing.T) {
	l := newCommonLog(t, 2)
	noError(t, l.create(0, "Ann"))
	// A leader that lost its office proposes what it has made before.
	var late [][]byte
	noError(t, l.stores[1].ReplicateWith("", func(command []byte) (any, error) {
		late = append(late, bytes.Clone(command))
		return nil, errors.New("not the leader")
	}, func(Foreign) {}))
	if l.create(1, "Bob") == nil || l.stores[1].PutMetadata("a", []byte("old")) == nil {
		t.Fatal("no error without a leader")
	}
	noError(t, l.stores[0].PutMetadata("a", []byte("new")))
	want := l.wantEqual()
	for _, command := range late {
		result, err := l.propose(command)
		if refused, _ := result.(error); err != nil || !errors.Is(refused, ErrStale) {
			t.Errorf("the answer to a stale change is %v, %v", result, err)
		}
	}
	if got := l.wantEqual(); got != want {
		t.Errorf("a stale change has changed the content to %s", got)
	}
	for i := range l.stores {
		l.open(i)
	}
	if got := l.wantEqual(); got != want {
		t.Errorf("content after a restart = %s", got)
	}
}

// The query runs again if another server was faster.
func TestReplicatedStoreRefusesACommitToAnOldVersion(t *testing.T) {
	l := newCommonLog(t, 2)
	version, before := l.stores[1].Snapshot()
	after := graph.Clone(before)
	if _, err := after.AddNode([]string{"Person"}, nil); err != nil {
		t.Fatal(err)
	}
	noError(t, l.create(0, "Ann"))
	if err := l.stores[1].CommitTx(version, DiffGraphs(before, after)); !errors.Is(err, ErrStale) {
		t.Errorf("error = %v, want %v", err, ErrStale)
	}
}

func TestReplicatedStoreTellsOfForeignSchema(t *testing.T) {
	l := newCommonLog(t, 2)
	noError(t, l.create(0, "Ann"))
	if l.changed[1] != 0 {
		t.Error("new data is reported as a new schema")
	}
	noError(t, l.create(1, "Bob")) // it knows the schema
	noError(t, l.stores[0].PutMetadata("a", []byte("1")))
	if l.changed[0] != 0 || l.changed[1] != 1 {
		t.Errorf("reports = %v, want 0 and 1", l.changed)
	}
	// It would overwrite what it has not read, or break a new constraint.
	if err := l.create(1, "Cid"); !errors.Is(err, ErrStale) {
		t.Errorf("a store with an old schema writes: %v", err)
	}
	version := l.stores[1].SchemaVersion()
	l.stores[1].SchemaIsRead(version)
	noError(t, l.create(1, "Cid"))
	// The writer thinks that its change is lost, so it has to look again.
	l.lose = errors.New("no answer")
	if err := l.stores[0].PutMetadata("a", []byte("2")); !errors.Is(err, l.lose) {
		t.Errorf("error = %v", err)
	}
	if l.changed[0] != 1 {
		t.Errorf("the writer of a lost answer got %d reports", l.changed[0])
	}
}

func TestReplicatedStoreTakesAWholeState(t *testing.T) {
	l := newCommonLog(t, 1)
	noError(t, l.stores[0].SetChangeCaptureMode("DIFF"))
	noError(t, l.stores[0].PutMetadata("a", []byte("1")))
	noError(t, l.create(0, "Ann"))
	encode := l.stores[0].Capture()
	want := contentOf(l.stores[0])
	noError(t, l.create(0, "Bob"))
	state, err := encode()
	noError(t, err)

	path := filepath.Join(t.TempDir(), "other.gqlite")
	other, err := OpenSingleFile(path, 0)
	noError(t, err)
	noError(t, other.PutMetadata("b", []byte("is replaced")))
	reports := 0
	noError(t, other.ReplicateWith("", nil, func(Foreign) { reports++ }))
	if other.RestoreState(7, state[:len(state)-1]) == nil {
		t.Error("a damaged state is accepted")
	}
	noError(t, other.RestoreState(7, state))
	if got := contentOf(other); got != want || other.Applied() != 7 || reports != 1 {
		t.Errorf("restored at %d with %d reports: %s\nwant %s", other.Applied(), reports, got, want)
	}
	noError(t, other.Close())
	other, err = OpenSingleFile(path, 0)
	noError(t, err)
	defer other.Close() //nolint:errcheck
	if got := contentOf(other); got != want || other.Applied() != 7 {
		t.Errorf("restored and opened at %d: %s", other.Applied(), got)
	}
	// It goes on with the next change like the others.
	if refused, err := other.ApplyReplicated(8, l.commands[3]); refused != nil || err != nil {
		t.Errorf("the next change gives %v, %v", refused, err)
	}
	if got, want := contentOf(other), contentOf(l.stores[0]); got != want {
		t.Errorf("content = %s\nwant %s", got, want)
	}
	// A file that leaves the cluster counts from the beginning in a new one.
	noError(t, other.ForgetReplication())
	if other.Applied() != 0 {
		t.Errorf("a file outside of a cluster has applied %d changes", other.Applied())
	}
}

// Two servers can want the same change at the same time. Only one of them
// makes it.
func TestReplicatedStoreKnowsItsOwnCommand(t *testing.T) {
	l := newCommonLog(t, 2)
	noError(t, l.stores[1].ReplicateWith("", func(command []byte) (any, error) {
		noError(t, l.create(0, "same"))
		return l.propose(command)
	}, func(Foreign) { l.changed[1]++ }))
	if err := l.create(1, "same"); !errors.Is(err, ErrStale) {
		t.Errorf("the second writer gets %v, want %v", err, ErrStale)
	}
	if l.changed[1] != 1 {
		t.Errorf("the second writer was told of %d foreign changes, want 1", l.changed[1])
	}
	if lsn, _ := l.stores[1].Snapshot(); l.stores[1].ForeignLSN() != lsn {
		t.Errorf("the second writer takes version %d for its own", lsn)
	}
	l.wantEqual()
}
