package storage

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc64"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// logMetadata is the ID of the history of a file. In a cluster, it is the ID
	// of the copies.
	logMetadata = "log/id"
	// lastCommitMetadata has the LSN and the checksum of the last transaction
	// before a checkpoint.
	lastCommitMetadata = "log/last"

	logIDFile     = "id"
	defaultLogMax = 256 << 20
)

// Position is a place in the history of a database. Two databases with the same
// position have the same graph. The checksum is the one of the last transaction,
// or 0 if nobody knows it.
type Position struct {
	ID       string `json:"id"`
	LSN      uint64 `json:"lsn"`
	Checksum uint64 `json:"checksum"`
}

// LogRecord is a transaction in the log, or a change of the metadata after the
// transaction LSN.
type LogRecord struct {
	LSN     uint64
	Time    time.Time
	kind    byte
	payload []byte
}

// LogAmount is what a part of the log has after it, and its age.
type LogAmount struct {
	Transactions, Bytes int64
	Age                 time.Duration
}

// transactionLog has the transactions that differential backups need, also those
// before a checkpoint. It is a directory beside the database. The database does
// not depend on it: after a failure, the next backup must be a full one.
type transactionLog struct {
	directory string
	id        string
	first     uint64       // the LSN at which it began
	segments  []logSegment // without gaps, and the last one is open
	f         *os.File
	rotate    func() int64
	obsolete  func(newer LogAmount) bool
}

type logSegment struct {
	before uint64 // the LSN before its first transaction
	last   uint64
	size   int64
	time   time.Time // of the last transaction
}

func logDirectory(path string) string { return path + ".log" }

func (l *transactionLog) file(segment logSegment) string {
	return filepath.Join(l.directory, fmt.Sprintf("%020d.log", segment.before))
}

// RemoveLog removes the log of a database that is no longer there.
func RemoveLog(path string) error { return os.RemoveAll(logDirectory(path)) }

// LimitLog sets how large a file of the log becomes, and which ones are obsolete.
func (s *SingleFileStore) LimitLog(rotate func() int64, obsolete func(newer LogAmount) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.logRotate, s.logObsolete = rotate, obsolete
	if s.log != nil {
		s.log.rotate, s.log.obsolete = rotate, obsolete
	}
}

// KeepLog begins to keep transactions, if the store does not do so already.
func (s *SingleFileStore) KeepLog() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return errClosedFile
	}
	id := s.historyLocked()
	if s.log != nil && s.log.id == id {
		return nil
	}
	if s.replication.marked && id == "" {
		return errors.New("storage: the copies have no ID")
	}
	if s.log != nil { // from before the cluster
		s.log.close()
		s.log = nil
	}
	if !s.replication.marked {
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return err
		}
		id = hex.EncodeToString(random)
		if err := s.putMetadataLocked(logMetadata, []byte(id)); err != nil {
			return err
		}
	}
	log, err := s.newLog(id)
	s.log = log
	return err
}

func (s *SingleFileStore) historyLocked() string {
	if s.replication.marked {
		return string(s.metadata[groupMetadata])
	}
	return string(s.metadata[logMetadata])
}

// Position returns where the history of the store is now. Its ID is empty if no
// backup has begun one.
func (s *SingleFileStore) Position() Position {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.positionLocked()
}

func (s *SingleFileStore) positionLocked() Position {
	return Position{ID: s.historyLocked(), LSN: s.lsn, Checksum: s.lastChecksum}
}

// newLog makes an empty log after the current transaction.
func (s *SingleFileStore) newLog(id string) (*transactionLog, error) {
	log := &transactionLog{directory: logDirectory(s.path), id: id, rotate: s.logRotate, obsolete: s.logObsolete, first: s.lsn}
	if err := os.RemoveAll(log.directory); err != nil {
		return nil, err
	}
	if err := os.Mkdir(log.directory, 0o700); err != nil {
		return nil, err
	}
	if err := log.open(logSegment{before: s.lsn, last: s.lsn}); err != nil {
		return nil, err
	}
	// The ID comes last, so that an interrupted start leaves no log.
	if err := os.WriteFile(filepath.Join(log.directory, logIDFile), fmt.Appendf(nil, "%d %s", s.lsn, id), 0o600); err != nil {
		log.close()
		return nil, err
	}
	return log, nil
}

func (l *transactionLog) open(segment logSegment) error {
	f, err := os.OpenFile(l.file(segment), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	l.close()
	l.f, l.segments = f, append(l.segments, segment)
	return nil
}

func (l *transactionLog) close() {
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}

// openLog opens the log after the database, whose transactions since the last
// checkpoint are in frames. What is missing in the log, they have.
func (s *SingleFileStore) openLog(frames []singleFrame) {
	changes := changesOf(frames)
	s.lastChecksum = lastCommit(s.metadata, s.lsn)
	for _, change := range changes {
		if change.kind != singleMetadataKind {
			s.lastChecksum = change.checksum()
		}
	}
	directory := logDirectory(s.path)
	start, err := os.ReadFile(filepath.Join(directory, logIDFile)) // #nosec G304 -- beside the database
	digits, id, _ := strings.Cut(string(start), " ")
	first, wrong := strconv.ParseUint(digits, 10, 64)
	if err != nil || wrong != nil || id == "" || id != s.historyLocked() {
		if _, err := os.Stat(directory); err == nil {
			s.reportLog(os.RemoveAll(directory))
		}
		return
	}
	log := &transactionLog{directory: directory, id: id, first: first}
	if err := log.load(s.lsn, changes, s.fileTime()); err != nil {
		log.close()
		if log, err = s.newLog(id); err != nil {
			s.reportLog(err)
			return
		}
	}
	s.log = log
}

func encodeLastCommit(lsn, checksum uint64) []byte {
	return binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(nil, lsn), checksum)
}

// lastCommit returns the checksum of the transaction lsn, if it was the last one
// at the last checkpoint.
func lastCommit(metadata map[string][]byte, lsn uint64) uint64 {
	last := metadata[lastCommitMetadata]
	if len(last) != 16 || binary.BigEndian.Uint64(last) != lsn {
		return 0
	}
	return binary.BigEndian.Uint64(last[8:])
}

func (s *SingleFileStore) fileTime() time.Time {
	information, err := s.f.Stat()
	if err != nil {
		return time.Now()
	}
	return information.ModTime()
}

// changesOf returns what belongs into the log of a file.
func changesOf(frames []singleFrame) []LogRecord {
	var all []LogRecord
	for _, frame := range frames {
		switch frame.kind {
		case singleMutationKind, singleChangeCommitKind, singleMetadataKind:
			all = append(all, LogRecord{LSN: frame.lsn, kind: frame.kind, payload: frame.payload})
		case singleReplicatedKind:
			if _, changes, err := decodeReplicated(frame.payload); err == nil {
				for _, c := range changes {
					all = append(all, LogRecord{LSN: c.lsn, kind: c.kind, payload: c.payload})
				}
			}
		}
	}
	return slices.DeleteFunc(all, LogRecord.isOfThisFile)
}

// isOfThisFile tells whether a record is metadata that another file of the same
// database does not need.
func (r LogRecord) isOfThisFile() bool {
	if r.kind != singleMetadataKind {
		return false
	}
	name, _, err := decodeSingleMetadata(r.payload)
	return err != nil || isMetadataOfFile(name)
}

func isMetadataOfFile(name string) bool {
	return strings.HasPrefix(name, "cluster/") || strings.HasPrefix(name, "log/") || name == removedChangesMetadata
}

var errOtherHistory = errors.New("storage: the log does not have the transactions of the database")

// load reads which segments there are, and completes the last one.
func (l *transactionLog) load(lsn uint64, changes []LogRecord, written time.Time) error {
	checksums := map[uint64]uint64{}
	for _, change := range changes {
		if change.kind != singleMetadataKind {
			checksums[change.LSN] = change.checksum()
		}
	}
	entries, err := os.ReadDir(l.directory) // sorted
	if err != nil {
		return err
	}
	metadata := map[string]string{} // as of the end of the log
	for _, entry := range entries {
		digits, found := strings.CutSuffix(entry.Name(), ".log")
		before, err := strconv.ParseUint(digits, 10, 64)
		if !found || err != nil {
			continue
		}
		segment := logSegment{before: before, last: before}
		if n := len(l.segments); n != 0 && l.segments[n-1].last != before {
			return errOtherHistory
		}
		data, err := os.ReadFile(l.file(segment))
		if err != nil {
			return err
		}
		records, size := readLog(data)
		for _, record := range records {
			if !record.follows(segment.last) {
				return errOtherHistory
			}
			if record.kind == singleMetadataKind {
				name, value, err := decodeSingleMetadata(record.payload)
				if err != nil {
					return err
				}
				metadata[name] = string(value)
				continue
			}
			if sum, known := checksums[record.LSN]; known && sum != record.checksum() {
				return errOtherHistory
			}
			segment.last, segment.time = record.LSN, record.Time
		}
		segment.size = int64(size)
		l.segments = append(l.segments, segment)
	}
	if len(l.segments) == 0 {
		return errOtherHistory
	}
	last := l.segments[len(l.segments)-1]
	l.segments = l.segments[:len(l.segments)-1]
	if err := l.open(last); err != nil {
		return err
	}
	if err := l.f.Truncate(last.size); err != nil {
		return err
	}
	end := last.last
	for _, change := range changes {
		if change.kind == singleMetadataKind {
			name, value, err := decodeSingleMetadata(change.payload)
			if known, there := metadata[name]; err != nil || change.LSN < end || there && known == string(value) {
				continue
			}
			metadata[name] = string(value)
		} else if change.LSN <= end {
			continue
		}
		change.Time = written
		if err := l.append(change); err != nil {
			return err
		}
	}
	if l.segments[len(l.segments)-1].last != lsn {
		return errOtherHistory
	}
	return nil
}

func checksumOf(kind byte, payload []byte) uint64 {
	return crc64.Update(crc64.Checksum([]byte{kind}, singleFileCRC), singleFileCRC, payload)
}

func (r LogRecord) checksum() uint64 { return checksumOf(r.kind, r.payload) }

// encode returns a record as in the file of a database, with the time before the
// payload.
func (r LogRecord) encode() []byte {
	payload := binary.BigEndian.AppendUint64(make([]byte, 0, 8+len(r.payload)), uint64(r.Time.UnixMilli())) // #nosec G115 -- the same bits
	return encodeSingleFrame(r.kind, r.LSN, append(payload, r.payload...))
}

// readLog returns the complete records at the beginning of data, and their size.
func readLog(data []byte) (records []LogRecord, size int) {
	for {
		rest := data[size:]
		if len(rest) < singleFrameHeader+8+singleFrameTrailer {
			return records, size
		}
		length := binary.BigEndian.Uint64(rest[9:])
		if length < 8 || length > uint64(len(rest)-singleFrameHeader-singleFrameTrailer) {
			return records, size
		}
		frame := rest[:singleFrameHeader+int(length)+singleFrameTrailer] // #nosec G115 -- below the length of rest
		if !validSingleFrame(frame) {
			return records, size
		}
		payload := frame[singleFrameHeader : len(frame)-singleFrameTrailer]
		records = append(records, LogRecord{
			LSN: binary.BigEndian.Uint64(frame[1:]), kind: frame[0], payload: payload[8:],
			Time: time.UnixMilli(int64(binary.BigEndian.Uint64(payload))), // #nosec G115 -- the same bits
		})
		size += len(frame)
	}
}

// ReadLog reads what LogAfter returns.
func ReadLog(data []byte) ([]LogRecord, error) {
	records, size := readLog(data)
	if size != len(data) {
		return nil, fmt.Errorf("storage: damaged log after %d bytes", size)
	}
	for i, record := range records {
		if i > 0 && !record.follows(records[i-1].LSN) {
			return nil, fmt.Errorf("storage: the log does not have the transaction %d", records[i-1].LSN+1)
		}
	}
	return records, nil
}

// follows tells whether a record can be the next one after the transaction lsn.
func (r LogRecord) follows(lsn uint64) bool {
	if r.kind == singleMetadataKind {
		return r.LSN == lsn
	}
	return r.LSN == lsn+1
}

func (l *transactionLog) append(record LogRecord) error {
	last := &l.segments[len(l.segments)-1]
	if !record.follows(last.last) {
		return errOtherHistory
	}
	limit := int64(defaultLogMax)
	if l.rotate != nil {
		limit = l.rotate()
	}
	if last.size >= limit && record.kind != singleMetadataKind {
		if err := l.f.Sync(); err != nil {
			return err
		}
		if err := l.open(logSegment{before: last.last, last: last.last}); err != nil {
			return err
		}
		last = &l.segments[len(l.segments)-1]
	}
	data := record.encode()
	if _, err := l.f.WriteAt(data, last.size); err != nil {
		return err
	}
	last.size += int64(len(data))
	if record.kind != singleMetadataKind {
		last.last, last.time = record.LSN, record.Time
	}
	return nil
}

// forget removes the oldest segments that are obsolete.
func (l *transactionLog) forget() {
	if l.obsolete == nil {
		return
	}
	newer := LogAmount{}
	first := len(l.segments) - 1 // is never obsolete
	for ; first > 0; first-- {
		segment, before := l.segments[first], l.segments[first-1]
		newer.Transactions += int64(segment.last - segment.before) // #nosec G115 -- a count
		newer.Bytes += segment.size
		newer.Age = time.Since(before.time)
		if l.obsolete(newer) {
			break
		}
	}
	// The metadata after the last transaction of a segment is in this segment.
	for _, segment := range l.segments[:max(first-1, 0)] {
		if os.Remove(l.file(segment)) != nil {
			return // and try again later
		}
		l.segments = l.segments[1:]
	}
}

// logLocked adds a change that the database has confirmed.
func (s *SingleFileStore) logLocked(c change) {
	record := LogRecord{LSN: c.lsn, Time: time.Now(), kind: c.kind, payload: c.payload}
	if c.kind != singleMetadataKind {
		s.lastChecksum = record.checksum()
	}
	if s.log != nil && !record.isOfThisFile() {
		s.endLogAfter(s.log.append(record))
	}
}

// syncLogLocked is necessary before a checkpoint, as the database then does not
// have the transactions any more.
func (s *SingleFileStore) syncLogLocked() {
	if s.log != nil {
		s.endLogAfter(s.log.f.Sync())
	}
	if s.log != nil {
		s.log.forget()
	}
}

// endLogAfter ends the log after an error. The next backup begins a new one.
func (s *SingleFileStore) endLogAfter(err error) {
	if err == nil {
		return
	}
	s.reportLog(err)
	s.log.close()
	s.log = nil
	s.reportLog(os.RemoveAll(logDirectory(s.path)))
}

// restartLogLocked is for a graph that does not come from a transaction.
func (s *SingleFileStore) restartLogLocked() {
	s.lastChecksum = lastCommit(s.metadata, s.lsn)
	if s.log == nil {
		return
	}
	s.log.close()
	log, err := s.newLog(s.historyLocked())
	s.reportLog(err)
	s.log = log
}

func (s *SingleFileStore) reportLog(err error) {
	if err != nil {
		slog.Warn("cannot keep transactions for differential backups", "database", s.path, "error", err)
	}
}

// ErrNoLog means that a differential backup is not possible.
var ErrNoLog = errors.New("the server does not have all transactions since the last backup")

// openedLog has the files with the changes after a position. They stay readable
// when a checkpoint removes them.
type openedLog struct {
	after Position
	files []*os.File
	sizes []int64
}

// openLogLocked opens the changes after a position, for read.
func (s *SingleFileStore) openLogLocked(position Position) (*openedLog, error) {
	if s.log == nil || position.ID != s.log.id || position.ID != s.historyLocked() || position.LSN > s.lsn ||
		position.LSN <= s.log.segments[0].before && position.LSN != s.log.first || position.LSN < s.log.first ||
		position.LSN == s.lsn && position.differs(s.lastChecksum) {
		return nil, ErrNoLog
	}
	log := &openedLog{after: position}
	for _, segment := range s.log.segments {
		if segment.last < position.LSN {
			continue
		}
		f, err := os.Open(s.log.file(segment))
		if err != nil {
			log.close()
			return nil, err
		}
		log.files, log.sizes = append(log.files, f), append(log.sizes, segment.size)
	}
	return log, nil
}

// differs tells whether the position is after another transaction than the one
// with this checksum. Each of them can be unknown.
func (p Position) differs(checksum uint64) bool {
	return p.Checksum != 0 && checksum != 0 && p.Checksum != checksum
}

// read returns the changes, for ReadLog. They can begin with metadata that the
// position has already.
func (l *openedLog) read() ([]byte, error) {
	defer l.close()
	var log []byte
	for i, f := range l.files {
		data := make([]byte, l.sizes[i])
		if _, err := io.ReadFull(f, data); err != nil {
			return nil, err
		}
		records, size := readLog(data)
		if size != len(data) {
			return nil, fmt.Errorf("storage: damaged log %s", f.Name())
		}
		offset := 0
		for _, record := range records {
			end := offset + singleFrameHeader + 8 + len(record.payload) + singleFrameTrailer
			if record.LSN == l.after.LSN && record.kind != singleMetadataKind && l.after.differs(record.checksum()) {
				return nil, ErrNoLog
			}
			if record.LSN > l.after.LSN || record.LSN == l.after.LSN && record.kind == singleMetadataKind {
				log = append(log, data[offset:end]...)
			}
			offset = end
		}
	}
	return log, nil
}

func (l *openedLog) close() {
	for _, f := range l.files {
		_ = f.Close()
	}
}
