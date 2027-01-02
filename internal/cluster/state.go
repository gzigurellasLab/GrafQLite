package cluster

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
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
	// Origin says what the catalogs here are while the server has no cluster.
	// A new cluster begins with them.
	Origin origin `json:"origin,omitzero"`
	// Importing has the names of the databases that the server had without a
	// cluster, by the IDs of their copies, until all files are at their place.
	Importing map[string]string `json:"importing,omitempty"`
	// Unbinding is true until the catalogs have left their group.
	Unbinding bool `json:"unbinding,omitempty"`
	// Unknown has the copies from before, until the catalogs of the new cluster
	// know them. If these are older, they can lack a database.
	Unknown []string `json:"unknown,omitempty"`
}

// origin says from which cluster catalogs are, and how new they are. Without
// catalogs, it is empty.
type origin struct {
	Cluster string             `json:"cluster,omitempty"`
	End     consensus.Position `json:"end,omitzero"`
}

// before orders servers by who founds a cluster: the one with the newest
// catalogs, and of several the one with the smallest ID.
func (o origin) before(server string, other origin, otherServer string) bool {
	return cmp.Or(cmp.Compare(other.End.Term, o.End.Term), cmp.Compare(other.End.Index, o.End.Index), cmp.Compare(server, otherServer)) < 0
}

// fits tells whether two servers can be in the same cluster.
func (o origin) fits(other origin) bool {
	return o.Cluster == "" || other.Cluster == "" || o.Cluster == other.Cluster
}

type addresses struct {
	Bolt    string `json:"bolt,omitempty"`
	Cluster string `json:"cluster"`
	Raft    string `json:"raft"`
	Routing string `json:"routing,omitempty"` // for transactions that a server passes
	HTTP    string `json:"http,omitempty"`    // for questions about the cluster
	HTTPS   string `json:"https,omitempty"`
}

// A promise is for one attempt of a server to found a cluster.
type promise struct {
	Server  string `json:"server"`
	Attempt string `json:"attempt"`
	Origin  origin `json:"origin,omitzero"`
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
