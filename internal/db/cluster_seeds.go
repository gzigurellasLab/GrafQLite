package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// Seed says from where a new database of a cluster gets its content.
type Seed struct {
	URI string `json:"uri,omitempty"` // of an archive, which the founder reads
	// Server is the one that has a file with the name of the database, and
	// founds the group with it. In a command, it can be the name of the server.
	Server string `json:"server,omitempty"`
	// Replaced takes the copy that the founder has of the replaced database.
	Replaced bool `json:"replaced,omitempty"`
	// Database is the name of the one whose newest archive is wanted, if the URI
	// names a server without a file. "" stands for the name of the new one.
	Database string `json:"database,omitempty"`
	// Upstream takes the database of another cluster that a replica follows.
	Upstream bool               `json:"upstream,omitempty"`
	Options  cypher.SeedOptions `json:"options,omitzero"`
}

// ReadSeed reads the options of a command that name an archive.
func ReadSeed(uri, database, config, credentials string) (Seed, error) {
	seed := Seed{URI: uri, Database: database}
	parsed, err := url.Parse(uri)
	if err == nil && parsed.Scheme == "" {
		err = cypher.CheckSeedURI("file:///") // a path
	} else if err = cypher.CheckSeedURI(uri); err == nil && strings.EqualFold(parsed.Scheme, "file") {
		if seed.URI = parsed.Path; parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") || parsed.Path == "" {
			err = errors.New("it must name a local file")
		}
	}
	if err != nil {
		return seed, fmt.Errorf("the option 'seedURI' is not possible: %w", err)
	}
	if database != "" && (!strings.EqualFold(parsed.Scheme, "server") || strings.Trim(parsed.Path, "/") != "") {
		return seed, errors.New("the option 'seedSourceDatabase' needs a folder of a server, such as server://name/")
	}
	for _, entry := range strings.Split(config, ",") {
		if key, value, _ := strings.Cut(strings.TrimSpace(entry), "="); strings.EqualFold(key, "region") {
			seed.Options.Region = value
		}
	}
	if credentials != "" && strings.EqualFold(parsed.Scheme, "s3") {
		key, secret, found := strings.Cut(credentials, ";")
		if !found || key == "" || secret == "" {
			return seed, errors.New("the option 'seedCredentials' must be a key and a secret with ; between them")
		}
		seed.Options.Key, seed.Options.Secret = key, secret
	}
	return seed, nil
}

// FetchArchive returns a file with the archive that a seed names. The caller
// calls remove once it does not need it anymore.
func (m *Manager) FetchArchive(ctx context.Context, name string, seed Seed) (path string, remove func(), err error) {
	parsed, err := url.Parse(seed.URI)
	if err != nil || parsed.Scheme == "" {
		return seed.URI, func() {}, nil
	}
	if strings.EqualFold(parsed.Scheme, "file") {
		return parsed.Path, func() {}, nil
	}
	var source io.ReadCloser
	if strings.EqualFold(parsed.Scheme, "server") {
		source, err = m.openSeedOf(ctx, parsed.Host, strings.TrimPrefix(parsed.Path, "/"), cmp.Or(seed.Database, name))
	} else {
		source, err = cypher.OpenSeed(ctx, seed.URI, seed.Options)
	}
	if err != nil {
		return "", nil, fmt.Errorf("read %s: %w", parsed.Redacted(), err)
	}
	stop := context.AfterFunc(ctx, func() { _ = source.Close() })
	defer stop()
	defer func() { _ = source.Close() }()
	archive, err := os.CreateTemp(m.root, ".seed-*.archive")
	if err != nil {
		return "", nil, err
	}
	remove = func() { _ = os.Remove(archive.Name()) }
	_, err = io.Copy(archive, source)
	if err = errors.Join(err, archive.Close()); err != nil {
		remove()
		return "", nil, fmt.Errorf("read %s: %w", parsed.Redacted(), err)
	}
	return archive.Name(), remove, nil
}

// OpenSeedFile opens an archive in the seeds directory of this server, or the
// newest one of a database if the file has no name.
func (m *Manager) OpenSeedFile(file, database string) (*os.File, error) {
	return cypher.OpenSeedFile(m.root, file, database)
}

func (m *Manager) openSeedOf(ctx context.Context, selector, file, database string) (io.ReadCloser, error) {
	m.mu.RLock()
	index := findManagedServer(m.topology, selector)
	var server ManagedServer
	if index >= 0 {
		server = m.topology.Servers[index]
	}
	m.mu.RUnlock()
	switch {
	case index < 0:
		return nil, fmt.Errorf("server '%s' does not exist", selector)
	case m.cluster != nil && server.ID != m.cluster.server:
		return m.cluster.view.ReadSeed(ctx, server.ID, file, database)
	case m.cluster == nil && !server.Local:
		return nil, fmt.Errorf("server '%s' is not this server", selector)
	}
	archive, err := m.OpenSeedFile(file, database)
	if err != nil {
		return nil, err
	}
	return archive, nil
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
	if database.Seed.Upstream && database.Replica.PullURI != "" {
		return errors.Join(m.fetchNewestArchive(ctx, path, *database.Replica), ctx.Err())
	}
	if database.Seed.Upstream {
		return m.cluster.view.FetchUpstream(ctx, *database.Replica, path)
	}
	if database.Seed.URI == "" {
		own := filepath.Join(m.root, ".databases", name+".gqlite")
		if database.Seed.Replaced {
			own = m.copyPath(database.Replaces)
		}
		return errors.Join(RestoreSingleFile(own, path), ctx.Err())
	}
	archive, remove, err := m.FetchArchive(ctx, name, *database.Seed)
	if err != nil {
		return err
	}
	defer remove()
	if database.Replica != nil {
		return errors.Join(m.restoreForReplica(ctx, archive, archiveName(database.Seed.URI), path, *database.Replica), ctx.Err())
	}
	return errors.Join(RestoreArchive(archive, path), ctx.Err())
}

// InstallSeed ends what FetchSeed began.
func (m *Manager) InstallSeed(id string) error {
	return storage.MoveFile(m.seedPath(id), m.copyPath(id))
}

// RemoveSeed forgets what FetchSeed has read.
func (m *Manager) RemoveSeed(id string) error { return storage.RemoveFile(m.seedPath(id)) }
