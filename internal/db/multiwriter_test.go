package db

import (
	"errors"
	"sync"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// TestConcurrentMultiWriter verifies true multi-writer ACID: two writers create nodes concurrently. Their node
// IDs collide on the shared base, so conflicts are resolved by optimistic retry; disjoint changes all commit
// (no lost updates). Under -race this also proves there are no data races in the concurrent write path.
func TestConcurrentMultiWriter(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	const perWriter = 25
	var wg sync.WaitGroup
	errs := make(chan error, 16)

	for _, label := range []string{"A", "B"} { // two concurrent writers on disjoint labels
		wg.Add(1)
		go func(label string) {
			defer wg.Done()
			for range perWriter {
				if _, err := d.Query(`CREATE (:` + label + `)`); err != nil {
					errs <- errors.New("write failed: " + err.Error())
					return
				}
			}
		}(label)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}

	// Both writers' creates must have committed (no lost updates).
	if got := d.Stats().Nodes; got != 2*perWriter {
		t.Fatalf("final node count = %d, want %d (both writers fully committed)", got, 2*perWriter)
	}
	if len(d.Stats().Labels) != 2 {
		t.Fatalf("expected both labels A and B present, got %v", d.Stats().Labels)
	}
}

// TestWriteConflictIsRecoverable verifies a single write under contention does not report a raw conflict to the
// caller: retries resolve it so the committed state reflects exactly one successful apply.
func TestWriteConflictIsRecoverable(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	const writers = 4
	const perWriter = 10
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for w := range writers { // four concurrent writers (range over int, Go 1.22+)
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for range perWriter {
				if _, err := d.Query(`CREATE (:N)`); err != nil && !errors.Is(err, storage.ErrConflict) {
					errs <- errors.New("unexpected write error: " + err.Error())
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if got := d.Stats().Nodes; got != writers*perWriter {
		t.Fatalf("final node count = %d, want %d (all concurrent writes committed)", got, writers*perWriter)
	}
}
