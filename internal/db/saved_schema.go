package db

import "github.com/gzigurellasLab/GrafQLite/internal/graph"

// savedSchema is the schema that a store has.
type savedSchema struct {
	schemaState
	tokens   schemaTokens
	readOnly bool
}

func loadSchema(store schemaStore) (s savedSchema, err error) {
	for _, load := range []func() error{
		func() error { s.constraints, err = loadConstraintsFrom(store); return err },
		func() error { s.indexes, err = loadIndexesFrom(store); return err },
		func() error { s.lookupIndexes, err = loadLookupIndexesFrom(store); return err },
		func() error { s.fulltext, err = loadFulltextIndexesFrom(store); return err },
		func() error { s.vector, err = loadVectorIndexesFrom(store); return err },
		func() error { s.tokens, err = loadSchemaTokensFrom(store); return err },
		func() error { s.graphType, err = loadGraphTypeFrom(store); return err },
		func() error { s.migrations, err = loadAppliedMigrationsFrom(store); return err },
		func() error { s.readOnly, err = loadReadOnlyFrom(store); return err },
	} {
		if err := load(); err != nil {
			return s, err
		}
	}
	return s, nil
}

// catalog returns the indexes as queries use them.
func (s savedSchema) catalog() *graph.IndexCatalog {
	catalog := graph.NewIndexCatalog()
	catalog.SetPropertyIndexes(propertyIndexesForCatalog(s.indexes, s.constraints))
	for _, index := range s.fulltext {
		catalog.PutFulltext(index)
	}
	for _, index := range s.vector {
		catalog.PutVector(index)
	}
	catalog.ForgetCreated()
	return catalog
}
