// Package consensus keeps the copies of a database on several servers equal.
// It uses the Raft algorithm: one of the servers is the leader, and what it
// writes is confirmed as soon as most of the servers have it on disk.
package consensus

import (
	"fmt"
	"math"

	"go.etcd.io/raft/v3"
	"go.etcd.io/raft/v3/raftpb"
	"google.golang.org/protobuf/proto"

	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

// raftLog has the entries and the vote of one server in memory and on disk.
// Each record on disk is a raftpb.Message. One with a snapshot replaces all
// records before it.
type raftLog struct {
	*raft.MemoryStorage
	disk    *wal.Log
	records uint64
	state   *raftpb.HardState
	// needed is the last command that the database must have, as the log has
	// forgotten it.
	needed uint64
	// snapshot returns the state for a member that needs older entries.
	snapshot func() (*raftpb.Snapshot, error)
}

func (l *raftLog) Snapshot() (*raftpb.Snapshot, error) { return l.snapshot() }

func openLog(directory string) (*raftLog, error) {
	frames, err := wal.Recover(directory)
	if err != nil {
		return nil, fmt.Errorf("consensus: read the log: %w", err)
	}
	l := &raftLog{MemoryStorage: raft.NewMemoryStorage(), state: &raftpb.HardState{}}
	for _, frame := range frames {
		record := new(raftpb.Message)
		if err := proto.Unmarshal(frame.Payload, record); err != nil {
			return nil, fmt.Errorf("consensus: read record %d of the log: %w", frame.LSN, err)
		}
		if err := l.add(record); err != nil {
			return nil, fmt.Errorf("consensus: read record %d of the log: %w", frame.LSN, err)
		}
		l.records = frame.LSN
	}
	l.disk, err = wal.Open(directory, 0)
	return l, err
}

func (l *raftLog) close() error { return l.disk.Close() }

// isEmpty tells whether the server is not yet a member of a group.
func (l *raftLog) isEmpty() bool {
	last, _ := l.LastIndex()
	return last == 0 && l.state.GetTerm() == 0
}

// start begins the log of a new group. All its first members begin with the
// same entry, which is the empty database.
func (l *raftLog) start(members []uint64) error {
	first := uint64(1)
	return l.save(raft.Ready{
		HardState: &raftpb.HardState{Term: &first, Vote: new(uint64), Commit: &first},
		Snapshot: &raftpb.Snapshot{Metadata: &raftpb.SnapshotMetadata{
			Index: &first, Term: &first, ConfState: &raftpb.ConfState{Voters: members},
		}},
	})
}

// save stores what Raft wants to have on disk before it sends its messages.
func (l *raftLog) save(ready raft.Ready) error {
	record := &raftpb.Message{Entries: ready.Entries}
	state := l.state
	if !raft.IsEmptyHardState(ready.HardState) {
		state = ready.HardState
	}
	if raft.IsEmptySnap(ready.Snapshot) {
		if !raft.MustSync(state, l.state, len(ready.Entries)) {
			// Only the number of the last confirmed entry is new. The leader
			// tells it again after a restart.
			return l.add(withState(record, state))
		}
	} else {
		record.Snapshot = &raftpb.Snapshot{Metadata: ready.Snapshot.GetMetadata()}
	}
	return l.write(withState(record, state))
}

// compact forgets the entries up to the given one. The database on disk has
// them, the last one of which has the number needed, as it refuses some. The
// members are those after this entry.
func (l *raftLog) compact(index, needed uint64, members *raftpb.ConfState) error {
	first, err := l.FirstIndex()
	if err != nil || index < first {
		return err
	}
	last, err := l.LastIndex()
	if err != nil {
		return err
	}
	term, err := l.Term(index)
	if err != nil {
		return err
	}
	record := &raftpb.Message{Index: &needed, Snapshot: &raftpb.Snapshot{
		Metadata: &raftpb.SnapshotMetadata{Index: &index, Term: &term, ConfState: members},
	}}
	if index < last {
		if record.Entries, err = l.Entries(index+1, last+1, math.MaxUint64); err != nil {
			return err
		}
	}
	return l.write(withState(record, l.state))
}

func withState(record *raftpb.Message, state *raftpb.HardState) *raftpb.Message {
	record.Term, record.Vote, record.Commit = new(state.GetTerm()), new(state.GetVote()), new(state.GetCommit())
	return record
}

func (l *raftLog) write(record *raftpb.Message) error {
	data, err := proto.Marshal(record)
	if err != nil {
		return fmt.Errorf("consensus: write the log: %w", err)
	}
	put := l.disk.Append
	if record.GetSnapshot() != nil {
		put = l.disk.Restart
	}
	if err := put(l.records+1, data); err != nil {
		return fmt.Errorf("consensus: write the log: %w", err)
	}
	l.records++
	return l.add(record)
}

// add puts a record of the disk into memory.
func (l *raftLog) add(record *raftpb.Message) error {
	if record.GetSnapshot() != nil {
		// Raft reads the log only between two calls of save and compact.
		l.MemoryStorage, l.needed = raft.NewMemoryStorage(), record.GetIndex()
		if err := l.ApplySnapshot(record.GetSnapshot()); err != nil {
			return err
		}
	}
	last, err := l.LastIndex()
	if err != nil {
		return err
	}
	if entries := record.GetEntries(); len(entries) != 0 && entries[0].GetIndex() > last+1 {
		return fmt.Errorf("entry %d follows entry %d", entries[0].GetIndex(), last)
	}
	l.state = &raftpb.HardState{Term: record.Term, Vote: record.Vote, Commit: record.Commit}
	if err := l.SetHardState(l.state); err != nil {
		return err
	}
	return l.Append(record.GetEntries())
}
