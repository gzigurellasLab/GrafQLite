package db

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const topologyMoveFile = "topology-move.json"

type topologyMoveIntent struct {
	Database          string `json:"database"`
	From              string `json:"fromServerId"`
	To                string `json:"toServerId"`
	FromWasReadOnly   bool   `json:"fromWasReadOnly,omitempty"`
	TargetWasReadOnly bool   `json:"targetWasReadOnly,omitempty"`
	TransferComplete  bool   `json:"transferComplete,omitempty"`
}

// moveDatabaseLocked journals the data copy and placement switch as one
// recoverable operation. The placement catalog is the commit point: before it
// points at To, recovery removes the destination copy; after it points at To,
// recovery removes the source copy.
func (m *Manager) moveDatabaseLocked(database string, from ManagedServer, target ManagedServer, next topologyCatalog) error {
	if from.ID == "" || target.ID == "" || from.ID == target.ID {
		return fmt.Errorf("invalid topology move for database %q", database)
	}
	path := filepath.Join(m.root, topologyMoveFile)
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("cannot move database %q while an earlier topology move requires recovery", database)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect topology move journal: %w", err)
	}
	logicalReadOnly, hasAccessMode := m.topology.AccessModes[database]
	if !hasAccessMode {
		logicalReadOnly = from.Local && m.dbs[database] != nil && m.dbs[database].ReadOnly()
	}
	targetWasReplica := topologyContainsString(m.topology.Replicas[database], target.ID)
	targetWasReadOnly := targetWasReplica
	if target.Local {
		destination := m.dbs[database]
		if destination == nil {
			return fmt.Errorf("database %q is not open on the local destination server", database)
		}
		targetWasReadOnly = destination.ReadOnly()
	}
	intent := topologyMoveIntent{
		Database: database, From: from.ID, To: target.ID,
		FromWasReadOnly: logicalReadOnly, TargetWasReadOnly: targetWasReadOnly,
	}
	if err := persistTopologyMove(path, intent); err != nil {
		return fmt.Errorf("journal topology move for database %q: %w", database, err)
	}
	if err := m.setManagedServerDatabaseAccess(database, from, true); err != nil {
		return fmt.Errorf("fence source server %q before copying database %q (recovery journal retained): %w", from.Name, database, err)
	}
	if target.Local {
		destination := m.dbs[database]
		if targetWasReadOnly {
			if err := destination.SetReadOnly(false); err != nil {
				return fmt.Errorf("enable writes on local destination for database %q (recovery journal retained): %w", database, err)
			}
		}
	} else if targetWasReadOnly {
		if err := setManagedServerDatabaseReadOnly(database, target, false); err != nil {
			return fmt.Errorf("enable writes on destination server %q for database %q (recovery journal retained): %w", target.Name, database, err)
		}
	}
	if err := m.transferTopologyDatabase(database, from, target, targetWasReplica); err != nil {
		// The transfer helpers roll back their own uncommitted transaction and
		// compensate schema changes. Do not clear the target here: an error may
		// mean its pre-existing contents caused the transfer to be rejected.
		var restoreErr error
		if targetWasReadOnly {
			if target.Local {
				restoreErr = m.dbs[database].SetReadOnly(true)
			} else {
				restoreErr = setManagedServerDatabaseReadOnly(database, target, true)
			}
		}
		sourceRestoreErr := m.setManagedServerDatabaseAccess(database, from, logicalReadOnly)
		if restoreErr == nil {
			restoreErr = sourceRestoreErr
		}
		if restoreErr != nil {
			return fmt.Errorf("move database %q: %v (restore source/target access failed; recovery journal retained): %w", database, err, restoreErr)
		}
		if removeErr := removeTopologyMove(path); removeErr != nil {
			return fmt.Errorf("move database %q: %v (target was not cleared; recovery journal removal failed: %w)", database, err, removeErr)
		}
		return fmt.Errorf("move database %q: %w (target was not cleared; source and target access restored)", database, err)
	}
	intent.TransferComplete = true
	if err := persistTopologyMove(path, intent); err != nil {
		// The copied target is retained. Recovery will not delete it unless this
		// durable phase marker is present.
		return fmt.Errorf("database %q was copied but transfer completion could not be journaled: %w", database, err)
	}

	next.Allocations[database] = target.ID
	if targetWasReplica {
		next.Replicas[database] = removeTopologyServerID(next.Replicas[database], target.ID)
		if len(next.Replicas[database]) == 0 {
			delete(next.Replicas, database)
		}
	}
	if next.AccessModes == nil {
		next.AccessModes = make(map[string]bool)
	}
	next.AccessModes[database] = logicalReadOnly
	if err := m.saveTopologyLocked(next); err != nil {
		// A rename followed by a directory-sync error may already have made the
		// new placement visible. Keep the journal and both copies; startup will
		// inspect the durable placement before deciding which copy is disposable.
		return err
	}
	if err := m.setManagedServerDatabaseAccess(database, target, logicalReadOnly); err != nil {
		return fmt.Errorf("placement for database %q was saved but destination access mode could not be applied (recovery journal retained): %w", database, err)
	}
	if err := m.clearAllocatedSourceGraph(database, from); err != nil {
		return fmt.Errorf("placement for database %q was saved but source cleanup failed (recovery journal retained): %w", database, err)
	}
	if err := removeTopologyMove(filepath.Join(m.root, topologyMoveFile)); err != nil {
		return fmt.Errorf("database %q moved successfully but recovery journal could not be removed: %w", database, err)
	}
	return nil
}

func (m *Manager) setManagedServerDatabaseAccess(database string, server ManagedServer, readOnly bool) error {
	if server.Local {
		local := m.dbs[database]
		if local == nil {
			return fmt.Errorf("database %q is not open on the local server", database)
		}
		return local.SetReadOnly(readOnly)
	}
	if err := setManagedServerDatabaseReadOnly(database, server, readOnly); err != nil {
		return err
	}
	return nil
}

func (m *Manager) transferTopologyDatabase(database string, from, target ManagedServer, replaceExistingData bool) error {
	switch {
	case from.Local && !target.Local:
		return m.transferLocalDatabaseToServerMode(database, target, replaceExistingData)
	case !from.Local && target.Local:
		return m.transferRemoteDatabaseToLocal(database, from)
	case !from.Local && !target.Local:
		return m.transferRemoteDatabaseToServerMode(database, from, target, replaceExistingData)
	default:
		return fmt.Errorf("database %q cannot move between identical local server runtimes", database)
	}
}

func removeTopologyServerID(serverIDs []string, target string) []string {
	filtered := make([]string, 0, len(serverIDs))
	for _, serverID := range serverIDs {
		if serverID != target {
			filtered = append(filtered, serverID)
		}
	}
	return filtered
}

func persistTopologyMove(path string, intent topologyMoveIntent) error {
	data, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	file, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	installed = true
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	syncErr, closeErr := directory.Sync(), directory.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func removeTopologyMove(path string) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	syncErr, closeErr := directory.Sync(), directory.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

// recoverTopologyMoveLocked resolves an interrupted move against the durable
// allocation catalog. It only deletes a pre-commit destination when the
// journal proves the transfer completed; otherwise it preserves target data.
func (m *Manager) recoverTopologyMoveLocked() error {
	path := filepath.Join(m.root, topologyMoveFile)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var intent topologyMoveIntent
	if err := json.Unmarshal(data, &intent); err != nil {
		return fmt.Errorf("load topology move journal: %w", err)
	}
	if err := validateDatabaseName(intent.Database); err != nil || intent.From == "" || intent.To == "" || intent.From == intent.To {
		return fmt.Errorf("invalid topology move journal for database %q", intent.Database)
	}
	current := m.topology.Allocations[intent.Database]
	var cleanupID string
	switch current {
	case intent.From:
		if intent.TransferComplete {
			cleanupID = intent.To
		}
	case intent.To:
		cleanupID = intent.From
	default:
		return fmt.Errorf("topology move journal for database %q conflicts with durable allocation %q", intent.Database, current)
	}
	if cleanupID != "" {
		index := findManagedServer(m.topology, cleanupID)
		if index < 0 {
			return fmt.Errorf("topology move journal for database %q references missing server %q", intent.Database, cleanupID)
		}
		if err := m.clearAllocatedSourceGraph(intent.Database, m.topology.Servers[index]); err != nil {
			return fmt.Errorf("recover topology move for database %q by clearing server %q: %w", intent.Database, m.topology.Servers[index].Name, err)
		}
	}
	switch current {
	case intent.From:
		index := findManagedServer(m.topology, intent.From)
		if err := m.setManagedServerDatabaseAccess(intent.Database, m.topology.Servers[index], intent.FromWasReadOnly); err != nil {
			return fmt.Errorf("recover topology move for database %q by restoring source access: %w", intent.Database, err)
		}
		if intent.TargetWasReadOnly {
			index := findManagedServer(m.topology, intent.To)
			if err := m.setManagedServerDatabaseAccess(intent.Database, m.topology.Servers[index], true); err != nil {
				return fmt.Errorf("recover topology move for database %q by restoring destination access: %w", intent.Database, err)
			}
		}
	case intent.To:
		index := findManagedServer(m.topology, intent.To)
		readOnly, exists := m.topology.AccessModes[intent.Database]
		if !exists {
			readOnly = intent.FromWasReadOnly
		}
		if err := m.setManagedServerDatabaseAccess(intent.Database, m.topology.Servers[index], readOnly); err != nil {
			return fmt.Errorf("recover topology move for database %q by applying destination access: %w", intent.Database, err)
		}
	}
	if err := removeTopologyMove(path); err != nil {
		return fmt.Errorf("remove recovered topology move journal: %w", err)
	}
	return nil
}
