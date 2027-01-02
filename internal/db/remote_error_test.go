package db

import (
	"errors"
	"strings"
	"testing"

	"github.com/neo4j/neo4j-go-driver/v6/neo4j"
)

// Neo4j 5 answers a vector with this error, which names no vector.
func TestErrorOfServerWithoutVectors(t *testing.T) {
	answer := &neo4j.Neo4jError{Code: "Neo.ClientError.Request.Invalid", Msg: `Illegal value for field "params": Unexpected struct tag: 0x56`}
	var command *CommandError
	err := remoteError(answer)
	if !errors.As(err, &command) || command.Code != "Neo.ClientError.Statement.TypeError" || !strings.Contains(command.Message, "toFloatList") {
		t.Errorf("got %v", err)
	}
	if err := remoteError(&neo4j.Neo4jError{Code: "Neo.ClientError.Request.Invalid", Msg: "other"}); errors.As(err, &command) {
		t.Errorf("another error: %v", err)
	}
}
