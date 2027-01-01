package cypher

import (
	"errors"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const severalGraphsText = "Multiple graphs in the same query not allowed here. This feature is only available on composite databases.\nAttempted to access graph "

// GraphNotFoundError is the error about a database that does not exist, or that
// the user cannot see.
type GraphNotFoundError struct {
	Name       string
	inSubquery bool // Neo4j has another text there
}

func (e *GraphNotFoundError) Error() string {
	if e.inSubquery {
		return "Database " + e.Name + " not found"
	}
	return "Graph not found: " + e.Name
}

func (e *GraphNotFoundError) GQLStatus() *gqlstatus.Status {
	return gqlstatus.New("42001").Because("42N00", e.Name)
}

func severalGraphs(name string) error { return errorAt(0, "42NA5", nil, severalGraphsText+name) }

// UsesSeveralGraphs reports whether an error says that the parts of a query
// use different graphs.
func UsesSeveralGraphs(err error) bool {
	var placed *placedError
	return errors.As(err, &placed) && placed.code == "42NA5"
}

func notInSubquery(name string) error {
	if strings.EqualFold(name, "system") {
		return &SemanticError{message: severalGraphsText + name, status: gqlstatus.New("42001").Because("42NA5")}
	}
	return &GraphNotFoundError{Name: name, inSubquery: true}
}
