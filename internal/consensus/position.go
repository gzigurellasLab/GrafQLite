package consensus

import (
	"errors"
	"fmt"
	"path/filepath"

	"go.etcd.io/raft/v3/raftpb"
)

// Position is the place of an entry in a log. If the last one of a server is
// higher than that of another one, the server has more: every confirmed entry
// that the other one has, and maybe others.
type Position struct {
	Term  uint64 `json:"term"`
	Index uint64 `json:"index"`
}

// Last returns the position of the last entry that this server has, whether it
// is confirmed or not.
func (g *Group) Last() Position { return *g.last.Load() }

func (g *Group) noteLast() error {
	last, err := g.log.last()
	g.last.Store(&last)
	g.term.Store(g.log.state.GetTerm())
	g.committed.Store(g.log.state.GetCommit())
	return err
}

func (l *raftLog) last() (Position, error) {
	index, err := l.LastIndex()
	if err != nil {
		return Position{}, err
	}
	term, err := l.Term(index)
	return Position{term, index}, err
}

// LastOf returns what Last does for a member that is not open.
func LastOf(directory string) (Position, error) {
	log, err := openLog(filepath.Join(directory, "log"))
	if err != nil {
		return Position{}, err
	}
	last, err := log.last()
	return last, errors.Join(err, log.close())
}

// Replay gives a state machine all entries of the log of a member that is not
// open, also those that are not confirmed. It is for a group that has lost too
// many members to go on: nobody can tell anymore which of them are confirmed.
func Replay(directory string, machine StateMachine) error {
	log, err := openLog(filepath.Join(directory, "log"))
	if err != nil {
		return err
	}
	return errors.Join(replay(directory, log, machine), log.close())
}

func replay(directory string, log *raftLog, machine StateMachine) error {
	first, err := log.FirstIndex()
	if err != nil {
		return err
	}
	g := &Group{config: Config{Directory: directory, Machine: machine}}
	if err := g.finishRestore(first - 1); err != nil {
		return err
	}
	if applied := machine.Applied(); applied < log.needed {
		return behind(applied, log.needed)
	}
	last, err := log.last()
	if err != nil {
		return err
	}
	for index := first; index <= last.Index; index++ {
		entries, err := log.Entries(index, index+1, 0)
		if err != nil {
			return err
		}
		_, command, isCommand := splitCommand(entries[0].GetData())
		if entries[0].GetType() != raftpb.EntryNormal || !isCommand || len(command) == 0 || index <= machine.Applied() {
			continue
		}
		if _, err := machine.Apply(index, command); err != nil {
			return fmt.Errorf("consensus: apply entry %d: %w", index, err)
		}
	}
	return nil
}

func behind(applied, needed uint64) error {
	return fmt.Errorf("consensus: the database has the changes until %d, and the log needs those until %d", applied, needed)
}
