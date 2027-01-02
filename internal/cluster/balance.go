package cluster

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// balancePolls is how many polls are between two changes of leaders, so that
// the servers know the result of the last one.
const balancePolls = 10

// leaderCandidate is a server that can take the writes of a database.
type leaderCandidate struct {
	id       string
	tags     []string
	leads    int  // of how many databases it takes the writes
	readOnly bool // its settings refuse the writes of this database
}

// nextLeader returns who takes the writes from now on, or "" for the present
// leader. Each change brings the numbers of two servers nearer to each other,
// so that the changes come to an end.
func nextLeader(leader leaderCandidate, others []leaderCandidate, tag string, balanced bool) string {
	others = slices.DeleteFunc(slices.Clone(others), func(one leaderCandidate) bool { return one.readOnly })
	tagged := func(one leaderCandidate) bool {
		return slices.ContainsFunc(one.tags, func(other string) bool { return strings.EqualFold(other, tag) })
	}
	preferred := slices.DeleteFunc(slices.Clone(others), func(one leaderCandidate) bool { return !tagged(one) })
	if tag != "" && len(preferred) != 0 {
		if tagged(leader) && !leader.readOnly {
			return ""
		}
		others = preferred
	}
	if len(others) == 0 {
		return ""
	}
	best := slices.MinFunc(others, func(x, y leaderCandidate) int {
		return cmp.Or(cmp.Compare(x.leads, y.leads), cmp.Compare(x.id, y.id))
	})
	if leader.readOnly || tag != "" && len(preferred) != 0 || tag == "" && balanced && leader.leads-best.leads >= 2 {
		return best.id
	}
	return ""
}

// balanceLeaders gives the writes of at most one database to another server.
func (n *Node) balanceLeaders() {
	catalogs := n.catalogs.Load()
	if catalogs.system == nil {
		return
	}
	self := n.currentState().Server
	servers := n.livePeers()
	servers[self] = n.status()
	groups := map[string]*member{systemGroup: n.systemMember()}
	for id, one := range n.openCopies() {
		groups[id] = one.member
	}
	for id, group := range groups { // in any order, as a transfer can fail
		name, database := "system", catalogs.system
		if id != systemGroup {
			name, database = catalogs.database(id)
		}
		if group == nil || database == nil || !group.leads() || !hasMembers(group.group.Load().Members(), database) {
			continue
		}
		candidate := func(server string) leaderCandidate {
			one := leaderCandidate{id: server, readOnly: servers[server].Copies[id].ReadOnly}
			for _, copy := range servers[server].Copies {
				if copy.leads() {
					one.leads++
				}
			}
			for _, known := range catalogs.servers {
				if known.ID == server {
					one.tags = known.Tags
				}
			}
			return one
		}
		var others []leaderCandidate
		numbers := map[string]uint64{}
		for _, member := range database.Members {
			if state := servers[member.Server].Copies[id].State; member.Primary && state.Votes && member.Server != self && state.Online && state.Failure == "" {
				others = append(others, candidate(member.Server))
				numbers[member.Server] = member.Number
			}
		}
		next := nextLeader(candidate(self), others, cypher.LeaderTag(name), cypher.BalancesLeaders())
		if next == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(n.ctx, missedPolls*n.config.Poll)
		defer cancel()
		n.report(atNextStep(group.group.Load().TransferLeadership(ctx, numbers[next])))
		return
	}
}

// hasMembers tells whether nobody joins or leaves a group at the moment.
func hasMembers(current map[uint64]consensus.Role, wanted *db.ClusterDatabase) bool {
	roles := map[uint64]consensus.Role{}
	for _, member := range wanted.Members {
		roles[member.Number] = consensus.Secondary
		if member.Primary {
			roles[member.Number] = consensus.Primary
		}
	}
	return maps.Equal(current, roles)
}
