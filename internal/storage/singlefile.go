package storage

// SingleFileStore is the native single-file persistence backend. It keeps a
// versioned header followed by CRC-protected snapshot/WAL records in one file.
// A commit is durable only after its record is fsynced; publication happens
// afterwards, so recovery can replay a confirmed commit after a crash.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc64"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

const (
	singleFileMagic          = "GQLSFILE"
	singleFileVersion        = uint32(3)
	singleFileVersionV2      = uint32(2)
	singleFileVersionV1      = uint32(1)
	singleFileHeaderV1       = 12
	singleFileHeaderSize     = 16
	singleFrameHeader        = 1 + 8 + 8 // kind + lsn + payload length
	singleFrameTrailer       = 8
	singleSnapshotKind       = byte(1)
	singleMutationKind       = byte(2)
	singleMetadataKind       = byte(3)
	singleChangeCommitKind   = byte(4)
	singleChangeSnapshotKind = byte(5)
	singleReplicatedKind     = byte(6)
	maxSingleFrameKind       = singleReplicatedKind

	// replicatedFlag is the header flag of a file that a cluster writes.
	replicatedFlag = uint32(1)
)

var singleFileCRC = crc64.MakeTable(crc64.ECMA)

type SingleFileStore struct {
	mu                        sync.Mutex
	path                      string
	f                         *os.File
	end                       int64 // of the last confirmed record
	snapshotEnd               int64 // of the part that the last checkpoint has written
	obsoleteChanges           func([]ChangeBatch) int
	minimumLog                int64      // see checkpointIsDue
	notBefore                 int64      // the end from which a checkpoint is tried again after an error
	automatic                 bool       // checkpointIfDueLocked has started one
	nameUncertain             bool       // after a loss of power, the path can have the file before the last checkpoint
	checkpointing             sync.Mutex // held during Checkpoint, and taken before mu
	checkpoints               checkpointCounter
	unconfirmed               bool // the file can have more than end bytes, of a refused record
	g                         *graph.Graph
	lsn                       uint64
	maxBytes                  int64
	maxMutationPayloadBytes   int64
	metadata                  map[string][]byte
	changeBatches             []ChangeBatch
	replication               replication
	log                       *transactionLog // nil if nobody needs it
	lastChecksum              uint64          // of the last transaction, or 0
	logRotate                 func() int64
	logObsolete               func(LogAmount) bool
	testAfterSync             func()
	testAfterCheckpointRename func()
	testBeforeCommitSync      func() error
	testBeforeTruncate        func() error
	testBeforeCheckpointWrite func([]byte) error
	testBeforeCheckpointSync  func([]byte) error
	testSyncCreateFile        func() error
	testSyncCreateDir         func(string) error
}

const DefaultSingleFileMaxMutationPayloadBytes = DefaultMaxMutationPayloadBytes

const changeCaptureModeMetadata = "cdc/config"

// removedChangesMetadata has the LSN of the last change batch that a checkpoint
// has removed.
const removedChangesMetadata = "cdc/removed"

// Path returns the single-file database path.
func (s *SingleFileStore) Path() string { return s.path }

// Snapshot returns the latest committed graph and LSN.
func (s *SingleFileStore) Snapshot() (uint64, *graph.Graph) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lsn, s.g
}

// OpenSingleFile opens or creates the current versioned single-file database.
// maxBytes limits the physical file size; <=0 selects DefaultMaxSnapshotBytes.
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
	if err := ensureDirectoryDurable(filepath.Dir(path), syncDirectory); err != nil {
		return nil, fmt.Errorf("storage: create single-file parent: %w", err)
	}
	f, err := openSingleFileHandle(path)
	if err != nil {
		return nil, err
	}
	s := &SingleFileStore{path: path, f: f, maxBytes: maxBytes, maxMutationPayloadBytes: maxMutationPayloadBytes, minimumLog: defaultMinimumLog, g: graph.New(), metadata: make(map[string][]byte)}
	removeStages(path)
	if err := s.load(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func ensureDirectoryDurable(path string, syncDir func(string) error) error {
	return ensureDirectoryDurableWithOps(path, os.Stat, os.Mkdir, syncDir)
}

func ensureDirectoryDurableWithOps(path string, stat func(string) (os.FileInfo, error), mkdir func(string, os.FileMode) error, syncDir func(string) error) error {
	path = filepath.Clean(path)
	info, err := stat(path)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s is not a directory", path)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(path)
	if parent == path {
		return err
	}
	if err := ensureDirectoryDurableWithOps(parent, stat, mkdir, syncDir); err != nil {
		return err
	}
	if err := mkdir(path, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err = stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	if err := syncDir(parent); err != nil {
		return fmt.Errorf("sync parent %s after creating %s: %w", parent, path, err)
	}
	return nil
}

func openSingleFileHandle(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec
	if err != nil {
		return nil, fmt.Errorf("storage: open single-file database: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return nil, fmt.Errorf("storage: single-file database is %w: %s", ErrAlreadyOpen, path)
		}
		return nil, fmt.Errorf("storage: lock single-file database: %w", err)
	}
	opened, err := f.Stat()
	if err == nil {
		var current os.FileInfo
		if current, err = os.Stat(path); err == nil && !os.SameFile(opened, current) {
			err = fmt.Errorf("%w: %s", ErrAlreadyOpen, path) // a checkpoint has just replaced it
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("storage: open single-file database: %w", err)
	}
	return f, nil
}

func (s *SingleFileStore) load() error {
	info, err := s.f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		s.openLog(nil)
		return s.initializeEmptyFile()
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
	case singleFileVersionV2, singleFileVersion:
		headerSize = singleFileHeaderSize
		flags := make([]byte, 4)
		if _, err := io.ReadFull(io.NewSectionReader(s.f, singleFileHeaderV1, 4), flags); err != nil {
			return fmt.Errorf("storage: read single-file flags: %w", err)
		}
		switch binary.BigEndian.Uint32(flags) {
		case 0:
		case replicatedFlag:
			s.replication.marked = true
		default:
			return fmt.Errorf("storage: unsupported single-file flags %d", binary.BigEndian.Uint32(flags))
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
	s.end, s.snapshotEnd = goodEnd, headerSize
	size := headerSize
	for _, frame := range frames {
		size += singleFrameHeader + int64(len(frame.payload)) + singleFrameTrailer
		if frame.kind == singleSnapshotKind || frame.kind == singleChangeSnapshotKind {
			s.snapshotEnd = size
		}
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
		case singleChangeCommitKind:
			if version != singleFileVersion {
				return fmt.Errorf("storage: change commit in single-file version %d", version)
			}
			ms, changes, err := decodeChangeCommit(frame.payload)
			if err != nil {
				return fmt.Errorf("storage: decode single-file change commit: %w", err)
			}
			if err := ApplyMutations(s.g, ms); err != nil {
				return fmt.Errorf("storage: replay single-file change commit: %w", err)
			}
			s.lsn = frame.lsn
			s.changeBatches = append(s.changeBatches, ChangeBatch{LSN: frame.lsn, Data: changes})
		case singleChangeSnapshotKind:
			if version != singleFileVersion {
				return fmt.Errorf("storage: change snapshot in single-file version %d", version)
			}
			batches, err := decodeChangeSnapshot(frame.payload)
			if err != nil {
				return fmt.Errorf("storage: decode single-file change snapshot: %w", err)
			}
			s.changeBatches = batches
		case singleReplicatedKind:
			if !s.replication.marked {
				return fmt.Errorf("storage: replicated change in a file without a cluster")
			}
			index, changes, err := decodeReplicated(frame.payload)
			if err != nil {
				return fmt.Errorf("storage: decode replicated change: %w", err)
			}
			if _, err := s.applyChanges(s.g, index, changes); err != nil {
				return fmt.Errorf("storage: replay replicated change: %w", err)
			}
		default:
			return fmt.Errorf("storage: unknown single-file frame kind %d", frame.kind)
		}
	}
	s.g.Publish()
	s.loadReplication()
	s.openLog(frames)
	if version == singleFileVersionV1 || version == singleFileVersionV2 {
		if err := s.checkpointLocked(); err != nil {
			return fmt.Errorf("storage: migrate single-file v%d to v%d: %w", version, singleFileVersion, err)
		}
	}
	if s.changeCaptureModeLocked() == "OFF" {
		s.changeBatches = nil
	}
	_, err = s.f.Seek(0, io.SeekEnd)
	return err
}

func (s *SingleFileStore) initializeEmptyFile() error {
	if _, err := s.f.WriteAt(singleFileHeader(0), 0); err != nil {
		return fmt.Errorf("storage: initialize single-file header: %w", err)
	}
	syncFile := s.f.Sync
	if s.testSyncCreateFile != nil {
		syncFile = s.testSyncCreateFile
	}
	if err := syncFile(); err != nil {
		return fmt.Errorf("storage: fsync initialized single-file database: %w", err)
	}
	syncDir := syncDirectory
	if s.testSyncCreateDir != nil {
		syncDir = s.testSyncCreateDir
	}
	if err := syncDir(filepath.Dir(s.path)); err != nil {
		return fmt.Errorf("storage: fsync single-file parent directory: %w", err)
	}
	s.end = singleFileHeaderSize
	return nil
}

type singleFrame struct {
	kind    byte
	lsn     uint64
	payload []byte
}

// ChangeBatch is an opaque CDC payload committed atomically with its graph
// mutation batch. The database layer owns the payload schema; storage owns its
// transaction cursor and durability.
type ChangeBatch struct {
	LSN  uint64
	Data []byte
}

func singleFileHeader(flags uint32) []byte {
	b := make([]byte, singleFileHeaderSize)
	copy(b, singleFileMagic)
	binary.BigEndian.PutUint32(b[8:], singleFileVersion)
	binary.BigEndian.PutUint32(b[12:], flags)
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

func encodeChangeCommit(mutations []Mutation, changes []byte) []byte {
	mutationBytes := MarshalMutations(mutations)
	buf := make([]byte, 8+len(mutationBytes)+len(changes))
	binary.BigEndian.PutUint32(buf[:4], uint32(len(mutationBytes)))
	copy(buf[4:], mutationBytes)
	changeOffset := 4 + len(mutationBytes)
	binary.BigEndian.PutUint32(buf[changeOffset:changeOffset+4], uint32(len(changes)))
	copy(buf[changeOffset+4:], changes)
	return buf
}

func decodeChangeCommit(payload []byte) ([]Mutation, []byte, error) {
	if len(payload) < 8 {
		return nil, nil, fmt.Errorf("change commit payload is truncated")
	}
	mutationLen := uint64(binary.BigEndian.Uint32(payload[:4]))
	if mutationLen > uint64(len(payload)-8) {
		return nil, nil, fmt.Errorf("change commit mutation batch is truncated")
	}
	changeOffset := 4 + int(mutationLen)
	changeLen := uint64(binary.BigEndian.Uint32(payload[changeOffset : changeOffset+4]))
	if changeLen != uint64(len(payload)-changeOffset-4) {
		return nil, nil, fmt.Errorf("change commit data length is invalid")
	}
	mutations, err := UnmarshalMutations(payload[4:changeOffset])
	if err != nil {
		return nil, nil, fmt.Errorf("decode change commit mutations: %w", err)
	}
	return mutations, append([]byte(nil), payload[changeOffset+4:]...), nil
}

func encodeChangeSnapshot(batches []ChangeBatch) []byte {
	var count [4]byte
	binary.BigEndian.PutUint32(count[:], uint32(len(batches)))
	buf := append([]byte(nil), count[:]...)
	for _, batch := range batches {
		var header [12]byte
		binary.BigEndian.PutUint64(header[:8], batch.LSN)
		binary.BigEndian.PutUint32(header[8:], uint32(len(batch.Data)))
		buf = append(buf, header[:]...)
		buf = append(buf, batch.Data...)
	}
	return buf
}

func decodeChangeSnapshot(payload []byte) ([]ChangeBatch, error) {
	if len(payload) < 4 {
		return nil, fmt.Errorf("change snapshot is truncated")
	}
	count := uint64(binary.BigEndian.Uint32(payload[:4]))
	if count > uint64((len(payload)-4)/12) {
		return nil, fmt.Errorf("change snapshot batch count is invalid")
	}
	result := make([]ChangeBatch, 0, int(count))
	offset := 4
	for range count {
		if len(payload)-offset < 12 {
			return nil, fmt.Errorf("change snapshot batch header is truncated")
		}
		lsn := binary.BigEndian.Uint64(payload[offset : offset+8])
		dataLen := uint64(binary.BigEndian.Uint32(payload[offset+8 : offset+12]))
		offset += 12
		if dataLen > uint64(len(payload)-offset) {
			return nil, fmt.Errorf("change snapshot batch data is truncated")
		}
		result = append(result, ChangeBatch{LSN: lsn, Data: append([]byte(nil), payload[offset:offset+int(dataLen)]...)})
		offset += int(dataLen)
	}
	if offset != len(payload) {
		return nil, fmt.Errorf("change snapshot has trailing data")
	}
	return result, nil
}

// readSingleFrames returns the records of a file and where they end. Behind the
// end there can be a record whose writing a crash or a loss of power cut off.
func readSingleFrames(f *os.File, size, start int64) ([]singleFrame, int64, error) {
	var frames []singleFrame
	offset := start
	for offset < size {
		h := make([]byte, singleFrameHeader)
		n, err := f.ReadAt(h, offset)
		if err != nil && err != io.EOF {
			return nil, 0, fmt.Errorf("storage: read single-file frame header: %w", err)
		}
		if n < len(h) {
			return frames, offset, cutOff(f, h[0], offset, size)
		}
		payloadLen := binary.BigEndian.Uint64(h[9:])
		if payloadLen > uint64(size) || offset+singleFrameHeader+int64(payloadLen)+singleFrameTrailer > size {
			return frames, offset, cutOff(f, h[0], offset, size)
		}
		frame := make([]byte, int64(singleFrameHeader+singleFrameTrailer)+int64(payloadLen))
		if _, err := f.ReadAt(frame, offset); err != nil {
			return nil, 0, fmt.Errorf("storage: read single-file frame: %w", err)
		}
		if !validSingleFrame(frame) {
			lost, err := wal.LostWrite(f, offset, singleFrameHeader, offset+int64(len(frame)), size)
			if err != nil {
				return nil, 0, err
			}
			if !lost {
				return nil, 0, fmt.Errorf("storage: single-file checksum mismatch at offset %d", offset)
			}
			return frames, offset, cutOff(f, h[0], offset, size)
		}
		frames = append(frames, singleFrame{
			kind:    frame[0],
			lsn:     binary.BigEndian.Uint64(frame[1:9]),
			payload: append([]byte(nil), frame[singleFrameHeader:len(frame)-singleFrameTrailer]...),
		})
		offset += int64(len(frame))
	}
	return frames, offset, nil
}

func validSingleFrame(frame []byte) bool {
	body := frame[:len(frame)-singleFrameTrailer]
	return crc64.Checksum(body, singleFileCRC) == binary.BigEndian.Uint64(frame[len(body):])
}

// cutOff returns an error if the bad record at offset is not one whose writing
// was cut off: a checkpoint installs its snapshot whole, and nothing is written
// behind a record that is not confirmed.
func cutOff(f *os.File, kind byte, offset, size int64) error {
	if kind == singleSnapshotKind || kind == singleChangeSnapshotKind {
		return fmt.Errorf("storage: damaged single-file snapshot at offset %d", offset)
	}
	rest := make([]byte, size-offset)
	if _, err := f.ReadAt(rest, offset); err != nil {
		return fmt.Errorf("storage: read single-file tail: %w", err)
	}
	for at := 1; at+singleFrameHeader+singleFrameTrailer <= len(rest); at++ {
		if rest[at] == 0 || rest[at] > maxSingleFrameKind {
			continue
		}
		length := binary.BigEndian.Uint64(rest[at+9:])
		if length > uint64(len(rest)-at-singleFrameHeader-singleFrameTrailer) {
			continue
		}
		if validSingleFrame(rest[at : at+singleFrameHeader+int(length)+singleFrameTrailer]) {
			return fmt.Errorf("storage: damaged single-file record at offset %d, before the valid one at %d", offset, offset+int64(at))
		}
	}
	return nil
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
	return s.write(func() ([]change, error) {
		return []change{s.encodeCommit(ms, nil)}, nil
	}, func() error { return s.commitLockedWithChanges(ms, nil) })
}

// appendLocked writes a record behind the last confirmed one and confirms it.
// If that fails, it removes the record.
func (s *SingleFileStore) appendLocked(frame []byte) error {
	if s.f == nil {
		return fmt.Errorf("storage: single-file store is closed")
	}
	if s.end+int64(len(frame)) > s.maxBytes {
		return fmt.Errorf("storage: single-file database would be %d bytes; maximum is %d", s.end+int64(len(frame)), s.maxBytes)
	}
	if s.unconfirmed {
		if err := s.truncateLocked(); err != nil {
			return fmt.Errorf("storage: remove a refused single-file record: %w", err)
		}
	}
	s.unconfirmed = true
	err := s.writeLocked(frame)
	if err == nil {
		s.end, s.unconfirmed = s.end+int64(len(frame)), false
		s.checkpointIfDueLocked()
		return nil
	}
	if rollbackErr := s.truncateLocked(); rollbackErr != nil {
		return fmt.Errorf("storage: append single-file record: %w (rollback failed: %v)", err, rollbackErr)
	}
	return fmt.Errorf("storage: append single-file record: %w", err)
}

func (s *SingleFileStore) writeLocked(frame []byte) error {
	if _, err := s.f.WriteAt(frame, s.end); err != nil {
		return err
	}
	if s.testBeforeCommitSync != nil {
		if err := s.testBeforeCommitSync(); err != nil {
			return err
		}
	}
	if err := s.f.Sync(); err != nil {
		return fmt.Errorf("fsync: %w", err)
	}
	if s.nameUncertain {
		if err := syncDirectory(filepath.Dir(s.path)); err != nil {
			return fmt.Errorf("fsync parent: %w", err)
		}
		s.nameUncertain = false
	}
	return nil
}

// truncateLocked removes what is behind the last confirmed record.
func (s *SingleFileStore) truncateLocked() error {
	if s.testBeforeTruncate != nil {
		if err := s.testBeforeTruncate(); err != nil {
			return err
		}
	}
	if err := s.f.Truncate(s.end); err != nil {
		return err
	}
	if err := s.f.Sync(); err != nil {
		return err
	}
	s.unconfirmed = false
	return nil
}

// encodeCommit returns the record of a commit, with the changes for readers of
// the change data capture if there are any.
func (s *SingleFileStore) encodeCommit(ms []Mutation, changes []byte) change {
	if changes != nil {
		return change{singleChangeCommitKind, s.lsn + 1, encodeChangeCommit(ms, changes)}
	}
	return change{singleMutationKind, s.lsn + 1, MarshalMutations(ms)}
}

func (s *SingleFileStore) commitLockedWithChanges(ms []Mutation, changes []byte) error {
	next := graph.Clone(s.g)
	if err := ApplyMutations(next, ms); err != nil {
		return err
	}
	next.Publish()
	record := s.encodeCommit(ms, changes)
	if err := s.checkSize(record); err != nil {
		return err
	}
	if err := s.appendLocked(encodeSingleFrame(record.kind, record.lsn, record.payload)); err != nil {
		return err
	}
	if s.testAfterSync != nil {
		s.testAfterSync()
	}
	s.g, s.lsn = next, s.lsn+1
	s.logLocked(record)
	if changes != nil {
		s.changeBatches = append(s.changeBatches, ChangeBatch{LSN: s.lsn, Data: append([]byte(nil), changes...)})
	}
	return nil
}

// CommitTx commits changes to the version base. It returns ErrConflict if that
// is not the current version.
func (s *SingleFileStore) CommitTx(base uint64, delta []Mutation) error {
	return s.commitTx(base, delta, nil)
}

// CommitTxWithChanges appends an opaque change batch in the same checksummed,
// fsynced record as the graph mutation batch. The batch is therefore recovered
// either with the complete graph commit or not at all.
func (s *SingleFileStore) CommitTxWithChanges(base uint64, delta []Mutation, changes []byte) error {
	if changes == nil {
		return fmt.Errorf("storage: change batch cannot be nil")
	}
	return s.commitTx(base, delta, changes)
}

func (s *SingleFileStore) commitTx(base uint64, delta []Mutation, changes []byte) error {
	if len(delta) == 0 {
		return nil
	}
	check := func() error {
		if changes != nil && s.changeCaptureModeLocked() == "OFF" {
			return fmt.Errorf("storage: change capture is disabled")
		}
		if base != s.lsn {
			return ErrStale // in a cluster another server was faster
		}
		return nil
	}
	return s.write(func() ([]change, error) {
		return []change{s.encodeCommit(delta, changes)}, check()
	}, func() error {
		if err := check(); err != nil {
			return err
		}
		return s.commitLockedWithChanges(delta, changes)
	})
}

// ChangeBatchesAfter returns durable change batches with transaction LSNs
// strictly greater than the supplied cursor. Returned payloads do not alias
// storage-owned memory.
func (s *SingleFileStore) ChangeBatchesAfter(lsn uint64) []ChangeBatch {
	s.mu.Lock()
	defer s.mu.Unlock()
	var result []ChangeBatch
	for _, batch := range s.changeBatches {
		if batch.LSN > lsn {
			result = append(result, ChangeBatch{LSN: batch.LSN, Data: append([]byte(nil), batch.Data...)})
		}
	}
	return result
}

// ChangeBatchEnds returns the first and the last change batch. Their data must
// not change.
func (s *SingleFileStore) ChangeBatchEnds() (first, last ChangeBatch, captured bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.changeBatches) == 0 {
		return first, last, false
	}
	return s.changeBatches[0], s.changeBatches[len(s.changeBatches)-1], true
}

// RemoveChanges sets a function that tells how many of the oldest change batches
// a checkpoint removes.
func (s *SingleFileStore) RemoveChanges(obsolete func([]ChangeBatch) int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.obsoleteChanges = obsolete
}

// RemovedChanges returns the LSN of the last change batch that a checkpoint has
// removed, or 0.
func (s *SingleFileStore) RemovedChanges() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return numberIn(s.metadata[removedChangesMetadata])
}

func numberIn(data []byte) uint64 {
	if len(data) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(data)
}

// ChangeCaptureMode reports OFF when capture has not been explicitly enabled.
func (s *SingleFileStore) ChangeCaptureMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeCaptureModeLocked()
}

func (s *SingleFileStore) changeCaptureModeLocked() string {
	value, _, _ := strings.Cut(string(s.metadata[changeCaptureModeMetadata]), "\x00")
	if value != "FULL" && value != "DIFF" {
		return "OFF"
	}
	return value
}

func (s *SingleFileStore) ChangeCaptureEpoch() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeCaptureEpochLocked()
}

func (s *SingleFileStore) changeCaptureEpochLocked() string {
	_, epoch, _ := strings.Cut(string(s.metadata[changeCaptureModeMetadata]), "\x00")
	return epoch
}

// SetChangeCaptureMode enables FULL or DIFF capture, or disables it with OFF.
// Turning capture off or enabling it after an off period starts a new cursor
// history, matching the discontinuity of Neo4j's CDC configuration.
func (s *SingleFileStore) SetChangeCaptureMode(mode string) error {
	mode = strings.ToUpper(strings.TrimSpace(mode))
	if mode != "OFF" && mode != "FULL" && mode != "DIFF" {
		return fmt.Errorf("storage: change capture mode must be FULL, DIFF, or OFF")
	}
	return s.write(func() ([]change, error) {
		if mode == s.changeCaptureModeLocked() {
			return nil, nil
		}
		config, err := s.changeCaptureConfig(mode)
		if err != nil {
			return nil, err
		}
		return []change{s.encodeMetadata(MetadataEntry{changeCaptureModeMetadata, config})}, nil
	}, func() error {
		if mode == s.changeCaptureModeLocked() {
			return nil
		}
		config, err := s.changeCaptureConfig(mode)
		if err != nil {
			return err
		}
		if mode == "OFF" || s.changeCaptureModeLocked() == "OFF" {
			s.changeBatches = nil
		}
		if err := s.putMetadataLocked(changeCaptureModeMetadata, config); err != nil {
			return err
		}
		return s.checkpointLocked()
	})
}

func (s *SingleFileStore) changeCaptureConfig(mode string) ([]byte, error) {
	epoch := s.changeCaptureEpochLocked()
	if mode == "OFF" || s.changeCaptureModeLocked() == "OFF" {
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return nil, fmt.Errorf("storage: create change-capture epoch: %w", err)
		}
		epoch = base64.RawURLEncoding.EncodeToString(random)
	}
	return []byte(mode + "\x00" + epoch), nil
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
	return s.write(func() ([]change, error) {
		return []change{s.encodeMetadata(MetadataEntry{name, value})}, nil
	}, func() error { return s.putMetadataLocked(name, value) })
}

func (s *SingleFileStore) encodeMetadata(entry MetadataEntry) change {
	return change{singleMetadataKind, s.lsn, encodeSingleMetadata(entry.Name, entry.Data)}
}

func (s *SingleFileStore) putMetadataLocked(name string, value []byte) error {
	frame := encodeSingleFrame(singleMetadataKind, s.lsn, encodeSingleMetadata(name, value))
	if err := s.appendLocked(frame); err != nil {
		return err
	}
	s.metadata[name] = append([]byte(nil), value...)
	s.logLocked(s.encodeMetadata(MetadataEntry{name, value}))
	return nil
}

func (s *SingleFileStore) checkpointLocked() error {
	return s.installLocked(s.content().encode(s.flags()))
}

// Load makes g the graph of an empty database. This takes less time than to
// commit its nodes and relationships. Nobody may change g later.
func (s *SingleFileStore) Load(g *graph.Graph) error {
	s.checkpointing.Lock()
	defer s.checkpointing.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.g.NodeCount() != 0 || len(s.changeBatches) != 0 || s.replication.marked {
		return errors.New("storage: only an empty database can load a graph")
	}
	content := s.content()
	content.graph, content.lsn = g, s.lsn+1
	if err := s.installLocked(content.encode(s.flags())); err != nil {
		return err
	}
	s.g, s.lsn = content.graph, content.lsn
	s.restartLogLocked()
	return nil
}

func (s *SingleFileStore) flags() uint32 {
	if s.replication.marked {
		return replicatedFlag
	}
	return 0
}

// fileContent is all that a file has at one moment.
type fileContent struct {
	lsn           uint64
	lastChecksum  uint64 // of the last transaction, or 0
	graph         *graph.Graph
	changeBatches []ChangeBatch
	metadata      map[string][]byte
}

func (s *SingleFileStore) content() fileContent {
	checksum := s.lastChecksum
	if s.log == nil {
		checksum = 0 // without a log, nobody needs it
	}
	return fileContent{s.lsn, checksum, s.g, s.changeBatches, s.metadata}
}

func (c fileContent) encode(flags uint32) []byte {
	data := append(singleFileHeader(flags), encodeSingleFrame(singleSnapshotKind, c.lsn, MarshalBytes(c.graph))...)
	if len(c.changeBatches) > 0 {
		data = append(data, encodeSingleFrame(singleChangeSnapshotKind, c.lsn, encodeChangeSnapshot(c.changeBatches))...)
	}
	metadata := c.metadata
	if c.lastChecksum != 0 {
		metadata = maps.Clone(metadata)
		metadata[lastCommitMetadata] = encodeLastCommit(c.lsn, c.lastChecksum)
	}
	for _, key := range slices.Sorted(maps.Keys(metadata)) {
		data = append(data, encodeSingleFrame(singleMetadataKind, c.lsn, encodeSingleMetadata(key, metadata[key]))...)
	}
	return data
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
	if version == singleFileVersion || version == singleFileVersionV2 {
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
	out, tmp, err := createSingleFileStage(destination)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) //nolint:errcheck
	in, err := os.Open(s.path)
	if err != nil {
		_ = out.Close()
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
		return fmt.Errorf("storage: write single-file backup: %w", copyErr)
	}
	if err := publishSingleFileNoReplace(tmp, destination); err != nil {
		return fmt.Errorf("storage: install single-file backup: %w", err)
	}
	return nil
}

func createSingleFileStage(destination string) (*os.File, string, error) {
	f, err := os.CreateTemp(filepath.Dir(destination), stagePrefix(destination)+"*")
	if err != nil {
		return nil, "", fmt.Errorf("storage: create single-file staging file: %w", err)
	}
	return f, f.Name(), nil
}

// publishSingleFileNoReplace atomically installs a completed staged file only
// if the destination is still absent. A hard link is used instead of rename,
// whose POSIX semantics would replace a destination created after our initial
// existence check.
func publishSingleFileNoReplace(stage, destination string) error {
	if err := os.Link(stage, destination); err != nil {
		return err
	}
	_ = os.Remove(stage)
	return syncDirectory(filepath.Dir(destination))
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

// IsSingleFile reports whether a file is a database, going by its first bytes.
func IsSingleFile(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close() //nolint:errcheck
	begin := make([]byte, len(singleFileMagic))
	_, err = io.ReadFull(file, begin)
	return err == nil && string(begin) == singleFileMagic
}

// RestoreSingleFile validates source through the same recovery path used for
// normal opens, then installs it atomically into a new destination.
func RestoreSingleFile(source, destination string) error {
	return restoreSingleFileWithOps(source, destination, defaultSingleFileRestoreOps())
}

type singleFileRestoreOps struct {
	openSource     func(string) (*os.File, error)
	lockSource     func(*os.File) error
	statSource     func(*os.File) (os.FileInfo, error)
	createStage    func(string) (*os.File, string, error)
	writeStage     func(*os.File, io.Reader, int64) error
	validateStage  func(string) (*SingleFileStore, error)
	checkIntegrity func(*SingleFileStore) error
	closeValidated func(*SingleFileStore) error
	publish        func(string, string) error
}

func defaultSingleFileRestoreOps() singleFileRestoreOps {
	return singleFileRestoreOps{
		openSource: func(path string) (*os.File, error) { return os.OpenFile(path, os.O_RDWR, 0o600) },
		lockSource: func(file *os.File) error {
			return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		},
		statSource:  func(file *os.File) (os.FileInfo, error) { return file.Stat() },
		createStage: createSingleFileStage,
		writeStage: func(out *os.File, source io.Reader, maxBytes int64) error {
			return writeSingleFileRestoreStage(out, source, maxBytes, out.Sync, out.Close)
		},
		validateStage:  func(path string) (*SingleFileStore, error) { return OpenSingleFile(path, 0) },
		checkIntegrity: func(store *SingleFileStore) error { return store.CheckIntegrity() },
		closeValidated: func(store *SingleFileStore) error { return store.Close() },
		publish:        publishSingleFileNoReplace,
	}
}

func restoreSingleFileWithOps(source, destination string, ops singleFileRestoreOps) error {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: single-file restore destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	in, err := ops.openSource(source)
	if err != nil {
		return fmt.Errorf("storage: validate single-file restore source: %w", err)
	}
	if err := ops.lockSource(in); err != nil {
		_ = in.Close()
		if err == syscall.EWOULDBLOCK || err == syscall.EAGAIN {
			return fmt.Errorf("storage: single-file restore source is already open: %s", source)
		}
		return fmt.Errorf("storage: lock single-file restore source: %w", err)
	}
	defer in.Close() //nolint:errcheck
	info, err := ops.statSource(in)
	if err != nil {
		return fmt.Errorf("storage: validate single-file restore source: %w", err)
	}
	if info.Size() > DefaultMaxSnapshotBytes {
		return fmt.Errorf("storage: single-file database is %d bytes; maximum is %d", info.Size(), DefaultMaxSnapshotBytes)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	out, tmp, err := ops.createStage(destination)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) //nolint:errcheck
	if err := ops.writeStage(
		out,
		io.NewSectionReader(in, 0, DefaultMaxSnapshotBytes+1),
		DefaultMaxSnapshotBytes,
	); err != nil {
		return fmt.Errorf("storage: write single-file restore: %w", err)
	}
	validated, err := ops.validateStage(tmp)
	if err != nil {
		return fmt.Errorf("storage: validate single-file restore source: %w", err)
	}
	if err := ops.checkIntegrity(validated); err != nil {
		_ = ops.closeValidated(validated)
		return fmt.Errorf("storage: validate single-file restore source: %w", err)
	}
	if err := ops.closeValidated(validated); err != nil {
		return fmt.Errorf("storage: close single-file restore source: %w", err)
	}
	if err := ops.publish(tmp, destination); err != nil {
		return fmt.Errorf("storage: install single-file restore: %w", err)
	}
	return nil
}

func writeSingleFileRestoreStage(out *os.File, source io.Reader, maxBytes int64, syncStage, closeStage func() error) error {
	copied, copyErr := io.Copy(out, io.LimitReader(source, maxBytes+1))
	if copyErr == nil && copied > maxBytes {
		copyErr = fmt.Errorf("storage: restore source exceeds maximum size of %d bytes", maxBytes)
	}
	if copyErr == nil {
		copyErr = syncStage()
	}
	closeErr := closeStage()
	if copyErr == nil {
		copyErr = closeErr
	}
	return copyErr
}

// Close flushes and releases the single-file ownership lock.
func (s *SingleFileStore) Close() error {
	s.checkpointing.Lock() // it would leave a file
	defer s.checkpointing.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	_ = syscall.Flock(int(s.f.Fd()), syscall.LOCK_UN)
	err := s.f.Close()
	s.f = nil
	if s.log != nil {
		s.log.close()
		s.log = nil
	}
	return err
}
