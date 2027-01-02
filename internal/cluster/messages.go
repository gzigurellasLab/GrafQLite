package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// Servers talk over HTTP, except for the messages of the consensus.

const maxMessage = 64 << 20

// status is what servers tell each other all the time.
type status struct {
	Server    string                `json:"server"`
	Version   string                `json:"version,omitempty"`
	Addresses addresses             `json:"addresses"`
	Cluster   string                `json:"cluster,omitempty"`
	Primary   bool                  `json:"primary"` // may found a cluster and decide about its catalogs
	Origin    origin                `json:"origin,omitzero"`
	Promise   *promise              `json:"promise,omitempty"`
	Copies    map[string]copyStatus `json:"copies,omitempty"` // the open ones by the name of the group
	// Files has the ends of the logs of all copies on disk, by their IDs. One
	// that the server has not read yet is nil.
	Files map[string]*consensus.Position `json:"files,omitempty"`
}

type copyStatus struct {
	Number  uint64                    `json:"number"`
	Leader  uint64                    `json:"leader,omitempty"`
	Members map[uint64]consensus.Role `json:"members"`
	Term    uint64                    `json:"term,omitempty"`
	Last    uint64                    `json:"last,omitempty"`    // the last entry that it has
	Applied uint64                    `json:"applied,omitempty"` // and that it has applied
	State   db.CopyState              `json:"state"`
	// ReadOnly says that the settings of the server refuse writes.
	ReadOnly bool `json:"readOnly,omitempty"`
	// Outdated says that changes of another cluster cannot bring the copy
	// forward anymore.
	Outdated bool `json:"outdated,omitempty"`
}

// leads tells whether the server takes the writes. One without a copy has the
// number 0, as the leader that nobody knows.
func (c copyStatus) leads() bool { return c.Number != 0 && c.Leader == c.Number }

type joinRequest struct {
	Server  db.ManagedServer `json:"server"`
	Primary bool             `json:"primary"`
	Origin  string           `json:"origin,omitempty"` // the cluster of the catalogs that the server has
}

type joinAnswer struct {
	// Leader is the address to ask instead, if the others are empty.
	Leader   string               `json:"leader,omitempty"`
	Cluster  string               `json:"cluster,omitempty"`
	Number   uint64               `json:"number,omitempty"`
	Catalogs *db.ClusterDatabase  `json:"catalogs,omitempty"`
	Servers  map[string]addresses `json:"servers,omitempty"`
}

func (n *Node) handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /status", answer(n.exchangeStatus))
	mux.Handle("POST /promise", answer(n.givePromise))
	mux.Handle("POST /join", answer(n.letJoin))
	mux.Handle("POST /confirm", answer(n.confirmHere))
	mux.Handle("POST /seeds", answer(n.listSeeds))
	mux.HandleFunc("POST /seed", n.sendSeed)
	mux.HandleFunc("POST /changes", n.sendChanges)
	return mux
}

type seedRequest struct {
	File   string `json:"file,omitempty"`
	Folder string `json:"folder,omitempty"`
}

func (n *Node) listSeeds(wanted seedRequest) ([]cypher.SeedFile, error) {
	return n.manager.SeedsHere(wanted.Folder)
}

// Seeds returns the archives in a folder of the seeds directory of another
// server.
func (n *Node) Seeds(ctx context.Context, server, folder string) ([]cypher.SeedFile, error) {
	peer, live := n.livePeers()[server]
	if !live {
		return nil, errors.New("the server is unavailable")
	}
	return ask[[]cypher.SeedFile](ctx, n, peer.Addresses.Cluster, "seeds", seedRequest{Folder: folder})
}

func (n *Node) sendSeed(w http.ResponseWriter, r *http.Request) {
	var wanted seedRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxMessage)).Decode(&wanted); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	archive, err := n.manager.OpenSeedFile(wanted.File)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer func() { _ = archive.Close() }()
	if info, err := archive.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	_, _ = io.Copy(w, archive) // the other side notices a part
}

// ReadSeed reads an archive in the seeds directory of another server.
func (n *Node) ReadSeed(ctx context.Context, server, file string) (io.ReadCloser, error) {
	peer, live := n.livePeers()[server]
	if !live {
		return nil, errors.New("the server is unavailable")
	}
	return send(ctx, n, peer.Addresses.Cluster, "seed", seedRequest{File: file})
}

// answer makes a function one of the messages that a server understands.
func answer[Q, A any](do func(Q) (A, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var question Q
		if err := json.NewDecoder(io.LimitReader(r.Body, maxMessage)).Decode(&question); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		result, err := do(question)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result) // the other side notices
	})
}

// ask sends a message to another server.
func ask[A any](ctx context.Context, n *Node, address, message string, question any) (A, error) {
	var result A
	response, err := send(ctx, n, address, message, question)
	if err != nil {
		return result, err
	}
	defer func() { _ = response.Close() }()
	body, err := io.ReadAll(io.LimitReader(response, maxMessage))
	if err != nil {
		return result, err
	}
	return result, json.Unmarshal(body, &result)
}

// send returns the answer to a message. The caller closes it.
func send(ctx context.Context, n *Node, address, message string, question any) (io.ReadCloser, error) {
	data, err := json.Marshal(question)
	if err != nil {
		return nil, err
	}
	scheme := "http"
	if n.config.TLS != nil {
		scheme = "https"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, scheme+"://"+address+"/"+message, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	response, err := n.client.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		defer func() { _ = response.Body.Close() }()
		reason, _ := io.ReadAll(io.LimitReader(response.Body, maxMessage))
		return nil, fmt.Errorf("server %s: %s", address, bytes.TrimSpace(reason))
	}
	return response.Body, nil
}
