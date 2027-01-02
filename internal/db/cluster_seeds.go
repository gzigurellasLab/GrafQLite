package db

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage"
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
	// names a folder. "" stands for the name of the new one.
	Database string `json:"database,omitempty"`
	// Upstream takes the database of another cluster that a replica follows.
	Upstream bool               `json:"upstream,omitempty"`
	Options  cypher.SeedOptions `json:"options,omitzero"`
	Until    storage.Until      `json:"until,omitzero"`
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
	if _, file := splitSeed(parsed); database != "" && file != "" {
		return seed, errors.New("the option 'seedSourceDatabase' needs a folder, such as server://name/")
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

// splitSeed returns the folder of an archive, and its name there. Without one,
// the address is that of a folder, whose newest archive is wanted.
func splitSeed(address *url.URL) (folder, file string) {
	location := address.Path
	if strings.EqualFold(address.Scheme, "server") {
		location = strings.TrimPrefix(location, "/")
	}
	return path.Split(location)
}

// seedFolder is a place with archives.
type seedFolder struct {
	list func() ([]cypher.SeedFile, error)
	open func(address string) (io.ReadCloser, error)
}

// FetchArchive returns a file with the archive that a seed names. The archives
// that it continues are beside it. The caller calls remove once it does not need
// them anymore.
func (m *Manager) FetchArchive(ctx context.Context, name string, seed Seed) (archive string, remove func(), err error) {
	parsed, err := url.Parse(seed.URI)
	local := ""
	if err != nil || parsed.Scheme == "" {
		local = seed.URI
	} else if strings.EqualFold(parsed.Scheme, "file") {
		local = parsed.Path
	}
	if local != "" && seed.Until == (storage.Until{}) {
		return local, func() {}, nil
	}
	workplace, err := os.MkdirTemp(m.root, ".seed-*.archives")
	if err != nil {
		return "", nil, err
	}
	remove = func() { _ = os.RemoveAll(workplace) }
	if archive = local; local == "" {
		var from seedFolder
		folder, _ := splitSeed(parsed)
		if from, err = m.seedFolder(ctx, parsed, folder, seed.Options); err == nil {
			archive, err = fetchChain(ctx, workplace, parsed, from, cmp.Or(seed.Database, name), seed)
		}
		if err != nil {
			err = fmt.Errorf("read %s: %w", parsed.Redacted(), err)
		}
	}
	if err == nil && seed.Until != (storage.Until{}) {
		restored := filepath.Join(workplace, "restored.gqlite")
		err = storage.RestoreNativeArchiveUntil(archive, restored, seed.Until)
		archive = restored
	}
	if err != nil {
		remove()
		return "", nil, err
	}
	return archive, remove, nil
}

// FetchCloudArchive returns a file with an archive in cloud storage, or with the
// newest one of a database in a folder there. The archives that it continues are
// beside it. The caller calls remove once it does not need them anymore.
func FetchCloudArchive(ctx context.Context, directory, uri, database string) (archive string, remove func(), err error) {
	address, err := url.Parse(uri)
	if err != nil {
		return "", nil, err
	}
	workplace, err := os.MkdirTemp(directory, ".archives-*")
	if err != nil {
		return "", nil, err
	}
	remove = func() { _ = os.RemoveAll(workplace) }
	folder, _ := splitSeed(address)
	archive, err = fetchChain(ctx, workplace, address, otherFolder(ctx, address, folder, cypher.SeedOptions{}), database, Seed{URI: uri})
	if err != nil {
		remove()
		return "", nil, fmt.Errorf("read %s: %w", address.Redacted(), err)
	}
	return archive, remove, nil
}

func fetchChain(ctx context.Context, workplace string, address *url.URL, from seedFolder, database string, seed Seed) (string, error) {
	folder, name := splitSeed(address)
	var err error
	fetch := func(file cypher.SeedFile) (string, error) {
		target := filepath.Join(workplace, filepath.Base(cmp.Or(file.Name, "archive")))
		return target, download(ctx, target, func() (io.ReadCloser, error) { return from.open(file.Address) })
	}
	wanted := cypher.SeedFile{Name: name, Address: seed.URI}
	if strings.EqualFold(address.Scheme, "server") {
		wanted.Address = folder + name
	}
	var beside []cypher.SeedFile
	if name == "" && from.list != nil {
		if beside, err = from.list(); err != nil {
			return "", err
		}
		if wanted, err = cypher.NewestOf(beside, folder, database); err != nil {
			return "", err
		}
	}
	archive, err := fetch(wanted)
	if err != nil {
		return "", err
	}
	information, err := storage.ReadBackupInformation(archive)
	if err != nil || information.Full && seed.Until.Allows(information) || from.list == nil {
		return archive, nil // who restores it finds out what is wrong
	}
	if beside == nil {
		if beside, err = from.list(); err != nil {
			return "", err
		}
	}
	// The names have the time: those before the wanted one come first, beginning
	// with the last of them.
	slices.SortFunc(beside, func(a, b cypher.SeedFile) int {
		if before := a.Name < wanted.Name; before != (b.Name < wanted.Name) {
			return map[bool]int{true: -1, false: 1}[before]
		}
		return strings.Compare(b.Name, a.Name)
	})
	last := storage.BackupFile{Path: archive, BackupInformation: information}
	var files []storage.BackupFile
	for _, file := range beside {
		if file.Name == wanted.Name || !file.IsOf(information.Database) {
			continue
		}
		other, err := fetch(file)
		if err != nil {
			return "", fmt.Errorf("%s: %w", file.Name, err)
		}
		information, err := storage.ReadBackupInformation(other)
		if err != nil {
			continue
		}
		files = append(files, storage.BackupFile{Path: other, BackupInformation: information})
		if _, err := storage.BackupChain(last, files, seed.Until); err == nil {
			return archive, nil
		}
	}
	_, err = storage.BackupChain(last, files, seed.Until)
	return archive, err
}

func download(ctx context.Context, target string, open func() (io.ReadCloser, error)) error {
	source, err := open()
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = source.Close() })
	defer stop()
	defer func() { _ = source.Close() }()
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, source)
	return errors.Join(err, file.Close())
}

// otherFolder is a folder that is not on a server of the cluster.
func otherFolder(ctx context.Context, address *url.URL, folder string, options cypher.SeedOptions) seedFolder {
	from := seedFolder{open: func(address string) (io.ReadCloser, error) { return cypher.OpenSeed(ctx, address, options) }}
	if cloudstorage.IsURI(address.String()) {
		from.list = func() ([]cypher.SeedFile, error) {
			whole := *address
			whole.Path, whole.RawPath = folder, ""
			return cypher.CloudArchives(ctx, whole.String(), options)
		}
	}
	return from
}

func (m *Manager) seedFolder(ctx context.Context, address *url.URL, folder string, options cypher.SeedOptions) (seedFolder, error) {
	if !strings.EqualFold(address.Scheme, "server") {
		return otherFolder(ctx, address, folder, options), nil
	}
	m.mu.RLock()
	index := findManagedServer(m.topology, address.Host)
	var server ManagedServer
	if index >= 0 {
		server = m.topology.Servers[index]
	}
	m.mu.RUnlock()
	switch {
	case index < 0:
		return seedFolder{}, fmt.Errorf("server '%s' does not exist", address.Host)
	case m.cluster != nil && server.ID != m.cluster.server:
		return seedFolder{
			func() ([]cypher.SeedFile, error) { return m.cluster.view.Seeds(ctx, server.ID, folder) },
			func(file string) (io.ReadCloser, error) { return m.cluster.view.ReadSeed(ctx, server.ID, file) },
		}, nil
	case m.cluster == nil && !server.Local:
		return seedFolder{}, fmt.Errorf("server '%s' is not this server", address.Host)
	}
	return seedFolder{
		func() ([]cypher.SeedFile, error) { return m.SeedsHere(folder) },
		func(file string) (io.ReadCloser, error) { return m.OpenSeedFile(file) },
	}, nil
}

// SeedsHere returns the archives in a folder of the seeds directory of this
// server, and OpenSeedFile opens one.
func (m *Manager) SeedsHere(folder string) ([]cypher.SeedFile, error) {
	return cypher.SeedArchives(m.root, folder)
}

func (m *Manager) OpenSeedFile(file string) (*os.File, error) {
	return cypher.OpenSeedFile(m.root, file)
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
		return errors.Join(m.restoreForReplica(ctx, archive, filepath.Base(archive), path, *database.Replica), ctx.Err())
	}
	return errors.Join(RestoreArchive(archive, path), ctx.Err())
}

// InstallSeed ends what FetchSeed began.
func (m *Manager) InstallSeed(id string) error {
	return storage.MoveFile(m.seedPath(id), m.copyPath(id))
}

// RemoveSeed forgets what FetchSeed has read.
func (m *Manager) RemoveSeed(id string) error { return storage.RemoveFile(m.seedPath(id)) }
