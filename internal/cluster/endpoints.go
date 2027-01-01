package cluster

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Member describes a copy on this server as a member of its group.
func (n *Node) Member(id string) (db.RaftMember, bool) {
	catalogs := n.catalogs.Load()
	database := catalogs.system
	if id != systemGroup {
		_, database = catalogs.database(id)
	}
	member := n.memberOf(id)
	own, here := n.ownCopy(id)
	if database == nil || member == nil || !here {
		return db.RaftMember{}, false
	}
	wanted, _ := database.On(n.currentState().Server)
	group := member.group.Load()
	result := db.RaftMember{
		Applied: own.Applied, Primary: wanted.Primary, Votes: own.State.Votes && own.Leader != 0,
		Healthy: own.State.Failure == "", CommandsPerSecond: group.CommandsPerSecond(),
	}
	result.Appended, result.Committed, result.Term = group.Last().Index, group.Committed(), group.Term()
	counts := group.Counts()
	result.Proposed, result.Confirmed, result.Failed, result.Unknown = counts.Proposed, counts.Confirmed, counts.Failed, counts.Unknown
	result.Elections, result.Attempts = counts.Elections, counts.Attempts
	result.SinceLeader, result.HeardLeader = group.SinceLeader()
	for _, one := range database.Members {
		if one.Number == own.Leader {
			result.Leader = one.Server
		}
		if own.Members[one.Number] == consensus.Primary && n.Live(one.Server) {
			result.Voters = append(result.Voters, one.Server)
		}
	}
	slices.Sort(result.Voters)
	return result, true
}
