package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// defaultMinimumLog is the size of the changes behind a snapshot up to which a
// store makes no checkpoint of its own.
const defaultMinimumLog = 16 << 20

// checkpointIsDue tells whether the changes need more space than the snapshot
// before them. So, all checkpoints together write at most about as much as the
// changes did.
func checkpointIsDue(changes, snapshot, minimum int64) bool {
	return changes > max(snapshot, minimum)
}

// Checkpoints counts checkpoints since the store was opened.
type Checkpoints struct {
	Number      int
	Total, Last time.Duration // that they took
}

type checkpointCounter struct {
	mu sync.Mutex
	Checkpoints
}

func (c *checkpointCounter) add(elapsed time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Number++
	c.Total += elapsed
	c.Last = elapsed
}

func (c *checkpointCounter) get() Checkpoints {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.Checkpoints
}

var errClosedFile = errors.New("storage: single-file store is closed")

// Checkpoints returns what the checkpoints since the opening were.
func (s *SingleFileStore) Checkpoints() Checkpoints { return s.checkpoints.get() }

// Checkpoint replaces the file by one with a complete snapshot and the latest
// value of every metadata key. Changes can go on meanwhile. They follow the
// snapshot.
func (s *SingleFileStore) Checkpoint() error {
	s.checkpointing.Lock()
	defer s.checkpointing.Unlock()
	begin := time.Now()
	s.mu.Lock()
	f, end, content, flags, obsoleteChanges := s.f, s.end, s.copyOfContent(), s.flags(), s.obsoleteChanges
	s.mu.Unlock()
	if f == nil {
		return errClosedFile
	}
	var removed []byte // the LSN of the last removed batch
	if obsoleteChanges != nil && len(content.changeBatches) > 0 {
		if count := obsoleteChanges(content.changeBatches); count > 0 {
			removed = binary.BigEndian.AppendUint64(nil, content.changeBatches[count-1].LSN)
			content.changeBatches = content.changeBatches[count:]
			content.metadata[removedChangesMetadata] = removed
		}
	}
	next, err := s.stage(content.encode(flags))
	if err != nil {
		return err
	}
	defer next.discard()
	s.mu.Lock()
	later := s.end
	s.mu.Unlock()
	copyErr := next.copyFrom(f, end, later) // most of it, while others can write

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.f == nil:
		return errClosedFile
	case s.f != f:
		return nil // another function has replaced the file
	case copyErr != nil:
		return copyErr
	}
	if err := next.copyFrom(f, later, s.end); err != nil {
		return err
	}
	if err := s.replaceLocked(next); err != nil {
		return err
	}
	if removed != nil {
		last := binary.BigEndian.Uint64(removed)
		s.metadata[removedChangesMetadata] = removed
		s.changeBatches = slices.DeleteFunc(slices.Clone(s.changeBatches), func(batch ChangeBatch) bool { return batch.LSN <= last })
	}
	s.checkpoints.add(time.Since(begin))
	return nil
}

// checkpointIfDueLocked starts a checkpoint if the file has become too large.
func (s *SingleFileStore) checkpointIfDueLocked() {
	if s.automatic || s.end < s.notBefore || !checkpointIsDue(s.end-s.snapshotEnd, s.snapshotEnd, s.minimumLog) {
		return
	}
	s.automatic = true
	go func() {
		err := s.Checkpoint()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.automatic = false
		if err != nil && s.f != nil {
			s.notBefore = s.end + max(s.snapshotEnd, s.minimumLog)
			slog.Error("cannot write a checkpoint", "database", s.path, "error", err)
		}
	}()
}

// stagedFile is a file that will replace a database.
type stagedFile struct {
	f                 *os.File
	snapshotEnd, size int64
	installed         bool
}

func (s *SingleFileStore) stage(data []byte) (*stagedFile, error) {
	if int64(len(data)) > s.maxBytes {
		return nil, fmt.Errorf("storage: single-file checkpoint would be %d bytes; maximum is %d", len(data), s.maxBytes)
	}
	f, _, err := createSingleFileStage(s.path)
	if err != nil {
		return nil, fmt.Errorf("storage: create single-file checkpoint temp: %w", err)
	}
	next := &stagedFile{f: f, snapshotEnd: int64(len(data)), size: int64(len(data))}
	if s.testBeforeCheckpointWrite != nil {
		err = s.testBeforeCheckpointWrite(data)
	}
	if err == nil {
		_, err = f.Write(data)
	}
	if err != nil {
		next.discard()
		return nil, fmt.Errorf("storage: write single-file checkpoint: %w", err)
	}
	if s.testBeforeCheckpointSync != nil {
		err = s.testBeforeCheckpointSync(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		next.discard()
		return nil, fmt.Errorf("storage: fsync single-file checkpoint: %w", err)
	}
	return next, nil
}

// copyFrom adds the confirmed records between two places of the old file.
func (n *stagedFile) copyFrom(old *os.File, from, to int64) error {
	if from == to {
		return nil
	}
	written, err := io.Copy(io.NewOffsetWriter(n.f, n.size), io.NewSectionReader(old, from, to-from))
	if err == nil && written != to-from {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = n.f.Sync()
	}
	if err != nil {
		return fmt.Errorf("storage: copy changes behind a checkpoint: %w", err)
	}
	n.size += written
	return nil
}

func (n *stagedFile) discard() {
	if !n.installed {
		_ = n.f.Close()
		_ = os.Remove(n.f.Name())
	}
}

// replaceLocked makes a staged file the database. It is locked before it has
// the name, so that no other process can open it.
func (s *SingleFileStore) replaceLocked(next *stagedFile) error {
	s.syncLogLocked()
	if err := syscall.Flock(int(next.f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("storage: lock single-file checkpoint: %w", err)
	}
	if info, err := s.f.Stat(); err != nil {
		return fmt.Errorf("storage: read the mode of a single-file database: %w", err)
	} else if err := next.f.Chmod(info.Mode().Perm()); err != nil {
		return fmt.Errorf("storage: set the mode of a single-file checkpoint: %w", err)
	}
	if err := os.Rename(next.f.Name(), s.path); err != nil {
		return fmt.Errorf("storage: replace single-file checkpoint: %w", err)
	}
	next.installed = true
	_ = s.f.Close()
	s.f, s.end, s.snapshotEnd, s.notBefore, s.unconfirmed = next.f, next.size, next.snapshotEnd, 0, false
	s.nameUncertain = true
	if err := syncDirectory(filepath.Dir(s.path)); err != nil {
		return fmt.Errorf("storage: fsync single-file parent: %w", err)
	}
	s.nameUncertain = false
	if s.testAfterCheckpointRename != nil {
		s.testAfterCheckpointRename()
	}
	return nil
}

// installLocked replaces the file by another one.
func (s *SingleFileStore) installLocked(data []byte) error {
	if s.f == nil {
		return errClosedFile
	}
	next, err := s.stage(data)
	if err != nil {
		return err
	}
	defer next.discard()
	return s.replaceLocked(next)
}

// removeStages removes the files that interrupted checkpoints have left. The
// caller has the lock of the database.
func removeStages(path string) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), stagePrefix(path)) {
			_ = os.Remove(filepath.Join(filepath.Dir(path), entry.Name()))
		}
	}
}

func stagePrefix(destination string) string { return "." + filepath.Base(destination) + ".tmp-" }

var errClosedStore = errors.New("storage: store is closed")

// Checkpoint writes the current graph as a new snapshot, and then removes the
// part of the log that is in it. Changes can go on meanwhile.
func (ds *DurableStore) Checkpoint() error {
	ds.checkpointing.Lock()
	defer ds.checkpointing.Unlock()
	begin := time.Now()
	ds.mu.Lock()
	g, err := ds.beginCheckpointLocked()
	segment, changes := ds.log.Segment(), ds.changes
	ds.mu.Unlock()
	if err != nil {
		return err
	}
	if err := ds.writeCheckpoint(g, segment); err != nil {
		return err
	}
	ds.mu.Lock()
	defer ds.mu.Unlock()
	ds.changes -= changes
	ds.notBefore = 0
	ds.checkpoints.add(time.Since(begin))
	return nil
}

// checkpointIfDueLocked starts a checkpoint if the log has become too large.
func (ds *DurableStore) checkpointIfDueLocked() {
	snapshot := ds.snapshotSize.Load()
	if ds.automatic || ds.changes < ds.notBefore || !checkpointIsDue(ds.changes, snapshot, ds.minimumLog) {
		return
	}
	ds.automatic = true
	go func() {
		err := ds.Checkpoint()
		ds.mu.Lock()
		defer ds.mu.Unlock()
		ds.automatic = false
		if err != nil && !ds.closed {
			ds.notBefore = ds.changes + max(snapshot, ds.minimumLog)
			slog.Error("cannot write a checkpoint", "database", ds.dir, "error", err)
		}
	}()
}
