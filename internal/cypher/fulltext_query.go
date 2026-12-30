package cypher

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// fulltextQuery is the query of a full-text index by a procedure.
type fulltextQuery struct {
	index       graph.FulltextIndex
	text        string
	skip, limit int // a negative limit is none
	analyzer    string
}

// readFulltextQuery checks the arguments of a procedure that queries the
// full-text indexes of nodes or of relationships.
func readFulltextQuery(tx *Tx, name, entity string, args []any) (fulltextQuery, error) {
	call := callOfIndexProcedure(name, tx)
	fail := func(exception string) (fulltextQuery, error) {
		return fulltextQuery{}, call.fail(exception, &IndexError{})
	}
	indexName, given := args[0].(string)
	index, found := tx.FulltextIndex(indexName)
	if !given || !found {
		if !given {
			indexName = "null"
		}
		return fail(javaIllegalArgument + "There is no such fulltext schema index: " + indexName)
	}
	if indexed := cmp.Or(index.EntityType, "NODE"); indexed != entity {
		tokens := index.Labels
		if indexed == "RELATIONSHIP" {
			tokens = index.RelationshipTypes
		}
		return fail(javaIllegalArgument + wrongIndexedEntity(indexName, "FULLTEXT", indexed, tokens, index.Properties))
	}
	query := fulltextQuery{index: index, limit: -1, analyzer: index.Analyzer}
	if len(args) > 2 {
		options, given := args[2].(map[string]any)
		if !given {
			return fail(javaNullPointer + "'options' must not be null")
		}
		if skip, isInteger := toInt64(options["skip"]); isInteger {
			if skip < 0 {
				return fail(fmt.Sprintf("java.lang.IllegalStateException: Skip argument cannot be negative: %d.", skip))
			}
			query.skip = int(skip)
		}
		if limit, isInteger := toInt64(options["limit"]); isInteger {
			if limit < 0 {
				return fail(fmt.Sprintf("java.lang.IllegalStateException: Limit argument cannot be negative: %d.", limit))
			}
			query.limit = int(limit)
		}
		if analyzer, isText := options["analyzer"].(string); isText {
			if unknown := checkAnalyzer(analyzer); unknown != nil {
				return fulltextQuery{}, call.fail("java.lang.RuntimeException: Could not create fulltext analyzer: "+analyzer+
					". Could not find service provider org.neo4j.graphdb.schema.AnalyzerProvider["+analyzer+"]", unknown)
			}
			query.analyzer = analyzer
		}
	}
	query.text, given = args[1].(string)
	if !given {
		return fail(javaNullPointer + "'queryString' must not be null")
	}
	if message := checkFulltextQuery(query.text); message != "" {
		return fail("java.lang.RuntimeException: " + message)
	}
	return query, nil
}

func checkAnalyzer(name string) *IndexError {
	if slices.Contains(fulltextAnalyzerNames, name) {
		return nil
	}
	return &IndexError{argumentErrorCode, "No such full-text analyzer: '" + name + "'.",
		gqlstatus.New("22G03").Because("22N27", name, "analyzer name", strings.Join(FulltextAnalyzers(), ", "))}
}

func checkFulltextQuery(text string) (message string) {
	if strings.TrimSpace(text) == "" {
		return "Could not parse the given fulltext search query: '" + text + "'."
	}
	return ""
}

// checkFulltextSearch checks the query of a SEARCH and its options.
func checkFulltextSearch(query, options any) error {
	settings, _ := options.(map[string]any)
	if analyzer, isText := settings["analyzer"].(string); isText {
		if unknown := checkAnalyzer(analyzer); unknown != nil {
			return unknown
		}
	}
	if text, isText := query.(string); isText {
		if message := checkFulltextQuery(text); message != "" {
			return &IndexError{Code: argumentErrorCode, Message: message}
		}
	}
	return nil
}
