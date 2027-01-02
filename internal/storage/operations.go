package storage

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

// CheckIntegrity validates the checkpoint, every recoverable WAL frame, and
// the replayed graph without changing the live store. It is intentionally
// stricter than Open's torn-tail tolerance: a torn final WAL frame is allowed
// as a crash artifact, while a complete frame with an invalid mutation payload
// is reported as corruption.
func (ds *DurableStore) CheckIntegrity() error {
	ds.checkpointing.Lock()
	defer ds.checkpointing.Unlock()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errClosedStore
	}
	g, err := loadCheckpoint(ds.snapPath, ds.newGraph, ds.limits.MaxSnapshotBytes)
	if err != nil {
		return err
	}
	frames, err := wal.RecoverStrict(ds.walDir)
	if err != nil {
		return fmt.Errorf("storage: integrity WAL scan: %w", err)
	}
	for _, frame := range frames {
		mutations, err := UnmarshalMutations(frame.Payload)
		if err != nil {
			return fmt.Errorf("storage: integrity frame %d: %w", frame.LSN, err)
		}
		if err := ApplyMutations(g, mutations); err != nil {
			return fmt.Errorf("storage: integrity frame %d apply: %w", frame.LSN, err)
		}
	}
	if err := ValidateSnapshot(g); err != nil {
		return fmt.Errorf("storage: integrity snapshot: %w", err)
	}
	return nil
}

// Backup checkpoints and copies the complete database directory atomically
// with respect to commits. The destination must not already exist. The copy
// includes snapshot, WAL, and any files owned by higher-level DB metadata.
func (ds *DurableStore) Backup(destination string) error {
	ds.checkpointing.Lock()
	defer ds.checkpointing.Unlock()
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return errClosedStore
	}
	if err := ds.checkpointLocked(); err != nil {
		return err
	}
	return copyDirectory(ds.dir, destination)
}

func copyDirectory(source, destination string) error {
	source, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}
	if source == destination {
		return fmt.Errorf("storage: backup destination is the source database")
	}
	if rel, err := filepath.Rel(source, destination); err == nil && rel != ".." && !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("storage: backup destination must not be inside the source database")
	}
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: backup destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return fmt.Errorf("storage: create backup: %w", err)
	}
	if err := filepath.Walk(source, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(destination, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("storage: unsupported backup entry %s", path)
		}
		return copyFile(path, target, info.Mode().Perm())
	}); err != nil {
		return err
	}
	return syncDirectoryTree(destination)
}

// syncDirectoryTree makes directory-entry updates durable after a backup or
// restore. Files are synced by copyFile/the restore writer; directory fsync is
// what persists the corresponding creates and renames.
func syncDirectoryTree(root string) error {
	var dirs []string
	if err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			dirs = append(dirs, path)
		}
		return nil
	}); err != nil {
		return err
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := syncDirectory(dirs[i]); err != nil {
			return err
		}
	}
	return nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}

func copyFile(source, destination string, mode os.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck
	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// checkpointLocked is Checkpoint for callers that hold both locks, such as
// Backup.
func (ds *DurableStore) checkpointLocked() error {
	g, err := ds.beginCheckpointLocked()
	if err != nil {
		return err
	}
	if err := ds.writeCheckpoint(g, ds.log.Segment()); err != nil {
		return err
	}
	ds.changes, ds.notBefore = 0, 0
	return nil
}

// beginCheckpointLocked returns the current graph. Later changes go to a new
// segment of the log. It begins with a change of nothing, which has the number
// of the last transaction.
func (ds *DurableStore) beginCheckpointLocked() (*graph.Graph, error) {
	if ds.closed {
		return nil, errClosedStore
	}
	if err := ds.log.Rotate(); err != nil {
		return nil, err
	}
	lsn, g := ds.Snapshot()
	if err := ds.log.Append(lsn, MarshalMutations(nil)); err != nil {
		return nil, fmt.Errorf("storage: start a segment of the log: %w", err)
	}
	return g, nil
}

// writeCheckpoint makes a graph the snapshot, and removes the log before the
// given segment. The caller holds checkpointing.
func (ds *DurableStore) writeCheckpoint(g *graph.Graph, segment uint32) error {
	if ds.oldLog != 0 { // the last checkpoint could not remove them
		if err := ds.removeSegments(ds.oldLog); err != nil {
			return err
		}
	}
	if err := ValidateSnapshot(g); err != nil {
		return fmt.Errorf("storage: checkpoint validation: %w", err)
	}
	buf := MarshalBytes(g)
	if int64(len(buf)) > ds.limits.MaxSnapshotBytes {
		return fmt.Errorf("storage: snapshot is %d bytes; maximum is %d", len(buf), ds.limits.MaxSnapshotBytes)
	}
	tmp := ds.snapPath + ".tmp"
	installed := false
	defer func() {
		if !installed {
			_ = os.Remove(tmp)
		}
	}()
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) //nolint:gosec
	if err != nil {
		return fmt.Errorf("storage: open snapshot temp: %w", err)
	}
	if ds.testBeforeCheckpointWrite != nil {
		if err := ds.testBeforeCheckpointWrite(buf); err != nil {
			_ = f.Close()
			return fmt.Errorf("storage: write snapshot: %w", err)
		}
	}
	if _, err := f.Write(buf); err != nil {
		_ = f.Close()
		return fmt.Errorf("storage: write snapshot: %w", err)
	}
	if ds.testBeforeCheckpointSync != nil {
		if err := ds.testBeforeCheckpointSync(buf); err != nil {
			_ = f.Close()
			return fmt.Errorf("storage: fsync snapshot: %w", err)
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("storage: fsync snapshot: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("storage: write snapshot: %w", err)
	}
	if err := ds.writeMark(buf, segment); err != nil {
		return err
	}
	if err := os.Rename(tmp, ds.snapPath); err != nil {
		return fmt.Errorf("storage: rename snapshot: %w", err)
	}
	installed, ds.oldLog = true, segment
	ds.snapshotSize.Store(int64(len(buf)))
	dir, err := os.Open(ds.dir)
	if err != nil {
		return fmt.Errorf("storage: open snapshot directory: %w", err)
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return fmt.Errorf("storage: fsync snapshot directory: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("storage: close snapshot directory: %w", closeErr)
	}
	if ds.testAfterCheckpointRename != nil {
		ds.testAfterCheckpointRename()
	}
	if err := ds.removeSegments(segment); err != nil {
		return err
	}
	ds.oldLog = 0
	return ds.removeMark()
}
