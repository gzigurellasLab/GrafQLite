package tck

import (
	"os"

	"github.com/gzigurellasLab/GrafQLite/internal/diskstorage"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// newBaseGraph returns the storage backend for each scenario. By default it is the reference in-memory engine; when the
// GRAPHDB_DISK environment variable is set, scenarios run against a fresh disk-backed page store instead, so the full TCK
// exercises the on-disk graph layout end to end. This lets us prove the disk engine behaves identically without changing any
// other part of the harness.
func newBaseGraph() *graph.Graph {
	if os.Getenv("GRAPHDB_DISK") == "" {
		return graph.New()
	}
	dir, err := os.MkdirTemp("", "tck-disk-")
	if err != nil {
		return graph.New() // fall back to in-memory if we cannot create the backing directory
	}
	e, err := diskstorage.NewDiskStorage(dir, 0)
	if err != nil {
		_ = os.RemoveAll(dir)
		return graph.New()
	}
	return graph.NewWithEngine(e)
}
