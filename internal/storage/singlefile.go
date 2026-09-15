package storage

// SingleFileStore is the native single-file persistence backend. It keeps a
// versioned header followed by CRC-protected snapshot/WAL records in one file.
// A commit is durable only after its record is fsynced; publication happens
// afterwards, so recovery can replay a confirmed commit after a crash.

import (
	"encoding/binary"
	"fmt"
	"hash/crc64"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"syscall"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

const (
	singleFileMagic      = "GQLSFILE"
	singleFileVersion    = uint32(2)
	singleFileVersionV1  = uint32(1)
	singleFileHeaderV1   = 12
	singleFileHeaderSize = 16
	singleFrameHeader    = 1 + 8 + 8 // kind + lsn + payload length
	singleFrameTrailer   = 8
	singleSnapshotKind   = byte(1)
	singleMutationKind   = byte(2)
	singleMetadataKind   = byte(3)
)

var singleFileCRC = crc64.MakeTable(crc64.ECMA)

type SingleFileStore struct {
	mu                        sync.Mutex
	path                      string
	f                         *os.File
	g                         *graph.Graph
	lsn                       uint64
	maxBytes                  int64
	maxMutationPayloadBytes   int64
	metadata                  map[string][]byte
	testAfterSync             func()
	testAfterCheckpointRename func()
	testBeforeCommitSync      func() error
	testBeforeCheckpointWrite func([]byte) error
	testBeforeCheckpointSync  func([]byte) error
}

const DefaultSingleFileMaxMutationPayloadBytes int64 = 64 << 20

// Path returns the single-file database path.
func (s *SingleFileStore) Path() string { return s.path }

// Snapshot returns the latest committed graph and LSN.
func (s *SingleFileStore) Snapshot() (uint64, *graph.Graph) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lsn, s.g
}

// OpenSingleFile opens or creates the current versioned single-file database.
// maxBytes limits the physical file size; <=0 selects a 1 GiB default.
func OpenSingleFile(path string, maxBytes int64) (*SingleFileStore, error) {
	return OpenSingleFileWithOptions(path, maxBytes, DefaultSingleFileMaxMutationPayloadBytes)
}

// OpenSingleFileWithOptions opens a native single-file database with explicit
// physical-file and per-commit payload limits. Zero or negative limits select
// the documented defaults.
func OpenSingleFileWithOptions(path string, maxBytes, maxMutationPayloadBytes int64) (*SingleFileStore, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxSnapshotBytes
	}
	if maxMutationPayloadBytes <= 0 {
		maxMutationPayloadBytes = DefaultSingleFileMaxMutationPayloadBytes
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("storage: create single-file parent: %w", err)
	}
	f, err := openSingleFileHandle(path)
	if err != nil {
		return nil, err
	}
	s := &SingleFileStore{path: path, f: f, maxBytes: maxBytes, maxMutationPayloadBytes: maxMutationPayloadBytes, g: graph.New(), metadata: make(map[string][]byte)}
	if err := s.load(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func openSingleFileHandle(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("storage: open single-file database: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, fmt.Errorf("storage: single-file database is already open: %s", path)
		}
		return nil, fmt.Errorf("storage: lock single-file database: %w", err)
	}
	return f, nil
}

func (s *SingleFileStore) load() error {
	info, err := s.f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		if _, err := s.f.WriteAt(singleFileHeader(), 0); err != nil {
			return fmt.Errorf("storage: initialize single-file header: %w", err)
		}
		return s.f.Sync()
	}
	if info.Size() > s.maxBytes {
		return fmt.Errorf("storage: single-file database is %d bytes; maximum is %d", info.Size(), s.maxBytes)
	}
	header := make([]byte, singleFileHeaderV1)
	if _, err := io.ReadFull(io.NewSectionReader(s.f, 0, singleFileHeaderV1), header); err != nil {
		return fmt.Errorf("storage: read single-file header: %w", err)
	}
	if string(header[:8]) != singleFileMagic {
		return fmt.Errorf("storage: invalid single-file magic")
	}
	version := binary.BigEndian.Uint32(header[8:])
	headerSize := int64(singleFileHeaderV1)
	switch version {
	case singleFileVersionV1:
		// v1 has no flags field and is migrated after recovery.
	case singleFileVersion:
		headerSize = singleFileHeaderSize
		flags := make([]byte, 4)
		if _, err := io.ReadFull(io.NewSectionReader(s.f, singleFileHeaderV1, 4), flags); err != nil {
			return fmt.Errorf("storage: read single-file v2 flags: %w", err)
		}
		if binary.BigEndian.Uint32(flags) != 0 {
			return fmt.Errorf("storage: unsupported single-file v2 flags %d", binary.BigEndian.Uint32(flags))
		}
	default:
		return fmt.Errorf("storage: unsupported single-file version %d", version)
	}
	frames, goodEnd, err := readSingleFrames(s.f, info.Size(), headerSize)
	if err != nil {
		return err
	}
	if goodEnd < info.Size() {
		if err := s.f.Truncate(goodEnd); err != nil {
			return fmt.Errorf("storage: truncate torn single-file tail: %w", err)
		}
		if err := s.f.Sync(); err != nil {
			return fmt.Errorf("storage: fsync torn single-file truncation: %w", err)
		}
	}
	for _, frame := range frames {
		switch frame.kind {
		case singleSnapshotKind:
			g, err := Unmarshal(frame.payload)
			if err != nil {
				return fmt.Errorf("storage: decode single-file snapshot: %w", err)
			}
			s.g, s.lsn = g, frame.lsn
		case singleMutationKind:
			ms, err := UnmarshalMutations(frame.payload)
			if err != nil {
				return fmt.Errorf("storage: decode single-file mutation: %w", err)
			}
			if err := ApplyMutations(s.g, ms); err != nil {
				return fmt.Errorf("storage: replay single-file mutation: %w", err)
			}
			s.lsn = frame.lsn
		case singleMetadataKind:
			key, value, err := decodeSingleMetadata(frame.payload)
			if err != nil {
				return fmt.Errorf("storage: decode single-file metadata: %w", err)
			}
			s.metadata[key] = value
		default:
			return fmt.Errorf("storage: unknown single-file frame kind %d", frame.kind)
		}
	}
	s.g.BuildIndex()
	if version == singleFileVersionV1 {
		if err := s.checkpointLocked(); err != nil {
			return fmt.Errorf("storage: migrate single-file v1 to v2: %w", err)
		}
	}
	_, err = s.f.Seek(0, io.SeekEnd)
	return err
}

type singleFrame struct {
	kind    byte
	lsn     uint64
	payload []byte
}

func singleFileHeader() []byte {
	b := make([]byte, singleFileHeaderSize)
	copy(b, singleFileMagic)
	binary.BigEndian.PutUint32(b[8:], singleFileVersion)
	return b
}

func singleFileHeaderV1Bytes() []byte {
	b := make([]byte, singleFileHeaderV1)
	copy(b, singleFileMagic)
	binary.BigEndian.PutUint32(b[8:], singleFileVersionV1)
	return b
}

func encodeSingleFrame(kind byte, lsn uint64, payload []byte) []byte {
	b := make([]byte, 0, singleFrameHeader+len(payload)+singleFrameTrailer)
	b = append(b, kind)
	var n [8]byte
	binary.BigEndian.PutUint64(n[:], lsn)
	b = append(b, n[:]...)
	binary.BigEndian.PutUint64(n[:], uint64(len(payload)))
	b = append(b, n[:]...)
	b = append(b, payload...)
	binary.BigEndian.PutUint64(n[:], crc64.Checksum(b, singleFileCRC))
	return append(b, n[:]...)
}

func encodeSingleMetadata(key string, value []byte) []byte {
	b := make([]byte, 4+len(key)+len(value))
	binary.BigEndian.PutUint32(b[:4], uint32(len(key)))
	copy(b[4:], key)
	copy(b[4+len(key):], value)
	return b
}

func decodeSingleMetadata(payload []byte) (string, []byte, error) {
	if len(payload) < 4 {
		return "", nil, fmt.Errorf("metadata payload is truncated")
	}
	keyLen := int(binary.BigEndian.Uint32(payload[:4]))
	if keyLen < 0 || 4+keyLen > len(payload) {
		return "", nil, fmt.Errorf("metadata key is truncated")
	}
	return string(payload[4 : 4+keyLen]), append([]byte(nil), payload[4+keyLen:]...), nil
}

func readSingleFrames(f *os.File, size, start int64) ([]singleFrame, int64, error) {
	var frames []singleFrame
	offset := start
	for offset < size {
		remaining := size - offset
		if remaining < singleFrameHeader {
			return frames, offset, nil
		}
		h := make([]byte, singleFrameHeader)
		if _, err := f.ReadAt(h, offset); err != nil {
			return nil, 0, fmt.Errorf("storage: read single-file frame header: %w", err)
		}
		payloadLen := binary.BigEndian.Uint64(h[9:])
		available := size - offset
		if available < singleFrameHeader+singleFrameTrailer {
			return frames, offset, nil
		}
		maxPayload := available - singleFrameHeader - singleFrameTrailer
		if payloadLen > uint64(maxPayload) {
			return frames, offset, nil
		}
		frameLen := int64(singleFrameHeader+singleFrameTrailer) + int64(payloadLen)
		if frameLen > remaining {
			return frames, offset, nil
		}
		frame := make([]byte, frameLen)
		if _, err := f.ReadAt(frame, offset); err != nil {
			return nil, 0, fmt.Errorf("storage: read single-file frame: %w", err)
		}
		want := binary.BigEndian.Uint64(frame[len(frame)-singleFrameTrailer:])
		if crc64.Checksum(frame[:len(frame)-singleFrameTrailer], singleFileCRC) != want {
			return nil, 0, fmt.Errorf("storage: single-file checksum mismatch at offset %d", offset)
		}
		frames = append(frames, singleFrame{
			kind:    frame[0],
			lsn:     binary.BigEndian.Uint64(frame[1:9]),
			payload: append([]byte(nil), frame[singleFrameHeader:len(frame)-singleFrameTrailer]...),
		})
		offset += frameLen
	}
	return frames, offset, nil
}

// Graph returns the latest committed graph snapshot.
func (s *SingleFileStore) Graph() *graph.Graph {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.g
}

// LSN returns the latest committed record number.
func (s *SingleFileStore) LSN() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lsn
}

// Commit appends and fsyncs one mutation record before publishing the clone.
func (s *SingleFileStore) Commit(ms []Mutation) error {
	if len(ms) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.commitLocked(ms)
}

func (s *SingleFileStore) commitLocked(ms []Mutation) error {
	next := graph.Clone(s.g)
	if err := ApplyMutations(next, ms); err != nil {
		return err
	}
	next.BuildIndex()
	payload := MarshalMutations(ms)
	if int64(len(payload)) > s.maxMutationPayloadBytes {
		return fmt.Errorf("storage: single-file transaction payload is %d bytes; maximum is %d", len(payload), s.maxMutationPayloadBytes)
	}
	frame := encodeSingleFrame(singleMutationKind, s.lsn+1, payload)
	info, err := s.f.Stat()
	if err != nil {
		return err
	}
	if info.Size()+int64(len(frame)) > s.maxBytes {
		return fmt.Errorf("storage: single-file database would be %d bytes; maximum is %d", info.Size()+int64(len(frame)), s.maxBytes)
	}
	offset := info.Size()
	rollback := func(cause error) error {
		if truncateErr := s.f.Truncate(offset); truncateErr != nil {
			return fmt.Errorf("storage: append single-file commit: %w (rollback failed: %v)", cause, truncateErr)
		}
		if syncErr := s.f.Sync(); syncErr != nil {
			return fmt.Errorf("storage: append single-file commit: %w (rollback sync failed: %v)", cause, syncErr)
		}
		return fmt.Errorf("storage: append single-file commit: %w", cause)
	}
	if written, err := s.f.WriteAt(frame, offset); err != nil {
		return rollback(err)
	} else if written != len(frame) {
		return rollback(io.ErrShortWrite)
	}
	if s.testBeforeCommitSync != nil {
		if err := s.testBeforeCommitSync(); err != nil {
			return rollback(err)
		}
	}
	if err := s.f.Sync(); err != nil {
		return rollback(fmt.Errorf("fsync: %w", err))
	}
	if s.testAfterSync != nil {
		s.testAfterSync()
	}
	s.g, s.lsn = next, s.lsn+1
	return nil
}

// CommitTx provides the storage transaction contract for the single-file
// backend. A stale base is rejected; the caller can retry against a fresh
// snapshot just like the directory-backed implementation.
func (s *SingleFileStore) CommitTx(base uint64, delta []Mutation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if base != s.lsn {
		return ErrConflict
	}
	return s.commitLocked(delta)
}

// Metadata returns a copy of a named application metadata value.
func (s *SingleFileStore) Metadata(name string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.metadata[name]
	return append([]byte(nil), value...), ok
}

// PutMetadata durably replaces one named application metadata value. Metadata
// records share the same file and fsync discipline as graph commits.
func (s *SingleFileStore) PutMetadata(name string, value []byte) error {
	if name == "" {
		return fmt.Errorf("storage: metadata name cannot be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	frame := encodeSingleFrame(singleMetadataKind, s.lsn, encodeSingleMetadata(name, value))
	info, err := s.f.Stat()
	if err != nil {
		return err
	}
	if info.Size()+int64(len(frame)) > s.maxBytes {
		return fmt.Errorf("storage: single-file metadata would exceed maximum size %d", s.maxBytes)
	}
	if _, err := s.f.WriteAt(frame, info.Size()); err != nil {
		return fmt.Errorf("storage: append single-file metadata: %w", err)
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("storage: fsync single-file metadata: %w", err)
	}
	s.metadata[name] = append([]byte(nil), value...)
	return nil
}

// Checkpoint atomically compacts the file to one complete snapshot record and
// the latest value of every metadata key.
func (s *SingleFileStore) Checkpoint() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.checkpointLocked()
}

func (s *SingleFileStore) checkpointLocked() error {
	frame := encodeSingleFrame(singleSnapshotKind, s.lsn, MarshalBytes(s.g))
	if int64(singleFileHeaderSize+len(frame)) > s.maxBytes {
		return fmt.Errorf("storage: single-file checkpoint would be %d bytes; maximum is %d", singleFileHeaderSize+len(frame), s.maxBytes)
	}
	tmp := s.path + ".tmp"
	_ = os.Remove(tmp)
	tmpFile, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600) //nolint:gosec
	if err != nil {
		return fmt.Errorf("storage: open single-file checkpoint temp: %w", err)
	}
	keepTemp := true
	defer func() {
		if keepTemp {
			_ = os.Remove(tmp)
		}
	}()
	data := append(singleFileHeader(), frame...)
	keys := make([]string, 0, len(s.metadata))
	for key := range s.metadata {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		data = append(data, encodeSingleFrame(singleMetadataKind, s.lsn, encodeSingleMetadata(key, s.metadata[key]))...)
	}
	if int64(len(data)) > s.maxBytes {
		_ = tmpFile.Close()
		return fmt.Errorf("storage: single-file checkpoint would be %d bytes; maximum is %d", len(data), s.maxBytes)
	}
	if s.testBeforeCheckpointWrite != nil {
		if err := s.testBeforeCheckpointWrite(data); err != nil {
			_ = tmpFile.Close()
			return fmt.Errorf("storage: write single-file checkpoint: %w", err)
		}
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("storage: write single-file checkpoint: %w", err)
	}
	if s.testBeforeCheckpointSync != nil {
		if err := s.testBeforeCheckpointSync(data); err != nil {
			_ = tmpFile.Close()
			return fmt.Errorf("storage: fsync single-file checkpoint: %w", err)
		}
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("storage: fsync single-file checkpoint: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("storage: close single-file checkpoint: %w", err)
	}
	if err := syscall.Flock(int(s.f.Fd()), syscall.LOCK_UN); err != nil {
		return fmt.Errorf("storage: unlock single-file checkpoint: %w", err)
	}
	if err := s.f.Close(); err != nil {
		return fmt.Errorf("storage: close single-file before replace: %w", err)
	}
	s.f = nil
	if err := os.Rename(tmp, s.path); err != nil {
		f, reopenErr := openSingleFileHandle(s.path)
		if reopenErr == nil {
			s.f = f
		}
		return fmt.Errorf("storage: replace single-file checkpoint: %w", err)
	}
	keepTemp = false
	f, err := openSingleFileHandle(s.path)
	if err != nil {
		return fmt.Errorf("storage: reopen single-file checkpoint: %w", err)
	}
	s.f = f
	dir, err := os.Open(filepath.Dir(s.path))
	if err != nil {
		return fmt.Errorf("storage: open single-file parent: %w", err)
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return fmt.Errorf("storage: fsync single-file parent: %w", syncErr)
	}
	if closeErr != nil {
		return fmt.Errorf("storage: close single-file parent: %w", closeErr)
	}
	if s.testAfterCheckpointRename != nil {
		s.testAfterCheckpointRename()
	}
	return nil
}

// CheckIntegrity scans and validates every complete record without mutating
// the live graph.
func (s *SingleFileStore) CheckIntegrity() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	info, err := s.f.Stat()
	if err != nil {
		return err
	}
	header := make([]byte, singleFileHeaderV1)
	if _, err := io.ReadFull(io.NewSectionReader(s.f, 0, singleFileHeaderV1), header); err != nil {
		return err
	}
	version := binary.BigEndian.Uint32(header[8:])
	start := int64(singleFileHeaderV1)
	if version == singleFileVersion {
		start = singleFileHeaderSize
	} else if version != singleFileVersionV1 {
		return fmt.Errorf("storage: unsupported single-file version %d", version)
	}
	_, goodEnd, err := readSingleFrames(s.f, info.Size(), start)
	if err != nil {
		return err
	}
	if goodEnd != info.Size() {
		return fmt.Errorf("storage: single-file database has torn tail at offset %d", goodEnd)
	}
	return nil
}

// Backup copies the durable single-file image without exposing a partially
// written destination. The store lock serializes the copy with commits and
// checkpoints.
func (s *SingleFileStore) Backup(destination string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return fmt.Errorf("storage: single-file store is closed")
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("storage: fsync single-file backup source: %w", err)
	}
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: single-file backup destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	tmp := destination + ".tmp"
	_ = os.Remove(tmp)
	in, err := os.Open(s.path)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec
	if err != nil {
		_ = in.Close()
		return err
	}
	_, copyErr := io.Copy(out, in)
	_ = in.Close()
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: write single-file backup: %w", copyErr)
	}
	if err := os.Rename(tmp, destination); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: install single-file backup: %w", err)
	}
	if err := syncDirectory(filepath.Dir(destination)); err != nil {
		return fmt.Errorf("storage: fsync single-file backup directory: %w", err)
	}
	return nil
}

// BackupArchive writes the native image into the stable .gqlb container so
// callers can use one archive format for both storage backends.
func (s *SingleFileStore) BackupArchive(destination string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return fmt.Errorf("storage: single-file store is closed")
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("storage: fsync single-file backup source: %w", err)
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return err
	}
	return writeBackupArchive(destination, map[string][]byte{backupNativeFileName: data})
}

// RestoreSingleFile validates source through the same recovery path used for
// normal opens, then installs it atomically into a new destination.
func RestoreSingleFile(source, destination string) error {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: single-file restore destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	validated, err := OpenSingleFile(source, 0)
	if err != nil {
		return fmt.Errorf("storage: validate single-file restore source: %w", err)
	}
	if err := validated.CheckIntegrity(); err != nil {
		_ = validated.Close()
		return fmt.Errorf("storage: validate single-file restore source: %w", err)
	}
	if err := validated.Close(); err != nil {
		return fmt.Errorf("storage: close single-file restore source: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	tmp := destination + ".tmp"
	_ = os.Remove(tmp)
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) //nolint:gosec
	if err != nil {
		_ = in.Close()
		return err
	}
	_, copyErr := io.Copy(out, in)
	_ = in.Close()
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr == nil {
		copyErr = closeErr
	}
	if copyErr != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: write single-file restore: %w", copyErr)
	}
	if err := os.Rename(tmp, destination); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("storage: install single-file restore: %w", err)
	}
	if err := syncDirectory(filepath.Dir(destination)); err != nil {
		return fmt.Errorf("storage: fsync single-file restore directory: %w", err)
	}
	return nil
}

// Close flushes and releases the single-file ownership lock.
func (s *SingleFileStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	_ = syscall.Flock(int(s.f.Fd()), syscall.LOCK_UN)
	err := s.f.Close()
	s.f = nil
	return err
}
