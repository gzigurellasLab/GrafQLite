// Package wal implements a small, self-contained write-ahead log with append-only segments and
// torn-write-safe recovery. It is the durability backbone for turning validated in-memory graph
// mutations into durable commits: a transaction appends one LSN-tagged frame (its batch of
// mutations) and fsyncs it before publication; on startup, Recover replays every complete,
// checksum-valid frame in order and ignores a torn tail left by a crash.
package wal

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sort"
)

const (
	magic   = "WALG"
	header  = len(magic) + 8 /* lsn */ + 4 /* payload length */ // 16 bytes
	trailer = 4                            // crc32 over header+payload
)

// Frame is one committed log record: a monotonically increasing LSN plus an opaque payload (the
// caller's serialized mutation batch). The WAL itself does not interpret the payload, which keeps
// it decoupled from any particular graph schema and trivially testable.
type Frame struct {
	LSN     uint64
	Payload []byte
}

// FaultHooks are test-only failure points. Production callers should leave
// them nil; they make write/fsync/rotation failures reproducible without
// relying on host-specific permissions or disk exhaustion behavior.
type FaultHooks struct {
	BeforeWrite  func(lsn uint64, frame []byte) error
	BeforeSync   func(lsn uint64, frame []byte) error
	BeforeRotate func(sequence uint32) error
	BeforeOpen   func(sequence uint32) error
	// SyncDirectory replaces the fsync of a directory.
	SyncDirectory func(path string) error
	// AfterRotate runs after the old segment is closed and the new segment is
	// opened, but before the triggering frame is written. Tests use it to model
	// a process crash in the rotation window.
	AfterRotate func(oldSequence, newSequence uint32)
}

// Log appends frames to a directory of append-only segment files. A single writer is assumed (the
// engine's commit path); the log is safe for sequential use by one goroutine at a time.
type Log struct {
	dir        string
	maxSegment int64 // rotate once the current segment would exceed this many bytes
	seq        uint32
	f          *os.File
	offset     int64
	nameStored bool // the directories hold the name of f after a loss of power
	hooks      *FaultHooks

	unconfirmed bool // the file can have more than offset bytes, of a refused frame
}

// Open opens (or creates) a WAL rooted at dir, positioning the writer just past the last complete
// frame in the newest segment so new appends continue the log. maxSegmentBytes bounds how large a
// single segment grows before rotation; pass <=0 for a single unbounded segment.
func Open(dir string, maxSegmentBytes int64) (*Log, error) {
	return OpenWithHooks(dir, maxSegmentBytes, nil)
}

// OpenWithHooks is Open with deterministic test fault injection.
func OpenWithHooks(dir string, maxSegmentBytes int64, hooks *FaultHooks) (*Log, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("wal: create dir: %w", err)
	}
	l := &Log{dir: dir, maxSegment: maxSegmentBytes, hooks: hooks}

	segs, err := segmentFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(segs) == 0 {
		seq := uint32(1)
		f, off, err := l.openSegment(seq)
		if err != nil {
			return nil, err
		}
		l.seq, l.f, l.offset = seq, f, off
		return l, nil
	}

	newest := segs[len(segs)-1]
	seq, err := parseSeq(newest)
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, newest), os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("wal: open newest segment %q: %w", newest, err)
	}
	l.seq = seq
	l.f = f
	l.offset, _ = endOfLastCompleteFrame(f) // a torn tail is fine; resume after the last good frame
	if info, statErr := f.Stat(); statErr != nil {
		_ = f.Close()
		return nil, fmt.Errorf("wal: stat newest segment %q: %w", newest, statErr)
	} else if l.offset < info.Size() {
		// Remove bytes from the interrupted append before accepting another
		// frame. Otherwise a shorter retry can leave stale bytes after the new
		// frame and make the next recovery look corrupt.
		if err := f.Truncate(l.offset); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("wal: truncate torn tail in %q: %w", newest, err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("wal: fsync torn-tail truncation in %q: %w", newest, err)
		}
	}
	return l, nil
}

func (l *Log) openSegment(seq uint32) (*os.File, int64, error) {
	if l.hooks != nil && l.hooks.BeforeOpen != nil {
		if err := l.hooks.BeforeOpen(seq); err != nil {
			return nil, 0, fmt.Errorf("wal: open segment %d: %w", seq, err)
		}
	}
	path := segmentPath(l.dir, seq)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, 0, fmt.Errorf("wal: open segment %d: %w", seq, err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close() //nolint:errcheck
		return nil, 0, err
	}
	l.nameStored, l.unconfirmed = false, false
	return f, info.Size(), nil
}

// Append writes one frame (lsn + payload) to the log and fsyncs it, making the record durable. It
// rotates to a fresh segment first if adding this frame would push the current one past its limit.
func (l *Log) Append(lsn uint64, payload []byte) error {
	frame := encodeFrame(lsn, payload)

	if l.unconfirmed {
		if err := l.truncate(); err != nil {
			return fmt.Errorf("wal: remove a refused frame: %w", err)
		}
	}
	if l.maxSegment > 0 && l.offset+int64(len(frame)) > l.maxSegment && l.offset > 0 {
		if err := l.rotate(); err != nil {
			return err
		}
	}
	start := l.offset
	rollback := func(cause error) error {
		l.offset = start
		if err := l.truncate(); err != nil {
			return fmt.Errorf("%w; rollback failed: %v", cause, err)
		}
		return cause
	}
	if l.hooks != nil && l.hooks.BeforeWrite != nil {
		if err := l.hooks.BeforeWrite(lsn, frame); err != nil {
			return fmt.Errorf("wal: write frame %d: %w", lsn, err)
		}
	}

	l.unconfirmed = true
	if _, err := l.f.WriteAt(frame, l.offset); err != nil {
		return rollback(fmt.Errorf("wal: write frame %d: %w", lsn, err))
	}
	l.offset += int64(len(frame))
	if l.hooks != nil && l.hooks.BeforeSync != nil {
		if err := l.hooks.BeforeSync(lsn, frame); err != nil {
			return rollback(fmt.Errorf("wal: fsync frame %d: %w", lsn, err))
		}
	}
	if err := l.f.Sync(); err != nil {
		return rollback(fmt.Errorf("wal: fsync frame %d: %w", lsn, err))
	}
	if !l.nameStored {
		for _, dir := range []string{l.dir, filepath.Dir(l.dir)} {
			if err := l.syncDirectory(dir); err != nil {
				return rollback(err)
			}
		}
		l.nameStored = true
	}
	l.unconfirmed = false
	return nil
}

// truncate removes what is behind the last confirmed frame.
func (l *Log) truncate() error {
	if err := l.f.Truncate(l.offset); err != nil {
		return err
	}
	if err := l.f.Sync(); err != nil {
		return err
	}
	l.unconfirmed = false
	return nil
}

func (l *Log) syncDirectory(path string) error {
	if l.hooks != nil && l.hooks.SyncDirectory != nil {
		return l.hooks.SyncDirectory(path)
	}
	return syncDirectory(path)
}

// rotate closes the current segment and starts a new one.
func (l *Log) rotate() error {
	if l.hooks != nil && l.hooks.BeforeRotate != nil {
		if err := l.hooks.BeforeRotate(l.seq); err != nil {
			return fmt.Errorf("wal: rotate segment %d: %w", l.seq, err)
		}
	}
	if err := l.f.Sync(); err != nil { //nolint:errcheck
		return fmt.Errorf("wal: fsync before rotation: %w", err)
	}
	oldSeq := l.seq
	oldOffset := l.offset
	oldPath := segmentPath(l.dir, oldSeq)
	if err := l.f.Close(); err != nil { //nolint:errcheck
		return fmt.Errorf("wal: close segment %d: %w", l.seq, err)
	}
	newSeq := oldSeq + 1
	f, off, err := l.openSegment(newSeq)
	if err != nil {
		// Rotation must not strand the writer after the old durable segment has
		// been closed. Reopen it at its known complete-frame boundary so a
		// transient ENOSPC/open failure can be retried without losing data.
		old, reopenErr := os.OpenFile(oldPath, os.O_RDWR, 0o644)
		if reopenErr != nil {
			l.f = nil
			return fmt.Errorf("%w; reopen previous segment: %v", err, reopenErr)
		}
		l.seq, l.f, l.offset = oldSeq, old, oldOffset
		return err
	}
	l.seq, l.f, l.offset = newSeq, f, off
	if l.hooks != nil && l.hooks.AfterRotate != nil {
		l.hooks.AfterRotate(oldSeq, newSeq)
	}
	return nil
}

// RemoveSegmentsBelow drops segment files with a sequence number strictly less than seq. It is used
// by checkpointing: once the frames in older segments have been folded into a snapshot they can be
// deleted without affecting recovery of later transactions.
func (l *Log) RemoveSegmentsBelow(seq uint32) error {
	segs, err := segmentFiles(l.dir)
	if err != nil {
		return err
	}
	for _, name := range segs {
		sq, err := parseSeq(name)
		if err != nil || sq >= seq {
			continue
		}
		if err := os.Remove(filepath.Join(l.dir, name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("wal: remove segment %s: %w", name, err)
		}
	}
	return nil
}

// Restart makes one frame replace all frames before it. After a crash or a loss
// of power, Recover returns either the old frames, or the new one as the last
// one.
func (l *Log) Restart(lsn uint64, payload []byte) error {
	if err := l.rotate(); err != nil {
		return err
	}
	if err := l.Append(lsn, payload); err != nil {
		return err
	}
	return l.RemoveSegmentsBelow(l.seq)
}

// Reset discards every existing segment file and starts a fresh, empty log at the next sequence
// number. Checkpointing calls it after folding all committed state into a snapshot: recovery then
// reconstructs from the snapshot alone until new frames are appended. LSNs keep advancing because
// the caller controls them independently of segment sequence numbers.
func (l *Log) Reset() error {
	if l.f != nil {
		l.f.Close() //nolint:errcheck
		l.f = nil
	}
	segs, err := segmentFiles(l.dir)
	if err != nil {
		return err
	}
	for _, name := range segs {
		if err := os.Remove(filepath.Join(l.dir, name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("wal: remove segment %s during reset: %w", name, err)
		}
	}
	l.seq++
	f, off, err := l.openSegment(l.seq)
	if err != nil {
		return err
	}
	l.f, l.offset = f, off
	if err := l.syncDirectory(l.dir); err != nil {
		return err
	}
	l.nameStored = true
	return nil
}

func syncDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("wal: open directory for sync: %w", err)
	}
	syncErr := dir.Sync()
	closeErr := dir.Close()
	if syncErr != nil {
		return fmt.Errorf("wal: sync directory: %w", syncErr)
	}
	return closeErr
}

// Close flushes and closes the current segment.
func (l *Log) Close() error {
	if l.f == nil {
		return nil
	}
	err := l.f.Close() //nolint:errcheck
	l.f = nil
	return err
}

// Recover replays every complete, checksum-valid frame across all segments in the directory, in
// segment then offset order (which is LSN order for a correctly written log). A truncated tail is
// tolerated only in the newest segment because it is the expected crash window; CRC/magic
// corruption and malformed older segments fail closed instead of allowing later segments to be
// replayed without their prefix. An empty or missing directory yields an empty slice and no error.
func Recover(dir string) ([]Frame, error) {
	segs, err := segmentFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []Frame
	for index, name := range segs {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return nil, fmt.Errorf("wal: open segment %s during recovery: %w", name, err)
		}
		frames, _, readErr := readFramesRecoverable(f, index == len(segs)-1)
		closeErr := f.Close()
		if readErr != nil {
			return nil, fmt.Errorf("wal: recover segment %s: %w", name, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("wal: close segment %s during recovery: %w", name, closeErr)
		}
		out = append(out, frames...)
	}
	return out, nil
}

// RecoverStrict is the integrity-check variant of Recover. It reports malformed
// headers and checksum mismatches, including in the newest segment, while
// accepting only a physically truncated tail of that newest segment as the
// expected crash artifact.
func RecoverStrict(dir string) ([]Frame, error) {
	segs, err := segmentFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []Frame
	for index, name := range segs {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		frames, _, readErr := readFramesRecoverable(f, index == len(segs)-1)
		closeErr := f.Close()
		if readErr != nil {
			return nil, fmt.Errorf("wal: integrity %s: %w", name, readErr)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("wal: close %s during integrity scan: %w", name, closeErr)
		}
		out = append(out, frames...)
	}
	return out, nil
}

// encodeFrame lays a frame on the wire: magic, lsn, length, payload, then a CRC32 over everything
// before it. All integers are big-endian to match the rest of the storage layer.
func encodeFrame(lsn uint64, payload []byte) []byte {
	buf := make([]byte, 0, header+len(payload)+trailer)
	buf = append(buf, magic...)
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], lsn)
	buf = append(buf, tmp[:]...)
	binary.BigEndian.PutUint32(tmp[:4], uint32(len(payload)))
	buf = append(buf, tmp[:4]...)
	buf = append(buf, payload...)
	crc := crc32.ChecksumIEEE(buf)
	binary.BigEndian.PutUint32(tmp[:4], crc)
	return append(buf, tmp[:4]...)
}

// readFrames scans f from offset 0 with an explicit cursor, returning complete valid frames plus the
// file offset just past the last one. It stops at the first torn or corrupt frame; a truncated tail
// is the normal crash state and is not an error. The returned error is always nil (recovery is
// total over whatever is durably present).
func readFrames(f *os.File) ([]Frame, int64, error) {
	var out []Frame
	cursor := int64(0)
	size := fileSize(f)
	for cursor < size {
		hdr := make([]byte, header)
		if _, err := f.ReadAt(hdr, cursor); err != nil || !bytes.Equal(hdr[:len(magic)], magicBytes()) {
			break // short read or not a frame boundary: stop at the torn/corrupt point
		}
		length := int64(binary.BigEndian.Uint32(hdr[len(magic)+8 : len(magic)+12]))
		frameSize := int64(header) + length + int64(trailer)
		if length < 0 || cursor+frameSize > size {
			break // payload extends past the file: torn write
		}
		body := make([]byte, frameSize)
		copy(body[:header], hdr)
		if _, err := f.ReadAt(body[header:], cursor+int64(header)); err != nil {
			break
		}
		crcStored := binary.BigEndian.Uint32(body[frameSize-trailer:])
		crcCalc := crc32.ChecksumIEEE(body[:frameSize-trailer])
		if crcStored != crcCalc {
			break // checksum mismatch: corrupt frame; stop here
		}
		out = append(out, Frame{
			LSN:     binary.BigEndian.Uint64(hdr[len(magic) : len(magic)+8]),
			Payload: append([]byte(nil), body[int64(header):int64(header)+length]...),
		})
		cursor += frameSize
	}
	return out, cursor, nil
}

// readFramesRecoverable is the startup-recovery scanner. It differs from the
// permissive low-level scanner by distinguishing a short final write from a
// complete frame with invalid integrity data.
func readFramesRecoverable(f *os.File, allowTornTail bool) ([]Frame, int64, error) {
	var out []Frame
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := info.Size()
	var cursor int64
	for cursor < size {
		remaining := size - cursor
		if remaining < int64(header) {
			if allowTornTail {
				return out, cursor, cutOff(f, cursor, size)
			}
			return nil, cursor, fmt.Errorf("truncated header at offset %d", cursor)
		}
		hdr := make([]byte, header)
		if _, err := f.ReadAt(hdr, cursor); err != nil {
			return nil, cursor, fmt.Errorf("read header at offset %d: %w", cursor, err)
		}
		length := int64(binary.BigEndian.Uint32(hdr[len(magic)+8 : len(magic)+12]))
		frameSize := int64(header) + length + int64(trailer)
		lost := func() (bool, error) {
			if !allowTornTail {
				return false, nil
			}
			return LostWrite(f, cursor, int64(header), cursor+frameSize, size)
		}
		if !bytes.Equal(hdr[:len(magic)], magicBytes()) {
			if lost, err := lost(); err != nil {
				return nil, cursor, err
			} else if lost {
				return out, cursor, cutOff(f, cursor, size)
			}
			return nil, cursor, fmt.Errorf("invalid magic at offset %d", cursor)
		}
		if cursor+frameSize > size {
			if allowTornTail {
				return out, cursor, cutOff(f, cursor, size)
			}
			return nil, cursor, fmt.Errorf("truncated frame at offset %d", cursor)
		}
		body := make([]byte, frameSize)
		copy(body[:header], hdr)
		if _, err := f.ReadAt(body[header:], cursor+int64(header)); err != nil {
			return nil, cursor, fmt.Errorf("read payload at offset %d: %w", cursor, err)
		}
		stored := binary.BigEndian.Uint32(body[frameSize-trailer:])
		calculated := crc32.ChecksumIEEE(body[:frameSize-trailer])
		if stored != calculated {
			if lost, err := lost(); err != nil {
				return nil, cursor, err
			} else if lost {
				return out, cursor, cutOff(f, cursor, size)
			}
			return nil, cursor, fmt.Errorf("checksum mismatch at offset %d", cursor)
		}
		out = append(out, Frame{
			LSN:     binary.BigEndian.Uint64(hdr[len(magic) : len(magic)+8]),
			Payload: append([]byte(nil), body[int64(header):int64(header)+length]...),
		})
		cursor += frameSize
	}
	return out, cursor, nil
}

// cutOff returns an error if a valid frame follows the bad one at offset.
// Nothing is written behind a frame that is not confirmed, so the bad one is
// then not a write that was cut off.
func cutOff(f *os.File, offset, size int64) error {
	rest := make([]byte, size-offset)
	if _, err := f.ReadAt(rest, offset); err != nil {
		return fmt.Errorf("read tail: %w", err)
	}
	for at := 1; ; at++ {
		next := bytes.Index(rest[at:], magicBytes())
		if next < 0 {
			return nil
		}
		at += next
		frame := rest[at:]
		if len(frame) < header+trailer {
			return nil
		}
		end := int64(header) + int64(binary.BigEndian.Uint32(frame[len(magic)+8:]))
		if end+trailer <= int64(len(frame)) && crc32.ChecksumIEEE(frame[:end]) == binary.BigEndian.Uint32(frame[end:]) {
			return fmt.Errorf("damaged frame at offset %d, before the valid one at %d", offset, offset+int64(at))
		}
	}
}

// endOfLastCompleteFrame returns the file offset just past the last complete valid frame.
func endOfLastCompleteFrame(f *os.File) (int64, error) {
	_, end, _ := readFrames(f) //nolint:errcheck
	return end, nil
}

// fileSize returns f's byte length, or 0 if it cannot be stat'd.
func fileSize(f *os.File) int64 {
	info, err := f.Stat() //nolint:errcheck
	if err != nil {
		return 0
	}
	return info.Size()
}

// magicBytes is the log frame magic as a []byte for comparison.
func magicBytes() []byte { return []byte(magic) }

// segmentFiles lists the WAL's segment files in ascending sequence order, ignoring non-segment files.
func segmentFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("wal: read dir: %w", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && len(e.Name()) > 4 && e.Name()[len(e.Name())-4:] == ".seg" {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool {
		si, ei := parseSeq(names[i])
		sj, ej := parseSeq(names[j])
		if (ei != nil) != (ej != nil) {
			return ej == nil // valid sequences sort before unparseable names
		}
		return si < sj
	})
	return names, nil
}

func segmentPath(dir string, seq uint32) string {
	return filepath.Join(dir, fmt.Sprintf("wal-%08d.seg", seq))
}

// parseSeq extracts the sequence number from a segment filename of the form wal-NNNNNNNN.seg.
func parseSeq(name string) (uint32, error) {
	base := name[:len(name)-4] // strip ".seg"
	if len(base) < 9 || base[:4] != "wal-" {
		return 0, fmt.Errorf("wal: not a segment filename: %q", name)
	}
	var seq uint32
	for i := 4; i < len(base); i++ {
		c := base[i]
		if c < '0' || c > '9' {
			return 0, fmt.Errorf("wal: bad sequence digits in %q", name)
		}
		seq = seq*10 + uint32(c-'0')
	}
	return seq, nil
}
