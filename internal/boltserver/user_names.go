package boltserver

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// userNamePattern matches a user name in a command: an identifier or a
// parameter.
const userNamePattern = `(?:\$?(?:\x60(?:[^\x60]|\x60\x60)*\x60|[\p{L}_][\p{L}\p{N}_]*))`

// userNames reads user names of a command and resolves parameters.
func userNames(params cypher.Params, names ...string) ([]string, error) {
	resolved := make([]string, len(names))
	for index, name := range names {
		if parameter, ok := strings.CutPrefix(strings.TrimSpace(name), "$"); ok {
			value, err := commandParameter(parameter, params)
			if err != nil {
				return nil, err
			}
			if name, ok = value.(string); !ok {
				return nil, &statementError{"Neo.ClientError.Statement.TypeError",
					"Expected parameter $" + unquoteAdminIdentifier(parameter) + " to have type String but was " + cypher.ValueText(value)}
			}
			resolved[index] = name
			continue
		}
		resolved[index] = unquoteAdminIdentifier(name)
	}
	return resolved, nil
}

func validateNewUserName(name string) error {
	if name == "" {
		return argumentError("The provided username is empty.")
	}
	for _, char := range name {
		if char <= ' ' || char > '~' || char == ',' || char == ':' {
			return argumentError("Username '%s' contains illegal characters.\nUse ascii characters that are not ',', ':' or whitespaces.", name)
		}
	}
	return nil
}

func isOwnUser(requester *connState, name string) bool {
	return requester != nil && requester.principal == name
}
