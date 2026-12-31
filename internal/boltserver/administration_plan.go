package boltserver

import (
	"maps"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// planAdministration describes an administration command that follows EXPLAIN,
// or that follows PROFILE and runs.
func (s *Server) planAdministration(cs *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	prefix, command, err := cypher.SplitPrefix(query)
	if err != nil || !prefix.Explain && !prefix.Profile {
		return nil, false, nil
	}
	command, administration := administrationCommand(command)
	if !administration {
		return nil, false, nil
	}
	params = maps.Clone(params)
	version, _ := params[cypher.CypherVersionParam].(string)
	if prefix.Version != "" {
		version = prefix.Version
		params[cypher.CypherVersionParam] = version
	}
	if prefix.Profile {
		result, err := s.executeQuery(cs, command, params)
		if err == nil {
			result.Profile = cypher.AdministrationPlan(version)
			result.Profile["dbHits"], result.Profile["rows"] = int64(1), int64(0) // for any command, as in Neo4j
		}
		return result, true, err
	}
	planned := &cypher.Result{}
	if !databaseCommandRE.MatchString(command) {
		// A command on a copy of the users finds its columns and mistakes.
		s.usersMu.RLock()
		view := s.administrationViewLocked()
		s.usersMu.RUnlock()
		result, _, err := view.executeAdminQueryWithParams(cs, command, params)
		if err != nil && strings.HasSuffix(boltErrorCode(err), ".SyntaxError") {
			return nil, true, err
		}
		if err == nil && result != nil {
			planned.Columns = result.Columns
		}
	}
	planned.Plan = cypher.AdministrationPlan(version)
	return planned, true, nil
}
