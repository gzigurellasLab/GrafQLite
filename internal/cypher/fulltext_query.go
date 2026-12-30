package cypher

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/fulltext"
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

// nodes returns the nodes that the query finds and their scores.
func (q fulltextQuery) nodes(tx *Tx) ([][]any, error) {
	return findTexts(tx, q, tx.Nodes(), func(node *graph.Node) (uint64, graph.Properties, bool) {
		return node.ID, node.Props, !node.Deleted && nodeHasAnyLabel(node, q.index.Labels)
	})
}

// relationships returns the relationships that the query finds and their
// scores.
func (q fulltextQuery) relationships(tx *Tx) ([][]any, error) {
	return findTexts(tx, q, tx.Rels(), func(rel *graph.Relationship) (uint64, graph.Properties, bool) {
		return rel.ID, rel.Props, !rel.Deleted && slices.Contains(q.index.RelationshipTypes, rel.Type)
	})
}

// findTexts finds entities by the texts in their properties. The function
// read returns the id and the properties of one, and whether it is indexed.
func findTexts[E any](tx *Tx, query fulltextQuery, all []E, read func(E) (uint64, graph.Properties, bool)) ([][]any, error) {
	id := func(entity E) uint64 {
		id, _, _ := read(entity)
		return id
	}
	all = slices.SortedFunc(slices.Values(all), func(a, b E) int { return cmp.Compare(id(a), id(b)) })
	index := fulltext.NewIndex(query.index.Analyzer, query.index.Properties)
	var indexed []E
	for _, entity := range all {
		if err := tx.CheckCancelled(); err != nil {
			return nil, err
		}
		_, properties, included := read(entity)
		if included && index.Add(func(name string) any { return properties[name] }) {
			indexed = append(indexed, entity)
		}
	}
	hits := index.Search(fulltext.AnyTerm(query.text, query.analyzer, query.index.Properties))
	hits = hits[min(query.skip, len(hits)):]
	if query.limit >= 0 {
		hits = hits[:min(query.limit, len(hits))]
	}
	rows := make([][]any, len(hits))
	for i, hit := range hits {
		rows[i] = []any{indexed[hit.Document], hit.Score}
	}
	return rows, nil
}

func checkAnalyzer(name string) *IndexError {
	if fulltext.IsAnalyzer(name) {
		return nil
	}
	return &IndexError{argumentErrorCode, "No such full-text analyzer: '" + name + "'.",
		gqlstatus.New("22G03").Because("22N27", name, "analyzer name", strings.Join(fulltext.AnalyzerNames(), ", "))}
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
