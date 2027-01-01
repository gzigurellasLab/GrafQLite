package cluster

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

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

// ledGroup is a group that this server leads, and that nobody joins or leaves
// at the moment.
type ledGroup struct {
	id, name string
	member   *member
	database *db.ClusterDatabase
}

func (n *Node) ledGroups() []ledGroup {
	catalogs := n.catalogs.Load()
	if catalogs.system == nil {
		return nil
	}
	members := map[string]*member{systemGroup: n.systemMember()}
	for id, one := range n.openCopies() {
		members[id] = one.member
	}
	var led []ledGroup
	for id, member := range members {
		name, database := "system", catalogs.system
		if id != systemGroup {
			name, database = catalogs.database(id)
		}
		if member != nil && database != nil && member.leads() && hasMembers(member.group.Load().Members(), database) {
			led = append(led, ledGroup{id, name, member, database})
		}
	}
	return led
}

// candidate describes a server that could lead a group.
func (n *Node) candidate(server, group string, servers map[string]status) leaderCandidate {
	one := leaderCandidate{id: server, readOnly: servers[server].Copies[group].ReadOnly}
	for _, copy := range servers[server].Copies {
		if copy.leads() {
			one.leads++
		}
	}
	for _, known := range n.catalogs.Load().servers {
		if known.ID == server {
			one.tags = known.Tags
		}
	}
	return one
}

// successors returns the other servers that can lead a group, and their numbers
// in it.
func (n *Node) successors(led ledGroup, servers map[string]status) ([]leaderCandidate, map[string]uint64) {
	var others []leaderCandidate
	numbers := map[string]uint64{}
	self := n.currentState().Server
	for _, member := range led.database.Members {
		if state := servers[member.Server].Copies[led.id].State; member.Primary && state.Votes && member.Server != self && state.Online && state.Failure == "" {
			others = append(others, n.candidate(member.Server, led.id, servers))
			numbers[member.Server] = member.Number
		}
	}
	return others, numbers
}

// balanceLeaders gives the writes of at most one database to another server.
func (n *Node) balanceLeaders() {
	self := n.currentState().Server
	servers := n.livePeers()
	servers[self] = n.status()
	for _, led := range n.ledGroups() { // in any order, as a transfer can fail
		others, numbers := n.successors(led, servers)
		next := nextLeader(n.candidate(self, led.id, servers), others, cypher.LeaderTag(led.name), cypher.BalancesLeaders())
		if next == "" {
			continue
		}
		ctx, cancel := context.WithTimeout(n.ctx, missedPolls*n.config.Poll)
		defer cancel()
		n.report(atNextStep(led.member.group.Load().TransferLeadership(ctx, numbers[next])))
		return
	}
}

// HandOver gives the writes of all databases to other servers, as this one is
// about to stop. Without it, the others notice only after some time that nobody
// leads. It does what it can until the limit.
func (n *Node) HandOver(limit time.Duration) {
	ctx, cancel := context.WithTimeout(n.ctx, limit)
	defer cancel()
	servers := n.livePeers()
	var transfers sync.WaitGroup
	for _, led := range n.ledGroups() {
		others, numbers := n.successors(led, servers)
		// A leader that refuses writes has to go, so this finds the best one.
		next := nextLeader(leaderCandidate{readOnly: true}, others, cypher.LeaderTag(led.name), cypher.BalancesLeaders())
		if next != "" {
			transfers.Go(func() {
				n.report(atNextStep(led.member.group.Load().TransferLeadership(ctx, numbers[next])))
			})
		}
	}
	transfers.Wait()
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
