package db

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

// RemoteError is an error of a query on another server, as that server
// described it.
type RemoteError struct {
	cause       *neo4j.Neo4jError
	sameCluster bool
}

func (e *RemoteError) Error() string { return e.cause.Msg }
func (e *RemoteError) Unwrap() error { return e.cause }

// Code is the code for the client of this server. Drivers react to some codes:
// they log in again, or look for another server. Those of the other server say
// nothing about this one, so they are not passed on.
func (e *RemoteError) Code() string {
	code := e.cause.Code
	if e.sameCluster || code == "Neo.ClientError.Security.Forbidden" {
		return code
	}
	for _, aboutServer := range []string{".Security.", ".Cluster.", ".Database.", ".Request.", "DatabaseUnavailable", "ForbiddenOnReadOnlyDatabase"} {
		if strings.Contains(code, aboutServer) {
			return "Neo.ClientError.Statement.ExecutionFailed"
		}
	}
	return code
}

// GQLStatus returns the status that the other server gave, with its causes. It
// returns nil if the code of the error is not passed on.
func (e *RemoteError) GQLStatus() *gqlstatus.Status {
	if e.Code() != e.cause.Code {
		return nil
	}
	return remoteStatus(e.cause)
}

func remoteStatus(err *neo4j.Neo4jError) *gqlstatus.Status {
	if err == nil || err.GqlStatus == "" {
		return nil
	}
	return &gqlstatus.Status{
		Code: err.GqlStatus, Message: strings.TrimPrefix(err.Msg, err.GqlStatus+": "),
		Received: &gqlstatus.Received{Description: err.GqlStatusDescription, Classification: err.GqlRawClassification},
		Cause:    remoteStatus(err.GqlCause),
	}
}

// unknownVector ends the error of a server that does not know how a vector is
// sent, such as Neo4j 5.
const unknownVector = "Unexpected struct tag: 0x56"

// remoteError describes an error that the driver returned for a query on
// another server.
func remoteError(err error) error {
	var failure *neo4j.Neo4jError
	if errors.As(err, &failure) {
		if strings.HasSuffix(failure.Msg, unknownVector) {
			return NewCommandError("Neo.ClientError.Statement.TypeError",
				"The other server does not support vectors. Pass a list of numbers, for example with `toFloatList()`.", nil)
		}
		return &RemoteError{cause: failure}
	}
	return err
}

// checkSendable returns an error if a variable has a value that only the server
// that it comes from knows.
func checkSendable(variable string, value any) error {
	if !containsElement(value) {
		return nil
	}
	return NewCommandError("Neo.ClientError.Statement.TypeError", fmt.Sprintf(
		"The variable `%s` contains a node, a relationship or a path, which cannot be sent to another server. Pass the values that the query needs, for example properties.",
		variable), nil)
}

func containsElement(value any) bool {
	switch value := value.(type) {
	case *graph.Node, *graph.Relationship, cypher.PathValue:
		return true
	case []any:
		for _, item := range value {
			if containsElement(item) {
				return true
			}
		}
	case map[string]any:
		for _, item := range value {
			if containsElement(item) {
				return true
			}
		}
	}
	return false
}
