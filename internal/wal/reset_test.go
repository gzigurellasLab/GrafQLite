package wal

import (
	"bytes"
	"testing"
)

func TestWALResetSyncsAndStartsFreshLog(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Append(1, []byte("before-reset")); err != nil {
		t.Fatal(err)
	}
	if err := l.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := l.Append(2, []byte("after-reset")); err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	frames, err := Recover(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(frames) != 1 || frames[0].LSN != 2 || !bytes.Equal(frames[0].Payload, []byte("after-reset")) {
		t.Fatalf("frames after reset=%v, want only post-reset frame", frames)
	}
}
