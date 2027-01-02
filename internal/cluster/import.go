package cluster

import (
	"fmt"
	"log"
	"maps"
	"slices"

	"github.com/google/uuid"

	"github.com/gzigurellasLab/GrafQLite/internal/consensus"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// importStep is for tests, which stop between two steps.
var importStep = func(string) error { return nil }

// importStandalone makes the databases of a server on its own the first ones of
// a new cluster. It can go on after a stop at any point.
func importStandalone(root string, current *state, self db.ManagedServer) error {
	if current.Importing == nil && (current.Cluster != "" || current.Origin.Cluster != "" || !db.IsStandalone(root)) {
		return nil
	}
	written := false
	if current.Importing != nil {
		var err error
		if written, err = db.HasClusterCatalogs(root); err != nil {
			return err
		}
	}
	if !written {
		names, catalogs, err := db.ReadStandalone(root, self)
		if err != nil {
			return fmt.Errorf("%s has the databases of a server without a cluster: %w", root, err)
		}
		current.Importing, current.Copies = names, map[string]uint64{}
		for id := range names {
			current.Copies[id] = 1
		}
		// Any end is newer than that of a server without catalogs.
		current.Origin = origin{Cluster: uuid.NewString(), End: consensus.Position{Index: 1}}
		if err := current.save(root); err != nil {
			return err
		}
		if err := importStep("before the catalogs"); err != nil {
			return err
		}
		if err := db.WriteClusterCatalogs(root, catalogs); err != nil {
			return err
		}
	}
	if err := importStep("before the files"); err != nil {
		return err
	}
	for id, name := range current.Importing {
		if err := db.ImportCopy(root, name, id); err != nil {
			return err
		}
		if err := importStep("between the files"); err != nil {
			return err
		}
	}
	if err := importStep("before the end"); err != nil {
		return err
	}
	if err := db.PutStandaloneAside(root, slices.Collect(maps.Values(current.Importing))); err != nil {
		return err
	}
	log.Printf("cluster: a new cluster will begin with the %d databases of this server", len(current.Importing))
	current.Importing = nil
	return current.save(root)
}
