package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// backupMetadata says which users and roles an archive has besides its
// database: all of them if nothing is given and the user may see them.
type backupMetadata struct {
	users, roles, given bool
	only                []string // the names of the users, if not all are wanted

	known    *serverAccess
	warnedOf bool
}

func (m *backupMetadata) set(text string) error {
	*m = backupMetadata{given: true}
	kind, names, listed := strings.Cut(text, "=")
	switch strings.ToLower(kind) {
	case "none":
	case "all":
		m.users, m.roles = true, true
	case "users":
		m.users = true
	case "roles":
		m.roles = true
	default:
		return fmt.Errorf("it must be none, all, users, or roles, and not %q", text)
	}
	if listed && (!m.users || m.roles || strings.Trim(names, ", ") == "") {
		return errors.New("only users can have a list of names, such as users=alice,bob")
	}
	for name := range strings.SplitSeq(names, ",") {
		if name = strings.TrimSpace(name); name != "" {
			m.only = append(m.only, name)
		}
	}
	return nil
}

// serverAccess is what a server says about its users and roles.
type serverAccess struct {
	home                  string // the home database
	privileges            [][]any
	users, members, rules [][]any
}

func readAccess(ctx context.Context, driver neo4j.DriverWithContext) (*serverAccess, error) {
	var access serverAccess
	ask := func(query string) (rows [][]any, err error) {
		result, err := neo4j.ExecuteQuery(ctx, driver, query, nil, neo4j.EagerResultTransformer,
			neo4j.ExecuteQueryWithDatabase("system"), neo4j.ExecuteQueryWithReadersRouting())
		if err != nil {
			return nil, err
		}
		for _, record := range result.Records {
			rows = append(rows, record.Values)
		}
		return rows, nil
	}
	for _, one := range []struct {
		query string
		rows  *[][]any
	}{
		{`SHOW PRIVILEGES AS COMMANDS YIELD command RETURN command`, &access.privileges},
		{`SHOW USERS AS COMMANDS YIELD user, command RETURN user, command`, &access.users},
		{`SHOW ROLES WITH USERS YIELD role, member RETURN role, member`, &access.members},
		{`CYPHER 25 SHOW AUTH RULES AS COMMANDS YIELD command, roles RETURN command, roles`, &access.rules},
	} {
		rows, err := ask(one.query)
		if err != nil {
			return nil, err
		}
		*one.rows = rows
	}
	names, err := ask(`SHOW DEFAULT DATABASE YIELD name RETURN name`)
	if err != nil {
		return nil, err
	}
	if len(names) == 1 {
		access.home, _ = names[0][0].(string)
	}
	return &access, nil
}

// add writes the commands that create the users and roles into an archive.
func (m *backupMetadata) add(ctx context.Context, servers []neo4j.DriverWithContext, database, archive string) error {
	if !m.users && !m.roles && m.given || strings.EqualFold(database, "system") {
		return nil
	}
	if m.known == nil {
		var problems []error
		for _, server := range servers {
			access, err := readAccess(ctx, server)
			if err == nil {
				m.known = access
				break
			}
			problems = append(problems, err)
		}
		if m.known == nil {
			if err := errors.Join(problems...); m.given {
				return fmt.Errorf("--include-metadata: %w", err)
			} else if !m.warnedOf {
				m.warnedOf = true
				fmt.Fprintf(os.Stderr, "warning: the archives have no users and roles: %v\n", err)
			}
			return nil
		}
	}
	commands := m.known.commands(database, m.users || !m.given, m.roles || !m.given, m.only)
	if commands == "" {
		return nil
	}
	return storage.AddCommands(archive, commands)
}

// builtInRoles are on each server, with privileges for all databases. An archive
// has only what was added to them.
var builtInRoles = []string{"PUBLIC", "admin", "architect", "editor", "publisher", "reader"}

// commands returns the commands for a database. They leave out what has nothing
// to do with it.
func (a *serverAccess) commands(database string, users, roles bool, only []string) string {
	var script strings.Builder
	write := func(format string, args ...any) { fmt.Fprintf(&script, format+";\n", args...) }
	concerned := map[string]bool{}
	var privileges []string
	for _, row := range a.privileges {
		command, _ := row[0].(string)
		restored, named := cypher.RestoredPrivilege(command, database, strings.EqualFold(a.home, database))
		if restored == "" || slices.Contains(privileges, restored) {
			continue
		}
		role := cypher.GrantedRole(restored)
		concerned[role] = concerned[role] || role != "PUBLIC"
		if named || !slices.Contains(builtInRoles, role) || !strings.HasPrefix(command, "GRANT ") {
			privileges = append(privileges, restored)
		}
	}
	if roles {
		for _, role := range slices.Sorted(maps.Keys(concerned)) {
			if !slices.Contains(builtInRoles, role) {
				write("CREATE ROLE %s IF NOT EXISTS", cypher.QuoteName(role))
			}
		}
		for _, privilege := range privileges {
			write("%s", privilege)
		}
		for _, row := range a.rules {
			command, _ := row[0].(string)
			given, _ := row[1].([]any)
			given = slices.DeleteFunc(slices.Clone(given), func(role any) bool { name, _ := role.(string); return !concerned[name] })
			if len(given) == 0 {
				continue
			}
			write("CYPHER 25 %s", cypher.CreatedIfMissing(command))
			for _, role := range given {
				write("CYPHER 25 GRANT ROLE %s TO AUTH RULE %s", cypher.QuoteName(role.(string)), cypher.CreatedName(command))
			}
		}
	}
	if users {
		granted := map[string][]string{}
		for _, row := range a.members {
			role, _ := row[0].(string)
			member, _ := row[1].(string)
			if member != "" && role != "PUBLIC" && concerned[role] {
				granted[member] = append(granted[member], role)
			}
		}
		for _, row := range a.users {
			name, _ := row[0].(string)
			command, _ := row[1].(string)
			if len(granted[name]) == 0 || len(only) != 0 && !slices.Contains(only, name) {
				continue
			}
			write("%s", cypher.CreatedIfMissing(command))
			for _, role := range granted[name] {
				write("GRANT ROLE %s TO %s", cypher.QuoteName(role), cypher.QuoteName(name))
			}
		}
	}
	return script.String()
}
