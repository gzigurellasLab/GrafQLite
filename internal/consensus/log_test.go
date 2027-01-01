package consensus

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"go.etcd.io/raft/v3"
	"go.etcd.io/raft/v3/raftpb"
)

// described returns what a log holds: the last compacted entry, the members,
// the vote, and the entries.
func described(t *testing.T, l *raftLog) string {
	t.Helper()
	state, members, err := l.InitialState()
	if err != nil {
		t.Fatal(err)
	}
	first, _ := l.FirstIndex()
	last, _ := l.LastIndex()
	term, err := l.Term(first - 1)
	if err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf("base %d/%d members %v term %d vote %d:", first-1, term, members.GetVoters(), state.GetTerm(), state.GetVote())
	if last < first {
		return text
	}
	entries, err := l.Entries(first, last+1, 1<<30)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		text += fmt.Sprintf(" %d/%d=%s", entry.GetIndex(), entry.GetTerm(), entry.GetData())
	}
	return text
}

func entry(index, term uint64, data string) *raftpb.Entry {
	return &raftpb.Entry{Index: &index, Term: &term, Data: []byte(data)}
}

func voted(term, vote uint64) *raftpb.HardState {
	return &raftpb.HardState{Term: &term, Vote: &vote, Commit: new(uint64)}
}

func opened(t *testing.T, dir string) *raftLog {
	t.Helper()
	l, err := openLog(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.close() })
	return l
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// wantLog checks a log, also after it is opened again.
func wantLog(t *testing.T, l *raftLog, dir, want string) *raftLog {
	t.Helper()
	if got := described(t, l); got != want {
		t.Fatalf("log = %s\nwant  %s", got, want)
	}
	must(t, l.close())
	l = opened(t, dir)
	if got := described(t, l); got != want {
		t.Fatalf("opened log = %s\nwant         %s", got, want)
	}
	return l
}

func TestLogKeepsVotesAndEntries(t *testing.T) {
	dir := t.TempDir()
	l := opened(t, dir)
	if !l.isEmpty() {
		t.Fatal("a new log is not empty")
	}
	l = wantLog(t, l, dir, "base 0/0 members [] term 0 vote 0:")
	must(t, l.start([]uint64{1, 2, 3}))
	l = wantLog(t, l, dir, "base 1/1 members [1 2 3] term 1 vote 0:")
	if l.isEmpty() {
		t.Fatal("a started log is empty")
	}
	must(t, l.save(raft.Ready{HardState: voted(2, 3), Entries: []*raftpb.Entry{entry(2, 2, "a"), entry(3, 2, "b"), entry(4, 2, "c")}}))
	l = wantLog(t, l, dir, "base 1/1 members [1 2 3] term 2 vote 3: 2/2=a 3/2=b 4/2=c")
	// Another leader replaces entries that were never committed.
	must(t, l.save(raft.Ready{HardState: voted(3, 1)}))
	must(t, l.save(raft.Ready{Entries: []*raftpb.Entry{entry(3, 3, "B")}}))
	wantLog(t, l, dir, "base 1/1 members [1 2 3] term 3 vote 1: 2/2=a 3/3=B")
}

func TestLogForgetsAppliedEntries(t *testing.T) {
	dir := t.TempDir()
	l := opened(t, dir)
	must(t, l.start([]uint64{1}))
	for index := uint64(2); index < 200; index++ {
		must(t, l.save(raft.Ready{HardState: voted(2, 1), Entries: []*raftpb.Entry{entry(index, 2, fmt.Sprintf("%0100d", index))}}))
	}
	must(t, l.compact(198, 197, &raftpb.ConfState{Voters: []uint64{1, 2}}))
	want := fmt.Sprintf("base 198/2 members [1 2] term 2 vote 1: 199/2=%0100d", 199)
	l = wantLog(t, l, dir, want)
	files, err := os.ReadDir(dir)
	must(t, err)
	var size int64
	for _, file := range files {
		info, err := file.Info()
		must(t, err)
		size += info.Size()
	}
	if size > 500 {
		t.Errorf("the log has %d bytes after its entries are forgotten", size)
	}
	must(t, l.compact(198, 197, &raftpb.ConfState{Voters: []uint64{1, 2}})) // nothing to do
	must(t, l.save(raft.Ready{Entries: []*raftpb.Entry{entry(200, 2, "x")}}))
	l = wantLog(t, l, dir, want+" 200/2=x")
	if l.needed != 197 {
		t.Errorf("the database needs entry %d, want 197", l.needed)
	}
}

func TestLogBeginsAgainWithTheStateOfTheLeader(t *testing.T) {
	dir := t.TempDir()
	l := opened(t, dir)
	must(t, l.start([]uint64{1, 2, 3}))
	must(t, l.save(raft.Ready{HardState: voted(2, 3), Entries: []*raftpb.Entry{entry(2, 2, "a")}}))
	snapshot := &raftpb.Snapshot{Data: []byte("the whole graph"), Metadata: &raftpb.SnapshotMetadata{
		Index: new(uint64(50)), Term: new(uint64(4)), ConfState: &raftpb.ConfState{Voters: []uint64{1, 2, 4}},
	}}
	must(t, l.save(raft.Ready{HardState: voted(5, 0), Snapshot: snapshot, Entries: []*raftpb.Entry{entry(51, 5, "b")}}))
	wantLog(t, l, dir, "base 50/4 members [1 2 4] term 5 vote 0: 51/5=b")
	if snapshot.GetData() == nil {
		t.Error("the log changed the snapshot")
	}
}

// A server must never forget its vote or an entry that it has confirmed, also
// if it stops while it forgets old entries.
func TestLogAfterAnInterruptedWrite(t *testing.T) {
	dir := t.TempDir()
	l := opened(t, dir)
	must(t, l.start([]uint64{1, 2, 3}))
	must(t, l.save(raft.Ready{HardState: voted(2, 3), Entries: []*raftpb.Entry{entry(2, 2, "a"), entry(3, 2, "b"), entry(4, 2, "c")}}))
	before := described(t, l)
	old := filesOf(t, dir)
	must(t, l.compact(3, 3, &raftpb.ConfState{Voters: []uint64{1, 2, 3}}))
	after := described(t, l)
	for name, data := range filesOf(t, dir) {
		for length := range len(data) + 1 {
			copied := t.TempDir()
			for name, data := range old {
				must(t, os.WriteFile(filepath.Join(copied, name), data, 0o600))
			}
			must(t, os.WriteFile(filepath.Join(copied, name), data[:length], 0o600))
			want := before
			if length == len(data) {
				want = after
			}
			wantLog(t, opened(t, copied), copied, want)
		}
	}
}

func TestLogRefusesDamage(t *testing.T) {
	dir := t.TempDir()
	l := opened(t, dir)
	must(t, l.start([]uint64{1}))
	must(t, l.save(raft.Ready{Entries: []*raftpb.Entry{entry(2, 1, "first")}}))
	must(t, l.save(raft.Ready{Entries: []*raftpb.Entry{entry(3, 1, "second")}}))
	must(t, l.close())
	for name, data := range filesOf(t, dir) {
		data[len(data)/2] ^= 1
		must(t, os.WriteFile(filepath.Join(dir, name), data, 0o600))
	}
	if l, err := openLog(dir); err == nil {
		t.Fatalf("a damaged log opens with %s", described(t, l))
	}
}

func filesOf(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		must(t, err)
		files[entry.Name()] = data
	}
	return files
}
