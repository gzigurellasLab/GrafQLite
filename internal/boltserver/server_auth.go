package boltserver

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"regexp"
	"strings"
)

var (
	createDatabaseRE        = regexp.MustCompile(`(?is)^\s*CREATE\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s*(IF\s+NOT\s+EXISTS)?\s*;?\s*$`)
	dropDatabaseRE          = regexp.MustCompile(`(?is)^\s*DROP\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s*(IF\s+EXISTS)?\s*;?\s*$`)
	createAliasRE           = regexp.MustCompile(`(?is)^\s*CREATE\s+ALIAS\s+([A-Za-z_][A-Za-z0-9_]*)\s+FOR\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`)
	dropAliasRE             = regexp.MustCompile(`(?is)^\s*DROP\s+ALIAS\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	alterAccessRE           = regexp.MustCompile(`(?is)^\s*ALTER\s+DATABASE\s+([A-Za-z_][A-Za-z0-9_]*)\s+SET\s+ACCESS\s+(READ\s+ONLY|READ\s+WRITE)\s*;?\s*$`)
	showUsersRE             = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s*;?\s*$`)
	showUsersPipelineRE     = regexp.MustCompile(`(?is)^\s*SHOW\s+USERS\s+YIELD\b`)
	showCurrentUserRE       = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+USER\s*;?\s*$`)
	showCurrentUserPipeRE   = regexp.MustCompile(`(?is)^\s*SHOW\s+CURRENT\s+USER\s+YIELD\b`)
	createUserRE            = regexp.MustCompile(`(?is)^\s*CREATE\s+(OR\s+REPLACE\s+)?USER\s+([A-Za-z_][A-Za-z0-9_]*)\s*(IF\s+NOT\s+EXISTS\s*)?SET\s+PASSWORD\s+'([^']*)'(?:\s+CHANGE\s+(REQUIRED|NOT\s+REQUIRED))?\s*;?\s*$`)
	alterUserPasswordRE     = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+([A-Za-z_][A-Za-z0-9_]*)\s+SET\s+PASSWORD\s+'([^']*)'(?:\s+CHANGE\s+(REQUIRED|NOT\s+REQUIRED))?\s*;?\s*$`)
	alterUserStatusRE       = regexp.MustCompile(`(?is)^\s*ALTER\s+USER\s+([A-Za-z_][A-Za-z0-9_]*)\s+SET\s+STATUS\s+(ACTIVE|SUSPENDED)\s*;?\s*$`)
	alterCurrentUserRE      = regexp.MustCompile(`(?is)^\s*ALTER\s+CURRENT\s+USER\s+SET\s+PASSWORD\s+FROM\s+'([^']*)'\s+TO\s+'([^']*)'\s*;?\s*$`)
	dropUserRE              = regexp.MustCompile(`(?is)^\s*DROP\s+USER\s+([A-Za-z_][A-Za-z0-9_]*)(\s+IF\s+EXISTS)?\s*;?\s*$`)
	grantRoleRE             = regexp.MustCompile(`(?is)^\s*GRANT\s+ROLE\s+([A-Za-z_][A-Za-z0-9_]*)\s+TO\s+([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`)
	revokeRoleRE            = regexp.MustCompile(`(?is)^\s*REVOKE\s+ROLE\s+([A-Za-z_][A-Za-z0-9_]*)\s+FROM\s+([A-Za-z_][A-Za-z0-9_]*)\s*;?\s*$`)
	unsupportedAdminRE      = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:ROLES|PRIVILEGES|ROLE\b).*?;?\s*$`)
	adminQueryRE            = regexp.MustCompile(`(?is)^\s*(?:SHOW\s+(?:DATABASES|PROCEDURES|TRANSACTIONS|USERS)|TERMINATE\s+TRANSACTIONS?|(?:CREATE|DROP|ALTER)\s+(?:DATABASE|ALIAS|INDEX|CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX|USER)|(?:GRANT|REVOKE)\s+ROLE)`)
	schemaAdminQueryRE      = regexp.MustCompile(`(?is)^\s*(?:CREATE|DROP|ALTER)\s+(?:INDEX|CONSTRAINT|FULLTEXT\s+INDEX|VECTOR\s+INDEX)`)
	schemaShowQueryRE       = regexp.MustCompile(`(?is)^\s*SHOW\s+(?:INDEXES|FULLTEXT\s+INDEXES|VECTOR\s+INDEXES|RANGE\s+INDEXES|TEXT\s+INDEXES|LOOKUP\s+INDEXES|CONSTRAINTS)`)
	terminateTransactionsRE = regexp.MustCompile(`(?is)^\s*TERMINATE\s+TRANSACTIONS?\s+(.+?)\s*;?\s*$`)
	callProcedureRE         = regexp.MustCompile(`(?is)^\s*CALL\s+([A-Za-z_][A-Za-z0-9_]*(?:\.[A-Za-z_][A-Za-z0-9_]*)+)`)
)

func hasRole(cs *connState, wanted string) bool {
	for _, role := range cs.roles {
		if wanted == "writer" && strings.EqualFold(role, "writer") {
			return true
		}
		if strings.EqualFold(role, "writer") {
			continue
		}
		rank := func(name string) int {
			switch {
			case strings.EqualFold(name, "admin"):
				return 5
			case strings.EqualFold(name, "architect"):
				return 4
			case strings.EqualFold(name, "publisher"):
				return 3
			case strings.EqualFold(name, "editor"):
				return 2
			case strings.EqualFold(name, "reader"):
				return 1
			default:
				return 0
			}
		}
		if (wanted == "writer" && rank(role) >= 2) || (wanted != "writer" && rank(role) >= rank(wanted)) {
			return true
		}
	}
	return false
}

func hasSchemaManagementRole(cs *connState) bool {
	for _, role := range cs.roles {
		if strings.EqualFold(role, "admin") || strings.EqualFold(role, "architect") {
			return true
		}
	}
	return false
}

func hasReadRole(cs *connState) bool {
	return hasRole(cs, "reader") || hasRole(cs, "writer")
}

func (s *Server) authorizeQuery(cs *connState, query string) error {
	return s.authorizeQueryWithParams(cs, query, nil)
}

func (s *Server) authorizeQueryWithParams(cs *connState, query string, params cypher.Params) error {
	// A server without an auth map is the historical embedded/unauthenticated
	// mode and intentionally keeps its previous behavior.
	if !s.authEnabled() {
		return nil
	}
	if user, ok := s.lookupUser(cs.principal); ok {
		// Roles are mutable through GRANT/REVOKE ROLE. Refresh the connection
		// snapshot before every authorization decision so an already-open Bolt
		// session observes revocations and grants without reconnecting.
		cs.roles = append(cs.roles[:0], user.Roles...)
		if user.Suspended {
			return fmt.Errorf("user is suspended")
		}
		if user.PasswordChangeRequired && !alterCurrentUserRE.MatchString(query) {
			return fmt.Errorf("password change required")
		}
	}
	if adminQueryRE.MatchString(query) && !hasRole(cs, "admin") {
		if schemaAdminQueryRE.MatchString(query) && hasSchemaManagementRole(cs) {
			// architect manages schema; admin is handled above.
		} else if schemaShowQueryRE.MatchString(query) && hasReadRole(cs) {
			// reader/editor/publisher/architect may inspect schema.
		} else {
			return fmt.Errorf("administrative query requires admin role")
		}
	}
	if match := callProcedureRE.FindStringSubmatch(query); len(match) == 2 && cypher.ProcedureIsAdmin(match[1]) && !hasRole(cs, "admin") {
		return fmt.Errorf("administrative procedure requires admin role")
	}
	parsed, err := cypher.Parse(query)
	if err != nil {
		return nil // preserve the parser's normal Bolt error classification
	}
	if cypher.HasWrite(parsed) {
		if !hasRole(cs, "writer") {
			return fmt.Errorf("write query requires writer role")
		}
	} else if !hasReadRole(cs) {
		return fmt.Errorf("read query requires reader role")
	}
	if cypher.HasWrite(parsed) && hasRole(cs, "editor") && !hasRole(cs, "publisher") {
		if err := s.authorizeEditorTokens(cs, parsed, params); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) authorizeEditorTokens(cs *connState, q *cypher.Query, params cypher.Params) error {
	d, err := s.selectedDB(cs)
	if err != nil {
		return err
	}
	labels, types, properties := d.SchemaTokens()
	known := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	tokens := cypher.WriteTokens(q)
	if tokens.DynamicPropertyKey {
		return fmt.Errorf("editor role cannot write a dynamic property key")
	}
	if tokens.DynamicLabelOrType {
		for _, expression := range tokens.DynamicLabelExpressions {
			value, ok := dynamicTokenParam(expression, params)
			if !ok || !allKnownSchemaTokens(value, labels) {
				return fmt.Errorf("editor role cannot write a dynamic label or relationship type")
			}
		}
		for _, expression := range tokens.DynamicTypeExpressions {
			value, ok := dynamicTokenParam(expression, params)
			if !ok || !allKnownSchemaTokens(value, types) {
				return fmt.Errorf("editor role cannot write a dynamic label or relationship type")
			}
		}
	}
	for _, label := range tokens.Labels {
		if !known(labels, label) {
			return fmt.Errorf("editor role cannot create label %q; publisher role required", label)
		}
	}
	for _, typ := range tokens.Types {
		if !known(types, typ) {
			return fmt.Errorf("editor role cannot create relationship type %q; publisher role required", typ)
		}
	}
	for _, property := range tokens.Properties {
		if !known(properties, property) {
			return fmt.Errorf("editor role cannot create property key %q; publisher role required", property)
		}
	}
	return nil
}

func dynamicTokenParam(expression cypher.Expr, params cypher.Params) (any, bool) {
	variable, ok := expression.(cypher.VarExpr)
	if !ok || params == nil {
		return nil, false
	}
	value, ok := params[variable.Name]
	return value, ok
}

func allKnownSchemaTokens(value any, knownTokens []string) bool {
	known := func(token string) bool {
		for _, candidate := range knownTokens {
			if candidate == token {
				return true
			}
		}
		return false
	}
	check := func(token any) bool {
		name, ok := token.(string)
		return ok && name != "" && known(name)
	}
	switch values := value.(type) {
	case string:
		return check(values)
	case []string:
		if len(values) == 0 {
			return false
		}
		for _, token := range values {
			if !check(token) {
				return false
			}
		}
		return true
	case []any:
		if len(values) == 0 {
			return false
		}
		for _, token := range values {
			if !check(token) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
