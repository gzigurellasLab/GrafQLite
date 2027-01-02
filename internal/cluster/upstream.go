package cluster

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// A database can follow one of another cluster, its upstream. This server then
// reads the changes from any server there, over the cluster port.

// changesSize is how much data an answer has, if there is no larger command.
const changesSize = 8 << 20

type changesRequest struct {
	Database string `json:"database"`
	// After is the last version that the other side has of the database with
	// this ID.
	ID    string `json:"id,omitempty"`
	After uint64 `json:"after,omitempty"`
	State bool   `json:"state,omitempty"` // all is wanted
	// Forwarded means that the request comes from this cluster.
	Forwarded bool `json:"forwarded,omitempty"`
}

// changesAnswer is the whole answer, or what comes before the state.
type changesAnswer struct {
	ID       string              `json:"id"`
	Version  uint64              `json:"version"` // of the database, which the commands lead to
	Commands []consensus.Command `json:"commands,omitempty"`
	More     bool                `json:"more,omitempty"`
	// Forgotten means that only the state can help.
	Forgotten bool `json:"forgotten,omitempty"`
}

// sendChanges answers a server of another cluster, or asks another server of
// this one that has a copy.
func (n *Node) sendChanges(w http.ResponseWriter, r *http.Request) {
	var wanted changesRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxMessage)).Decode(&wanted); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	database := n.catalogs.Load().databases[n.manager.CanonicalName(n.manager.FoldName(wanted.Database))]
	if database == nil {
		http.Error(w, fmt.Sprintf("there is no database '%s'", wanted.Database), http.StatusNotFound)
		return
	}
	if one := n.openCopies()[database.ID]; one != nil && one.visible.Load() {
		if err := n.sendOwnChanges(r.Context(), w, one, wanted); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
		return
	}
	if !wanted.Forwarded {
		wanted.Forwarded = true
		for _, peer := range n.livePeers() {
			if !peer.Copies[database.ID].State.Online {
				continue
			}
			if answer, err := send(r.Context(), n, peer.Addresses.Cluster, "changes", wanted); err == nil {
				_, _ = io.Copy(w, answer) // the other side notices a part
				_ = answer.Close()
				return
			}
		}
	}
	http.Error(w, fmt.Sprintf("no server has a copy of '%s' that can be read", wanted.Database), http.StatusServiceUnavailable)
}

func (n *Node) sendOwnChanges(ctx context.Context, w http.ResponseWriter, one *databaseCopy, wanted changesRequest) (err error) {
	result := changesAnswer{ID: one.id}
	if wanted.State {
		version, capture := one.replica.VersionedState()
		state, err := capture()
		if err != nil {
			return err
		}
		if result.Version = version; json.NewEncoder(w).Encode(result) == nil { // it ends with a new line
			_, _ = w.Write(state)
		}
		return nil
	}
	if wanted.ID == "" || wanted.ID == one.id {
		result.Version = one.replica.Version() // before the commands, which then have all that lead to it
		if result.Version != wanted.After {
			var kept bool
			result.Commands, result.More, kept, err = one.member.group.Load().After(ctx, wanted.After, changesSize)
			if result.Forgotten = !kept; err != nil {
				return err
			}
		}
	}
	_ = json.NewEncoder(w).Encode(result)
	return nil
}

// askUpstream asks the servers of another cluster until one answers.
func (n *Node) askUpstream(ctx context.Context, from db.ReplicaSource, question changesRequest) (changesAnswer, io.Reader, io.Closer, error) {
	question.Database = from.Remote
	failure := errors.New("no address is given")
	for i, position := range rand.Perm(len(from.Addresses)) {
		if i == 0 {
			failure = nil
		}
		body, err := send(ctx, n, from.Addresses[position], "changes", question)
		if err != nil {
			failure = errors.Join(failure, err)
			continue
		}
		reader := bufio.NewReader(body)
		var result changesAnswer
		line, err := reader.ReadBytes('\n')
		if err == nil {
			err = json.Unmarshal(line, &result)
		}
		if err == nil {
			return result, reader, body, nil
		}
		failure = errors.Join(failure, err, body.Close())
	}
	return changesAnswer{}, nil, nil, fmt.Errorf("read the database '%s' of another cluster: %w", from.Remote, failure)
}

// FetchUpstream writes a file with the whole database of another cluster.
func (n *Node) FetchUpstream(ctx context.Context, from db.ReplicaSource, path string) error {
	answer, state, body, err := n.askUpstream(ctx, from, changesRequest{State: true})
	if err != nil {
		return err
	}
	n.statesRead.Add(1)
	return errors.Join(db.WriteState(state, path, answer.ID, answer.Version), body.Close())
}

// pull brings the changes of another cluster to a database, and tells whether
// there are more. If outdated is true, only the whole state can help.
func (n *Node) pull(ctx context.Context, from db.ReplicaSource, replica *db.Replica, propose func([]byte) (any, error)) (more, outdated bool, err error) {
	id, version := replica.Upstream()
	answer, _, body, err := n.askUpstream(ctx, from, changesRequest{ID: id, After: version})
	if err != nil {
		return false, false, err
	}
	_ = body.Close()
	if answer.ID != id {
		return false, false, fmt.Errorf("the database '%s' of the other cluster is another one than before. Create its replica again", from.Remote)
	}
	if answer.Forgotten {
		return false, true, nil
	}
	commands := make([]storage.UpstreamCommand, len(answer.Commands))
	last := version
	for i, command := range answer.Commands {
		commands[i] = storage.UpstreamCommand{Index: command.Index, Data: command.Data}
		last = command.Index
	}
	own := replica.Version()
	command, err := replica.Follow(commands)
	if err != nil {
		return false, false, err
	}
	if command != nil {
		result, err := propose(command)
		if err != nil {
			return false, false, err
		}
		if _, refused := result.(error); refused {
			return false, replica.Version() == own, nil // unless another leader was faster
		}
	}
	// The commands up to the version must have led to it.
	if _, version = replica.Upstream(); version < answer.Version && last >= answer.Version {
		return false, true, nil
	}
	return answer.More, false, nil
}

// CheckUpstream returns an error if no server of another cluster can send a
// database, and otherwise the ID of its copies.
func (n *Node) CheckUpstream(ctx context.Context, from db.ReplicaSource) (id string, err error) {
	ctx, cancel := context.WithTimeout(ctx, upstreamTimeout)
	defer cancel()
	answer, _, body, err := n.askUpstream(ctx, from, changesRequest{ID: "none"})
	if err != nil {
		return "", err
	}
	return answer.ID, body.Close()
}

// A server waits this long for the changes of another cluster. The whole
// database can take longer.
const upstreamTimeout = time.Minute

// follow brings the changes of another cluster to a replica, as long as this
// server leads its group and the catalogs say that it is one.
func (n *Node) follow(one *databaseCopy) {
	ended := one.member.group.Load().Done()
	wait, seen := time.Duration(0), ""
	for {
		select {
		case <-ended:
			return
		case <-time.After(wait):
		}
		wait = cypher.ChangesInterval()
		_, database := n.catalogs.Load().database(one.id)
		if database == nil || database.Replica == nil || !one.visible.Load() || !one.member.leads() || one.outdated.Load() {
			continue
		}
		var more, outdated bool
		var err error
		if database.Replica.PullURI != "" {
			wait = cypher.ArchivesInterval()
			var newest string
			if newest, outdated, err = n.manager.FindNewerArchive(n.ctx, one.replica, *database.Replica, seen); err == nil {
				seen = newest
			}
		} else {
			ctx, cancel := context.WithTimeout(n.ctx, upstreamTimeout)
			more, outdated, err = n.pull(ctx, *database.Replica, one.replica, one.member.propose)
			cancel()
		}
		n.report(err)
		if one.outdated.Store(outdated); outdated {
			poke(n.wake)
		}
		if more && err == nil {
			wait = 0
		}
	}
}
