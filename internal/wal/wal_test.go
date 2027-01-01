package wal

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWALInjectedSyncFailureRollsBackFrame(t *testing.T) {
	dir := t.TempDir()
	fail := true
	l, err := OpenWithHooks(dir, 0, &FaultHooks{BeforeSync: func(uint64, []byte) error {
		if fail {
			fail = false
			return errors.New("injected fsync failure")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(1, []byte("must-not-commit")); err == nil {
		t.Fatal("Append unexpectedly succeeded")
	}
	frames, err := Recover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 0 {
		t.Fatalf("failed append left %d recoverable frames", len(frames))
	}
	if err := l.Append(2, []byte("committed")); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
}

func TestWALInjectedWriteENOSPCRollsBackFrame(t *testing.T) {
	dir := t.TempDir()
	fail := true
	l, err := OpenWithHooks(dir, 0, &FaultHooks{BeforeWrite: func(uint64, []byte) error {
		if fail {
			fail = false
			return errors.New("injected ENOSPC")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(1, []byte("must-not-commit")); err == nil {
		t.Fatal("Append unexpectedly succeeded")
	}
	frames, err := Recover(dir)
	if err != nil || len(frames) != 0 {
		t.Fatalf("write failure left frames=%v err=%v", frames, err)
	}
	if err := l.Append(1, []byte("committed-after-retry")); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	frames, err = Recover(dir)
	if err != nil || len(frames) != 1 || frames[0].LSN != 1 || string(frames[0].Payload) != "committed-after-retry" {
		t.Fatalf("recovered frames=%v err=%v, want one retried frame", frames, err)
	}
}

func TestWALInjectedRotationFailureLeavesPriorSegmentsIntact(t *testing.T) {
	dir := t.TempDir()
	fail := true
	l, err := OpenWithHooks(dir, 32, &FaultHooks{BeforeRotate: func(uint32) error {
		if fail {
			fail = false
			return errors.New("injected rotation failure")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(1, bytes.Repeat([]byte("a"), 20)); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(2, bytes.Repeat([]byte("b"), 20)); err == nil {
		t.Fatal("rotation unexpectedly succeeded")
	}
	frames, err := Recover(dir)
	if err != nil || len(frames) != 1 {
		t.Fatalf("after injected rotation failure frames=%d err=%v, want one", len(frames), err)
	}
	if err := l.Append(2, bytes.Repeat([]byte("b"), 20)); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
}

func TestWALInjectedSegmentOpenFailureRestoresWriter(t *testing.T) {
	dir := t.TempDir()
	fail := true
	l, err := OpenWithHooks(dir, 32, &FaultHooks{BeforeOpen: func(sequence uint32) error {
		if sequence > 1 && fail {
			fail = false
			return errors.New("injected segment-open ENOSPC")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(1, bytes.Repeat([]byte("a"), 20)); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(2, bytes.Repeat([]byte("b"), 20)); err == nil {
		t.Fatal("segment open unexpectedly succeeded")
	}
	frames, err := Recover(dir)
	if err != nil || len(frames) != 1 || frames[0].LSN != 1 {
		t.Fatalf("after segment-open failure frames=%v err=%v, want only LSN 1", frames, err)
	}
	if err := l.Append(2, bytes.Repeat([]byte("b"), 20)); err != nil {
		t.Fatalf("retry after segment-open failure: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	frames, err = Recover(dir)
	if err != nil || len(frames) != 2 || frames[1].LSN != 2 {
		t.Fatalf("recovered frames=%v err=%v, want LSNs 1,2", frames, err)
	}
}

func TestWALCrashHelperAfterRotation(t *testing.T) {
	if os.Getenv("GQLITE_WAL_ROTATION_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	l, err := OpenWithHooks(os.Getenv("GQLITE_WAL_ROTATION_DIR"), 32, &FaultHooks{
		AfterRotate: func(_, _ uint32) { os.Exit(77) },
	})
	if err != nil {
		os.Exit(70)
	}
	if err := l.Append(1, bytes.Repeat([]byte("a"), 20)); err != nil {
		os.Exit(71)
	}
	if err := l.Append(2, bytes.Repeat([]byte("b"), 20)); err != nil {
		os.Exit(72)
	}
	os.Exit(73)
}

func TestWALCrashAfterRotationRecoversPrefix(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestWALCrashHelperAfterRotation$")
	cmd.Env = append(os.Environ(),
		"GQLITE_WAL_ROTATION_CRASH_HELPER=1",
		"GQLITE_WAL_ROTATION_DIR="+dir,
	)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 77 {
		t.Fatalf("rotation crash helper exit = %v, want status 77", err)
	}

	frames, err := Recover(dir)
	if err != nil {
		t.Fatalf("recover after rotation crash: %v", err)
	}
	if len(frames) != 1 || frames[0].LSN != 1 || string(frames[0].Payload) != string(bytes.Repeat([]byte("a"), 20)) {
		t.Fatalf("recovered frames=%v, want only durable pre-rotation frame", frames)
	}

	l, err := Open(dir, 32)
	if err != nil {
		t.Fatalf("reopen after rotation crash: %v", err)
	}
	if err := l.Append(2, bytes.Repeat([]byte("b"), 20)); err != nil {
		l.Close() //nolint:errcheck
		t.Fatalf("append after rotation crash: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	frames, err = Recover(dir)
	if err != nil || len(frames) != 2 || frames[1].LSN != 2 {
		t.Fatalf("recovered frames after retry=%v err=%v, want LSNs 1,2", frames, err)
	}
}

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

func TestWALTornTailIsTruncatedBeforeRetry(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	first := bytes.Repeat([]byte("a"), 80)
	second := bytes.Repeat([]byte("b"), 80)
	if err := l.Append(1, first); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(2, second); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "wal-00000001.seg")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cut := len(encodeFrame(1, first)) + len(encodeFrame(2, second))/2
	if err := os.WriteFile(path, data[:cut], 0o644); err != nil {
		t.Fatal(err)
	}

	l, err = Open(dir, 0)
	if err != nil {
		t.Fatalf("reopen torn WAL: %v", err)
	}
	if err := l.Append(2, []byte("retry")); err != nil {
		t.Fatalf("append after torn-tail recovery: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	frames, err := Recover(dir)
	if err != nil {
		t.Fatalf("recover retried WAL: %v", err)
	}
	if len(frames) != 2 || frames[0].LSN != 1 || frames[1].LSN != 2 || string(frames[1].Payload) != "retry" {
		t.Fatalf("recovered frames=%v, want original frame plus retried frame", frames)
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

	if _, err := Recover(dir); err == nil {
		t.Fatal("expected recovery to fail closed on a checksum-corrupt frame")
	}
}

func TestWALCorruptOlderSegmentFailsClosed(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 64)
	if err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 4; i++ {
		if err := l.Append(i, bytes.Repeat([]byte("x"), 40)); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	segments, err := segmentFiles(dir)
	if err != nil || len(segments) < 2 {
		t.Fatalf("segments=%v err=%v, want multiple segments", segments, err)
	}
	path := filepath.Join(dir, segments[0])
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[header+1] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Recover(dir); err == nil {
		t.Fatal("expected recovery to fail closed on a corrupt older segment")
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

// parseSegLast returns the sequence of the last (highest) segment in an ordered list.
func parseSegLast(names []string) (uint32, error) {
	if len(names) == 0 {
		return 0, nil
	}
	return parseSeq(names[len(names)-1])
}

// A file whose name is not stored in its directory is gone after a loss of
// power, with everything in it. So the first frame of each file waits for that.
func TestFrameWaitsForTheNameOfItsFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wal")
	var synced []string
	fail := false
	l, err := OpenWithHooks(dir, 60, &FaultHooks{SyncDirectory: func(path string) error {
		if fail {
			return errors.New("injected")
		}
		synced = append(synced, filepath.Base(path))
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	appendFrame := func(lsn uint64, wantSynced int) {
		t.Helper()
		synced = nil
		if err := l.Append(lsn, make([]byte, 20)); err != nil {
			t.Fatal(err)
		}
		if len(synced) != wantSynced {
			t.Errorf("frame %d: synced %v, want %d directories", lsn, synced, wantSynced)
		}
	}
	fail = true
	if err := l.Append(1, make([]byte, 20)); err == nil {
		t.Fatal("a frame in a file without a stored name was confirmed")
	}
	fail = false
	if frames, err := Recover(dir); err != nil || len(frames) != 0 {
		t.Fatalf("the refused frame: %v, %v", frames, err)
	}
	appendFrame(1, 2) // the names of the file and of its directory
	appendFrame(2, 2) // in a new file
	if err := l.Reset(); err != nil {
		t.Fatal(err)
	}
	appendFrame(3, 0) // Reset has done it
	if frames, err := Recover(dir); err != nil || len(frames) != 1 {
		t.Fatalf("%v, %v", frames, err)
	}
}

// A frame that was refused and could not be removed is removed before the next.
func TestRefusedFrameIsRemovedBeforeTheNext(t *testing.T) {
	dir := t.TempDir()
	fail := true
	var l *Log
	l, err := OpenWithHooks(dir, 200, &FaultHooks{BeforeSync: func(uint64, []byte) error {
		if !fail {
			return nil
		}
		// The disk refuses everything from now on.
		file := l.f
		readOnly, err := os.Open(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close(); readOnly.Close() })
		l.f = readOnly
		return errors.New("injected")
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(1, make([]byte, 150)); err == nil {
		t.Fatal("no error")
	}
	if err := l.Append(1, []byte("behind")); err == nil {
		t.Fatal("a frame was written behind a refused one")
	}
	fail = false
	if l.f, err = os.OpenFile(l.f.Name(), os.O_RDWR, 0); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for lsn, payload := range [][]byte{[]byte("small"), make([]byte, 180)} { // the second starts a new file
		if err := l.Append(uint64(lsn+1), payload); err != nil {
			t.Fatal(err)
		}
	}
	frames, err := RecoverStrict(dir)
	if err != nil || len(frames) != 2 || string(frames[0].Payload) != "small" {
		t.Fatalf("%d frames, %v", len(frames), err)
	}
}
