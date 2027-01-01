package cluster

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// state is what a server knows about itself, in <root>/cluster/state.json.
type state struct {
	Server string `json:"server"`
	// Cluster is empty until the server is in a cluster.
	Cluster string `json:"cluster,omitempty"`
	// Number is the one of this server among those with the catalogs.
	Number uint64 `json:"number,omitempty"`
	// Founder is true from the decision to found the cluster until the
	// catalogs have this server.
	Founder bool `json:"founder,omitempty"`
	// Promise says which server may found a cluster with this one.
	Promise *promise `json:"promise,omitempty"`
	// Catalogs and Servers are what a server needs until it has the catalogs.
	Catalogs *db.ClusterDatabase  `json:"catalogs,omitempty"`
	Servers  map[string]addresses `json:"servers,omitempty"`
	// Copies has the numbers of the copies whose files are here.
	Copies map[string]uint64 `json:"copies,omitempty"`
}

type addresses struct {
	Bolt    string `json:"bolt,omitempty"`
	Cluster string `json:"cluster"`
	Raft    string `json:"raft"`
	Routing string `json:"routing,omitempty"` // for transactions that a server passes
}

// A promise is for one attempt of a server to found a cluster.
type promise struct {
	Server  string `json:"server"`
	Attempt string `json:"attempt"`
}

func stateFile(root string) string { return filepath.Join(root, "cluster", "state.json") }

// readState returns the state of a server, which gets an ID at the first time.
func readState(root string) (*state, error) {
	data, err := os.ReadFile(stateFile(root))
	if errors.Is(err, os.ErrNotExist) {
		s := &state{Server: uuid.NewString()}
		return s, s.save(root)
	}
	if err != nil {
		return nil, err
	}
	s := &state{}
	if err := json.Unmarshal(data, s); err != nil {
		return nil, fmt.Errorf("read %s: %w", stateFile(root), err)
	}
	if s.Server == "" {
		return nil, fmt.Errorf("%s has no server ID", stateFile(root))
	}
	return s, nil
}

func (s *state) save(root string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(stateFile(root)), 0o755); err != nil {
		return err
	}
	return storage.ReplaceFile(stateFile(root), data)
}
