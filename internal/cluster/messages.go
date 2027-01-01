package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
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
	Promise   *promise              `json:"promise,omitempty"`
	Copies    map[string]copyStatus `json:"copies,omitempty"` // the open ones by the name of the group
	Files     []string              `json:"files,omitempty"`  // the IDs of all copies on disk
}

type copyStatus struct {
	Number  uint64                    `json:"number"`
	Leader  uint64                    `json:"leader,omitempty"`
	Members map[uint64]consensus.Role `json:"members"`
	State   db.CopyState              `json:"state"`
}

// leads tells whether the server takes the writes. One without a copy has the
// number 0, as the leader that nobody knows.
func (c copyStatus) leads() bool { return c.Number != 0 && c.Leader == c.Number }

type joinRequest struct {
	Server  db.ManagedServer `json:"server"`
	Primary bool             `json:"primary"`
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
	return mux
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
	data, err := json.Marshal(question)
	if err != nil {
		return result, err
	}
	scheme := "http"
	if n.config.TLS != nil {
		scheme = "https"
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, scheme+"://"+address+"/"+message, bytes.NewReader(data))
	if err != nil {
		return result, err
	}
	response, err := n.client.Do(request)
	if err != nil {
		return result, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxMessage))
	if err != nil {
		return result, err
	}
	if response.StatusCode != http.StatusOK {
		return result, fmt.Errorf("server %s: %s", address, bytes.TrimSpace(body))
	}
	return result, json.Unmarshal(body, &result)
}
