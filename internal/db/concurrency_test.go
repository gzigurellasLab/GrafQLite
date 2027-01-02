package db

import (
	"path/filepath"
	"sync"
	"testing"
)

// TestMVCCSnapshotIsolation verifies that a snapshot captured via Begin() is frozen: writes committed after
// the capture are invisible to it, while fresh reads observe them. The snapshot also carries its commit LSN.
func TestMVCCSnapshotIsolation(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	for i := 0; i < 3; i++ { // seed three nodes
		if _, err := d.Query(`CREATE (:P)`); err != nil {
			t.Fatal(err)
		}
	}

	snap := d.Begin() // capture a consistent MVCC snapshot
	if got := snap.g.NodeCount(); got != 3 {
		t.Fatalf("snapshot sees %d nodes, want 3", got)
	}
	_ = snap.g.NodeIDsByLabelProp("P", "missing", "x") // exercise an index read on the frozen version

	// A write lands after Begin(): invisible to the snapshot, visible to a fresh read.
	if _, err := d.Query(`CREATE (:P)`); err != nil {
		t.Fatal(err)
	}
	if got := snap.g.NodeCount(); got != 3 {
		t.Fatalf("snapshot changed after a later write: %d nodes (want frozen at 3)", got)
	}
	if got := d.Stats().Nodes; got != 4 {
		t.Fatalf("fresh read should see 4 nodes, saw %d", got)
	}
	if snap.CommitID() == 0 {
		t.Fatal("snapshot should carry a nonzero commit LSN")
	}
}

// TestConcurrentReadersWriters hammers the DB with many concurrent readers while a single writer creates
// nodes. Under -race it verifies there are no data races; the monotonic-count assertion verifies each read
// observes one consistent MVCC version (counts never go backwards).
func TestConcurrentReadersWriters(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	const readerIters = 150
	const writerAdds = 40
	var wg sync.WaitGroup

	for range 8 { // eight concurrent readers (range over int, Go 1.22+)
		wg.Add(1)
		go func() {
			defer wg.Done()
			prev := int64(-1)
			for range readerIters {
				res, err := d.Query(`MATCH (n:P) RETURN count(*) AS c`)
				if err != nil {
					t.Errorf("reader: %v", err)
					return
				}
				c, ok := res.Rows[0][0].(int64)
				if !ok {
					t.Errorf("reader: unexpected row type %+v", res.Rows)
					return
				}
				if prev >= 0 && c < prev {
					t.Errorf("read count went backwards %d -> %d (torn snapshot)", prev, c)
					return
				}
				prev = c
			}
		}()
	}

	wg.Add(1)
	go func() { // one writer creating nodes throughout the read storm
		defer wg.Done()
		for range writerAdds {
			if _, err := d.Query(`CREATE (:P)`); err != nil {
				t.Errorf("writer: %v", err)
				return
			}
		}
	}()

	wg.Wait()

	if got := d.Stats().Nodes; got != writerAdds {
		t.Fatalf("final node count = %d, want %d (all creates committed)", got, writerAdds)
	}
}

func openTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { d.Close() }) //nolint:errcheck
	return d
}
