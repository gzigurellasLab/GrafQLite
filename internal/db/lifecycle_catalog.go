package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

const databaseLifecycleCatalogFile = "database-lifecycle.json"

// DatabaseLifecycleStatus is the durable result surface for asynchronous
// database lifecycle commands. JobID prevents an older queued operation from
// clearing the status of a newer command targeting the same database.
type DatabaseLifecycleStatus struct {
	JobID        uint64 `json:"jobId"`
	Database     string `json:"database"`
	DatabaseType string `json:"databaseType"`
	Requested    string `json:"requestedStatus"`
	State        string `json:"currentStatus"`
	Message      string `json:"statusMessage"`
}

type databaseLifecycleCatalog struct {
	Version int                                `json:"version"`
	Entries map[string]DatabaseLifecycleStatus `json:"entries"`
}

func loadDatabaseLifecycleStatuses(root string) (map[string]DatabaseLifecycleStatus, error) {
	path := filepath.Join(root, databaseLifecycleCatalogFile)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return make(map[string]DatabaseLifecycleStatus), nil
	}
	if err != nil {
		return nil, err
	}
	var catalog databaseLifecycleCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return nil, fmt.Errorf("load database lifecycle status catalog: %w", err)
	}
	if catalog.Version != 1 || catalog.Entries == nil {
		return nil, fmt.Errorf("load database lifecycle status catalog: unsupported or incomplete catalog version %d", catalog.Version)
	}
	interrupted := false
	for name, status := range catalog.Entries {
		if err := validateDatabaseName(name); err != nil || status.Database != name {
			return nil, fmt.Errorf("load database lifecycle status catalog: invalid database entry %q", name)
		}
		if status.DatabaseType != "standard" && status.DatabaseType != "composite" {
			return nil, fmt.Errorf("load database lifecycle status catalog: invalid type %q for database %q", status.DatabaseType, name)
		}
		if status.Requested != "online" && status.Requested != "offline" {
			return nil, fmt.Errorf("load database lifecycle status catalog: invalid requested status %q for database %q", status.Requested, name)
		}
		if status.JobID == 0 || !validDatabaseLifecycleState(status.State) || strings.TrimSpace(status.Message) == "" {
			return nil, fmt.Errorf("load database lifecycle status catalog: incomplete lifecycle status for database %q", name)
		}
		if status.State == "failed" {
			continue
		}
		status.State = "failed"
		status.Message = "lifecycle operation was interrupted by a server restart"
		catalog.Entries[name] = status
		interrupted = true
	}
	if interrupted {
		if err := persistDatabaseLifecycleCatalog(path, catalog.Entries); err != nil {
			return nil, fmt.Errorf("persist interrupted database lifecycle operations: %w", err)
		}
	}
	return catalog.Entries, nil
}

func persistDatabaseLifecycleCatalog(path string, entries map[string]DatabaseLifecycleStatus) error {
	if len(entries) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		dir, err := os.Open(filepath.Dir(path))
		if err != nil {
			return err
		}
		syncErr, closeErr := dir.Sync(), dir.Close()
		if syncErr != nil {
			return syncErr
		}
		return closeErr
	}
	data, err := json.Marshal(databaseLifecycleCatalog{Version: 1, Entries: entries})
	if err != nil {
		return err
	}
	return storage.ReplaceFile(path, data)
}

// SetDatabaseLifecycleStatus persists a queued/running lifecycle state before
// its worker starts. This makes NOWAIT visible across server restarts.
func (m *Manager) SetDatabaseLifecycleStatus(status DatabaseLifecycleStatus) error {
	if m == nil {
		return fmt.Errorf("database lifecycle status requires a manager")
	}
	if err := validateDatabaseName(status.Database); err != nil {
		return err
	}
	if status.DatabaseType != "standard" && status.DatabaseType != "composite" {
		return fmt.Errorf("invalid database lifecycle type %q", status.DatabaseType)
	}
	if status.Requested != "online" && status.Requested != "offline" {
		return fmt.Errorf("invalid requested database status %q", status.Requested)
	}
	if status.JobID == 0 || !validDatabaseLifecycleState(status.State) || strings.TrimSpace(status.Message) == "" {
		return fmt.Errorf("database lifecycle state and message are required")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	next := cloneDatabaseLifecycleStatuses(m.lifecycleStatuses)
	next[status.Database] = status
	if err := persistDatabaseLifecycleCatalog(filepath.Join(m.root, databaseLifecycleCatalogFile), next); err != nil {
		return fmt.Errorf("persist database lifecycle status: %w", err)
	}
	m.lifecycleStatuses = next
	return nil
}

func validDatabaseLifecycleState(state string) bool {
	switch state {
	case "creating", "dropping", "starting", "stopping", "updating", "failed":
		return true
	default:
		return false
	}
}

// FinishDatabaseLifecycleStatus clears successful operations or retains the
// final failure for SHOW DATABASES. Updates are conditional on JobID.
func (m *Manager) FinishDatabaseLifecycleStatus(database string, jobID uint64, failure string) error {
	if m == nil {
		return fmt.Errorf("database lifecycle status requires a manager")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	current, exists := m.lifecycleStatuses[database]
	if !exists || current.JobID != jobID {
		return nil
	}
	next := cloneDatabaseLifecycleStatuses(m.lifecycleStatuses)
	if strings.TrimSpace(failure) == "" {
		delete(next, database)
	} else {
		current.State = "failed"
		current.Message = failure
		next[database] = current
	}
	if err := persistDatabaseLifecycleCatalog(filepath.Join(m.root, databaseLifecycleCatalogFile), next); err != nil {
		return fmt.Errorf("persist database lifecycle result: %w", err)
	}
	m.lifecycleStatuses = next
	return nil
}

// DatabaseLifecycleStatuses returns a stable snapshot for SHOW DATABASES.
func (m *Manager) DatabaseLifecycleStatuses() []DatabaseLifecycleStatus {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	statuses := make([]DatabaseLifecycleStatus, 0, len(m.lifecycleStatuses))
	for _, status := range m.lifecycleStatuses {
		statuses = append(statuses, status)
	}
	sort.Slice(statuses, func(i, j int) bool { return statuses[i].Database < statuses[j].Database })
	return statuses
}

func cloneDatabaseLifecycleStatuses(in map[string]DatabaseLifecycleStatus) map[string]DatabaseLifecycleStatus {
	out := make(map[string]DatabaseLifecycleStatus, len(in)+1)
	for database, status := range in {
		out[database] = status
	}
	return out
}
