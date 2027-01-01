package wal

import "testing"

func TestRestartReplacesOlderFrames(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() //nolint:errcheck
	for _, step := range []error{l.Append(1, []byte("a")), l.Append(2, []byte("b")), l.Restart(3, []byte("c")), l.Append(4, []byte("d"))} {
		if step != nil {
			t.Fatal(step)
		}
	}
	frames, err := Recover(dir)
	if err != nil || len(frames) != 2 || string(frames[0].Payload) != "c" || string(frames[1].Payload) != "d" {
		t.Fatalf("frames = %v, %v", frames, err)
	}
}
