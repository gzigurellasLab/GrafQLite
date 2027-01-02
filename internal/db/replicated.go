package db

import (
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// Replicated tells whether the file of the database belongs to a cluster.
func (d *DB) Replicated() bool {
	file, ok := d.ds.(*storage.SingleFileStore)
	return ok && file.Replicated()
}

// View returns the graph as it is now. Nobody may change it.
func (d *DB) View() *graph.Graph {
	_, snapshot := d.ds.Snapshot()
	return snapshot
}
