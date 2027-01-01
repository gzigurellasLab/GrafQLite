package cypher

import (
	"maps"
	"math"
	"slices"
	"strings"
)

// streamFilter selects the rows of operators that the debugger sends.
type streamFilter struct {
	operators map[int64]*operatorFilter
	variables []string // nil for all of them
	limit     int64    // -1 for no limit
	sent      int64
	errors    int64 // of the predicates
	version   int64 // 1 for the first filter of a stream
}

type operatorFilter struct {
	from, to int64 // the first and the last row
	where    *rowPredicate
}

// readStreamFilter checks the filter of a client against the operators of a
// query.
func readStreamFilter(given map[string]any, operators []watchedOperator, limit int64) (*streamFilter, error) {
	filter := &streamFilter{operators: map[int64]*operatorFilter{}, limit: limit, version: 1}
	for key := range given {
		if !slices.Contains([]string{"limit", "operators", "params", "variables"}, key) {
			return nil, argumentError("Unknown key `%s` in the stream filter. The keys are %s.", key, fmtKeys("limit", "operators", "params", "variables"))
		}
	}
	wrong := func(key string) error {
		return argumentError("Wrong value for `%s` in the stream filter: %s", key, OptionValueText(given[key]))
	}
	if value := given["limit"]; value != nil {
		number, ok := value.(int64)
		if !ok || number < 0 {
			return nil, wrong("limit")
		}
		filter.limit = number
	}
	params, ok := given["params"].(map[string]any)
	if !ok && given["params"] != nil {
		return nil, wrong("params")
	}
	byID := map[int64]watchedOperator{}
	for _, operator := range operators {
		if operator.variables != nil {
			byID[operator.id] = operator
		}
	}
	list, ok := given["operators"].([]any)
	if !ok && given["operators"] != nil {
		return nil, wrong("operators")
	}
	for _, item := range list {
		id, selected, err := readOperatorFilter(item, byID, operators, params)
		if err != nil {
			return nil, err
		}
		filter.operators[id] = selected
	}
	if given["operators"] == nil {
		for id := range byID {
			filter.operators[id] = &operatorFilter{to: math.MaxInt64}
		}
	}
	names, ok := given["variables"].([]any)
	if !ok && given["variables"] != nil {
		return nil, wrong("variables")
	}
	if given["variables"] != nil {
		filter.variables = []string{}
	}
	for _, item := range names {
		name, ok := item.(string)
		if !ok {
			return nil, wrong("variables")
		}
		if !slices.ContainsFunc(slices.Collect(maps.Keys(filter.operators)), func(id int64) bool { return slices.Contains(byID[id].variables, name) }) {
			return nil, argumentError("None of the operators in the stream filter has the variable `%s`.", name)
		}
		filter.variables = append(filter.variables, name)
	}
	return filter, nil
}

func readOperatorFilter(given any, watched map[int64]watchedOperator, operators []watchedOperator, params Params) (int64, *operatorFilter, error) {
	entries, isMap := given.(map[string]any)
	if !isMap {
		entries = map[string]any{"id": given}
	}
	filter := &operatorFilter{to: math.MaxInt64}
	id, ok := entries["id"].(int64)
	if !ok {
		return 0, nil, argumentError("An operator in the stream filter needs its number as `id`: %s", OptionValueText(given))
	}
	operator, ok := watched[id]
	if !ok {
		return 0, nil, unknownOperator(id, operators)
	}
	for key, value := range entries {
		var err error
		valid := true
		switch key {
		case "id":
		case "from":
			filter.from, valid = value.(int64)
		case "to":
			filter.to, valid = value.(int64)
		case "where":
			var text string
			if text, valid = value.(string); valid {
				filter.where, err = readRowPredicate(text, operator.variables, params)
			}
		default:
			err = argumentError("Unknown key `%s` for an operator in the stream filter. The keys are %s.", key, fmtKeys("from", "id", "to", "where"))
		}
		if err == nil && !valid {
			err = argumentError("Wrong value for `%s` of an operator in the stream filter: %s", key, OptionValueText(value))
		}
		if err != nil {
			return 0, nil, err
		}
	}
	return id, filter, nil
}

func (f *streamFilter) full() bool { return f.limit >= 0 && f.sent >= f.limit }

// event returns the event for a row, or nil if the filter does not select it.
func (f *streamFilter) event(ctx *EvalCtx, operator *watchedOperator, number int64, values row, populate string) (map[string]any, error) {
	selected := f.operators[operator.id]
	if selected == nil || number < selected.from || number > selected.to {
		return nil, nil
	}
	if selected.where != nil {
		matches, err := selected.where.matches(ctx, number, values)
		if err != nil {
			f.errors++
			return nil, nil
		}
		if !matches {
			return nil, nil
		}
	}
	variables, err := variablesAt(ctx, operator, values, f.variables, populate)
	if err != nil {
		return nil, err
	}
	f.sent++
	return map[string]any{
		"type": "RowData", "operatorId": operator.id, "rowNumber": number, "variables": variables,
		"cachedProperties": map[string]any{}, "filterVersion": f.version,
	}, nil
}

// variablesAt returns the variables of a row of an operator, or only the wanted
// ones, as the user of the query sees them.
func variablesAt(ctx *EvalCtx, operator *watchedOperator, values row, wanted []string, populate string) (map[string]any, error) {
	variables := map[string]any{}
	for _, name := range operator.variables {
		if value, exists := values[name]; exists && (wanted == nil || slices.Contains(wanted, name)) {
			visible, err := sanitizeVisibleValue(ctx, value)
			if err != nil {
				return nil, err
			}
			variables[name] = populatedValue(wireValue(visible), populate)
		}
	}
	return variables, nil
}

// rowPredicate is a condition on a row of an operator.
type rowPredicate struct {
	condition Expr
	params    Params
}

const rowNumberParam = "debug.rowNumber()"

func readRowPredicate(text string, variables []string, params Params) (*rowPredicate, error) {
	wrong := func(reason error) error {
		return argumentError("Wrong predicate `%s`: %s", text, strings.TrimPrefix(reason.Error(), "cypher: "))
	}
	replaced, err := replaceRowNumber(text)
	if err != nil {
		return nil, wrong(err)
	}
	// As a query, it goes through all the checks of an expression.
	query, err := Parse("CYPHER 25 RETURN (" + replaced + "\n) AS selected")
	if err != nil {
		return nil, wrong(err)
	}
	returned, ok := query.Clauses[0].(ReturnClause)
	if !ok || len(query.Clauses) != 1 || query.Union != nil || query.NextQuery != nil || len(returned.Items) != 1 || returned.Distinct || returned.Order != nil || returned.Skip != nil || returned.Limit != nil {
		return nil, argumentError("Wrong predicate `%s`: it is not one expression", text)
	}
	condition := returned.Items[0].Expr
	if functions, err := UserDefinedFunctionsCalled(query.text); err != nil || len(functions) != 0 || readsDatabase(condition) {
		return nil, argumentError("Wrong predicate `%s`: it can use the row of the operator, but not the database", text)
	}
	own := Params{rowNumberParam: int64(0), CypherVersionParam: "25"}
	for name, value := range params {
		if !strings.HasPrefix(name, "__gql") {
			own[name] = value
		}
	}
	if err := analyzeQueryForVersion(query, variables, "25", own); err != nil {
		return nil, wrong(err)
	}
	if missing := missingParameters(query, "25", own); len(missing) != 0 {
		return nil, wrong(NewMissingParameterError(nil, missing...))
	}
	return &rowPredicate{condition, own}, nil
}

func readsDatabase(expression Expr) bool {
	if expressionContainsSubquery(expression) {
		return true
	}
	reads := false
	walk(expression, func(expression Expr) bool {
		switch expression.(type) {
		case PatternExpr, PatternCompExpr:
			reads = true
		}
		return !reads
	})
	return reads
}

// replaceRowNumber replaces debug.rowNumber() by a parameter.
func replaceRowNumber(text string) (string, error) {
	tokens, err := lex(text)
	if err != nil {
		return "", err
	}
	var replaced strings.Builder
	written := 0
	words := []string{"debug", ".", "rowNumber", "(", ")"}
	for index := range tokens {
		if index+len(words) > len(tokens) {
			break
		}
		matches := true
		for offset, word := range words {
			token := tokens[index+offset]
			matches = matches && text[token.start:token.end] == word
		}
		if matches {
			replaced.WriteString(text[written:tokens[index].start])
			replaced.WriteString("$`" + rowNumberParam + "`")
			written = tokens[index+len(words)-1].end
		}
	}
	replaced.WriteString(text[written:])
	return replaced.String(), nil
}

func (p *rowPredicate) matches(ctx *EvalCtx, number int64, values row) (bool, error) {
	params := maps.Clone(p.params)
	params[rowNumberParam] = number
	if filter := ctx.params[EntityPropertyAccessFilterParam]; filter != nil {
		params[EntityPropertyAccessFilterParam] = filter
	}
	value, err := evalExpr(values, NewEvalCtx(ctx.g, params), p.condition)
	if err != nil {
		return false, err
	}
	return boolVal(value)
}
