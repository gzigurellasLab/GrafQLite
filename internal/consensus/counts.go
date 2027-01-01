package consensus

import (
	"errors"
	"sync/atomic"

	"go.etcd.io/raft/v3"
)

// Counts tells what a member has done since its start.
type Counts struct {
	Proposed  uint64 // commands that this server gave to the group
	Confirmed uint64
	Failed    uint64 // no server applies them
	Unknown   uint64 // nobody knows whether they are confirmed
	Elections uint64 // that this member started
	Attempts  uint64 // to find out whether it could win one
}

type counters struct{ proposed, confirmed, failed, unknown, elections, attempts atomic.Uint64 }

func (c *counters) answered(err error) {
	switch {
	case err == nil:
		c.confirmed.Add(1)
	case errors.Is(err, ErrLost) || errors.As(err, new(*NotLeaderError)):
		c.failed.Add(1)
	default:
		c.unknown.Add(1)
	}
}

func (c *counters) enters(state raft.StateType) {
	switch state {
	case raft.StateCandidate:
		c.elections.Add(1)
	case raft.StatePreCandidate:
		c.attempts.Add(1)
	}
}

// Counts returns what this member has done since its start.
func (g *Group) Counts() Counts {
	c := &g.counters
	counts := Counts{Confirmed: c.confirmed.Load(), Failed: c.failed.Load(), Unknown: c.unknown.Load(), Elections: c.elections.Load(), Attempts: c.attempts.Load()}
	counts.Proposed = c.proposed.Load()
	return counts
}

// Committed returns the number of the last entry that this member knows to be
// confirmed.
func (g *Group) Committed() uint64 { return g.committed.Load() }
