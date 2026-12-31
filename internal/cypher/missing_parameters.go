package cypher

import (
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// MissingParameterError is the error of a query that needs parameters which the
// request does not have.
type MissingParameterError struct{ names, given []string }

// NewMissingParameterError returns the error for the names that the parameters
// do not have.
func NewMissingParameterError(params Params, names ...string) *MissingParameterError {
	var given []string
	for name := range params {
		if !strings.HasPrefix(name, "__gql.") {
			given = append(given, name)
		}
	}
	slices.Sort(given)
	return &MissingParameterError{names, given}
}

func (e *MissingParameterError) Error() string {
	return "cypher: Expected parameter(s): " + strings.Join(e.names, ", ")
}

func (e *MissingParameterError) GQLStatus() *gqlstatus.Status {
	given := "nothing"
	if len(e.given) > 0 {
		given = listOfParameters(e.given)
	}
	return gqlstatus.New("42001").Because("42N81", listOfParameters(e.names), given)
}

func listOfParameters(names []string) string {
	written := make([]string, len(names))
	for i, name := range names {
		written[i] = "$`" + name + "`"
	}
	return listOfColumns(written, "")
}

// parameterNames returns the parameters in a query text, in their order.
func parameterNames(tokens []token) []string {
	var names []string
	for i, t := range tokens {
		switch t.kind {
		case tParam:
			// $any(...) and $all(...) are dynamic labels.
			if (i+1 == len(tokens) || tokens[i+1].kind != tLParen) && !slices.Contains(names, t.text) {
				names = append(names, t.text)
			}
		case tDynamic:
			inner, _ := lex(t.text) // the parser has read it without an error
			for _, name := range parameterNames(inner) {
				if !slices.Contains(names, name) {
					names = append(names, name)
				}
			}
		}
	}
	return names
}

func missingParameters(query *Query, version string, params Params) []string {
	names := slices.Clone(query.parameters)
	for _, clause := range query.Clauses {
		call, ok := clause.(CallClause)
		if !ok || call.ArgsProvided {
			continue
		}
		// A call without parentheses takes its arguments from the parameters.
		procedure, _ := lookupProcedureForVersion(call.Proc, version)
		for _, argument := range procedure.Args {
			if !argument.Optional {
				names = append(names, argument.Name)
			}
		}
	}
	return slices.DeleteFunc(names, func(name string) bool {
		_, given := params[name]
		return given
	})
}

// MissingParameterWarnings returns a notification for a query with EXPLAIN that
// lacks parameters. Without EXPLAIN they are an error.
func MissingParameterWarnings(query *Query, params Params) []any {
	if query == nil || !query.Explain {
		return nil
	}
	missing := missingParameters(query, cypherVersionOf(query, params), params)
	if len(missing) == 0 {
		return nil
	}
	return []any{map[string]any{
		"gql_status": "01N60",
		"neo4j_code": "Neo.ClientNotification.Statement.ParameterNotProvided",
		"title":      "The statement refers to a parameter that was not provided in the request.",
		"description": "Did not supply query with enough parameters. The produced query plan will not be cached and is not executable without EXPLAIN. " +
			"(Missing parameters: " + strings.Join(missing, ", ") + ")",
		"status_description": "warn: parameter missing. The query plan cannot be cached and is not executable without 'EXPLAIN' " +
			"due to the undefined parameter(s) " + listOfParameters(missing) + ". Provide the parameter(s).",
		"diagnostic_record": map[string]any{
			"OPERATION": "", "OPERATION_CODE": "0", "CURRENT_SCHEMA": "/",
			"_classification": "GENERIC", "_severity": "WARNING",
		},
	}}
}
