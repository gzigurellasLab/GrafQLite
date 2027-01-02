package cluster

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// seeding brings the first content of a new database to its founder. The others
// get a copy from it.
type seeding struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error // after done
}

// seeded tells whether the founder of a database can open it. If the database
// starts from a seed, the first call begins to read it. After an error, the
// server tries it again only if the database is stopped and started.
func (n *Node) seeded(name string, database *db.ClusterDatabase) (bool, error) {
	if database.Seed == nil || n.manager.HasCopy(database.ID) {
		return true, nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	job := n.seeds[database.ID]
	if job == nil {
		ctx, cancel := context.WithCancel(n.ctx)
		job = &seeding{cancel: cancel, done: make(chan struct{})}
		n.seeds[database.ID] = job
		go func() {
			defer close(job.done)
			if database.Seed.Replaced {
				job.err = completeCopy(n.manager, n.config.Root, database.Replaces)
			}
			if job.err == nil {
				job.err = n.manager.FetchSeed(ctx, name, database)
			}
			if job.err != nil && ctx.Err() == nil {
				log.Printf("cluster: read the seed of database %s: %v", name, job.err)
			}
			poke(n.wake)
		}()
		return false, nil
	}
	select {
	case <-job.done:
	default:
		return false, nil
	}
	if job.err != nil {
		return false, nil // the status tells it
	}
	delete(n.seeds, database.ID)
	return true, n.manager.InstallSeed(database.ID)
}

// endSeed forgets what seeded began.
func (n *Node) endSeed(id string) error {
	n.mu.Lock()
	job := n.seeds[id]
	delete(n.seeds, id)
	n.mu.Unlock()
	if job == nil {
		return nil
	}
	job.cancel()
	<-job.done
	return n.manager.RemoveSeed(id)
}

// failedSeeds describes the databases that cannot start.
func (n *Node) failedSeeds() map[string]copyStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	failed := map[string]copyStatus{}
	for id, job := range n.seeds {
		select {
		case <-job.done:
			if job.err != nil {
				name, _ := n.catalogs.Load().database(id)
				failed[id] = copyStatus{State: db.CopyState{Failure: fmt.Sprintf("Unable to start database `DatabaseId{%s[%s]}`", id[:min(8, len(id))], name)}}
			}
		default:
		}
	}
	return failed
}

// completeCopy gives a closed copy the changes that only its log has. The
// server can have confirmed them to the leader that is lost.
func completeCopy(manager *db.Manager, root, id string) error {
	if !manager.HasCopy(id) {
		return errors.New("the copy is gone")
	}
	database, err := manager.OpenCopy(id)
	if err != nil {
		return err
	}
	refuse := func() error { return db.ErrNotLeader }
	replica, err := database.Replicate(func([]byte) (any, error) { return nil, refuse() }, refuse)
	if err == nil {
		err = consensus.Replay(filepath.Join(root, "cluster", "log", id), replica)
	}
	return errors.Join(err, database.Close())
}

// Ends asks all servers how far their copies of a database are.
func (n *Node) Ends(id string) map[string]db.CopyEnd {
	var mu sync.Mutex
	ends := map[string]db.CopyEnd{}
	note := func(from status) {
		position, here := from.Files[id]
		if !here {
			return
		}
		end := db.CopyEnd{Leads: from.Copies[id].leads()}
		if position != nil {
			end.Known, end.Term, end.Index = true, position.Term, position.Index
		}
		mu.Lock()
		defer mu.Unlock()
		ends[from.Server] = end
	}
	n.askAll(note)
	return ends
}

// askAll calls a function with the status of this server and, at the same
// time, with that of each other one that answers.
func (n *Node) askAll(note func(from status)) {
	own := n.status()
	note(own)
	ctx, cancel := context.WithTimeout(n.ctx, max(missedPolls*n.config.Poll, time.Second))
	defer cancel()
	var asked sync.WaitGroup
	for _, peer := range n.livePeers() {
		asked.Go(func() {
			if now, err := ask[status](ctx, n, peer.Addresses.Cluster, "status", own); err == nil {
				note(now)
			}
		})
	}
	asked.Wait()
}
