package boltserver

import (
	"maps"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// showTableOf returns the table of a SHOW command among other clauses of a
// query. authorizeProcedureCalls has checked its privileges, except on another
// database that a subquery uses.
func (s *Server) showTableOf(cs *connState, command string, params cypher.Params) (*cypher.Result, error) {
	command += " YIELD *"
	name, _ := params[cypher.ResolvedDatabaseParam].(string)
	if s.manager != nil && name != "" && !strings.EqualFold(name, cs.database) { // after USE
		if err := s.authorizeQueryWithParams(cs, useDatabase(name)+command, maps.Clone(params)); err != nil {
			return nil, err
		}
		if result, handled, err := s.executeAdminQueryWithParams(cs, command, params); handled {
			return result, err
		}
		database, err := s.manager.Get(name)
		if err != nil {
			return nil, err
		}
		return database.QueryParams(command, params)
	}
	if cs.txn != nil {
		return s.executeTransactionCommand(cs, command, params)
	}
	if result, handled, err := s.executeAdminQueryWithParams(cs, command, params); handled {
		return result, err
	}
	database, err := s.selectedDB(cs)
	if err != nil {
		return nil, err
	}
	return database.QueryParams(command, params)
}

// useDatabase returns the start of a query on a database.
func useDatabase(name string) string {
	return "USE `" + strings.ReplaceAll(name, "`", "``") + "` "
}
