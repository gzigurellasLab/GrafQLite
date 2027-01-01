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
	text        fulltext.Query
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
	text, given := args[1].(string)
	if !given {
		return fail(javaNullPointer + "'queryString' must not be null")
	}
	parsed, err := fulltext.Parse(text, query.analyzer, index.Properties)
	if err != nil {
		return fail("java.lang.RuntimeException: " + unreadableQuery(text))
	}
	query.text = parsed
	return query, nil
}

// nodes returns the nodes that the query finds and their scores.
func (q fulltextQuery) nodes(tx *Tx) ([][]any, error) {
	return findTexts(tx, q, tx.g.DerivedNodeIndex, func(id uint64) (any, graph.Properties, bool) {
		node := tx.g.Node(id)
		if node == nil || node.Deleted || !nodeHasAnyLabel(node, q.index.Labels) {
			return nil, nil, false
		}
		return node, node.Props, true
	})
}

// relationships returns the relationships that the query finds and their
// scores.
func (q fulltextQuery) relationships(tx *Tx) ([][]any, error) {
	return findTexts(tx, q, tx.g.DerivedRelIndex, func(id uint64) (any, graph.Properties, bool) {
		rel := tx.g.Rel(id)
		if rel == nil || rel.Deleted || !slices.Contains(q.index.RelationshipTypes, rel.Type) {
			return nil, nil, false
		}
		return rel, rel.Props, true
	})
}

// deriveIndex keeps an index of the graph up to date and returns it.
type deriveIndex func(name string, update func(index any, changed []uint64) (any, error)) (any, error)

// findTexts finds entities by the texts in their properties. The function
// read returns an entity and its properties, and whether it is indexed.
func findTexts(tx *Tx, query fulltextQuery, derive deriveIndex, read func(id uint64) (any, graph.Properties, bool)) ([][]any, error) {
	of := query.index
	tx.g.IndexCatalog().CountReads(of.Name, 1)
	name := fmt.Sprintf("fulltext %q %q %q %q", of.Analyzer, of.Labels, of.RelationshipTypes, of.Properties)
	kept, err := derive(name, func(known any, changed []uint64) (any, error) {
		change := func(index *fulltext.Index) error {
			for _, id := range changed {
				if err := tx.CheckCancelled(); err != nil {
					return err
				}
				if _, properties, indexed := read(id); indexed {
					index.Set(id, func(name string) any { return properties[name] })
				} else {
					index.Remove(id)
				}
			}
			return nil
		}
		if known, _ := known.(*fulltext.Index); known != nil {
			return known.With(change)
		}
		index := fulltext.NewIndex(of.Analyzer, of.Properties)
		return index, change(index)
	})
	if err != nil {
		return nil, err
	}
	hits := kept.(*fulltext.Index).Search(query.text)
	end := len(hits)
	if query.limit >= 0 && query.limit < end-query.skip {
		end = query.skip + query.limit
	}
	hits = visibleHits(tx, hits, end, of.Properties, func(hit fulltext.Hit) any {
		entity, _, _ := read(hit.Document)
		return entity
	})
	hits = hits[min(query.skip, len(hits)):]
	rows := make([][]any, len(hits))
	for i, hit := range hits {
		entity, _, _ := read(hit.Document)
		rows[i] = []any{entity, hit.Score}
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

func unreadableQuery(text string) string {
	return "Could not parse the given fulltext search query: '" + text + "'."
}

// checkFulltextSearch checks the query of a SEARCH and its options.
func checkFulltextSearch(query, options any) error {
	settings, _ := options.(map[string]any)
	analyzer, isText := settings["analyzer"].(string)
	if isText {
		if unknown := checkAnalyzer(analyzer); unknown != nil {
			return unknown
		}
	}
	if text, isText := query.(string); isText {
		if _, err := fulltext.Parse(text, analyzer, nil); err != nil {
			return &IndexError{Code: argumentErrorCode, Message: unreadableQuery(text)}
		}
	}
	return nil
}
