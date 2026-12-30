package boltserver

import (
	"fmt"
	"maps"
	"slices"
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
					"Expected parameter $" + unquoteAdminIdentifier(parameter) + " to have type String but was " + describeValue(value)}
			}
			resolved[index] = strings.ToLower(name)
			continue
		}
		resolved[index] = normalizeAdminUser(name)
	}
	return resolved, nil
}

// describeValue shows the type and content of a value as Neo4j does.
func describeValue(value any) string {
	switch value := value.(type) {
	case string:
		return `String("` + value + `")`
	case int64:
		return fmt.Sprintf("Long(%d)", value)
	case float64:
		return fmt.Sprintf("Double(%e)", value)
	case bool:
		return fmt.Sprintf("Boolean('%t')", value)
	case []any:
		items := make([]string, len(value))
		for index, item := range value {
			items[index] = describeValue(item)
		}
		return "List{" + strings.Join(items, ", ") + "}"
	case map[string]any:
		entries := make([]string, 0, len(value))
		for _, key := range slices.Sorted(maps.Keys(value)) {
			entries = append(entries, key+" -> "+describeValue(value[key]))
		}
		return "Map{" + strings.Join(entries, ", ") + "}"
	}
	return fmt.Sprint(value)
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
	return requester != nil && strings.EqualFold(requester.principal, name)
}
