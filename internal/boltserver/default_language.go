package boltserver

import (
	"maps"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const cypher25Prefix = "CYPHER 25 "

// withDefaultLanguage adds the default language of the session's database to a
// query that names no version. It is in the text too, as the parser needs it.
// A remote server uses its own.
func (s *Server) withDefaultLanguage(cs *connState, query string, params cypher.Params) string {
	delete(params, cypher.CypherVersionParam)
	if s.manager == nil || s.manager.IsRemoteAlias(cs.database) {
		return query
	}
	prefix, _, err := cypher.SplitPrefix(query)
	if err != nil || prefix.Version != "" {
		return query
	}
	version := s.manager.DefaultLanguage(cs.database)
	if version != "" {
		params[cypher.CypherVersionParam] = version
	}
	if version == "25" {
		return cypher25Prefix + query
	}
	return query
}

// placeInStatement moves the positions of notifications from the query that
// withDefaultLanguage returned to the statement of the client.
func placeInStatement(statuses []any, statement, query string) {
	if strings.HasPrefix(statement, cypher25Prefix) || !strings.HasPrefix(query, cypher25Prefix) {
		return
	}
	for index, status := range statuses {
		status, _ := status.(map[string]any)
		record, _ := status["diagnostic_record"].(map[string]any)
		position, _ := record["_position"].(map[string]any)
		offset, _ := position["offset"].(int64)
		if offset < int64(len(cypher25Prefix)) {
			continue
		}
		position = maps.Clone(position)
		position["offset"] = offset - int64(len(cypher25Prefix))
		if position["line"] == int64(1) {
			position["column"] = position["column"].(int64) - int64(len(cypher25Prefix))
		}
		status, record = maps.Clone(status), maps.Clone(record)
		record["_position"], status["diagnostic_record"] = position, record
		statuses[index] = status
	}
}
