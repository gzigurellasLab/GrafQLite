package storage

import (
	"errors"
	"fmt"
	"hash/crc64"
	"os"
	"path/filepath"

	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

// checkpointMark is a file that exists while a checkpoint replaces the
// snapshot. It names the new snapshot, and the first segment of the log that is
// not in it. After a crash, the older segments must not change that snapshot
// again: they can refer to data that it no longer has.
const checkpointMark = "checkpoint.mark"

func markOf(snapshot []byte, segment uint32) string {
	return fmt.Sprintf("%016x %d %d\n", crc64.Checksum(snapshot, singleFileCRC), len(snapshot), segment)
}

func (ds *DurableStore) writeMark(snapshot []byte, segment uint32) error {
	f, err := os.OpenFile(filepath.Join(ds.dir, checkpointMark), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644) //nolint:gosec
	if err != nil {
		return fmt.Errorf("storage: mark a checkpoint: %w", err)
	}
	_, err = f.WriteString(markOf(snapshot, segment))
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("storage: mark a checkpoint: %w", err)
	}
	return syncDirectory(ds.dir)
}

func (ds *DurableStore) removeMark() error {
	if err := os.Remove(filepath.Join(ds.dir, checkpointMark)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("storage: finish a checkpoint: %w", err)
	}
	return syncDirectory(ds.dir)
}

// finishCheckpoint removes what the log has of a checkpoint that a crash has
// cut off. The mark does not fit the snapshot if the crash came before the new
// one.
func (ds *DurableStore) finishCheckpoint() error {
	mark, err := os.ReadFile(filepath.Join(ds.dir, checkpointMark))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("storage: read the mark of a checkpoint: %w", err)
	}
	snapshot, err := os.ReadFile(ds.snapPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("storage: read snapshot: %w", err)
	}
	var checksum, size uint64
	var segment uint32
	if _, err := fmt.Sscanf(string(mark), "%x %d %d\n", &checksum, &size, &segment); err == nil && string(mark) == markOf(snapshot, segment) {
		if err := ds.removeSegments(segment); err != nil {
			return err
		}
	}
	return ds.removeMark()
}

func (ds *DurableStore) removeSegments(below uint32) error {
	if err := wal.RemoveSegments(ds.walDir, below); err != nil {
		return err
	}
	return syncDirectory(ds.walDir)
}
