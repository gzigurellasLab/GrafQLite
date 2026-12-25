package cypher

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"sort"
	"strings"
)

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
			if len(args) < 2 || len(args) > 3 {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: expected index name and query")
			}
			indexName, ok := args[0].(string)
			if !ok || strings.TrimSpace(indexName) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: index name must be a non-empty string")
			}
			index, ok := tx.FulltextIndex(indexName)
			if !ok {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: index %q does not exist", indexName)
			}
			if index.EntityType == "RELATIONSHIP" {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: index %q is a relationship index", indexName)
			}
			query, ok := args[1].(string)
			if !ok || strings.TrimSpace(query) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: query must be a non-empty string")
			}
			skip, limit, analyzer, err := fulltextQueryOptions(args, index.Analyzer)
			if err != nil {
				return nil, err
			}
			terms := fulltextTermsForAnalyzer(query, analyzer)
			if len(terms) == 0 {
				return nil, nil
			}
			type hit struct {
				node  *graph.Node
				text  string
				score float64
			}
			hits := make([]hit, 0)
			corpus := make([]string, 0)
			for _, node := range tx.Nodes() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				if !nodeHasAnyLabel(node, index.Labels) {
					continue
				}
				text := ""
				for _, property := range index.Properties {
					value := node.Props[property]
					if s, ok := value.(string); ok {
						if analyzer == "keyword" {
							text += " " + strings.TrimSpace(s)
						} else {
							text += " " + strings.ToLower(s)
						}
					}
				}
				if text == "" {
					continue
				}
				corpus = append(corpus, text)
				text = fulltextTextForAnalyzer(text, analyzer)
				matched := 0
				if analyzer == "keyword" {
					if strings.EqualFold(strings.TrimSpace(text), strings.TrimSpace(query)) {
						matched = len(terms)
					}
				} else if fulltextUsesWhitespaceMatching(analyzer) {
					words := strings.Fields(text)
					for _, term := range terms {
						for _, word := range words {
							if word == term {
								matched++
								break
							}
						}
					}
				} else if fulltextUsesTokenMatching(analyzer) {
					words := fulltextTerms(text)
					for _, term := range terms {
						for _, word := range words {
							if word == term {
								matched++
								break
							}
						}
					}
				} else {
					for _, term := range terms {
						if strings.Contains(text, term) {
							matched++
						}
					}
				}
				if matched != 0 {
					hits = append(hits, hit{node: node, text: text})
				}
			}
			scores := make([]float64, len(hits))
			for i, hit := range hits {
				scores[i] = fulltextBM25Score(hit.text, terms, analyzer, corpus)
			}
			for i := range hits {
				hits[i].score = scores[i]
			}
			sort.SliceStable(hits, func(i, j int) bool {
				if hits[i].score != hits[j].score {
					return hits[i].score > hits[j].score
				}
				return hits[i].node.ID < hits[j].node.ID
			})
			start, end := fulltextWindow(len(hits), skip, limit)
			hits = hits[start:end]
			out := make([][]any, len(hits))
			for i, h := range hits {
				out[i] = []any{h.node, h.score}
			}
			return out, nil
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
			if len(args) < 2 || len(args) > 3 {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: expected index name and query")
			}
			name, ok := args[0].(string)
			if !ok || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: index name must be a non-empty string")
			}
			index, ok := tx.FulltextIndex(name)
			if !ok || index.EntityType != "RELATIONSHIP" {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: index %q does not exist", name)
			}
			query, ok := args[1].(string)
			if !ok || strings.TrimSpace(query) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: query must be a non-empty string")
			}
			skip, limit, analyzer, err := fulltextQueryOptions(args, index.Analyzer)
			if err != nil {
				return nil, err
			}
			terms := fulltextTermsForAnalyzer(query, analyzer)
			if len(terms) == 0 {
				return nil, nil
			}
			type hit struct {
				rel   *graph.Relationship
				text  string
				score float64
			}
			hits := make([]hit, 0)
			corpus := make([]string, 0)
			for _, rel := range tx.Rels() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				if rel.Deleted || !containsString(index.RelationshipTypes, rel.Type) {
					continue
				}
				text := fulltextPropertyText(rel.Props, index.Properties)
				if text == "" {
					continue
				}
				corpus = append(corpus, text)
				matched := fulltextMatchedTerms(text, query, terms, analyzer)
				if matched != 0 {
					hits = append(hits, hit{rel: rel, text: text})
				}
			}
			scores := make([]float64, len(hits))
			for i, hit := range hits {
				scores[i] = fulltextBM25Score(hit.text, terms, analyzer, corpus)
			}
			for i := range hits {
				hits[i].score = scores[i]
			}
			sort.SliceStable(hits, func(i, j int) bool {
				if hits[i].score != hits[j].score {
					return hits[i].score > hits[j].score
				}
				return hits[i].rel.ID < hits[j].rel.ID
			})
			start, end := fulltextWindow(len(hits), skip, limit)
			hits = hits[start:end]
			out := make([][]any, len(hits))
			for i, h := range hits {
				out[i] = []any{h.rel, h.score}
			}
			return out, nil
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
			rows := make([][]any, 0, len(fulltextAnalyzerNames))
			for _, name := range fulltextAnalyzerNames {
				stopwords := make([]any, 0)
				for _, word := range fulltextStopWordsForAnalyzer(name) {
					stopwords = append(stopwords, word)
				}
				rows = append(rows, []any{name, "Neo4j-compatible full-text analyzer", stopwords})
			}
			return rows, nil
		},
	})

}
