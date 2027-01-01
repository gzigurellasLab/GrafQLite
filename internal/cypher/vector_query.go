package cypher

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const (
	javaIllegalArgument = "java.lang.IllegalArgumentException: "
	javaNullPointer     = "java.lang.NullPointerException: "
)

// indexProcedure is a call of a procedure that queries an index.
type indexProcedure struct {
	name     string
	cypher25 bool
}

func callOfIndexProcedure(name string, tx *Tx) indexProcedure {
	version, _ := tx.ContextValue(CypherVersionParam)
	return indexProcedure{name, version == "25"}
}

// fail returns the error of the call. Neo4j 5.26 has the same code for each,
// and shows the exception. Later versions have their own code and message.
func (p indexProcedure) fail(exception string, later *IndexError) error {
	status := later.status
	if status == nil {
		status = gqlstatus.New("52U00", p.name, exception)
	}
	if status.Code != "22N69" && status.Code != "52N16" {
		cause := status
		status = gqlstatus.New("52N37", p.name)
		status.Cause = cause
	}
	if p.cypher25 && later.Code != "" {
		return &IndexError{later.Code, later.Message, status}
	}
	return &IndexError{"Neo.ClientError.Procedure.ProcedureCallFailed", "Failed to invoke procedure `" + p.name + "`: Caused by: " + exception, status}
}

// exception returns an error that all versions show as an exception.
func (p indexProcedure) exception(text string) error { return p.fail(text, &IndexError{}) }

// notFinite returns the error for a vector with other values than numbers.
func (p indexProcedure) notFinite(message string, coordinates []any) error {
	text := ValueText(coordinates)
	return p.fail(javaIllegalArgument+message+". Provided: SequenceValueVectorCandidate[sequence="+text+"]",
		&IndexError{argumentErrorCode, message + ". Provided: " + text, gqlstatus.New("22NBG", OptionValueText(coordinates))})
}

// findIndex returns an error if the database has no index with the name.
func findIndex(tx *Tx, name any, procedure string) error {
	names, _ := tx.ContextValue("__gql.indexNames")
	indexes, _ := names.([]string)
	if name, _ := name.(string); slices.Contains(indexes, name) {
		return nil
	}
	text := "null"
	if name != nil {
		text = name.(string)
	}
	return &IndexError{indexNotFoundCode, "No such index '" + text + "'", gqlstatus.New("22N69", text).Because("52N02", procedure)}
}

// vectorQuery is the query of a vector index by a procedure.
type vectorQuery struct {
	index  graph.VectorIndex
	limit  int
	vector []float32
}

// readVectorQuery checks the arguments of a procedure that queries the vector
// indexes of nodes or of relationships.
func readVectorQuery(tx *Tx, name, entity string, args []any) (vectorQuery, error) {
	call := callOfIndexProcedure(name, tx)
	missing := func(argument string) error {
		message := "'" + argument + "' must not be null"
		return call.fail(javaNullPointer+message, &IndexError{argumentErrorCode, message, gqlstatus.New("22N06", argument)})
	}
	function := gqlstatus.New("22N38", strings.TrimPrefix(name, "db."))
	outOfRange := func(exception string, limit int64) error {
		function.Because("22N03", "numberOfNearestNeighbours", "INTEGER", 1, math.MaxInt32, limit)
		return call.fail(exception, &IndexError{argumentErrorCode, "'numberOfNearestNeighbours' must be between 1 and 2147483647 inclusively", function})
	}
	indexName, given := args[0].(string)
	if !given {
		return vectorQuery{}, missing("indexName")
	}
	limit, given := toInt64(args[1])
	switch {
	case !given:
		return vectorQuery{}, missing("numberOfNearestNeighbours")
	case limit < 1:
		return vectorQuery{}, outOfRange(javaIllegalArgument+"'numberOfNearestNeighbours' must be positive", limit)
	case limit > math.MaxInt32 && call.cypher25:
		return vectorQuery{}, outOfRange("", limit)
	case args[2] == nil:
		return vectorQuery{}, missing("query")
	}
	if _, isList := queriedCoordinates(args[2]); !isList {
		const message = "'query' must be a non-null numerical array"
		function.Because("22N01", OptionValueText(args[2]), "LIST<INTEGER | FLOAT> or VECTOR", valueTypeName(args[2]))
		return vectorQuery{}, call.fail(javaIllegalArgument+message, &IndexError{typeErrorCode, message, function})
	}
	index, found := tx.VectorIndex(indexName)
	if !found {
		return vectorQuery{}, call.fail(javaIllegalArgument+"There is no such vector schema index: "+indexName,
			&IndexError{indexNotFoundCode, "No such index '" + indexName + "'", gqlstatus.New("22N69", indexName).Because("52N02", name)})
	}
	if indexed := cmp.Or(index.EntityType, "NODE"); indexed != entity {
		message := wrongIndexedEntity(indexName, "VECTOR", indexed, vectorIndexTokens(index), []string{index.Property})
		status := gqlstatus.New("52N16").Because("52N36", indexName, "indexName", strings.TrimPrefix(name, "db."), "an index on "+strings.ToLower(entity)+"s")
		return vectorQuery{}, call.fail(javaIllegalArgument+message, &IndexError{argumentErrorCode, message, status})
	}
	vector, exception, invalid := checkQueryVector(index, args[2])
	if invalid != nil {
		return vectorQuery{}, call.fail(javaIllegalArgument+exception, invalid)
	}
	if limit > math.MaxInt32 {
		return vectorQuery{}, outOfRange("java.lang.ArithmeticException: integer overflow", limit)
	}
	tx.g.IndexCatalog().CountReads(indexName, 1)
	return vectorQuery{index, int(limit), vector}, nil
}

// wrongIndexedEntity is the message for an index on nodes that a query for
// relationships names, or the reverse.
func wrongIndexedEntity(name, kind, indexed string, tokens, properties []string) string {
	schema, wanted := "(:%s {%s})", "relationships"
	if indexed == "RELATIONSHIP" {
		schema, wanted = "()-[:%s {%s}]-()", "nodes"
	}
	schema = fmt.Sprintf(schema, strings.Join(tokens, "|"), strings.Join(properties, ", "))
	return fmt.Sprintf("The '%s' index (Index( name='%[1]s', type='%s', schema=%s )) is an index on %s, so it cannot be queried for %s.",
		name, kind, schema, indexed, wanted)
}

func vectorIndexTokens(index graph.VectorIndex) []string {
	if index.EntityType == "RELATIONSHIP" {
		return index.RelationshipTypes
	}
	return vectorIndexLabels(index)
}

// queriedCoordinates returns the items of a vector or a list.
func queriedCoordinates(value any) ([]any, bool) {
	if coordinates, isVector := vectorCoordinates(value); isVector {
		return coordinates, true
	}
	return cypherPredicateListItems(value)
}

// checkQueryVector returns the vector to compare with those of the index. If
// the index can not have such a vector, the result is the error, and the
// message of the exception in Neo4j 5.26.
func checkQueryVector(index graph.VectorIndex, value any) (vector []float32, exception string, invalid *IndexError) {
	coordinates, _ := queriedCoordinates(value)
	if index.Dimensions > 0 && len(coordinates) != index.Dimensions {
		return nil, fmt.Sprintf("Index query vector has %d dimensions, but indexed vectors have %d.", len(coordinates), index.Dimensions),
			&IndexError{typeErrorCode, fmt.Sprintf("Vector index '%s' has a configured dimensionality of %d, but the provided vector has dimension %d.", index.Name, index.Dimensions, len(coordinates)),
				gqlstatus.New("51N65", index.Name, index.Dimensions, len(coordinates))}
	}
	vector, finite := toFloat32Vec(value)
	var squares float64
	for _, coordinate := range vector {
		squares += float64(coordinate) * float64(coordinate)
	}
	finite = finite && !math.IsNaN(squares) && !math.IsInf(squares, 0)
	message := "Vector must only contain finite values"
	switch index.Similarity {
	case "euclidean", "l2", "inner_product":
	default:
		finite = finite && squares > 0
		message += ", and have positive and finite l2-norm"
	}
	if finite {
		return vector, "", nil
	}
	text := ValueText(coordinates)
	return nil, message + ". Provided: SequenceValueVectorCandidate[sequence=" + text + "]",
		&IndexError{argumentErrorCode, message + ". Provided: " + text, gqlstatus.New("22NBG", OptionValueText(coordinates))}
}
