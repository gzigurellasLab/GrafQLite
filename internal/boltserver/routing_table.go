package boltserver

import (
	"net"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

const defaultBoltPort = "7687"

// routingTable returns how long the table is valid, in seconds, and the servers
// of the database for writes, reads and routing. An empty name is the database
// of the connection.
func (s *Server) routingTable(cs *connState, context map[string]any, database string) (int64, []any, error) {
	address, err := routingAddress(cs, context)
	if err != nil {
		return 0, nil, err
	}
	if database == "" {
		database = cs.database
	}
	if s.restricts(cs) && !s.databaseNameVisibleTo(cs, database) || !s.hasDatabase(cs, database) {
		return 0, nil, newStatementError("Neo.ClientError.Database.DatabaseNotFound",
			"Unable to get a routing table for database '"+database+"' because this database does not exist")
	}
	if s.manager != nil && s.manager.IsStopped(database) {
		return 0, nil, db.NewCommandError("Neo.TransientError.General.DatabaseUnavailable",
			"Unable to get a routing table for database '"+database+"' because this database is unavailable", gqlstatus.New("08N09", database))
	}
	system := strings.EqualFold(database, "system")
	if s.manager != nil && (!system || s.manager.InCluster()) && !s.manager.IsCompositeDatabase(database) {
		policy, _ := context["policy"].(string)
		ttl, groups, err := s.manager.RoutingTable(database, address, policy)
		servers := make([]any, len(groups))
		for i, group := range groups { // the manager has the roles in the opposite order
			servers[len(groups)-1-i] = group
		}
		return ttl, servers, err
	}
	here := []any{address}
	return int64(cypher.RoutingTime() / time.Second), []any{
		map[string]any{"role": "WRITE", "addresses": here},
		map[string]any{"role": "READ", "addresses": here},
		map[string]any{"role": "ROUTE", "addresses": here},
	}, nil
}

// routingAddress returns the address at which the client reached the server.
func routingAddress(cs *connState, context map[string]any) (string, error) {
	value, given := context["address"]
	if !given {
		return cs.serverAddress, nil
	}
	address, _ := value.(string)
	if address = strings.TrimSpace(address); address == "" {
		return "", newStatementError("Neo.ClientError.Procedure.ProcedureCallFailed",
			"An address key is included in the query string provided to the GetRoutingTableProcedure, but its value could not be parsed.")
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(strings.Trim(address, "[]"), defaultBoltPort)
	}
	return address, nil
}

func (s *Server) hasDatabase(cs *connState, name string) bool {
	switch {
	case strings.EqualFold(name, "system"):
		return true
	case s.manager != nil:
		return s.manager.HasDatabase(name)
	default:
		return s.db != nil && (cypher.IsDefaultDatabaseName(name) || strings.EqualFold(name, cs.database))
	}
}
