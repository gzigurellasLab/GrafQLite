// Package cluster makes several servers one. Each database has copies on some
// of them, which follow a common log (package consensus). The servers, and
// where the copies are, are in the catalogs of the manager, which are
// themselves copied to all servers.
package cluster

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// A write waits this long for its confirmation by other servers.
const confirmationTimeout = 30 * time.Second

type memberConfig struct {
	ctx       context.Context // its end ends the writes that wait
	transport *consensus.Transport
	name      string // of the group
	number    uint64
	founder   bool // the group is new and has only this member
	directory string
	tick      time.Duration // 0 for the default
	timeout   time.Duration // 0 for the default
}

// member connects a copy on this server with those on others.
type member struct {
	config  memberConfig
	network *consensus.GroupNetwork
	group   atomic.Pointer[consensus.Group] // nil while the member opens
}

// openMember connects a copy. The function replicate is DB.Replicate or
// Manager.ReplicateCatalogs.
func openMember(config memberConfig, replicate func(propose func([]byte) (any, error), mayWrite func() error) (*db.Replica, error)) (*member, error) {
	if config.timeout == 0 {
		config.timeout = confirmationTimeout
	}
	m := &member{config: config}
	replica, err := replicate(m.propose, m.mayWrite)
	if err != nil {
		return nil, err
	}
	var founders []uint64
	if config.founder {
		founders = []uint64{config.number}
	}
	m.network = config.transport.Network(config.name)
	group, err := consensus.Open(consensus.Config{
		ID: config.number, Founders: founders, Directory: config.directory,
		Machine: replica, Network: m.network, Tick: config.tick,
	})
	if err != nil {
		m.network.Close()
		return nil, err
	}
	m.group.Store(group)
	config.transport.Join(config.name, group)
	return m, nil
}

// close disconnects the copy. The caller closes the copy itself.
func (m *member) close() error {
	m.config.transport.Leave(m.config.name)
	m.network.Close()
	return m.group.Load().Close()
}

// leads tells whether this server takes the writes.
func (m *member) leads() bool {
	group := m.group.Load()
	return group != nil && group.Err() == nil && group.Leader() == m.config.number
}

func (m *member) mayWrite() error {
	if !m.leads() {
		return db.ErrNotLeader
	}
	return nil
}

func (m *member) propose(command []byte) (any, error) {
	group := m.group.Load()
	if group == nil {
		return nil, db.ErrNotLeader
	}
	ctx, cancel := context.WithTimeout(m.config.ctx, m.config.timeout)
	defer cancel()
	result, err := group.Propose(ctx, command)
	var elsewhere *consensus.NotLeaderError
	switch {
	case errors.As(err, &elsewhere):
		return nil, db.ErrNotLeader
	case errors.Is(err, consensus.ErrLost):
		return nil, db.ErrLeaderChanged
	case err != nil: // the write can still be confirmed later
		return nil, db.ErrNotConfirmed
	}
	return result, nil
}

func (m *member) status(state db.CopyState) copyStatus {
	group := m.group.Load()
	state.Leads = m.leads()
	if err := group.Err(); err != nil {
		state.Failure, state.Online = err.Error(), false
	}
	members := group.Members()
	state.Votes = members[m.config.number] == consensus.Primary
	return copyStatus{
		Number: m.config.number, Leader: group.Leader(), Members: members, State: state,
		Term: group.Term(), Last: group.Last().Index, Applied: group.Applied(),
	}
}

// changeMembers does the next step, if this server leads, so that the group has
// the members of the catalogs. It adds primaries before it removes others, and
// another server leads the group before this one leaves.
func (m *member) changeMembers(ctx context.Context, wanted *db.ClusterDatabase, timeout time.Duration) error {
	if wanted == nil || !m.leads() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	group := m.group.Load()
	current := group.Members()
	roles := map[uint64]consensus.Role{}
	for _, member := range wanted.Members {
		roles[member.Number] = consensus.Secondary
		if member.Primary {
			roles[member.Number] = consensus.Primary
		}
	}
	for _, added := range []consensus.Role{consensus.Primary, consensus.Secondary} {
		for number, role := range roles {
			if role == added && current[number] != role && number != m.config.number {
				return m.setMember(ctx, number, role)
			}
		}
	}
	if roles[m.config.number] != consensus.Primary {
		return m.leave(ctx, roles)
	}
	for number := range current {
		if roles[number] == consensus.Removed {
			return m.setMember(ctx, number, consensus.Removed)
		}
	}
	return nil
}

// leave makes another primary the leader.
func (m *member) leave(ctx context.Context, roles map[uint64]consensus.Role) error {
	for number, role := range roles { // in any order, as one can be away
		if role == consensus.Primary {
			return atNextStep(m.group.Load().TransferLeadership(ctx, number))
		}
	}
	return nil
}

func (m *member) setMember(ctx context.Context, number uint64, role consensus.Role) error {
	return atNextStep(m.group.Load().SetMember(ctx, number, role))
}

// atNextStep returns nil for an error that only means that it takes longer.
func atNextStep(err error) error {
	var elsewhere *consensus.NotLeaderError
	if errors.As(err, &elsewhere) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return nil // the next step or the next leader goes on
	}
	return err
}
