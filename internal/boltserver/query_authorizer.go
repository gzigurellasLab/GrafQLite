package boltserver

import (
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// letProceduresRunQueries lets a procedure run the text of a query for the user
// of a connection, with the privileges that the user has for such a query.
func (s *Server) letProceduresRunQueries(cs *connState, params cypher.Params) {
	delete(params, cypher.QueryAuthorizerParam)
	if !s.restricts(cs) {
		return
	}
	principal, roles := cs.principal, slices.Clone(cs.roles)
	params[cypher.QueryAuthorizerParam] = cypher.QueryAuthorizer(func(database, text string, own cypher.Params) error {
		// Several transactions of a query can come here at the same time, and
		// the authorization changes the roles of its connection.
		user := &connState{principal: principal, roles: slices.Clone(roles), database: database}
		return s.authorizeQueryWithParams(user, text, own)
	})
}
