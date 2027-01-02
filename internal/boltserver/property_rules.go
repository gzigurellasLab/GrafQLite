package boltserver

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const (
	nativeUserTags = "abac.native.user_tags"
	pluginUserTags = "abac.plugin.user_tags"
)

var (
	ruleParameterRE = regexp.MustCompile("\\$(?:[\\p{L}_\\p{N}]+|`(?:[^`]|``)+`)")
	currentTimeRE   = regexp.MustCompile(`(?i)\b(?:date|datetime|localdatetime|time|localtime)(?:\s*\(\s*\)|\s*\.\s*(?:transaction|statement|realtime)\s*\([^()]*\))`)
	abacFunctionRE  = regexp.MustCompile(`(?i)\babac\s*\.`)
	userTagsRE      = regexp.MustCompile(`(?i)\babac\.(native|plugin)\.user_tags\s*\(\s*\)`)
)

// fixRuleValues writes the values of the parameters and of the current time
// into the text of a property rule. A rule must never read the parameters of
// the query that it restricts.
func fixRuleValues(text string, params cypher.Params) (string, error) {
	var failure error
	write := func(expression string) string {
		value, err := ruleValue(expression, params)
		if err == nil {
			var literal string
			if literal, err = ruleLiteral(value); err == nil {
				return literal
			}
		}
		if failure == nil {
			failure = err
		}
		return expression
	}
	text = replaceCypherCallsOutsideLiterals(text, ruleParameterRE, write)
	text = replaceCypherCallsOutsideLiterals(text, currentTimeRE, write)
	return text, failure
}

func ruleValue(expression string, params cypher.Params) (any, error) {
	query, err := cypher.Parse("CYPHER 25 RETURN (" + expression + ")")
	if err != nil {
		return nil, err
	}
	params = maps.Clone(params)
	if params == nil {
		params = cypher.Params{}
	}
	params[cypher.CypherVersionParam] = "25"
	result, err := cypher.ExecParams(graph.New(), query, params)
	if err != nil {
		return nil, err
	}
	return result.WireRows()[0][0], nil
}

// ruleLiteral writes a value as an expression.
func ruleLiteral(value any) (string, error) {
	switch value := value.(type) {
	case nil:
		return "null", nil
	case bool:
		return strconv.FormatBool(value), nil
	case int64:
		return strconv.FormatInt(value, 10), nil
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return "", errors.New("a property rule cannot contain NaN or an infinite number")
		}
		text := strconv.FormatFloat(value, 'f', -1, 64)
		if !strings.Contains(text, ".") {
			text += ".0"
		}
		return text, nil
	case string:
		return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(value) + "'", nil
	case []any:
		items := make([]string, len(value))
		for i, item := range value {
			text, err := ruleLiteral(item)
			if err != nil {
				return "", err
			}
			items[i] = text
		}
		return "[" + strings.Join(items, ", ") + "]", nil
	case map[string]any:
		var items []string
		for _, key := range slices.Sorted(maps.Keys(value)) {
			text, err := ruleLiteral(value[key])
			if err != nil {
				return "", err
			}
			items = append(items, renderPrivilegeNames([]string{key})+": "+text)
		}
		return "{" + strings.Join(items, ", ") + "}", nil
	}
	text, err := ruleValue("[valueType($value), toStringOrNull($value)]", cypher.Params{"value": value})
	if err != nil {
		return "", err
	}
	described, _ := text.([]any)
	if len(described) != 2 {
		return "", fmt.Errorf("a property rule cannot contain a value of type %T", value)
	}
	function := map[string]string{
		"DATE NOT NULL": "date", "DURATION NOT NULL": "duration", "LOCAL TIME NOT NULL": "localtime", "ZONED TIME NOT NULL": "time",
		"LOCAL DATETIME NOT NULL": "localdatetime", "ZONED DATETIME NOT NULL": "datetime",
	}[fmt.Sprint(described[0])]
	content, isText := described[1].(string)
	if function == "" || !isText {
		return "", fmt.Errorf("a property rule cannot contain a value of type %s", strings.TrimSuffix(fmt.Sprint(described[0]), " NOT NULL"))
	}
	return function + "('" + content + "')", nil
}

// storedPredicate is the form in which the predicate of a property rule is
// stored and shown: with its values and with the property first.
func storedPredicate(predicate string, params cypher.Params, effect string) (string, error) {
	predicate, err := fixRuleValues(predicate, params)
	if err != nil {
		return "", err
	}
	parts := splitPrivilegePredicateAnd(predicate)
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if abacFunctionRE.MatchString(part) {
			if part, err = userTagsPredicate(part, effect); err != nil {
				return "", err
			}
		} else if call, isCall := ruleExpression(part).(cypher.CallExpr); isCall && strings.EqualFold(call.Name, "coll.hasAnyOf") && len(call.Args) == 2 {
			if value, err := ruleValue(firstArgument(part), nil); err == nil && isRuleProperty(call.Args[1]) {
				if literal, err := ruleLiteral(value); err == nil {
					part = "coll.hasAnyOf(" + rulePropertyText(call.Args[1]) + ", " + literal + ")"
				}
			}
		}
		parts[i] = part
	}
	return canonicalizePrivilegePredicate(strings.Join(parts, " AND ")), nil
}

func ruleExpression(text string) cypher.Expr {
	query, err := cypher.Parse("CYPHER 25 RETURN (" + text + ")")
	if err != nil || len(query.Clauses) != 1 {
		return nil
	}
	clause, isReturn := query.Clauses[0].(cypher.ReturnClause)
	if !isReturn || len(clause.Items) != 1 {
		return nil
	}
	return clause.Items[0].Expr
}

func isRuleProperty(expression cypher.Expr) bool {
	property, isProperty := expression.(cypher.PropExpr)
	if !isProperty {
		return false
	}
	_, isVariable := property.Target.(cypher.VarExpr)
	return isVariable
}

func rulePropertyText(expression cypher.Expr) string {
	property := expression.(cypher.PropExpr)
	return renderPrivilegeNames([]string{property.Target.(cypher.VarExpr).Name}) + "." + renderPrivilegeNames([]string{property.Key})
}

// firstArgument returns the text of the first argument of a function call.
func firstArgument(call string) string {
	arguments := call[strings.IndexByte(call, '(')+1:]
	for i := range len(arguments) {
		if arguments[i] == ',' && hasTopLevelComma(arguments[:i+1]) {
			return arguments[:i]
		}
	}
	return arguments
}

// userTagsPredicate checks and writes a predicate that compares a property
// with the tags of the user. It cannot be negated or denied: a user without
// tags would get more access.
func userTagsPredicate(predicate, effect string) (string, error) {
	tagsOf := func(expression cypher.Expr) string {
		call, isCall := expression.(cypher.CallExpr)
		if name := strings.ToLower(call.Name); isCall && len(call.Args) == 0 && (name == nativeUserTags || name == pluginUserTags) {
			return name + "()"
		}
		return ""
	}
	text := ""
	switch expression := ruleExpression(predicate).(type) {
	case cypher.BinExpr:
		if tags := tagsOf(expression.R); tags != "" && strings.EqualFold(expression.Op, "IN") && isRuleProperty(expression.L) {
			text = rulePropertyText(expression.L) + " IN " + tags
		}
	case cypher.CallExpr:
		if !strings.EqualFold(expression.Name, "coll.hasAnyOf") || len(expression.Args) != 2 {
			break
		}
		property, tags := expression.Args[0], expression.Args[1]
		if tagsOf(property) != "" {
			property, tags = tags, property
		}
		if isRuleProperty(property) && tagsOf(tags) != "" {
			text = "coll.hasAnyOf(" + rulePropertyText(property) + ", " + tagsOf(tags) + ")"
		}
	}
	if text == "" {
		return "", fmt.Errorf("the functions for user tags can only be used as `var.property IN abac.native.user_tags()` or `coll.hasAnyOf(var.property, abac.native.user_tags())` in a property rule")
	}
	if effect == "DENY" {
		return "", fmt.Errorf("the functions for user tags cannot be used in a property rule with DENY")
	}
	return text, nil
}

// ruleFor returns the privilege as it applies to a user with these tags.
func (p Privilege) ruleFor(tags []string) Privilege {
	hasParameter := false
	find := func(text string) string {
		hasParameter = true
		return text
	}
	for _, text := range []string{p.Predicate, p.PatternProperties, p.PathPattern} {
		replaceCypherCallsOutsideLiterals(text, ruleParameterRE, find)
	}
	if hasParameter {
		// Earlier versions stored parameters. Their values are not known, so
		// the rule gives no access, or denies all that it is about.
		p.PatternProperties, p.PathPattern, p.PathBindings = "", "", nil
		p.Predicate = strconv.FormatBool(p.Effect == "DENY")
		return p
	}
	if p.Predicate != "" {
		p.Predicate = replaceCypherCallsOutsideLiterals(p.Predicate, userTagsRE, func(call string) string {
			if !strings.EqualFold(userTagsRE.FindStringSubmatch(call)[1], "native") {
				return "[]" // there are no authorization plugins
			}
			literal, _ := ruleLiteral(stringListAsAny(tags))
			return literal
		})
	}
	return p
}

// ruleTagsLocked returns the tags of a user if property rules can read them.
func (s *Server) ruleTagsLocked(user string) []string {
	if !slices.Contains(s.providers.Attributes, native) {
		return nil
	}
	return s.users[user].Tags
}

func skipCypherLiteral(input string, start int) (int, bool) {
	if start >= len(input) || (input[start] != '\'' && input[start] != '"' && input[start] != '`') {
		return start, false
	}
	quote := input[start]
	for index := start + 1; index < len(input); index++ {
		if input[index] == '\\' && quote != '`' && index+1 < len(input) {
			index++
			continue
		}
		if input[index] != quote {
			continue
		}
		if index+1 < len(input) && input[index+1] == quote {
			index++
			continue
		}
		return index + 1, true
	}
	return len(input), true
}

func hasTopLevelComma(input string) bool {
	paren, bracket, brace := 0, 0, 0
	for index := 0; index < len(input); index++ {
		if end, ok := skipCypherLiteral(input, index); ok {
			index = end - 1
			continue
		}
		switch input[index] {
		case '(':
			paren++
		case ')':
			paren--
		case '[':
			bracket++
		case ']':
			bracket--
		case '{':
			brace++
		case '}':
			brace--
		case ',':
			if paren == 0 && bracket == 0 && brace == 0 {
				return true
			}
		}
	}
	return false
}

func replaceCypherCallsOutsideLiterals(input string, callPattern *regexp.Regexp, replace func(string) string) string {
	var output strings.Builder
	for index := 0; index < len(input); {
		current := input[index]
		if current == '\'' || current == '"' || current == '`' {
			quote := current
			start := index
			index++
			for index < len(input) {
				if input[index] == '\\' && quote != '`' && index+1 < len(input) {
					index += 2
					continue
				}
				if input[index] == quote {
					if index+1 < len(input) && input[index+1] == quote {
						index += 2
						continue
					}
					index++
					break
				}
				index++
			}
			output.WriteString(input[start:index])
			continue
		}
		if match := callPattern.FindStringIndex(input[index:]); match != nil && match[0] == 0 {
			call := input[index : index+match[1]]
			output.WriteString(replace(call))
			index += match[1]
			continue
		}
		output.WriteByte(current)
		index++
	}
	return output.String()
}

func stringListAsAny(values []string) []any {
	result := make([]any, len(values))
	for index, value := range values {
		result[index] = value
	}
	return result
}
