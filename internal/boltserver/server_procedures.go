package boltserver

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// executeServerProcedure runs the call of a procedure about servers that
// stands alone. It needs no graph, so it works in any database, also in the
// one that it moves. Inside a longer query it needs the system database.
func (s *Server) executeServerProcedure(requester *connState, query string, params cypher.Params) (*cypher.Result, bool, error) {
	parsed, err := cypher.Parse(query)
	if err != nil || !isStandaloneServerManagementCall(parsed) {
		return nil, false, nil
	}
	name := parsed.Clauses[0].(cypher.CallClause).Proc
	switch strings.ToLower(name) {
	case "dbms.setdefaultdatabase", "dbms.setdefaultallocationnumbers", "dbms.showtopologygraphconfig":
		if requester != nil && !strings.EqualFold(requester.database, "system") {
			return nil, true, fmt.Errorf("%s must be called against the system database", name)
		}
	}
	var notifications []any
	params = s.withSystemDatabase(params)
	params[cypher.ServerProceduresParam] = s.notingCordonedServers(&notifications)
	result, err := cypher.ExecParams(graph.New(), parsed, params)
	if err == nil {
		result.Statuses = append(result.Statuses, notifications...)
	}
	return result, true, err
}

// callProcedureAboutThisServer is for queries on any database. The other
// procedures change the catalogs, and need the system database.
func (s *Server) callProcedureAboutThisServer(user, name string, arguments []any) ([][]any, error) {
	switch name {
	case "dbms.cluster.checkConnectivity", "dbms.cluster.protocols", "dbms.cluster.statusCheck", "dbms.cluster.secondaryReplicationDisable", "dbms.cluster.readReplicaToggle":
		return s.callServerProcedure(user, name, arguments)
	}
	return nil, fmt.Errorf("%s must be called against the system database", name)
}

// callServerProcedure is the implementation of the procedures about servers.
// The types of the arguments are already checked.
func (s *Server) callServerProcedure(user, name string, arguments []any) ([][]any, error) {
	if s.manager == nil {
		return nil, errNoCatalog
	}
	arguments = append(slices.Clone(arguments), nil, nil) // for those that are optional
	text := func(i int) string { value, _ := arguments[i].(string); return value }
	number := func(i int) int { value, _ := arguments[i].(int64); return int(value) }
	flag := func(i int) bool { value, _ := arguments[i].(bool); return value }
	rows := func(result *cypher.Result, err error) ([][]any, error) {
		if err != nil {
			return nil, err
		}
		return result.Rows, nil
	}
	switch name {
	case "dbms.setDefaultDatabase":
		message, err := s.manager.SetDefaultDatabase(text(0))
		return [][]any{{message}}, err
	case "dbms.quarantineDatabase":
		result := "Database quarantined"
		err := error(nil)
		if flag(1) {
			err = s.manager.Quarantine(text(0), user, text(2), time.Now())
		} else if s.manager.QuarantineOf(text(0)) == "" {
			result = "Database is not quarantined"
		} else {
			result = "Quarantine lifted"
			err = s.manager.LiftQuarantine(s.manager.LocalServerID(), text(0), "")
		}
		return [][]any{{text(0), flag(1), result}}, err
	case "dbms.unquarantineDatabase":
		return nil, s.manager.LiftQuarantine(text(0), text(1), text(2))
	case "dbms.setDefaultAllocationNumbers":
		if number(0) < 1 || number(1) < 0 {
			return nil, fmt.Errorf("%s requires a positive number of primaries, and no negative number of secondaries", name)
		}
		var replicas *int
		if arguments[2] != nil {
			if number(2) < 1 {
				return nil, fmt.Errorf("%s requires a positive number of property shard replicas", name)
			}
			replicas = new(int)
			*replicas = number(2)
		}
		return nil, s.manager.SetDefaultAllocationNumbers(number(0), number(1), replicas)
	case "dbms.showTopologyGraphConfig":
		allocator, primaries, secondaries, defaultDatabase, autoEnable, replicas := s.manager.TopologyGraphConfig()
		return [][]any{{allocator, int64(primaries), int64(secondaries), defaultDatabase, autoEnable, int64(replicas)}}, nil
	case "dbms.cluster.secondaryReplicationDisable", "dbms.cluster.readReplicaToggle":
		state, err := s.manager.PauseReplication(text(0), flag(1))
		return [][]any{{state}}, err
	case "dbms.cluster.checkConnectivity":
		return s.manager.CheckConnectivity(text(0), text(1), s.checkRelay)
	case "dbms.cluster.protocols":
		return s.manager.ClusterProtocols(), nil
	case "dbms.cluster.statusCheck":
		var names []string
		for _, value := range arguments[0].([]any) {
			database, _ := value.(string)
			names = append(names, database)
		}
		timeout := time.Second
		if arguments[1] != nil {
			timeout = time.Duration(number(1)) * time.Millisecond
		}
		var rows [][]any
		for _, one := range s.manager.StatusCheck(names, timeout) {
			rows = append(rows, one.Row())
		}
		return rows, nil
	case "dbms.recreateDatabase":
		options, _ := arguments[1].(map[string]any)
		return nil, s.manager.Recreate(text(0), options)
	case "dbms.promoteReplicaDatabase":
		options, _ := arguments[1].(map[string]any)
		return nil, s.manager.PromoteReplicaDatabase(text(0), options)
	case "dbms.cluster.setAutomaticallyEnableFreeServers":
		return nil, s.manager.SetAutomaticallyEnableFreeServers(flag(0))
	case "dbms.cluster.cordonServer":
		return nil, s.manager.CordonServer(text(0))
	case "dbms.cluster.uncordonServer":
		return nil, s.manager.UncordonServer(text(0))
	case "dbms.cluster.reallocateDatabase":
		return rows(s.manager.ReallocateDatabase(text(0), flag(1)))
	case "dbms.cluster.reallocateNumberOfDatabases":
		return rows(s.manager.ReallocateNumberOfDatabases(number(0), flag(1)))
	case "dbms.cluster.deallocateNumberOfDatabases":
		return rows(s.manager.DeallocateNumberOfDatabases(text(0), number(1), flag(2)))
	case "dbms.cluster.deallocateDatabaseFromServer":
		return rows(s.manager.DeallocateDatabaseFromServer(text(0), text(1), flag(2)))
	case "dbms.cluster.deallocateDatabaseFromServers":
		values, _ := arguments[0].([]any)
		servers := make([]string, len(values))
		for i, value := range values {
			servers[i], _ = value.(string)
		}
		return rows(s.manager.DeallocateDatabaseFromServers(servers, text(1), flag(2)))
	}
	return nil, fmt.Errorf("unknown procedure %s", name)
}

// needsNoGraph reports whether a query runs on the system database and has
// only what works there.
func needsNoGraph(cs *connState, query *cypher.Query, params cypher.Params) bool {
	name, named, err := cypher.ResolveUseDatabase(query, params)
	if err != nil || named && !strings.EqualFold(name, "system") || !named && !strings.EqualFold(cs.database, "system") {
		return false
	}
	return readsNoGraph(query)
}

// readsNoGraph reports whether a query works without a graph: on the system
// database, or with the given clauses too.
func readsNoGraph(query *cypher.Query, clauses ...string) bool {
	refused, _, _ := refusedOnSystem(query, query.CypherVersion)
	refused = slices.DeleteFunc(refused, func(name string) bool { return slices.Contains(clauses, name) })
	return len(refused) == 0 && cypher.SubqueryOnSystem(query) == nil
}
