package db

import (
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// openDatabaseLocked opens a database of the catalog with its options. If that
// fails, the database is unavailable until START DATABASE or the next start of
// the server, and the others can be used. Only files that another process uses
// are an error, as it most likely serves the same catalog.
func (m *Manager) openDatabaseLocked(name, path string) error {
	database, err := Open(path)
	if err == nil {
		database.databaseName = name
		if err = applyStoredDatabaseOptions(database, m.databaseOptions[name]); err == nil {
			m.dbs[name] = database
			return nil
		}
		_ = database.Close()
	}
	if errors.Is(err, storage.ErrAlreadyOpen) {
		return err
	}
	m.failed[name] = err
	m.offline[name] = true
	return nil
}

// FailedDatabases returns why databases that should be online are not.
func (m *Manager) FailedDatabases() map[string]error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return maps.Clone(m.failed)
}

// persistOfflineLocked stores which databases are stopped. One that failed to
// open is not, so that the next start of the server tries it again, nor is one
// that only its quarantine keeps closed.
func (m *Manager) persistOfflineLocked() error {
	stopped := maps.Clone(m.offline)
	for name := range m.failed {
		delete(stopped, name)
	}
	for name, entry := range m.quarantined {
		if !entry.stopped {
			delete(stopped, name)
		}
	}
	return persistOffline(filepath.Join(m.root, "offline.json"), stopped)
}

// fail describes a database that could not be opened.
func (status *DatabaseStatus) fail(err error) {
	status.stop()
	status.RequestedStatus, status.CurrentStatus, status.StatusMessage = "online", "dirty", strings.TrimPrefix(err.Error(), "storage: ")
	var file *fs.PathError
	if errors.As(err, &file) { // the message must not tell the path of the file
		status.CurrentStatus, status.StatusMessage = "offline", file.Err.Error()
	} else if errors.As(err, new(syscall.Errno)) {
		status.CurrentStatus = "offline"
	}
}
