package db

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// quarantine keeps a database closed, also after a restart of the server,
// until somebody lifts it. The manager has the database in offline too.
type quarantine struct {
	Message string `json:"message"`
	stopped bool   // STOP DATABASE, so it stays closed afterwards
}

// The operations of dbms.unquarantineDatabase. The first two are the same
// without copies on other servers.
const (
	keepStateKeepStore       = "keepStateKeepStore"
	replaceStateKeepStore    = "replaceStateKeepStore"
	replaceStateReplaceStore = "replaceStateReplaceStore"
)

const quarantineProcedure, liftProcedure = "dbms.quarantineDatabase", "dbms.unquarantineDatabase"

// setQuarantineLocked stores a change of the databases in quarantine.
func (m *Manager) setQuarantineLocked(name string, entry *quarantine) error {
	next := maps.Clone(m.quarantined)
	delete(next, name)
	if entry != nil {
		next[name] = *entry
	}
	if err := saveCatalog(m.catalogs, quarantineCatalog, next); err != nil {
		return err
	}
	m.quarantined = next
	return nil
}

// Quarantine closes a database until LiftQuarantine. SHOW DATABASES tells who
// did it, when and why.
func (m *Manager) Quarantine(name, user, reason string, at time.Time) (err error) {
	defer describeQuarantineRefusal(&err, quarantineProcedure)
	m.mu.Lock()
	defer m.mu.Unlock()
	name, err = m.ownDatabaseLocked(name)
	if err != nil {
		return err
	}
	if reason == "" {
		reason = "No reason given"
	}
	_, failed := m.failed[name]
	entry := quarantine{
		Message: fmt.Sprintf("By %s at %s: %s", user, at.UTC().Format("2006-01-02T15:04:05.000Z"), reason),
		stopped: m.offline[name] && !failed,
	}
	if previous, already := m.quarantined[name]; already {
		entry.stopped = previous.stopped
	}
	if err := m.setQuarantineLocked(name, &entry); err != nil {
		return err
	}
	m.offline[name] = true
	delete(m.failed, name)
	if database := m.dbs[name]; database != nil {
		delete(m.dbs, name)
		return database.Close()
	}
	return nil
}

// LiftQuarantine ends the quarantine of a database on a server and opens it,
// unless it is stopped.
func (m *Manager) LiftQuarantine(server, name, operation string) (err error) {
	defer describeQuarantineRefusal(&err, liftProcedure)
	m.mu.Lock()
	defer m.mu.Unlock()
	index := findManagedServer(m.topology, server)
	if index < 0 {
		return refused("Cannot find server: %s", server)
	}
	name, err = m.ownDatabaseLocked(name)
	if err != nil {
		return err
	}
	if !m.topology.Servers[index].Local {
		return refused("Database '%s' is not on server '%s'", name, server)
	}
	entry, quarantined := m.quarantined[name]
	if !quarantined {
		return refused("Database '%s' is not quarantined", name)
	}
	switch operation {
	case "", keepStateKeepStore, replaceStateKeepStore:
	case replaceStateReplaceStore:
		return refused("The operation '%s' would delete the only copy of database '%s'", operation, name)
	default:
		return refused("Unknown operation '%s', expected '%s', '%s' or '%s'", operation, keepStateKeepStore, replaceStateKeepStore, replaceStateReplaceStore)
	}
	if err := m.setQuarantineLocked(name, nil); err != nil || entry.stopped {
		return err
	}
	path, exists, err := m.managedDatabasePath(name)
	if err != nil {
		return err
	}
	if !exists {
		return refused("Database '%s' has no file", name)
	}
	delete(m.offline, name)
	if err := m.openDatabaseLocked(name, path); err != nil {
		m.offline[name] = true
		return errors.Join(err, m.setQuarantineLocked(name, &entry))
	}
	return nil
}

// stopInQuarantineLocked records START and STOP of a database in quarantine.
func (m *Manager) stopInQuarantineLocked(name string, entry quarantine, stopped bool) error {
	previous := entry
	entry.stopped = stopped
	m.quarantined[name] = entry
	err := m.persistOfflineLocked()
	if err != nil {
		m.quarantined[name] = previous
	}
	return err
}

// QuarantineOf returns the message of the quarantine of a database, or "".
func (m *Manager) QuarantineOf(name string) string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.quarantined[m.resolveNameLocked(name)].Message
}

// ownDatabaseLocked returns the name of a database that this server keeps.
func (m *Manager) ownDatabaseLocked(name string) (string, error) {
	if strings.EqualFold(name, "system") {
		return "", refused("The system database cannot be quarantined")
	}
	own := m.resolveNameLocked(name)
	if m.composites[own] {
		return "", refused("'%s' is a composite database", name)
	}
	if m.dbs[own] == nil && !m.offline[own] {
		return "", refused("Database '%s' does not exist", name)
	}
	if index := findManagedServer(m.topology, m.topology.Allocations[own]); index >= 0 && !m.topology.Servers[index].Local {
		return "", refused("Database '%s' is on server '%s'", name, m.topology.Servers[index].Name)
	}
	return own, nil
}

// inQuarantine is the error of a command that needs to open the database.
func inQuarantine(name string) error {
	return NewCommandError("Neo.ClientError.Statement.ExecutionFailed",
		fmt.Sprintf("Database '%s' is quarantined. Lift the quarantine with dbms.unquarantineDatabase().", name), nil)
}

func describeQuarantineRefusal(err *error, procedure string) {
	var reason refusedOperation
	if errors.As(*err, &reason) {
		*err = NewCommandError("Neo.ClientError.Procedure.ProcedureCallFailed",
			"Failed to invoke procedure `"+procedure+"`: Caused by: "+string(reason),
			gqlstatus.New("52N02", procedure).Because("52N17", string(reason)))
	}
}

// quarantine describes a database in quarantine.
func (status *DatabaseStatus) quarantine(entry quarantine) {
	status.stop()
	status.CurrentStatus, status.StatusMessage, status.Role = "quarantined", entry.Message, "unknown"
	if !entry.stopped {
		status.RequestedStatus = "online"
	}
}
