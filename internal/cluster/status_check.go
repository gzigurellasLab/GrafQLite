package cluster

import (
	"context"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

type confirmRequest struct {
	ID      string        `json:"id"` // of the group
	Timeout time.Duration `json:"timeout"`
}

func (n *Node) memberOf(id string) *member {
	if id == systemGroup {
		return n.systemMember()
	}
	if one := n.openCopies()[id]; one != nil {
		return one.member
	}
	return nil
}

// confirmHere asks the group of a copy to confirm an entry, if this server
// leads it. It returns the number of the entry, or 0.
func (n *Node) confirmHere(wanted confirmRequest) (uint64, error) {
	member := n.memberOf(wanted.ID)
	if member == nil || !member.leads() {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(n.ctx, wanted.Timeout)
	defer cancel()
	return member.group.Load().Confirm(ctx)
}

// Confirm asks the leader of a group to confirm something, and waits until
// this server has seen it.
func (n *Node) Confirm(id string, timeout time.Duration) (bool, map[string]db.MemberStatus) {
	ctx, cancel := context.WithTimeout(n.ctx, timeout)
	defer cancel()
	pause := func() bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(20*time.Millisecond, timeout/10+1)):
			return true
		}
	}
	var index uint64
	confirmed := false
	for again := true; again && !confirmed; again = !confirmed && pause() {
		if index == 0 {
			index = n.confirmAnywhere(ctx, id, timeout)
		}
		member := n.memberOf(id)
		confirmed = index != 0 && member != nil && member.group.Load().Applied() >= index
	}
	for {
		members, late := n.membersAt(id, index)
		if !late || !pause() {
			return confirmed, members
		}
	}
}

func (n *Node) confirmAnywhere(ctx context.Context, id string, timeout time.Duration) uint64 {
	wanted := confirmRequest{ID: id, Timeout: timeout}
	if index, err := n.confirmHere(wanted); err == nil && index != 0 {
		return index
	}
	for _, peer := range n.livePeers() {
		if !peer.Copies[id].leads() {
			continue
		}
		if index, err := ask[uint64](ctx, n, peer.Addresses.Cluster, "confirm", wanted); err == nil && index != 0 {
			return index
		}
	}
	return 0
}

// membersAt asks the servers for their copies. The result late means that one
// of them has not applied an entry yet.
func (n *Node) membersAt(id string, index uint64) (members map[string]db.MemberStatus, late bool) {
	var mu sync.Mutex
	members = map[string]db.MemberStatus{}
	note := func(from status) {
		one, here := from.Copies[id]
		if !here || one.Number == 0 || one.State.Failure != "" {
			return
		}
		state := db.MemberStatus{State: "APPLYING", Leader: one.Leader, Term: one.Term}
		switch {
		case one.Last < index:
			state.State = "UNAVAILABLE"
		case !one.State.Online || one.Applied < index:
			state.State = "REPLICATING"
		}
		mu.Lock()
		defer mu.Unlock()
		members[from.Server] = state
		late = late || state.State != "APPLYING"
	}
	n.askAll(note)
	return members, late
}
