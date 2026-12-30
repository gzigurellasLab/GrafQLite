package boltserver

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

const minimumPasswordLength = 8

// statementError is an error with a known Neo4j status code.
type statementError struct{ code, message string }

func (e *statementError) Error() string { return e.message }

func argumentError(format string, arguments ...any) error {
	return &statementError{"Neo.ClientError.Statement.ArgumentError", fmt.Sprintf(format, arguments...)}
}

func userSyntaxError(format string, arguments ...any) error {
	return &statementError{"Neo.ClientError.Statement.SyntaxError", fmt.Sprintf(format, arguments...)}
}

// validateNewPassword applies Neo4j's password policy. A password given in
// encrypted form cannot be checked.
func validateNewPassword(password string) error {
	if _, _, encrypted := splitLocalEncryptedPassword(password); encrypted {
		return nil
	}
	if password == "" {
		return argumentError("A password cannot be empty.")
	}
	if utf8.RuneCountInString(password) < minimumPasswordLength {
		return argumentError("A password must be at least %d characters.", minimumPasswordLength)
	}
	return nil
}

// normalizePasswordClauses rewrites the spellings that Neo4j accepts for the
// password clauses of CREATE USER and ALTER USER into the ones the option
// parsers read: it resolves password parameters, and drops PLAINTEXT and
// PROVIDER. It also rejects a CHANGE clause where the grammar has none.
func normalizePasswordClauses(tokens []userOptionToken, params cypher.Params) ([]userOptionToken, error) {
	keyword := func(index int, word string) bool {
		return index >= 0 && index < len(tokens) && !tokens[index].quoted && strings.EqualFold(tokens[index].value, word)
	}
	normalized := make([]userOptionToken, 0, len(tokens))
	braces := 0
	for index := 0; index < len(tokens); index++ {
		token := tokens[index]
		switch {
		case keyword(index, "{"):
			braces++
		case keyword(index, "}"):
			braces--
		case keyword(index, "PLAINTEXT") && keyword(index+1, "PASSWORD"),
			keyword(index, "PROVIDER") && keyword(index-1, "AUTH"):
			continue
		case keyword(index, "CHANGE"):
			afterPassword := index >= 2 && keyword(index-2, "PASSWORD") && !keyword(index-1, "CHANGE")
			if !keyword(index-1, "PASSWORD") && (braces != 0 || !afterPassword) {
				return nil, userSyntaxError("Invalid input 'CHANGE': expected 'SET'")
			}
		case keyword(index-1, "PASSWORD") && !token.quoted && strings.HasPrefix(token.value, "$"):
			value, err := passwordParameter(token.value, params)
			if err != nil {
				return nil, err
			}
			token = userOptionToken{value: value, quoted: true}
		}
		normalized = append(normalized, token)
	}
	return normalized, nil
}

// parseAlterUserOptionsForAuthorization reads which changes a command asks for.
// Authorization comes before the parameters are checked, so a parameter counts
// as a password whatever its value; the result must not be applied.
func parseAlterUserOptionsForAuthorization(raw string) (userAlterations, error) {
	tokens, err := tokenizeUserOptions(raw)
	if err != nil {
		return userAlterations{}, err
	}
	params := cypher.Params{}
	for _, token := range tokens {
		if !token.quoted && strings.HasPrefix(token.value, "$") {
			params[unquoteAdminIdentifier(token.value[1:])] = "any password"
		}
	}
	return parseAlterUserOptions(raw, params)
}

func passwordParameter(token string, params cypher.Params) (string, error) {
	name := strings.TrimPrefix(token, "$")
	value, err := commandParameter(name, params)
	if err != nil {
		return "", err
	}
	password, ok := value.(string)
	if !ok {
		// The message must not contain the value.
		valueType, _, _ := strings.Cut(describeValue(value), "(")
		valueType, _, _ = strings.Cut(valueType, "{")
		return "", &statementError{"Neo.ClientError.Statement.TypeError", fmt.Sprintf("Expected password parameter $%s to have type String but was %s", unquoteAdminIdentifier(name), valueType)}
	}
	return password, nil
}

func commandParameter(name string, params cypher.Params) (any, error) {
	name = unquoteAdminIdentifier(name)
	value, ok := params[name]
	if !ok || value == nil || strings.HasPrefix(name, "__gql.") {
		return nil, &statementError{"Neo.ClientError.Statement.ParameterMissing", "Expected parameter(s): " + name}
	}
	return value, nil
}

// parseCurrentUserPasswords reads "'old' TO 'new'". Each side is a string or a
// parameter.
func parseCurrentUserPasswords(raw string, params cypher.Params) (oldPassword, newPassword string, err error) {
	tokens, err := tokenizeUserOptions(raw)
	if err != nil {
		return "", "", err
	}
	if len(tokens) != 3 || tokens[1].quoted || !strings.EqualFold(tokens[1].value, "TO") {
		return "", "", userSyntaxError("ALTER CURRENT USER requires SET PASSWORD FROM 'old' TO 'new'")
	}
	passwords := [2]string{}
	for index, token := range []userOptionToken{tokens[0], tokens[2]} {
		switch {
		case token.quoted:
			passwords[index] = token.value
		case strings.HasPrefix(token.value, "$"):
			if passwords[index], err = passwordParameter(token.value, params); err != nil {
				return "", "", err
			}
		default:
			return "", "", userSyntaxError("Invalid input '%s': expected a parameter or a string", token.value)
		}
	}
	return passwords[0], passwords[1], nil
}
