package cypher

import "github.com/gzigurellasLab/GrafQLite/internal/fulltext"

// registerFulltextBuiltinsLocked registers the full-text built-ins. Caller holds procMu.
func registerFulltextBuiltinsLocked() {
	storeUnlocked(&Procedure{
		Name:          "db.index.fulltext.awaitEventuallyConsistentIndexRefresh",
		Description:   "Wait for the updates from recently committed transactions to be applied to any eventually-consistent full-text indexes.",
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			// GrafQLite applies graph mutations to its full-text query view
			// synchronously, so there is no refresh queue to wait for.
			if err := tx.CheckCancelled(); err != nil {
				return nil, err
			}
			return nil, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:        "db.index.fulltext.queryNodes",
		Description: "Query the given full-text index. Returns the matching nodes and their Lucene query score, ordered by score.\nValid _key: value_ pairs for the `options` map are:\n\n* 'skip' -- to skip the top N results.\n* 'limit' -- to limit the number of results returned.\n* 'analyzer' -- to use the specified analyzer as a search analyzer for this query.\n\nThe `options` map and any of the keys are optional.\nAn example of the `options` map: `{skip: 30, limit: 10, analyzer: 'whitespace'}`\n",
		Args: []ProcParam{
			{Name: "indexName", Type: "STRING", Description: "The name of the full-text index."},
			{Name: "queryString", Type: "STRING", Description: "The string to find approximate matches for."},
			{Name: "options", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "{skip :: INTEGER, limit :: INTEGER, analyzer :: STRING}"},
		},
		Outs: []ProcOut{
			{Name: "node", Type: "NODE", Description: "A node which contains a property similar to the query string."},
			{Name: "score", Type: "FLOAT", Description: "The score measuring how similar the node property is to the query string."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			query, err := readFulltextQuery(tx, "db.index.fulltext.queryNodes", "NODE", args)
			if err != nil {
				return nil, err
			}
			return query.nodes(tx)
		},
	})

	storeUnlocked(&Procedure{
		Name:        "db.index.fulltext.queryRelationships",
		Description: "Query the given full-text index. Returns the matching relationships and their Lucene query score, ordered by score.\nValid _key: value_ pairs for the `options` map are:\n\n* 'skip' -- to skip the top N results.\n* 'limit' -- to limit the number of results returned.\n* 'analyzer' -- to use the specified analyzer as a search analyzer for this query.\n\nThe `options` map and any of the keys are optional.\nAn example of the `options` map: `{skip: 30, limit: 10, analyzer: 'whitespace'}`\n",
		Args: []ProcParam{
			{Name: "indexName", Type: "STRING", Description: "The name of the full-text index."},
			{Name: "queryString", Type: "STRING", Description: "The string to find approximate matches for."},
			{Name: "options", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "{skip :: INTEGER, limit :: INTEGER, analyzer :: STRING}"},
		},
		Outs: []ProcOut{
			{Name: "relationship", Type: "RELATIONSHIP", Description: "A relationship which contains a property similar to the query string."},
			{Name: "score", Type: "FLOAT", Description: "The score measuring how similar the relationship property is to the query string."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			query, err := readFulltextQuery(tx, "db.index.fulltext.queryRelationships", "RELATIONSHIP", args)
			if err != nil {
				return nil, err
			}
			return query.relationships(tx)
		},
	})

	storeUnlocked(&Procedure{
		Name:        "db.index.fulltext.listAvailableAnalyzers",
		Description: "List the available analyzers that the full-text indexes can be configured with.",
		Outs: []ProcOut{
			{Name: "analyzer", Type: "STRING", Description: "The name of the analyzer."},
			{Name: "description", Type: "STRING", Description: "The  description of the analyzer."},
			{Name: "stopwords", Type: "LIST<STRING>", Description: "The stopwords used by the analyzer to tokenize strings."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			rows := [][]any{}
			for _, name := range fulltext.AnalyzerNames() {
				stopwords := make([]any, 0)
				for _, word := range fulltext.StopWords(name) {
					stopwords = append(stopwords, word)
				}
				rows = append(rows, []any{name, "Neo4j-compatible full-text analyzer", stopwords})
			}
			return rows, nil
		},
	})

}
