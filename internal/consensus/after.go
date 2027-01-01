package consensus

import (
	"context"
	"math"

	"go.etcd.io/raft/v3/raftpb"
)

// Command is a command of the log. The state machine can have refused it.
type Command struct {
	Index uint64 `json:"index"`
	Data  []byte `json:"data"`
}

// After returns the commands that this server has applied after the given one,
// up to about maxBytes, and whether there are more. The result kept is false
// if the log has forgotten some of them.
func (g *Group) After(ctx context.Context, index uint64, maxBytes int) (commands []Command, more, kept bool, err error) {
	applied := g.Applied()
	if index >= applied {
		return nil, false, true, nil
	}
	done := make(chan struct{})
	if err := g.do(ctx, func() {
		defer close(done)
		commands, more, kept, err = g.log.after(index, applied, maxBytes)
	}); err != nil {
		return nil, false, false, err
	}
	select {
	case <-done:
		return commands, more, kept, err
	case <-g.ctx.Done():
		return nil, false, false, g.Err()
	}
}

func (l *raftLog) after(index, applied uint64, maxBytes int) (commands []Command, more, kept bool, err error) {
	first, err := l.FirstIndex()
	if err != nil {
		return nil, false, false, err
	}
	// The first entry of a group has no command. Of the forgotten ones, the
	// last that changed the database is known.
	if kept = index+1 >= first || first == 2 || l.needed != 0 && index >= l.needed; !kept {
		return nil, false, false, nil
	}
	entries, err := l.Entries(max(index+1, first), applied+1, math.MaxUint64)
	if err != nil {
		return nil, false, false, err
	}
	size := 0
	for _, entry := range entries {
		_, command, isCommand := splitCommand(entry.GetData())
		if entry.GetType() != raftpb.EntryNormal || !isCommand || len(command) == 0 {
			continue
		}
		if size += len(command); size > maxBytes && len(commands) != 0 {
			return commands, true, true, nil
		}
		commands = append(commands, Command{entry.GetIndex(), command})
	}
	return commands, false, true, nil
}
