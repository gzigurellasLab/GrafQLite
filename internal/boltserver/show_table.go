package boltserver

import (
	"maps"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// showTableOf returns the table of a SHOW command among other clauses of a
// query, or terminates the transactions of TERMINATE TRANSACTIONS.
// authorizeProcedureCalls has checked the privileges of a SHOW command, except
// on another database that a subquery uses.
func (s *Server) showTableOf(cs *connState, command string, params cypher.Params) (*cypher.Result, error) {
	if strings.HasPrefix(command, "TERMINATE") {
		return s.terminateTransactions(command, cs, params)
	}
	command += " YIELD *"
	name, _ := params[cypher.ResolvedDatabaseParam].(string)
	if s.manager != nil && name != "" && !strings.EqualFold(name, cs.database) { // after USE
		if err := s.authorizeQueryWithParams(cs, useDatabase(name)+command, maps.Clone(params)); err != nil {
			return nil, err
		}
		if result, handled, err := s.executeAdminQueryWithParams(cs, command, params); handled {
			return result, err
		}
		database, err := s.manager.Session(name)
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
