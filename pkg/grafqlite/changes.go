package grafqlite

import "github.com/gzigurellasLab/GrafQLite/internal/cypher"

// Changes counts what a query has changed, as the counters of a Neo4j driver.
type Changes struct {
	NodesCreated, NodesDeleted                 int64
	RelationshipsCreated, RelationshipsDeleted int64
	PropertiesSet                              int64
	LabelsAdded, LabelsRemoved                 int64
	IndexesAdded, IndexesRemoved               int64
	ConstraintsAdded, ConstraintsRemoved       int64
}

// Any reports whether the query has changed something.
func (c Changes) Any() bool { return c != Changes{} }

func changesOf(progress *cypher.QueryProgress) Changes {
	counts := progress.UpdateCounts()
	count := func(name string) int64 {
		value, _ := counts[name].(int64)
		return value
	}
	return Changes{
		NodesCreated: count("nodes-created"), NodesDeleted: count("nodes-deleted"),
		RelationshipsCreated: count("relationships-created"), RelationshipsDeleted: count("relationships-deleted"),
		PropertiesSet: count("properties-set"),
		LabelsAdded:   count("labels-added"), LabelsRemoved: count("labels-removed"),
		IndexesAdded: count("indexes-added"), IndexesRemoved: count("indexes-removed"),
		ConstraintsAdded: count("constraints-added"), ConstraintsRemoved: count("constraints-removed"),
	}
}
