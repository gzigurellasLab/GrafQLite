// Package wal implements a small, self-contained write-ahead log with append-only segments and
// torn-write-safe recovery. It is the durability backbone for turning in-memory graph mutations
// into durable commits: a transaction appends one LSN-tagged frame (its batch of mutations) to the
// log and fsyncs before applying them to memory; on startup, Recover replays every complete,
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

// Log appends frames to a directory of append-only segment files. A single writer is assumed (the
// engine's commit path); the log is safe for sequential use by one goroutine at a time.
type Log struct {
	dir        string
	maxSegment int64 // rotate once the current segment would exceed this many bytes
	seq        uint32
	f          *os.File
	offset     int64
}

// Open opens (or creates) a WAL rooted at dir, positioning the writer just past the last complete
// frame in the newest segment so new appends continue the log. maxSegmentBytes bounds how large a
// single segment grows before rotation; pass <=0 for a single unbounded segment.
func Open(dir string, maxSegmentBytes int64) (*Log, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("wal: create dir: %w", err)
	}
	l := &Log{dir: dir, maxSegment: maxSegmentBytes}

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
	l.offset, _ = endOfLastCompleteFrame(f) // a torn tail is fine; we resume after the last good frame
	return l, nil
}

func (l *Log) openSegment(seq uint32) (*os.File, int64, error) {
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
	return f, info.Size(), nil
}

// Append writes one frame (lsn + payload) to the log and fsyncs it, making the record durable. It
// rotates to a fresh segment first if adding this frame would push the current one past its limit.
func (l *Log) Append(lsn uint64, payload []byte) error {
	frame := encodeFrame(lsn, payload)

	if l.maxSegment > 0 && l.offset+int64(len(frame)) > l.maxSegment && l.offset > 0 {
		if err := l.rotate(); err != nil {
			return err
		}
	}

	if _, err := l.f.WriteAt(frame, l.offset); err != nil {
		return fmt.Errorf("wal: write frame %d: %w", lsn, err)
	}
	l.offset += int64(len(frame))
	if err := l.f.Sync(); err != nil {
		return fmt.Errorf("wal: fsync frame %d: %w", lsn, err)
	}
	return nil
}

// rotate closes the current segment and starts a new one.
func (l *Log) rotate() error {
	if err := l.f.Sync(); err != nil { //nolint:errcheck
		return fmt.Errorf("wal: fsync before rotation: %w", err)
	}
	if err := l.f.Close(); err != nil { //nolint:errcheck
		return fmt.Errorf("wal: close segment %d: %w", l.seq, err)
	}
	l.seq++
	f, off, err := l.openSegment(l.seq)
	if err != nil {
		return err
	}
	l.f, l.offset = f, off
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
	return nil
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
// segment then offset order (which is LSN order for a correctly written log). It stops at the first
// torn or corrupt frame within each segment, so a crash mid-write never surfaces garbage to the
// caller. An empty or missing directory yields an empty slice and no error.
func Recover(dir string) ([]Frame, error) {
	segs, err := segmentFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []Frame
	for _, name := range segs {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			continue // a vanished segment is not an error during recovery
		}
		frames, _, _ := readFrames(f) //nolint:errcheck // torn tails are expected and ignored
		out = append(out, frames...)
		f.Close() //nolint:errcheck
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
