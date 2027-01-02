package db

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// Seed says from where a new database of a cluster gets its content.
type Seed struct {
	URI string `json:"uri,omitempty"` // of an archive, which the founder reads
	// Server is the one that has a file with the name of the database, and
	// founds the group with it. In a command, it can be the name of the server.
	Server string `json:"server,omitempty"`
}

// allocateFrom is allocate for a database that a given server has to found.
func (t *topologyCatalog) allocateFrom(selector, name string, primaries, secondaries int, live func(server string) bool) ([]copyRole, string, error) {
	index := findManagedServer(*t, selector)
	if index < 0 {
		return nil, "", topologyError(gqlstatus.New("51N57", fmt.Sprintf("Server '%s' does not exist.", selector)))
	}
	server := t.Servers[index]
	if server.State == "Enabled" && live(server.ID) && mayHost(server, name, true) {
		roles, err := t.allocate(name, []ClusterMember{{Server: server.ID, Primary: true}}, primaries, secondaries, live)
		return roles, server.ID, err
	}
	return nil, "", topologyError(gqlstatus.New("51N57", fmt.Sprintf("Server '%s' cannot have a primary of database '%s'.", selector, name)))
}

// HasCopy tells whether the file of a copy exists.
func (m *Manager) HasCopy(id string) bool {
	_, err := os.Stat(m.copyPath(id))
	return err == nil
}

func (m *Manager) seedPath(id string) string {
	return filepath.Join(m.root, ".databases", id+".seed.gqlite")
}

// FetchSeed reads the first content of a database. InstallSeed makes it the
// copy of this server.
func (m *Manager) FetchSeed(ctx context.Context, name string, database *ClusterDatabase) error {
	path := m.seedPath(database.ID)
	if err := storage.RemoveFile(path); err != nil { // from before a crash
		return err
	}
	var err error
	if database.Seed.URI != "" {
		err = RestoreArchive(database.Seed.URI, path)
	} else {
		err = RestoreSingleFile(filepath.Join(m.root, ".databases", name+".gqlite"), path)
	}
	return errors.Join(err, ctx.Err())
}

// InstallSeed ends what FetchSeed began.
func (m *Manager) InstallSeed(id string) error {
	return storage.MoveFile(m.seedPath(id), m.copyPath(id))
}

// RemoveSeed forgets what FetchSeed has read.
func (m *Manager) RemoveSeed(id string) error { return storage.RemoveFile(m.seedPath(id)) }
