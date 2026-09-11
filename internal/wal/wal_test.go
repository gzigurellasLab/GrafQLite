package wal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWALRoundTrip verifies frames appended to a fresh log are recovered in LSN order with intact
// payloads.
func TestWALRoundTrip(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 0) // single unbounded segment
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	payloads := []string{"alpha", "beta gamma", "", "δ-unicode"}
	for i, p := range payloads {
		if err := l.Append(uint64(i+1), []byte(p)); err != nil {
			t.Fatalf("Append %d: %v", i+1, err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	frames, err := Recover(dir)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(frames) != len(payloads) {
		t.Fatalf("got %d frames, want %d", len(frames), len(payloads))
	}
	for i, f := range frames {
		if f.LSN != uint64(i+1) || string(f.Payload) != payloads[i] {
			t.Fatalf("frame %d: LSN=%d payload=%q; want LSN=%d payload=%q", i, f.LSN, f.Payload, i+1, payloads[i])
		}
	}
}

// TestWALSegmentRotation verifies that a size-bounded log rotates across multiple segment files and
// recovery reassembles every frame in order regardless of which segment holds it.
func TestWALSegmentRotation(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 64) // force frequent rotation (frame overhead alone is ~20 bytes)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const n = 12
	for i := range n {
		p := strings.Repeat("x", 40) // large enough to push each append toward the limit
		if err := l.Append(uint64(i+1), []byte(p)); err != nil {
			t.Fatalf("Append %d: %v", i+1, err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	segs, _ := segmentFiles(dir)
	if len(segs) < 2 {
		t.Fatalf("expected multiple segments after rotation, got %d (%v)", len(segs), segs)
	}
	frames, err := Recover(dir)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(frames) != n {
		t.Fatalf("got %d frames across segments, want %d", len(frames), n)
	}
	for i, f := range frames {
		if f.LSN != uint64(i+1) || !bytes.Equal(f.Payload, []byte(strings.Repeat("x", 40))) {
			t.Fatalf("frame %d: LSN=%d len(payload)=%d; want LSN=%d len=40", i, f.LSN, len(f.Payload), i+1)
		}
	}
}

// TestWALTornTailRecovery verifies that truncating the newest segment mid-frame (simulating a crash
// during a write) makes recovery return only the complete frames before it.
func TestWALTornTailRecovery(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for i := 1; i <= 4; i++ { // non-zero start: explicit loop is clearer than a range offset
		if err := l.Append(uint64(i), []byte(strings.Repeat(string(rune('a'+i)), 20))); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	l.Close() //nolint:errcheck

	segs, _ := segmentFiles(dir)
	path := filepath.Join(dir, segs[len(segs)-1])
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read segment: %v", err)
	}
	// Cut off the last 5 bytes of the final frame so it becomes a torn tail.
	truncated := data[:len(data)-5]
	if err := os.WriteFile(path, truncated, 0o644); err != nil {
		t.Fatalf("truncate: %v", err)
	}

	frames, err := Recover(dir)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(frames) != 3 {
		t.Fatalf("expected the 3 complete frames (torn tail dropped), got %d", len(frames))
	}
	for i, f := range frames {
		if f.LSN != uint64(i+1) {
			t.Fatalf("frame order broken at %d: LSN=%d", i, f.LSN)
		}
	}
}

// TestWALCorruptCRC verifies that a checksum-invalid frame stops recovery there, discarding it and
// any frames after.
func TestWALCorruptCRC(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for i := 1; i <= 3; i++ { // non-zero start: explicit loop is clearer than a range offset
		if err := l.Append(uint64(i), []byte(strings.Repeat(string(rune('a'+i)), 20))); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
	l.Close() //nolint:errcheck

	segs, _ := segmentFiles(dir)
	path := filepath.Join(dir, segs[len(segs)-1])
	data, _ := os.ReadFile(path)
	// Flip a byte inside the first frame's payload to invalidate its checksum.
	data[header+5] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}

	frames, err := Recover(dir)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(frames) != 0 {
		t.Fatalf("expected recovery to stop at the corrupted first frame, got LSNs %v", lsnList(frames))
	}
}

// TestWALEmptyDir verifies recovery on a missing directory is not an error and yields no frames.
func TestWALEmptyDir(t *testing.T) {
	frames, err := Recover(filepath.Join(t.TempDir(), "does-not-exist"))
	if err != nil {
		t.Fatalf("Recover on missing dir should be nil-error, got %v", err)
	}
	if len(frames) != 0 {
		t.Fatalf("expected no frames from a missing dir, got %d", len(frames))
	}
}

// TestWALCheckpointDelete verifies RemoveSegmentsBelow deletes older segments while recovery still
// returns the surviving (newer) frames.
func TestWALCheckpointDelete(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 64) // rotate frequently so we get several segments
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	const n = 10
	for i := range n {
		if err := l.Append(uint64(i+1), []byte(strings.Repeat("y", 32))); err != nil {
			t.Fatalf("Append %d: %v", i+1, err)
		}
	}

	before, err := Recover(dir)
	if err != nil || len(before) == 0 {
		t.Fatalf("pre-checkpoint Recover: frames=%d err=%v", len(before), err)
	}
	segsBefore, _ := segmentFiles(dir)
	newestSeq, _ := parseSegLast(segsBefore)
	if err := l.RemoveSegmentsBelow(newestSeq); err != nil {
		t.Fatalf("RemoveSegmentsBelow: %v", err)
	}
	l.Close() //nolint:errcheck

	segsAfter, _ := segmentFiles(dir)
	if len(segsAfter) >= len(segsBefore) {
		t.Fatalf("expected fewer segments after checkpoint delete (%d before, %d after)", len(segsBefore), len(segsAfter))
	}
	after, err := Recover(dir)
	if err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if len(after) == 0 || len(after) >= len(before) {
		t.Fatalf("expected a non-empty proper subset of frames after checkpoint (%d before, %d after)", len(before), len(after))
	}
	// Surviving frames must be the tail (highest LSNs) of the pre-checkpoint log.
	for i := range after {
		if after[i].LSN != before[len(before)-len(after)+i].LSN {
			t.Fatalf("surviving frame %d has LSN %d, expected tail LSN %d", i, after[i].LSN, before[len(before)-len(after)+i].LSN)
		}
	}
}

func lsnList(frames []Frame) []uint64 {
	out := make([]uint64, len(frames))
	for i, f := range frames {
		out[i] = f.LSN
	}
	return out
}

// parseSegLast returns the sequence of the last (highest) segment in an ordered list.
func parseSegLast(names []string) (uint32, error) {
	if len(names) == 0 {
		return 0, nil
	}
	return parseSeq(names[len(names)-1])
}
