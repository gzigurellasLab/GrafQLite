package cypher

import (
	"fmt"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// The functions that read the attributes of the user. Only the conditions of
// auth rules have them.
const (
	NativeUserTags    = "abac.native.user_tags"
	PluginUserTags    = "abac.plugin.user_tags"
	OIDCUserAttribute = "abac.oidc.user_attribute"
)

func readsUserAttributes(function string) bool {
	switch strings.ToLower(function) {
	case NativeUserTags, PluginUserTags, OIDCUserAttribute:
		return true
	}
	return false
}

// UserAttributes are what the condition of an auth rule can read of a user.
type UserAttributes struct {
	Tags   []string
	Claims map[string]any // of the OIDC token
}

// userAttributesParam holds *UserAttributes. Programs cannot give such a value.
const userAttributesParam = "__gql.userAttributes"

// ruleFunctions are the functions that the condition of an auth rule can call.
// Their result depends only on their arguments and on the transaction's time.
var ruleFunctions = wordSet(`
	all allreduce any isempty none single property_exists
	head last reduce range reverse tail tobooleanlist tofloatlist tointegerlist tostringlist
	abs ceil ceiling floor isnan round sign
	btrim lower tolower upper toupper trim ltrim rtrim split replace left right substring string.regexreplace
	tostring tostringornull tointeger tointegerornull tofloat tofloatornull toboolean tobooleanornull
	char_length character_length nullif coalesce size
	date datetime localdatetime time localtime zoned_datetime local_datetime zoned_time local_time
	date.transaction datetime.transaction localdatetime.transaction time.transaction localtime.transaction
	date.truncate datetime.truncate localdatetime.truncate time.truncate localtime.truncate
	datetime.fromepoch datetime.fromepochmillis
	duration duration.between duration.indays duration.inmonths duration.inseconds duration_between
	uuid.mostsignificantbits uuid.leastsignificantbits
	vector.similarity.cosine vector.similarity.euclidean vector_dimension_count
	abac.native.user_tags abac.plugin.user_tags abac.oidc.user_attribute`)

// AuthRuleCondition is the condition of an auth rule.
type AuthRuleCondition struct {
	expression Expr
	text       string
}

func ParseAuthRuleCondition(text string) (*AuthRuleCondition, error) {
	toks, err := lex(text)
	if err != nil {
		return nil, err
	}
	p := newParser(text, toks)
	p.cypherVersion = "25"
	expression, err := p.parseExpr()
	if err == nil && !p.atEOF() {
		err = p.wrongInput("an expression", "<EOF>")
	}
	if err != nil {
		placeIn(err, text)
		return nil, syntaxError(err)
	}
	return &AuthRuleCondition{expression, text}, nil
}

// Check returns an error if the condition uses something that an auth rule
// cannot use. Whether its value is a boolean shows only when it is evaluated.
func (c *AuthRuleCondition) Check() (err error) {
	walk(c.expression, func(e Expr) bool {
		if err != nil {
			return false
		}
		switch e := e.(type) {
		case ParamExpr:
			err = c.invalid("22N05", "$"+e.Name, "auth rule condition")
		case SubqueryExpr, PatternExpr, PatternCompExpr, ExistsExpr:
			err = c.invalid("22N04", "subquery expression", "auth rule condition", "'boolean expression'")
		}
		return err == nil
	})
	walk(c.expression, func(e Expr) bool {
		if call, isCall := e.(CallExpr); isCall && err == nil {
			err = c.checkCall(call)
		}
		return err == nil
	})
	return err
}

func (c *AuthRuleCondition) checkCall(call CallExpr) error {
	name := strings.ToLower(call.Name)
	if name == "count" && call.Star {
		return nil // Neo4j accepts it, see Holds
	}
	_, readsClock := map[string]bool{"date": true, "datetime": true, "localdatetime": true, "time": true, "localtime": true, "timestamp": true}[name]
	if !ruleFunctions[name] || readsClock && len(call.Args) == 0 {
		return c.invalid("22N05", c.writtenFunction(name), "function in auth rule condition")
	}
	if readsClock {
		if fields, isMap := call.Args[0].(MapExpr); isMap && len(fields.Keys) == 1 && strings.EqualFold(fields.Keys[0], "timezone") {
			name, zone, argument := c.writtenFunction(name), exprText(fields.Vals[0]), ""
			if literal, isLiteral := fields.Vals[0].(LitExpr); isLiteral {
				if text, isText := literal.Val.(string); isText {
					zone = "'" + text + "'"
					argument = zone
				}
			}
			return c.invalid("42NAM", fmt.Sprintf("%s({%s: %s})", name, fields.Keys[0], zone), fmt.Sprintf("%s.transaction(%s)", name, argument))
		}
	}
	expected := 0
	switch name {
	case OIDCUserAttribute:
		expected = 1
	case NativeUserTags, PluginUserTags:
	default:
		return nil // the evaluation checks the arguments of other functions
	}
	if len(call.Args) != expected {
		signature := map[string]string{
			OIDCUserAttribute: OIDCUserAttribute + "(attributeKey :: STRING) :: ANY",
		}[name]
		if signature == "" {
			signature = name + "() :: LIST<STRING>"
		}
		return &placedError{
			message: fmt.Sprintf("Function call does not provide the required number of arguments: expected %d got %d.", expected, len(call.Args)),
			code:    "42I13", args: []any{expected, len(call.Args), name, signature},
		}
	}
	if expected == 1 {
		// Neo4j checks only values that are written out.
		kind, name := "", ""
		switch argument := call.Args[0].(type) {
		case LitExpr:
			switch argument.Val.(type) {
			case int64:
				kind, name = "INTEGER", "Integer"
			case float64:
				kind, name = "FLOAT", "Float"
			case bool:
				kind, name = "BOOLEAN", "Boolean"
			}
		case ListExpr:
			kind, name = "LIST<ANY>", "List<T>"
		case MapExpr:
			kind, name = "MAP", "Map"
		}
		if kind != "" {
			return &placedError{message: "Type mismatch: expected String but was " + name, code: "22NB1", args: []any{"STRING", kind}}
		}
	}
	return nil
}

// invalid is an error without a place, as Neo4j has none for it. The message of
// Neo4j is only "42001".
func (c *AuthRuleCondition) invalid(code string, args ...any) error {
	return &placedError{message: gqlstatus.New(code, args...).Message, code: code, args: args}
}

// writtenFunction is the name of a function as the condition writes it.
func (c *AuthRuleCondition) writtenFunction(name string) string {
	toks, err := lex(c.text)
	if err != nil {
		return name
	}
	for i := range toks {
		written, next := toks[i].text, i+1
		for next+1 < len(toks) && toks[next].kind == tDot {
			written, next = written+"."+toks[next+1].text, next+2
		}
		if next < len(toks) && toks[next].kind == tLParen && strings.EqualFold(written, name) {
			return written
		}
	}
	return name
}

// Calls tells if the condition calls the function.
func (c *AuthRuleCondition) Calls(name string) bool {
	found := false
	walk(c.expression, func(e Expr) bool {
		if call, isCall := e.(CallExpr); isCall && strings.EqualFold(call.Name, name) {
			found = true
		}
		return !found
	})
	return found
}

// Holds tells if the condition is true for a user. An error is not true.
func (c *AuthRuleCondition) Holds(user UserAttributes, transactionTime time.Time) bool {
	if hasAggregateNoSubquery(c.expression) {
		return false // there are no rows to count
	}
	query := &Query{Clauses: []Clause{ReturnClause{Projection{Items: []ReturnItem{{Expr: c.expression, Alias: "allowed"}}}}}, CypherVersion: "25"}
	result, err := ExecParams(graph.New(), query, Params{
		userAttributesParam:  &user,
		TransactionTimeParam: transactionTime,
		CypherVersionParam:   "25",
	})
	if err != nil || result.RowCount() != 1 || len(result.Rows[0]) != 1 {
		return false
	}
	allowed, isBoolean := result.Rows[0][0].(bool)
	return isBoolean && allowed
}

// userAttribute evaluates a function that reads the attributes of the user.
func userAttribute(r row, c *EvalCtx, call CallExpr) (any, error) {
	user, _ := c.params[userAttributesParam].(*UserAttributes)
	if user == nil {
		return nil, unknownFunction(call.Name)
	}
	switch strings.ToLower(call.Name) {
	case NativeUserTags:
		tags := make([]any, len(user.Tags))
		for i, tag := range user.Tags {
			tags[i] = tag
		}
		return tags, nil
	case OIDCUserAttribute:
		if len(call.Args) != 1 {
			return nil, errWrongCall
		}
		key, err := evalExpr(r, c, call.Args[0])
		if err != nil || key == nil {
			return nil, err
		}
		name, isText := key.(string)
		if !isText {
			return nil, typeError("the name of a user attribute must be a STRING")
		}
		return user.Claims[name], nil
	}
	return []any{}, nil // there are no authorization plugins
}
