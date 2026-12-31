package boltserver

import (
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// executeOnSystem runs a query that is no administration command in a session
// on the system database. That database has no graph, so it takes only the call
// of a procedure that works there, and a query that names another database.
func (s *Server) executeOnSystem(cs *connState, query string, params cypher.Params) (result *cypher.Result, handled bool, err error) {
	if db.IsDatabaseCommand(query) && !cypher.IsCombinedShow(query) {
		result, handled, err := db.ShowCatalog(query, params)
		if !handled && err == nil {
			err = notForSystem(query)
		}
		return result, true, err
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil, true, err
	}
	name, named, err := cypher.ResolveUseDatabase(parsed, params)
	if err != nil {
		return nil, true, err
	}
	if named && !strings.EqualFold(name, "system") {
		if cs.inTransaction() {
			return nil, true, fmt.Errorf("cannot switch databases inside an explicit transaction")
		}
		return nil, false, nil
	}
	version := parsed.CypherVersion
	if version == "" {
		version, _ = params[cypher.CypherVersionParam].(string)
	}
	calls, shows, others := 0, 0, 0
	for _, clause := range parsed.Clauses {
		switch clause := clause.(type) {
		case cypher.UseClause, cypher.ReturnClause:
		case cypher.CallClause:
			if clause.IsShowCommand() {
				shows++
			} else {
				calls++
			}
			if procedure, known := cypher.ProcedureForCypherVersion(clause.Proc, version); known && !procedure.WorksOnSystem {
				return nil, true, notForSystem(query)
			}
		case cypher.WithClause:
			if !clause.BelongsToShow() {
				others++
			}
		default:
			others++
		}
	}
	switch {
	case calls+shows+others == 0:
		return nil, true, notForSystem(query)
	case others != 0 || calls > 1 || calls != 0 && shows != 0 || parsed.Union != nil || parsed.NextQuery != nil:
		return nil, true, &statementError{
			"Neo.ClientError.Statement.SemanticError",
			"The system database supports a restricted set of Cypher clauses. The supported clause structure for procedure calls is: CALL, YIELD, RETURN.",
		}
	}
	statuses, serverID := s.userDatabases()
	system := db.SystemDatabaseStatus(serverID, statuses)
	params = maps.Clone(params)
	if params == nil {
		params = cypher.Params{}
	}
	params["__gql.databaseInfo"] = map[string]any{
		"id": system.ID, "name": system.Name, "creationDate": system.Created.Format(time.RFC3339Nano),
	}
	result, err = cypher.ExecParams(graph.New(), parsed, params)
	return result, true, err
}

func notForSystem(query string) error {
	return &statementError{
		"Neo.ClientError.Statement.SemanticError",
		"Not a recognised system command or procedure. This Cypher command can only be executed in a user database: " + query,
	}
}
