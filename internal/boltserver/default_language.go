package boltserver

import (
	"maps"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// withDefaultLanguage adds the default language of the session's database to a
// query that names no version. It is in the text too, as the parser needs it.
// A remote server uses its own.
func (s *Server) withDefaultLanguage(cs *connState, query string, params cypher.Params) string {
	delete(params, cypher.CypherVersionParam)
	version := cypher.DefaultLanguage()
	if s.manager != nil {
		if s.manager.IsRemoteAlias(cs.database) {
			return query
		}
		version = s.manager.DefaultLanguage(cs.database)
	}
	if prefix, _, err := cypher.SplitPrefix(query); err == nil && prefix.Version == "" && version != "" {
		params[cypher.CypherVersionParam] = version
	}
	return cypher.InLanguage(query, version)
}

// placeInStatement moves the positions of notifications from the query that
// withDefaultLanguage returned to the statement of the client.
func placeInStatement(statuses []any, statement, query string) {
	prefix, added := strings.CutSuffix(query, statement)
	if !added || prefix == "" {
		return
	}
	length := int64(len(prefix))
	for index, status := range statuses {
		status, _ := status.(map[string]any)
		record, _ := status["diagnostic_record"].(map[string]any)
		position, _ := record["_position"].(map[string]any)
		offset, _ := position["offset"].(int64)
		if offset < length {
			continue
		}
		position = maps.Clone(position)
		position["offset"] = offset - length
		if position["line"] == int64(1) {
			position["column"] = position["column"].(int64) - length
		}
		status, record = maps.Clone(status), maps.Clone(record)
		record["_position"], status["diagnostic_record"] = position, record
		statuses[index] = status
	}
}
