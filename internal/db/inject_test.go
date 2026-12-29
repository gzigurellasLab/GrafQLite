package db

import (
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// markerEngine embeds the in-memory engine so it reuses all logic, but is a distinct concrete type so we can verify a
// custom StorageEngine was actually injected rather than silently falling back to the default.
type markerEngine struct {
	*graph.InMemoryStorage
}

func TestOpenWithInjectsCustomEngine(t *testing.T) {
	var calls int64

	factory := func() graph.StorageEngine {
		atomic.AddInt64(&calls, 1)
		return &markerEngine{InMemoryStorage: graph.NewInMemory()}
	}

	d, err := OpenWith(filepath.Join(t.TempDir(), "inj.db"), factory)
	if err != nil {
		t.Fatalf("OpenWith: %v", err)
	}
	defer d.Close()

	if got := atomic.LoadInt64(&calls); got == 0 {
		t.Fatal("injected engine factory was never invoked; the injection seam is not wired")
	}

	// Before any write, the committed graph must be backed by exactly the custom engine we injected.
	eng := d.ds.Graph().Engine()
	if _, ok := eng.(*markerEngine); !ok {
		t.Fatalf("live graph not backed by the injected engine before first write; got %T", eng)
	}

	// The injected-backed store must still behave identically end to end (write then read).
	if _, err := d.Query(`CREATE (a:Person {name:"Alice"})`); err != nil {
		t.Fatalf("create via injected backend: %v", err)
	}
	res, err := d.Query(`MATCH (a:Person) RETURN a.name`)
	if err != nil {
		t.Fatalf("read via injected backend: %v", err)
	}
	if res.RowCount() != 1 || res.Rows[0][0] != "Alice" {
		t.Fatalf("unexpected result through injected engine: %+v", res.Rows)
	}
}
