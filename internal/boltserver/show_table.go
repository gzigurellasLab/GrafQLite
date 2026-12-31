package boltserver

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// showTableOf returns the table of a SHOW command among other clauses of a
// query. The user needs the same privileges as for the command alone.
func (s *Server) showTableOf(cs *connState, command string, params cypher.Params) (*cypher.Result, error) {
	command += " YIELD *"
	authorized := command
	name, _ := params[cypher.ResolvedDatabaseParam].(string)
	other := s.manager != nil && name != "" && !strings.EqualFold(name, cs.database) // after USE
	if other {
		authorized = "USE " + "`" + strings.ReplaceAll(name, "`", "``") + "`" + " " + command
	}
	if err := s.authorizeQueryWithParams(cs, authorized, params); err != nil {
		return nil, err
	}
	if cs.txn != nil && !other {
		return s.executeTransactionCommand(cs, command, params)
	}
	if result, handled, err := s.executeAdminQueryWithParams(cs, command, params); handled {
		return result, err
	}
	if other {
		database, err := s.manager.Get(name)
		if err != nil {
			return nil, err
		}
		return database.QueryParams(command, params)
	}
	database, err := s.selectedDB(cs)
	if err != nil {
		return nil, err
	}
	return database.QueryParams(command, params)
}
