package cypher

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const (
	argumentErrorCode    = "Neo.ClientError.Statement.ArgumentError"
	invalidArgumentsCode = "Neo.ClientError.General.InvalidArguments"
	indexNotFoundCode    = "Neo.ClientError.Schema.IndexNotFound"
	propertyNotFoundCode = "Neo.ClientError.Statement.PropertyNotFound"
	typeErrorCode        = "Neo.ClientError.Statement.TypeError"
)

// IndexError is an error of a query on an index, with the code that Neo4j
// gives it.
type IndexError struct {
	Code, Message string
	status        *gqlstatus.Status
}

func (e *IndexError) Error() string { return e.Message }

// GQLStatus returns the status of the error, or nil if it has none.
func (e *IndexError) GQLStatus() *gqlstatus.Status { return e.status }

// searchRead is a SEARCH as it is written.
type searchRead struct {
	clause *SearchClause
	entity string // what the MATCH binds: node, rel or nothing
}

// checkSearchedIndexes checks that each SEARCH names an index that it can use.
func checkSearchedIndexes(g *graph.Graph, query *Query, params Params) error {
	for _, at := range slices.Sorted(maps.Keys(query.searches)) {
		search := query.searches[at]
		name := search.clause.IndexName
		if parameter := search.clause.IndexNameParam; parameter != "" {
			given, isText := params[parameter].(string)
			if !isText { // running the query tells it
				continue
			}
			name = given
		}
		kind, entity := indexKind(g.IndexCatalog(), name)
		if kind == "" {
			status := gqlstatus.New("22N69", name)
			return &IndexError{indexNotFoundCode, status.Code + ": " + status.Message, status}
		}
		if wanted := strings.ToLower(search.clause.Kind); kind != wanted {
			status := gqlstatus.New("22NCG", name, wanted, kind)
			return &IndexError{argumentErrorCode, status.Code + ": " + status.Message, status}
		}
		bound := map[string]string{"node": "NODE", "rel": "RELATIONSHIP"}[search.entity]
		if bound != "" && bound != entity {
			status := gqlstatus.New("22G03").Because("22N01", fmt.Sprintf("`%s`", search.clause.Binding), entity, bound)
			return &IndexError{typeErrorCode, status.Cause.Code + ": " + status.Cause.Message, status}
		}
		if err := checkFilteredProperties(g.IndexCatalog(), search.clause); err != nil {
			return err
		}
	}
	return nil
}

// checkFilteredProperties checks that the vector index has the properties that
// the filter of a SEARCH compares.
func checkFilteredProperties(catalog *graph.IndexCatalog, search *SearchClause) error {
	if search.Where == nil {
		return nil
	}
	var missing string
	index, _ := catalog.Vector(search.IndexName)
	walk(search.Where, func(expr Expr) bool {
		if property, ok := searchProperty(expr, search.Binding); ok && missing == "" && !slices.Contains(index.FilterProperties, property) {
			missing = property
		}
		return missing == ""
	})
	if missing == "" {
		return nil
	}
	status := gqlstatus.New("22ND3", missing, index.Name)
	return &IndexError{propertyNotFoundCode, status.Code + ": " + status.Message, status}
}

// indexKind returns the type of an index, in lower case, and the entities that
// it has. Without the index both are empty.
func indexKind(catalog *graph.IndexCatalog, name string) (kind, entity string) {
	if catalog == nil {
		return "", ""
	}
	if index, found := catalog.Vector(name); found {
		kind, entity = "vector", index.EntityType
	} else if index, found := catalog.Fulltext(name); found {
		kind, entity = "fulltext", index.EntityType
	} else if index, found := catalog.PropertyIndexNamed(name); found {
		kind, entity = strings.ToLower(index.Type), index.EntityType
	}
	if kind != "" && entity == "" {
		entity = "NODE"
	}
	return kind, entity
}
