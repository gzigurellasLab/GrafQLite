package cluster

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/uuid"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// At the first start, the servers have to agree on one cluster. One of them
// founds it alone, and the others join: the one with the newest catalogs from
// an earlier cluster, or else with the smallest ID. Before that, it needs
// the promise of enough servers, and no server promises this to two others at
// the same time. So two clusters can only exist if there are at least twice as
// many servers as dbms.cluster.minimum_initial_system_primaries_count.

// form does the next step of a server without a cluster.
func (n *Node) form(ctx context.Context) error {
	peers := n.livePeers()
	for _, peer := range peers {
		if peer.Cluster != "" {
			return n.join(ctx, peer.Addresses.Cluster)
		}
	}
	for _, peer := range peers {
		if own := n.currentState().Origin; !own.fits(peer.Origin) {
			return fmt.Errorf("server %s at %s has other databases. Use gql unbind-server for one of the two servers", peer.Server, peer.Addresses.Cluster)
		}
	}
	if err := n.checkPromise(ctx, peers); err != nil {
		return err
	}
	attempt, candidates, err := n.choosePromise(peers)
	if err != nil || attempt == nil {
		return err
	}
	promises := 1 // its own
	var mu sync.Mutex
	var asking sync.WaitGroup
	for _, peer := range candidates {
		asking.Go(func() {
			given, err := ask[bool](ctx, n, peer.Addresses.Cluster, "promise", attempt)
			if err == nil && given {
				mu.Lock()
				promises++
				mu.Unlock()
			}
		})
	}
	asking.Wait()
	if promises < n.config.MinimumPrimaries {
		return nil
	}
	return n.changeState(func(s *state) bool {
		if s.Cluster != "" || s.Promise == nil || *s.Promise != *attempt {
			return false // it has changed its mind meanwhile
		}
		s.Cluster, s.Number, s.Founder = uuid.NewString(), 1, true
		s.Catalogs = &db.ClusterDatabase{
			ID: s.Cluster, Members: []db.ClusterMember{{Number: 1, Server: s.Server, Primary: true}}, LastMember: 1,
		}
		return true
	})
}

// checkPromise ends a promise if the other server has given up its attempt. It
// has to ask, as an older status can come from before the attempt.
func (n *Node) checkPromise(ctx context.Context, peers map[string]status) error {
	current := n.currentState()
	if current.Promise == nil || current.Promise.Server == current.Server {
		return nil
	}
	peer, live := peers[current.Promise.Server]
	if !live {
		return nil // it can have founded a cluster
	}
	now, err := ask[status](ctx, n, peer.Addresses.Cluster, "status", n.status())
	if err != nil || now.Server != peer.Server || now.Cluster != "" || now.Promise != nil && *now.Promise == *current.Promise {
		return nil //nolint:nilerr // the promise stays
	}
	return n.changeState(func(s *state) bool {
		if s.Promise == nil || *s.Promise != *current.Promise {
			return false
		}
		s.Promise = nil
		return true
	})
}

// choosePromise returns the attempt of this server to found a cluster, if it
// is its turn, and the servers that it has to ask.
func (n *Node) choosePromise(peers map[string]status) (attempt *promise, candidates []status, err error) {
	if !n.config.Primary {
		return nil, nil, nil
	}
	for _, peer := range peers {
		if peer.Primary {
			candidates = append(candidates, peer)
		}
	}
	err = n.changeState(func(s *state) bool {
		old := s.Promise
		first, firstOrigin := s.Server, s.Origin
		for _, peer := range candidates {
			if peer.Origin.before(peer.Server, firstOrigin, first) && (s.Promise == nil || peer.Promise != nil && peer.Promise.Server == peer.Server) {
				first, firstOrigin = peer.Server, peer.Origin
			}
		}
		switch {
		case first != s.Server:
			if s.Promise != nil && s.Promise.Server == s.Server {
				s.Promise = nil // the other one comes first
			}
		case s.Promise == nil && len(candidates)+1 >= n.config.MinimumPrimaries:
			s.Promise = &promise{Server: s.Server, Attempt: uuid.NewString(), Origin: s.Origin}
		}
		if s.Promise != nil && s.Promise.Server == s.Server {
			attempt = s.Promise
		}
		return s.Promise != old
	})
	return attempt, candidates, err
}

// givePromise answers a server that wants to found a cluster.
func (n *Node) givePromise(wanted promise) (given bool, err error) {
	err = n.changeState(func(s *state) bool {
		if s.Cluster != "" || !n.config.Primary {
			return false
		}
		if !s.Origin.fits(wanted.Origin) || s.Origin.before("", wanted.Origin, "") {
			return false // this server has newer catalogs
		}
		given = s.Promise == nil || *s.Promise == wanted
		if s.Promise != nil {
			return false
		}
		s.Promise = &wanted
		return true
	})
	return given && err == nil, err
}

// join asks a server of an existing cluster for a place.
func (n *Node) join(ctx context.Context, address string) error {
	request := joinRequest{Server: n.self, Primary: n.config.Primary, Origin: n.currentState().Origin.Cluster}
	answer, err := ask[joinAnswer](ctx, n, address, "join", request)
	if err == nil && answer.Leader != "" {
		answer, err = ask[joinAnswer](ctx, n, answer.Leader, "join", request)
	}
	if err != nil {
		return err
	}
	if answer.Number == 0 {
		return nil // the cluster has no leader at the moment
	}
	return n.changeState(func(s *state) bool {
		s.Cluster, s.Number, s.Promise = answer.Cluster, answer.Number, nil
		s.Catalogs, s.Servers, s.Origin = answer.Catalogs, answer.Servers, origin{}
		return true
	})
}

// letJoin gives a server a place in the cluster. The answer is empty if that is
// not possible yet.
func (n *Node) letJoin(request joinRequest) (joinAnswer, error) {
	catalogs := n.catalogs.Load().system
	system := n.systemMember()
	if catalogs == nil || system == nil {
		return joinAnswer{}, nil
	}
	if !system.leads() {
		leader, err := n.addressOf(systemGroup, system.group.Load().Leader())
		if err != nil {
			return joinAnswer{}, nil //nolint:nilerr // the other server tries again
		}
		return joinAnswer{Leader: leader.Cluster}, nil
	}
	member, err := n.manager.JoinCluster(request.Server, request.Primary, request.Origin)
	if err != nil {
		return joinAnswer{}, err
	}
	n.readCatalogs()
	now := n.catalogs.Load()
	result := joinAnswer{Cluster: now.system.ID, Number: member.Number, Catalogs: now.system, Servers: map[string]addresses{}}
	for _, server := range now.servers {
		result.Servers[server.ID] = addressesOf(server)
	}
	return result, nil
}
