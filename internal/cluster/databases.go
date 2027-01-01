package cluster

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// databaseCopy is a copy of a database on this server.
type databaseCopy struct {
	id, name string
	database *db.DB
	replica  *db.Replica
	member   *member
	visible  atomic.Bool // for queries
	paused   atomic.Bool
	outdated atomic.Bool // see copyStatus
}

// Live tells whether a server answers.
func (n *Node) Live(server string) bool {
	_, live := n.livePeers()[server]
	return live || server == n.currentState().Server
}

// Copy returns what a server says about a copy.
func (n *Node) Copy(server, id string) (db.CopyState, bool) {
	peers := n.livePeers()
	own, here := n.ownCopy(id)
	one, known := own, here
	if server != n.currentState().Server {
		one, known = peers[server].Copies[id]
	}
	// A leader that has stopped or lost the others does not say that it is one
	// no longer.
	deposed := func(other copyStatus) bool { return other.Leader != 0 && other.Term > one.Term }
	if deposed(own) {
		one.State.Leads = false
	}
	for _, peer := range peers {
		if deposed(peer.Copies[id]) {
			one.State.Leads = false
		}
	}
	return one.State, known
}

// HasFiles tells whether a server has the files of a copy, also of one that is
// not open.
func (n *Node) HasFiles(server, id string) bool {
	if server == n.currentState().Server {
		return n.currentState().Copies[id] != 0
	}
	_, here := n.livePeers()[server].Files[id]
	return here
}

// forgetDumps removes the dumps from the catalogs that no server has to write
// anymore.
func (n *Node) forgetDumps(catalogs *catalogs) error {
	var done []string
	for id := range catalogs.dumps {
		if !slices.ContainsFunc(catalogs.servers, func(server db.ManagedServer) bool {
			return n.HasFiles(server.ID, id) || !n.Live(server.ID)
		}) {
			done = append(done, id)
		}
	}
	if len(done) == 0 {
		return nil
	}
	defer n.readCatalogs()
	return n.manager.ForgetDumps(done)
}

// openCopies returns the open copies by their IDs.
func (n *Node) openCopies() map[string]*databaseCopy {
	n.mu.Lock()
	defer n.mu.Unlock()
	return maps.Clone(n.copies)
}

// updateCopies opens, shows, closes, and removes copies on this server, as the
// catalogs say.
func (n *Node) updateCopies(ctx context.Context) error {
	catalogs := n.catalogs.Load()
	if catalogs.system == nil {
		return nil // the server does not know anything yet
	}
	own := n.currentState()
	var failures []error
	for id, number := range own.Copies {
		_, database := catalogs.database(id)
		if database != nil && slices.Contains(own.Unknown, id) {
			failures = append(failures, n.changeState(func(s *state) bool {
				s.Unknown = slices.DeleteFunc(slices.Clone(s.Unknown), func(other string) bool { return other == id })
				return true
			}))
		}
		if database != nil {
			if wanted, here := database.On(own.Server); here && wanted.Number == number {
				continue
			} else if !here && !n.hasLeft(ctx, database, number) {
				continue // the others can still need its confirmation
			}
		}
		if next := catalogs.inPlaceOf(id); database == nil && next != nil && n.needsReplaced(next, own.Server) {
			if one := n.openCopies()[id]; one != nil {
				failures = append(failures, n.closeCopy(one))
			}
			continue
		}
		dump := catalogs.dumps[id]
		if dump == "" && slices.Contains(own.Unknown, id) {
			dump = id // somebody has to decide what it was
			n.report(fmt.Errorf("the catalogs do not know the database %s. Its content is in the dump %s", id, id))
		}
		failures = append(failures, n.removeCopy(id, dump))
	}
	for name, database := range catalogs.databases {
		member, here := database.On(own.Server)
		if number, leaving := own.Copies[database.ID]; !here && leaving {
			member, here = db.ClusterMember{Number: number}, n.currentState().Copies[database.ID] != 0
		}
		one := n.openCopies()[database.ID]
		switch {
		case here && !database.Stopped && one == nil:
			if err := n.openCopy(name, database, member.Number); err != nil {
				failures = append(failures, fmt.Errorf("open database %s: %w", name, err))
			}
		case here && !database.Stopped:
			n.showCopy(one, database)
			if member.Primary && one.paused.Load() {
				failures = append(failures, n.PauseCopy(one.id, false))
			}
			if one.visible.Load() && one.member.leads() {
				failures = append(failures, n.manager.ApplyOptions(name, one.database))
			}
		case one != nil:
			failures = append(failures, n.closeCopy(one))
		default:
			failures = append(failures, n.endSeed(database.ID))
		}
	}
	return errors.Join(append(failures, n.readEnds())...)
}

// needsReplaced tells whether this server keeps the copy that a database
// replaces: until the group has its first member, and then until the server has
// the new content itself.
func (n *Node) needsReplaced(next *db.ClusterDatabase, server string) bool {
	_, here := next.On(server)
	one := n.openCopies()[next.ID]
	return !next.Formed || here && (one == nil || !one.visible.Load())
}

// readEnds reads the logs of the copies that are not open.
func (n *Node) readEnds() error {
	var failures []error
	for id := range n.currentState().Copies {
		n.mu.Lock()
		known := n.copies[id] != nil || n.ends[id] != nil
		n.mu.Unlock()
		if known || !n.manager.HasCopy(id) {
			continue
		}
		last, err := consensus.LastOf(n.logDirectory(id))
		if err != nil {
			failures = append(failures, err)
			continue
		}
		n.mu.Lock()
		n.ends[id] = &last
		n.mu.Unlock()
	}
	return errors.Join(failures...)
}

func (n *Node) openCopy(name string, database *db.ClusterDatabase, number uint64) error {
	founder := !database.Formed && database.Members[0].Number == number
	if n.currentState().Copies[database.ID] != number {
		// Files of an older copy with another number must not be used.
		if err := n.removeFiles(database.ID); err != nil {
			return err
		}
		if err := n.changeState(func(s *state) bool {
			s.Copies = maps.Clone(s.Copies)
			if s.Copies == nil {
				s.Copies = map[string]uint64{}
			}
			s.Copies[database.ID] = number
			return true
		}); err != nil {
			return err
		}
	}
	if founder {
		if ready, err := n.seeded(name, database); !ready || err != nil {
			return err
		}
	}
	opened, err := n.manager.OpenCopy(database.ID)
	if err != nil {
		return err
	}
	one := &databaseCopy{id: database.ID, name: name, database: opened}
	one.member, err = openMember(memberConfig{
		ctx: n.ctx, transport: n.transport, name: database.ID, number: number, founder: founder,
		directory: n.logDirectory(database.ID), tick: n.config.Tick,
	}, func(propose func([]byte) (any, error), mayWrite func() error) (*db.Replica, error) {
		one.replica, err = opened.Replicate(propose, mayWrite)
		return one.replica, err
	})
	if err != nil {
		return errors.Join(err, opened.Close())
	}
	n.mu.Lock()
	n.copies[one.id] = one
	delete(n.ends, one.id)
	n.mu.Unlock()
	n.manage(one.member, func() *db.ClusterDatabase {
		_, wanted := n.catalogs.Load().database(one.id)
		return wanted
	})
	if database.Replica != nil {
		n.running.Go(func() { n.follow(one) })
	}
	n.showCopy(one, database)
	return nil
}

// PauseCopy stops and continues the changes of a secondary on this server.
func (n *Node) PauseCopy(id string, pause bool) error {
	one := n.openCopies()[id]
	if one == nil {
		return errors.New("The database is not open on this server.")
	}
	ctx, cancel := context.WithTimeout(n.ctx, confirmationTimeout)
	defer cancel()
	if err := one.member.group.Load().Pause(ctx, pause); err != nil {
		return err
	}
	one.paused.Store(pause)
	return nil
}

// showCopy lets queries use a copy that has its first state.
func (n *Node) showCopy(one *databaseCopy, database *db.ClusterDatabase) {
	number := one.member.config.number
	ready := database.Formed && one.member.group.Load().Members()[number] != consensus.Removed &&
		(number == 1 || one.replica.Applied() != 0)
	if ready && !one.visible.Load() {
		one.visible.Store(true)
		n.manager.ShowCopy(one.name, one.database)
	}
}

func (n *Node) closeCopy(one *databaseCopy) error {
	n.manager.HideCopy(one.name, one.database)
	err := one.member.close()
	last := one.member.group.Load().Last()
	n.mu.Lock()
	delete(n.copies, one.id)
	n.ends[one.id] = &last
	n.mu.Unlock()
	return errors.Join(err, one.database.Close())
}

// removeCopy removes what this server has of a database. With a name, it writes
// a dump before.
func (n *Node) removeCopy(id, dump string) error {
	if one := n.openCopies()[id]; one != nil {
		if err := n.closeCopy(one); err != nil {
			return err
		}
	}
	if err := n.endSeed(id); err != nil {
		return err
	}
	if dump != "" {
		if err := n.manager.DumpCopy(id, dump); err != nil {
			return err
		}
	}
	if err := n.removeFiles(id); err != nil {
		return err
	}
	return n.changeState(func(s *state) bool {
		s.Copies = maps.Clone(s.Copies)
		delete(s.Copies, id)
		return true
	})
}

// removeFiles removes the log first, as a log without its database is not
// possible.
func (n *Node) removeFiles(id string) error {
	n.mu.Lock()
	delete(n.ends, id)
	n.mu.Unlock()
	if err := os.RemoveAll(n.logDirectory(id)); err != nil {
		return err
	}
	return n.manager.RemoveCopy(id)
}

// hasLeft tells whether the group of a database goes on without the member of
// this server. It asks the leader, as an older status can come from before the
// member joined.
func (n *Node) hasLeft(ctx context.Context, database *db.ClusterDatabase, number uint64) bool {
	for _, peer := range n.livePeers() {
		if !peer.Copies[database.ID].leads() {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, missedPolls*n.config.Poll)
		now, err := ask[status](ctx, n, peer.Addresses.Cluster, "status", n.status())
		cancel()
		if other := now.Copies[database.ID]; err == nil && other.leads() {
			_, member := other.Members[number]
			return !member
		}
	}
	return false
}

// updateDatabases does what only the leader of the catalogs does for databases.
func (n *Node) updateDatabases() error {
	catalogs := n.catalogs.Load()
	system := n.systemMember()
	if catalogs.system == nil || !system.leads() {
		return nil
	}
	if err := n.manager.SaveInitialEntries(); err != nil {
		return err
	}
	if !catalogs.begun {
		primaries := 0
		for _, role := range system.group.Load().Members() {
			if role == consensus.Primary {
				primaries++
			}
		}
		if primaries < n.config.MinimumPrimaries {
			return nil
		}
		defer n.readCatalogs()
		return n.manager.BeginCluster()
	}
	if err := n.forgetDumps(catalogs); err != nil {
		return err
	}
	var formed, outdated []string
	states := []status{n.status()}
	for _, peer := range n.livePeers() {
		states = append(states, peer)
	}
	for _, database := range catalogs.databases {
		for _, one := range states {
			if other, here := one.Copies[database.ID]; !database.Formed && here && other.leads() {
				formed = append(formed, database.ID)
			} else if here && other.leads() && other.Outdated {
				outdated = append(outdated, database.ID)
			}
		}
	}
	if len(formed) == 0 && len(outdated) == 0 {
		return nil
	}
	defer n.readCatalogs()
	if len(outdated) != 0 {
		return n.manager.ReadReplicasAgain(outdated)
	}
	return n.manager.NoteFormed(formed)
}
