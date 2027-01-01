package boltserver

import (
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

type supportedPrivilege struct {
	action, target, qualifier string
	scopes                    []string
}

// privilegeDescriptions is kept next to the privilege catalog so SHOW
// SUPPORTED PRIVILEGES describes the authorization effect, not just the
// spelling of an action. These descriptions intentionally describe the
// behavior implemented by GrafQLite's local authorization engine.
var privilegeDescriptions = map[string]string{
	"access":                        "Allows connecting to and querying the selected database.",
	"start":                         "Allows starting the selected database.",
	"stop":                          "Allows stopping the selected database.",
	"create index":                  "Allows creating indexes in the selected database.",
	"drop index":                    "Allows dropping indexes in the selected database.",
	"show index":                    "Allows listing indexes in the selected database.",
	"index management":              "Allows creating, dropping, and listing indexes in the selected database.",
	"create constraint":             "Allows creating constraints in the selected database.",
	"drop constraint":               "Allows dropping constraints in the selected database.",
	"show constraint":               "Allows listing constraints and the current graph type in the selected database.",
	"constraint management":         "Allows creating, dropping, and listing constraints in the selected database.",
	"name management":               "Allows creating new labels, relationship types, and property names in the selected database.",
	"create new label":              "Allows introducing new node labels in the selected database.",
	"create new type":               "Allows introducing new relationship types in the selected database.",
	"create new name":               "Allows introducing new property names in the selected database.",
	"create new property name":      "Allows introducing new property names in the selected database.",
	"transaction management":        "Allows listing and terminating transactions for the selected users in the selected database.",
	"show transaction":              "Allows listing transactions for the selected users in the selected database.",
	"terminate transaction":         "Allows terminating transactions for the selected users in the selected database.",
	"create database":               "Allows creating standard databases.",
	"create composite database":     "Allows creating composite databases.",
	"drop database":                 "Allows dropping standard databases.",
	"drop composite database":       "Allows dropping composite databases.",
	"alter database":                "Allows modifying the selected standard database.",
	"set database access":           "Allows changing the selected database between read-only and read-write access.",
	"set database default language": "Allows changing the selected database's default Cypher language version.",
	"alter composite database":      "Allows modifying the selected composite database.",
	"database management":           "Allows managing database and alias lifecycle, including creation, alteration, access, and removal.",
	"composite database management": "Allows creating, altering, and dropping composite databases.",
	"alias management":              "Allows creating, altering, dropping, and listing database aliases.",
	"create alias":                  "Allows creating database aliases.",
	"alter alias":                   "Allows modifying database aliases.",
	"drop alias":                    "Allows dropping database aliases.",
	"show database":                 "Allows listing database metadata.",
	"show alias":                    "Allows listing database aliases.",
	"create role":                   "Allows creating roles.",
	"drop role":                     "Allows dropping roles.",
	"rename role":                   "Allows renaming roles.",
	"assign role":                   "Allows assigning roles to users.",
	"remove role":                   "Allows removing role assignments from users.",
	"show role":                     "Allows listing roles and role metadata.",
	"role management":               "Allows creating, dropping, renaming, assigning, removing, and listing roles.",
	"create user":                   "Allows creating users.",
	"alter user":                    "Allows modifying user properties.",
	"rename user":                   "Allows renaming users.",
	"drop user":                     "Allows dropping users.",
	"show user":                     "Allows listing users and user metadata.",
	"show user credentials":         "Allows viewing user credential metadata.",
	"user management":               "Allows creating, altering, renaming, dropping, and listing users.",
	"impersonate":                   "Allows executing queries as the selected users.",
	"set user metadata":             "Allows setting user metadata.",
	"show user metadata":            "Allows viewing user metadata.",
	"user metadata management":      "Allows setting and viewing user metadata.",
	"set passwords":                 "Allows setting user passwords.",
	"set auth":                      "Allows changing user authentication configuration.",
	"set user status":               "Allows changing whether users are suspended.",
	"set user home database":        "Allows changing a user's home database.",
	"assign privilege":              "Allows granting or denying privileges to roles.",
	"remove privilege":              "Allows revoking privileges from roles.",
	"show privilege":                "Allows listing role, user, and supported privileges.",
	"privilege management":          "Allows assigning, removing, and listing privileges.",
	"create auth rule":              "Allows creating authentication rules.",
	"alter auth rule":               "Allows changing authentication rules.",
	"drop auth rule":                "Allows dropping authentication rules.",
	"rename auth rule":              "Allows renaming authentication rules.",
	"show auth rule":                "Allows listing authentication rules.",
	"auth rule management":          "Allows creating, altering, renaming, dropping, and listing authentication rules.",
	"create server":                 "Allows registering a server in the local topology catalog.",
	"enable server":                 "Allows enabling a server in the local topology catalog.",
	"alter server":                  "Allows changing server metadata in the local topology catalog.",
	"drop server":                   "Allows removing a server from the local topology catalog.",
	"rename server":                 "Allows renaming a server in the local topology catalog.",
	"reallocate database":           "Allows reallocating database placements in the local topology catalog.",
	"deallocate database":           "Allows deallocating database placements from selected servers.",
	"show servers":                  "Allows listing servers and their local topology metadata.",
	"server management":             "Allows managing servers and database allocations in the local topology catalog.",
	"show setting":                  "Allows viewing matching server configuration settings.",
	"write secrets":                 "enables the specified roles to write secrets to the secrets manager",
	"execute admin procedures":      "Allows executing registered administrative procedures.",
	"all graph privileges":          "Allows all graph data operations on the selected graph elements.",
	"all database privileges":       "Allows all database privileges except start/stop, database modification, and transaction management.",
	"all dbms privileges":           "Allows all supported DBMS administrative actions.",
	"load":                          "Allows loading data from permitted external sources.",
	"traverse":                      "Allows traversing matching nodes and relationships.",
	"read":                          "Allows reading the selected property on matching graph elements.",
	"match":                         "Allows matching graph patterns and reading selected properties.",
	"create":                        "Allows creating matching nodes and relationships.",
	"delete":                        "Allows deleting matching nodes and relationships.",
	"write":                         "Allows creating and modifying matching nodes, relationships, and properties.",
	"merge":                         "Allows creating or matching the selected graph elements with MERGE.",
	"set label":                     "Allows adding the selected labels to nodes.",
	"remove label":                  "Allows removing the selected labels from nodes.",
	"set property":                  "Allows setting the selected properties on matching graph elements.",
	"remove property":               "Allows removing the selected properties from matching graph elements.",
}

// neo4j526PrivilegeDescriptions preserves the descriptions exposed by the
// Neo4j Enterprise 5.26 SHOW SUPPORTED PRIVILEGES catalog for its core rows.
// GrafQLite-only privilege extensions continue to use privilegeDescriptions.
var neo4j526PrivilegeDescriptions = map[string]string{
	"access\x00\x00database":                         "allows access to a specific database or remote database alias",
	"alias management\x00\x00dbms":                   "enables the specified roles to list, create, delete, and modify aliases",
	"all database privileges\x00\x00database":        "allows access, index, constraint, and name management for the specified database or remote database alias",
	"all dbms privileges\x00\x00dbms":                "enables the specified roles to use execute, role, user, privilege, database, alias, and server management",
	"all graph privileges\x00\x00graph":              "allows all READ and WRITE operations on an entire graph",
	"alter alias\x00\x00dbms":                        "enables the specified roles to modify aliases",
	"alter auth rule\x00\x00dbms":                    "enables the specified roles to modify auth rules",
	"alter composite database\x00\x00database":       "allows the specified composite database to be modified",
	"alter composite database\x00\x00dbms":           "enables the specified roles to modify composite databases",
	"alter database\x00\x00database":                 "allows the specified standard database to be modified",
	"alter database\x00\x00dbms":                     "enables the specified roles to modify standard databases",
	"auth rule management\x00\x00dbms":               "enables the specified roles to create, delete, modify, remove, and list auth rules",
	"alter user\x00\x00dbms":                         "enables the specified roles to modify users",
	"assign privilege\x00\x00dbms":                   "enables the specified roles to assign privileges using the GRANT and DENY commands",
	"assign role\x00\x00dbms":                        "enables the specified roles to assign roles to users",
	"composite database management\x00\x00dbms":      "enables the specified roles to create, delete and modify composite databases",
	"constraint management\x00\x00database":          "allows constraints to be created, deleted, and listed on the specified database",
	"create\x00\x00graph":                            "allows creating nodes and relationships",
	"create alias\x00\x00dbms":                       "enables the specified roles to create new aliases",
	"create auth rule\x00\x00dbms":                   "enables the specified roles to create auth rules",
	"create composite database\x00\x00dbms":          "enables the specified roles to create new composite databases",
	"create constraints\x00\x00database":             "allows constraints to be created on the specified database",
	"create database\x00\x00dbms":                    "enables the specified roles to create new standard databases",
	"create indexes\x00\x00database":                 "allows indexes to be created on the specified database",
	"create new node labels\x00\x00database":         "allows new node labels to be created",
	"create new property names\x00\x00database":      "allows property names to be created, so that nodes and relationships can have properties assigned with these names",
	"create new relationship types\x00\x00database":  "allows new relationship types to be created",
	"create role\x00\x00dbms":                        "enables the specified roles to create new roles",
	"create user\x00\x00dbms":                        "enables the specified roles to create new users",
	"database management\x00\x00dbms":                "enables the specified roles to create, delete, and modify databases",
	"delete\x00\x00graph":                            "allows deleting nodes and relationships",
	"drop alias\x00\x00dbms":                         "enables the specified roles to delete aliases",
	"drop auth rule\x00\x00dbms":                     "enables the specified roles to delete auth rules",
	"drop composite database\x00\x00dbms":            "enables the specified roles to delete composite databases",
	"drop constraints\x00\x00database":               "allows constraints to be deleted on the specified database",
	"drop database\x00\x00dbms":                      "enables the specified roles to delete standard databases",
	"drop indexes\x00\x00database":                   "allows indexes to be deleted on the specified database",
	"drop role\x00\x00dbms":                          "enables the specified roles to delete roles",
	"drop user\x00\x00dbms":                          "enables the specified roles to delete users",
	"execute admin procedures\x00\x00dbms":           "enables the specified roles to execute procedures annotated with @Admin. The procedures are executed with elevated privileges",
	"execute boosted function\x00function\x00dbms":   "enables the specified roles to execute the specified user defined functions with elevated privileges",
	"execute boosted procedure\x00procedure\x00dbms": "enables the specified roles to execute the specified procedures with elevated privileges",
	"execute function\x00function\x00dbms":           "enables the specified roles to execute the specified user defined functions",
	"execute procedure\x00procedure\x00dbms":         "enables the specified roles to execute the specified procedures",
	"impersonate\x00username\x00dbms":                "enables the specified roles to impersonate the specified users",
	"index management\x00\x00database":               "allows indexes to be created, deleted, and listed on the specified database",
	"load\x00\x00all data":                           "allows LOAD CSV to load data from any location",
	"load\x00\x00cidr":                               "allows LOAD CSV to load data from the specified CIDR location",
	"match\x00property\x00graph":                     "enabling an entity to be found and its properties read",
	"merge\x00property\x00graph":                     "allows MATCH, CREATE and SET PROPERTY to apply the MERGE command",
	"name management\x00\x00database":                "allows all of the name management capabilities: node labels, relationship types, and property names",
	"privilege management\x00\x00dbms":               "enables the specified roles to list, assign, and remove privileges",
	"read\x00property\x00graph":                      "enables the specified properties of the found entities to be read",
	"remove label\x00label\x00graph":                 "allows removing the specified node labels using the REMOVE clause",
	"remove privilege\x00\x00dbms":                   "enables the specified roles to remove privileges using the REVOKE command",
	"remove role\x00\x00dbms":                        "enables the specified roles to remove roles from users",
	"rename role\x00\x00dbms":                        "enables the specified roles to change the name of roles",
	"rename auth rule\x00\x00dbms":                   "enables the specified roles to rename auth rules",
	"read secrets\x00secret\x00dbms":                 "enables the specified roles to read secrets stored in the secrets manager",
	"secrets management\x00\x00dbms":                 "enables the specified roles to read from, write to, and show secrets stored in the secrets manager",
	"rename user\x00\x00dbms":                        "enables the specified roles to change the name of users",
	"role management\x00\x00dbms":                    "enables the specified roles to create, delete, modify, assign, remove, and list roles",
	"server management\x00\x00dbms":                  "enables the specified roles to show, enable, rename, alter, reallocate, deallocate, and drop servers",
	"set auth\x00\x00dbms":                           "enables the specified roles to modify users' auth information",
	"set database access\x00\x00dbms":                "enables the specified roles to modify access to standard databases",
	"set database access\x00\x00database":            "allows modifying the database access on a specific standard database",
	"set database default language\x00\x00database":  "allows modifying the default language of a specific standard database",
	"set database default language\x00\x00dbms":      "enables the specified roles to modify the default Cypher language version of a standard database",
	"set label\x00label\x00graph":                    "allows setting the specified node labels using the SET clause",
	"set password\x00\x00dbms":                       "enables the specified roles to modify users' passwords and whether those passwords must be changed upon first login",
	"set property\x00property\x00graph":              "allows setting and removing properties on nodes and relationships",
	"set user home database\x00\x00dbms":             "enables the specified roles to modify users' home database",
	"set user status\x00\x00dbms":                    "enables the specified roles to modify the account status of users",
	"show alias\x00\x00dbms":                         "enables the specified roles to list aliases",
	"show auth rule\x00\x00dbms":                     "enables the specified roles to list auth rules",
	"show secrets\x00\x00dbms":                       "enables the specified roles to show secrets stored in the secrets manager",
	"show constraints\x00\x00database":               "allows constraints to be listed on the specified database",
	"show indexes\x00\x00database":                   "allows indexes to be listed on the specified database",
	"show privilege\x00\x00dbms":                     "enables the specified roles to list privileges",
	"show role\x00\x00dbms":                          "enables the specified roles to list roles",
	"show servers\x00\x00dbms":                       "enables the specified roles to show servers",
	"show settings\x00setting\x00dbms":               "enables the specified roles to show the specified configuration settings",
	"show transactions\x00username\x00database":      "allows listing transactions and queries for the specified users on the specified database",
	"show user\x00\x00dbms":                          "enables the specified roles to list users",
	"show user credentials\x00\x00dbms":              "enables the specified roles to list users with hashed credentials as commands",
	"set user metadata\x00\x00dbms":                  "enables the specified roles to set and remove attributes and tags on users",
	"show user metadata\x00\x00dbms":                 "enables the specified roles to view attributes and tags on users",
	"user metadata management\x00\x00dbms":           "enables the specified roles to set, remove, and view attributes and tags on users",
	"start\x00\x00database":                          "allows the specified database to be started",
	"stop\x00\x00database":                           "allows the specified database to be stopped",
	"terminate transactions\x00username\x00database": "allows ending transactions and queries for the specified users on the specified database",
	"transaction management\x00username\x00database": "allows listing and ending transactions and queries for the specified users on the specified database",
	"traverse\x00\x00graph":                          "enables the specified entities to be found",
	"user management\x00\x00dbms":                    "enables the specified roles to create, delete, modify, and list users",
	"write\x00\x00graph":                             "allows all WRITE operations on an entire graph",
}

func supportedPrivilegeDescription(definition supportedPrivilege) string {
	key := definition.action + "\x00" + definition.qualifier + "\x00" + definition.target
	if description, ok := neo4j526PrivilegeDescriptions[key]; ok {
		return description
	}
	return describeSupportedPrivilege(definition.action, definition.qualifier)
}

func describeSupportedPrivilege(action, qualifier string) string {
	if strings.HasPrefix(action, "execute") {
		switch qualifier {
		case "procedure":
			if strings.Contains(action, "boosted") {
				return "Allows executing matching procedures with elevated privileges."
			}
			return "Allows executing matching procedures."
		case "boosted procedure":
			return "Allows executing matching procedures with elevated privileges."
		case "function":
			if strings.Contains(action, "boosted") {
				return "Allows executing matching user-defined functions with elevated privileges."
			}
			return "Allows executing matching user-defined functions."
		case "boosted function":
			return "Allows executing matching user-defined functions with elevated privileges."
		}
	}
	if description, ok := privilegeDescriptions[action]; ok {
		return description
	}
	if normalized, _ := cypher.PrivilegeAction(action); normalized != "" {
		if description, ok := privilegeDescriptions[strings.ToLower(normalized)]; ok {
			return description
		}
	}
	return "Allows " + action + " operations."
}

// showSupportedPrivileges is intentionally derived from the local action
// vocabulary of the parser. It describes this server's
// actual grantable surface rather than advertising Neo4j actions that the
// embedded authorization engine cannot enforce.
func showSupportedPrivileges() *cypher.Result {
	var definitions []supportedPrivilege
	add := func(target, qualifier string, scopes []string, actions ...string) {
		for _, action := range actions {
			if normalized, _ := cypher.PrivilegeAction(action); normalized == "" {
				continue
			}
			definitions = append(definitions, supportedPrivilege{
				action: strings.ToLower(action), target: target, qualifier: qualifier,
				scopes: append([]string(nil), scopes...),
			})
		}
	}
	// These core rows mirror the supported-privilege inventory returned by a
	// Neo4j Enterprise 5.26 DBMS. The accepted GRANT/DENY aliases continue to
	// normalize to GrafQLite's internal action names.
	add("graph", "", []string{"elements", "nodes", "pattern", "relationships"}, "TRAVERSE")
	add("graph", "property", []string{"elements", "nodes", "pattern", "relationships"}, "READ", "MATCH")
	add("graph", "", []string{"elements", "nodes", "relationships"}, "CREATE", "DELETE")
	add("graph", "property", []string{"elements", "nodes", "relationships"}, "MERGE", "SET PROPERTY")
	add("graph", "label", nil, "SET LABEL", "REMOVE LABEL")
	add("graph", "", nil, "WRITE")
	add("graph", "", nil, "ALL GRAPH PRIVILEGES")

	add("database", "", nil, "ACCESS", "ALL DATABASE PRIVILEGES", "CONSTRAINT MANAGEMENT", "CREATE CONSTRAINTS", "CREATE INDEXES", "CREATE NEW NODE LABELS", "CREATE NEW PROPERTY NAMES", "CREATE NEW RELATIONSHIP TYPES", "DROP CONSTRAINTS", "DROP INDEXES", "INDEX MANAGEMENT", "NAME MANAGEMENT", "SHOW CONSTRAINTS", "SHOW INDEXES", "START", "STOP")
	add("database", "username", nil, "SHOW TRANSACTIONS", "TERMINATE TRANSACTIONS", "TRANSACTION MANAGEMENT")
	add("all data", "", nil, "LOAD")
	add("cidr", "", nil, "LOAD")
	add("dbms", "", nil,
		"ALIAS MANAGEMENT", "ALL DBMS PRIVILEGES", "ALTER ALIAS", "ALTER AUTH RULE", "ALTER DATABASE", "ALTER COMPOSITE DATABASE", "ALTER USER", "ASSIGN PRIVILEGE", "ASSIGN ROLE",
		"AUTH RULE MANAGEMENT", "COMPOSITE DATABASE MANAGEMENT", "CREATE ALIAS", "CREATE AUTH RULE", "CREATE COMPOSITE DATABASE", "CREATE DATABASE", "CREATE ROLE", "CREATE USER",
		"DATABASE MANAGEMENT", "DROP ALIAS", "DROP AUTH RULE", "DROP COMPOSITE DATABASE", "DROP DATABASE", "DROP ROLE", "DROP USER", "EXECUTE ADMIN PROCEDURES",
		"PRIVILEGE MANAGEMENT", "REMOVE PRIVILEGE", "REMOVE ROLE", "RENAME ROLE", "RENAME USER", "ROLE MANAGEMENT", "SERVER MANAGEMENT",
		"RENAME AUTH RULE", "SET AUTH", "SET DATABASE ACCESS", "SET DATABASE DEFAULT LANGUAGE", "SET HOME DATABASE", "SET PASSWORD", "SET USER STATUS", "SET USER METADATA", "SHOW ALIAS", "SHOW AUTH RULE", "SHOW PRIVILEGE", "SHOW ROLE",
		"SHOW SERVERS", "SHOW USER", "SHOW USER CREDENTIALS", "SHOW USER METADATA", "USER MANAGEMENT", "USER METADATA MANAGEMENT")
	add("dbms", "username", nil, "IMPERSONATE")
	add("dbms", "setting", nil, "SHOW SETTINGS")
	for _, qualifier := range []string{"procedure", "boosted procedure", "function", "boosted function"} {
		definitions = append(definitions, supportedPrivilege{
			action: "execute " + qualifier, target: "dbms", qualifier: strings.TrimPrefix(qualifier, "boosted "),
		})
	}

	// GrafQLite-specific administration and metadata operations remain visible
	// as explicit extensions rather than being confused with Neo4j 5.26 rows.
	add("database", "", nil, "SET DATABASE DEFAULT LANGUAGE", "SET DATABASE ACCESS", "ALTER DATABASE", "ALTER COMPOSITE DATABASE", "CREATE NEW LABEL", "CREATE NEW TYPE", "CREATE NEW NAME", "CREATE NEW PROPERTY NAME", "CREATE INDEX", "DROP INDEX", "SHOW INDEX", "CREATE CONSTRAINT", "DROP CONSTRAINT", "SHOW CONSTRAINT")
	add("database", "username", nil, "SHOW TRANSACTION", "TERMINATE TRANSACTION")
	add("dbms", "", nil, "CREATE SERVER", "ENABLE SERVER", "ALTER SERVER", "DROP SERVER", "RENAME SERVER", "REALLOCATE DATABASE", "DEALLOCATE DATABASE", "SHOW DATABASE", "SHOW SETTING", "SHOW SECRETS", "SECRETS MANAGEMENT", "WRITE SECRETS")
	add("dbms", "secret", nil, "READ SECRETS")
	add("dbms", "", nil, "SET PASSWORDS", "SET USER HOME DATABASE")

	sort.Slice(definitions, func(i, j int) bool {
		left, right := definitions[i], definitions[j]
		leftKey := left.action + "\x00" + left.target + "\x00" + left.qualifier + "\x00" + strings.Join(left.scopes, ",")
		rightKey := right.action + "\x00" + right.target + "\x00" + right.qualifier + "\x00" + strings.Join(right.scopes, ",")
		return leftKey < rightKey
	})

	result := &cypher.Result{Columns: []string{"action", "qualifier", "target", "scope", "description"}}
	for _, definition := range definitions {
		var qualifier, scopes any
		if definition.qualifier != "" {
			qualifier = definition.qualifier
		}
		if definition.scopes != nil {
			values := make([]any, len(definition.scopes))
			for i, scope := range definition.scopes {
				values[i] = scope
			}
			scopes = values
		}
		description := supportedPrivilegeDescription(definition)
		row := []any{definition.action, qualifier, definition.target, scopes, description}
		result.Rows = append(result.Rows, row)
		result.RawRows = append(result.RawRows, row)
	}
	return result
}
