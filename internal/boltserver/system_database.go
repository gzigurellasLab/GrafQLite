package boltserver

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// executeOnSystem runs a query that is no administration command in a session
// on the system database. That database has no graph, so it takes only the call
// of a procedure that works there, and a query that names another database.
func (s *Server) executeOnSystem(cs *connState, query string, params cypher.Params) (result *cypher.Result, handled bool, err error) {
	if db.IsDatabaseCommand(query) && !cypher.IsCombinedShow(query) && !isShowClause(query) {
		result, handled, err := db.ShowCatalog(query, params)
		if !handled && err == nil {
			err = notForSystem(query)
			// With EXPLAIN a SHOW command alone is a clause too.
			if command, parseError := cypher.Parse("EXPLAIN " + commandWithoutPrefix(query)); parseError == nil {
				if refused, shows, _ := refusedOnSystem(command, ""); len(refused) != 0 {
					err = refusedClauses(refused, shows)
				}
			}
		}
		return result, true, err
	}
	parsed, elsewhere, err := readSystemQuery(query, params)
	if err != nil {
		return nil, true, err
	}
	if elsewhere {
		if cs.inTransaction() {
			return nil, true, errOtherDatabase
		}
		return nil, false, nil
	}
	if _, shows, calls := refusedOnSystem(parsed, parsed.CypherVersion); !calls && !shows {
		return nil, true, notForSystem(query)
	}
	params = s.withSystemDatabase(params)
	result, err = cypher.ExecParams(graph.New(), parsed, params)
	return result, true, err
}

// withSystemDatabase returns the parameters for a query on the system database.
func (s *Server) withSystemDatabase(params cypher.Params) cypher.Params {
	statuses, serverID := s.userDatabases()
	system := db.SystemDatabaseStatus(serverID, statuses)
	params = maps.Clone(params)
	if params == nil {
		params = cypher.Params{}
	}
	params[cypher.ResolvedDatabaseParam] = system.Name
	params[cypher.ServerProceduresParam] = cypher.ServerProcedures(s.callServerProcedure)
	params["__gql.databaseInfo"] = map[string]any{
		"id": system.ID, "name": system.Name, "creationDate": system.Created.Format(time.RFC3339Nano),
	}
	return params
}

// readSystemQuery parses a query for the system database and checks that it
// needs no graph. Then elsewhere tells if the query names another database.
func readSystemQuery(query string, params cypher.Params) (parsed *cypher.Query, elsewhere bool, err error) {
	parsed, err = cypher.Parse(query)
	if err != nil {
		return nil, false, err
	}
	name, named, err := cypher.ResolveUseDatabase(parsed, params)
	if err != nil {
		return nil, false, err
	}
	if named && !strings.EqualFold(name, "system") {
		return parsed, true, nil
	}
	version := parsed.CypherVersion
	if version == "" {
		version, _ = params[cypher.CypherVersionParam].(string)
	}
	if refused, shows, _ := refusedOnSystem(parsed, version); len(refused) != 0 {
		return nil, false, refusedClauses(refused, shows)
	}
	if err := cypher.SubqueryOnSystem(parsed); err != nil {
		return nil, false, err
	}
	return parsed, false, nil
}

// showPipelineOnSystem runs what follows a SHOW command on the system database.
func (s *Server) showPipelineOnSystem(query, prefix string, source *cypher.Result, params cypher.Params) (*cypher.Result, bool, error) {
	return db.ShowAdminPipelineWithExecutor(query, prefix, source, func(text string, params cypher.Params, rows []map[string]any, columns []string) (*cypher.Result, error) {
		parsed, err := cypher.Parse(text)
		if err != nil {
			return nil, err
		}
		version, _ := params[cypher.CypherVersionParam].(string)
		written := *parsed
		written.Clauses = written.Clauses[1:] // the first one is for YIELD
		if refused, _, _ := refusedOnSystem(&written, version); len(refused) != 0 {
			return nil, refusedClauses(refused, true)
		}
		if err := cypher.SubqueryOnSystem(parsed); err != nil {
			return nil, err
		}
		return cypher.ExecParamsFromRowsWithInitialVariables(graph.New(), parsed, s.withSystemDatabase(params), rows, columns)
	}, params)
}

// refusedOnSystem returns the names of the clauses of a query that the system
// database does not take, and whether the query has SHOW commands and calls
// procedures.
func refusedOnSystem(query *cypher.Query, version string) (names []string, shows, calls bool) {
	var visit func(*cypher.Query)
	visit = func(query *cypher.Query) {
		if query == nil {
			return
		}
		if query.Union != nil {
			names = append(names, "UNION")
		}
		if query.NextQuery != nil {
			names = append(names, "NEXT")
		}
		for i, clause := range query.Clauses {
			switch clause := clause.(type) {
			case cypher.UseClause, cypher.ReturnClause, cypher.FinishClause:
				continue
			case cypher.CallClause:
				if clause.IsShowCommand() {
					shows = true
					if clause.Proc == "SHOW INDEXES" || clause.Proc == "SHOW CONSTRAINTS" {
						names = append(names, clause.Proc)
					}
					continue
				}
				calls = true
				if procedure, known := cypher.ProcedureForCypherVersion(clause.Proc, version); known && !procedure.WorksOnSystem {
					names = append(names, "CALL "+clause.Proc)
				}
				continue
			case cypher.WhereClause:
				if i > 0 {
					if _, afterCall := query.Clauses[i-1].(cypher.CallClause); afterCall {
						continue // CALL … YIELD … WHERE
					}
				}
			case cypher.WithClause:
				if clause.BelongsToShow() {
					continue
				}
			}
			if name, _ := cypher.ClauseName(clause); name != "" {
				names = append(names, name)
			}
		}
		visit(query.UnionLeft)
		visit(query.Union)
		visit(query.NextQuery)
	}
	visit(query)
	slices.Sort(names)
	return slices.Compact(names), shows, calls
}

func refusedClauses(names []string, besideShow bool) error {
	list := strings.Join(names, ", ")
	message := "The following unsupported clauses were used: " + list + ". \n" +
		"The system database supports a restricted set of Cypher clauses. The supported clause structure for procedure calls is: CALL, YIELD, RETURN. YIELD and RETURN clauses are optional. The order of the clauses is fixed and each can only occur once."
	if besideShow {
		kind := "commands"
		if slices.ContainsFunc(names, func(name string) bool { return !strings.HasPrefix(name, "SHOW ") }) {
			kind = "clauses"
		}
		message = "The following " + kind + " are not allowed on a system database: " + list + "."
	}
	status := gqlstatus.New("42001")
	status.Because("42N17", list).Cause.Because("42NA9")
	return db.NewCommandError("Neo.ClientError.Statement.SemanticError", message, status)
}

func commandWithoutPrefix(query string) string {
	if _, text, err := cypher.SplitPrefix(query); err == nil {
		return strings.TrimSpace(text)
	}
	return query
}

func notForSystem(query string) error {
	query = commandWithoutPrefix(query)
	return db.NewCommandError("Neo.ClientError.Statement.SemanticError",
		"Not a recognised system command or procedure. This Cypher command can only be executed in a user database: "+query,
		gqlstatus.New("42001").Because("42N17", query))
}
