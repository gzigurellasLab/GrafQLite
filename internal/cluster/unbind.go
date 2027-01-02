package cluster

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// The functions in this file are for servers that are stopped, after a cluster
// has lost too many others to go on.

// UnbindCatalogs takes the catalogs of a server out of their cluster. When the
// servers start again, they found a new cluster with the newest catalogs that
// one of them has. The databases keep their copies. It returns how new the
// catalogs are.
func UnbindCatalogs(root string) (consensus.Position, error) {
	current, err := existingState(root)
	if err != nil {
		return consensus.Position{}, err
	}
	if current.Cluster == "" {
		if current.Origin.Cluster == "" {
			return consensus.Position{}, errors.New("the server is not in a cluster")
		}
		return current.Origin.End, finishUnbind(root, current) // it was done before
	}
	log := filepath.Join(root, "cluster", "log", systemGroup)
	end, err := consensus.LastOf(log)
	if err != nil {
		return end, err
	}
	manager, err := db.OpenClusterManager(root, current.Server)
	if err != nil {
		return end, err
	}
	refuse := func() error { return db.ErrNotLeader }
	replica, err := manager.ReplicateCatalogs(func([]byte) (any, error) { return nil, refuse() }, refuse, func() {})
	if err == nil {
		err = consensus.Replay(log, replica)
	}
	if err := errors.Join(err, manager.Close()); err != nil {
		return end, err
	}
	current.Origin = origin{Cluster: current.Cluster, End: end}
	current.Unknown = slices.Sorted(maps.Keys(current.Copies))
	current.Cluster, current.Number, current.Founder, current.Promise = "", 0, false, nil
	current.Catalogs, current.Servers, current.Unbinding = nil, nil, true
	if err := current.save(root); err != nil {
		return end, err
	}
	return end, finishUnbind(root, current)
}

func finishUnbind(root string, current *state) error {
	if !current.Unbinding {
		return nil
	}
	manager, err := db.OpenClusterManager(root, current.Server)
	if err != nil {
		return err
	}
	if err := errors.Join(manager.LeaveCatalogGroup(), manager.Close()); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(root, "cluster", "log", systemGroup)); err != nil {
		return err
	}
	current.Unbinding = false
	return current.save(root)
}

// UnbindServer lets a server forget its cluster. At the next start, it is a new
// server. It returns where the last content of its databases is.
func UnbindServer(root string) (directory string, err error) {
	current, err := existingState(root)
	if err != nil {
		return "", err
	}
	manager, err := db.OpenClusterManager(root, current.Server)
	if err != nil {
		return "", err
	}
	names := map[string]string{}
	for name, database := range manager.ClusterDatabases() {
		names[database.ID] = name
	}
	directory = filepath.Join(root, "unbound", time.Now().Format("20060102150405"))
	for id := range current.Copies {
		if err == nil && manager.HasCopy(id) {
			name := names[id]
			if name == "" {
				name = id
			}
			err = errors.Join(completeCopy(manager, root, id), os.MkdirAll(directory, 0o755))
			if err == nil {
				err = manager.ReleaseCopy(id, filepath.Join(directory, name+".gqlite"))
			}
		}
	}
	if err := errors.Join(err, manager.Close()); err != nil {
		return "", err
	}
	// The state goes first, as it says that the rest belongs to something.
	if err := (&state{Server: uuid.NewString()}).save(root); err != nil {
		return "", err
	}
	return directory, errors.Join(os.RemoveAll(filepath.Join(root, "cluster", "log")), db.RemoveClusterCatalogs(root))
}

// Bound tells whether the server of a directory belongs to a cluster.
func Bound(root string) (bool, error) {
	if _, err := os.Stat(stateFile(root)); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	current, err := readState(root)
	return err == nil && current.Cluster != "", err
}

func existingState(root string) (*state, error) {
	if _, err := os.Stat(stateFile(root)); errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%s is not the directory of a server of a cluster", root)
	}
	return readState(root)
}

// ArchiveState writes what a server knows about its cluster, without the
// databases, to a ZIP file. It returns the name of the file. A path that is a
// directory gets a file with the date.
func ArchiveState(root, path string) (name string, err error) {
	if _, err := existingState(root); err != nil {
		return "", err
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		path = filepath.Join(path, "unbound_cluster_state."+time.Now().Format("200601021504")+".zip")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return "", err
	}
	archive := zip.NewWriter(file)
	add := func(path string) error {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		source, err := os.Open(path)
		if err != nil {
			return err
		}
		defer func() { _ = source.Close() }()
		target, err := archive.Create(filepath.ToSlash(relative))
		if err != nil {
			return err
		}
		_, err = io.Copy(target, source)
		return err
	}
	err = filepath.WalkDir(filepath.Join(root, "cluster"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		return add(path)
	})
	if err == nil {
		err = add(db.ClusterCatalogs(root))
	}
	err = errors.Join(err, archive.Close(), file.Sync(), file.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return path, err
}
