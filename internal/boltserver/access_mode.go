package boltserver

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// refuseWrite returns an error for a query that writes in a transaction with
// the access mode READ, whether or not the query would find something to change.
// A query that is wrong has its own error.
func (s *Server) refuseWrite(cs *connState, query string, params cypher.Params) error {
	if !cs.onlyReads {
		return nil
	}
	database := s.sessionDatabaseName(cs)
	if command, administration := administrationCommand(query); administration {
		if words := strings.Fields(command); len(words) != 0 && strings.EqualFold(words[0], "SHOW") {
			return nil
		}
		database = "system"
	} else {
		prefix, text, err := cypher.SplitPrefix(query)
		if err != nil || prefix.Explain || !writesGraph(text) {
			return nil // the execution reports an error
		}
		explained := "EXPLAIN " + text
		if prefix.Version != "" {
			explained = "CYPHER " + prefix.Version + " " + explained
		}
		if _, err := s.executeQuery(cs, explained, params); err != nil {
			return err
		}
	}
	return &statementError{
		code:    "Neo.ClientError.Statement.AccessMode",
		message: "Writing in read access mode not allowed. Attempted write to " + database,
		status:  gqlstatus.New("08N03", database).Because("42N02"),
	}
}

func writesGraph(text string) bool {
	if command, err := cypher.ParseGraphTypeCommand(text); command != nil || err != nil {
		return err == nil
	}
	parsed, err := cypher.Parse(text)
	return err == nil && (parsed.SchemaCommand() != nil || cypher.HasWrite(parsed))
}
