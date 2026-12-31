package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// TokenNameError marks a computed label or property name that is not valid.
type TokenNameError struct {
	name any // a string or nil
	kind TokenKind
}

// TokenKind tells what a name is for.
type TokenKind string

const (
	LabelToken            TokenKind = "label"
	RelationshipTypeToken TokenKind = "relationship type"
	PropertyToken         TokenKind = "property key"
)

func (e *TokenNameError) Error() string {
	if e.name == nil {
		return "cypher: " + invalidTokenName("Null")
	}
	return "cypher: " + invalidTokenName(fmt.Sprintf("'%s'", e.name))
}

func (e *TokenNameError) GQLStatus() *gqlstatus.Status {
	name := e.name
	if name == nil {
		name = "Null"
	}
	return gqlstatus.New("42001").Because("42I11", string(e.kind), name)
}

func invalidTokenName(name string) string {
	return name + " is not a valid token name. Token names cannot be empty or contain any null-bytes."
}

func validTokenName(name string) bool {
	return name != "" && !strings.ContainsRune(name, 0)
}

// invalidToken is the error for a name in the text of a query that is not
// valid. The name is a string or nil.
func invalidToken(name any, kind TokenKind, at place) *placedError {
	text, isText := name.(string)
	message := text
	switch {
	case !isText:
		text, message = "Null", "Null"
	case text == "":
		message = "''"
	}
	return &placedError{place: at, message: invalidTokenName(message), code: "42I11", args: []any{string(kind), text}}
}

func invalidUpdatedProperty(updated Expr, name any) error {
	err := invalidToken(name, PropertyToken, place{offset: -1})
	err.about, err.fromStart = updated, true
	return err
}

// invalidLabel is the error for the label or relationship type at the token.
func (p *parser) invalidLabel(name any, token int) error {
	if p.labelsAt > 0 {
		token = p.labelsAt - 1
	}
	kind := LabelToken
	if p.readsTypes {
		kind = RelationshipTypeToken
	}
	return invalidToken(name, kind, place{text: p.src, offset: p.toks[token].start})
}

// labelOperand reads the operand after an operator of a label expression. An
// invalid name in it is reported at the operator, as in Neo4j.
func (p *parser) labelOperand(read func() (LabelExpr, error)) (LabelExpr, error) {
	if p.labelsAt == 0 {
		p.labelsAt = p.pos
		defer func() { p.labelsAt = 0 }()
	}
	return read()
}

// checkConstantLabels checks the names in $(expression) that are constants.
func (p *parser) checkConstantLabels(expression Expr, token int) error {
	names := []Expr{expression}
	if list, ok := expression.(ListExpr); ok {
		names = list.Elems
	}
	for _, name := range names {
		literal, ok := name.(LitExpr)
		if !ok {
			continue
		}
		if text, isText := literal.Val.(string); literal.Val == nil || isText && !validTokenName(text) {
			return p.invalidLabel(literal.Val, token)
		}
	}
	return nil
}

func evalDynamicTypes(r row, ctx *EvalCtx, expressions []Expr) ([]string, error) {
	return evalTokenNames(r, ctx, expressions, RelationshipTypeToken)
}

func evalDynamicLabels(r row, ctx *EvalCtx, expressions []Expr) ([]string, error) {
	return evalTokenNames(r, ctx, expressions, LabelToken)
}

// evalTokenNames returns the names that the expressions of $(expression) give.
func evalTokenNames(r row, ctx *EvalCtx, expressions []Expr, kind TokenKind) ([]string, error) {
	names := make([]string, 0, len(expressions))
	for _, expression := range expressions {
		value, err := evalExpr(r, ctx, expression)
		if err != nil {
			return nil, err
		}
		if list, ok := value.([]string); ok {
			names = append(names, list...)
			continue
		}
		values, accepted := []any{value}, "STRING NOT NULL or LIST<STRING NOT NULL>"
		if list, ok := value.([]any); ok {
			values, accepted = list, "STRING NOT NULL"
		}
		for _, item := range values {
			name, ok := item.(string)
			if !ok {
				return nil, notTokenName(item, kind, accepted)
			}
			names = append(names, name)
		}
	}
	for _, name := range names {
		if !validTokenName(name) {
			return nil, &TokenNameError{name, kind}
		}
	}
	return names, nil
}

func notTokenName(value any, kind TokenKind, accepted string) error {
	text, what := "NULL", string(kind)
	if value != nil {
		text = OptionValueText(value)
	}
	if kind == LabelToken {
		what = "node label"
	}
	return &statusError{
		typeError("Expected %s to be a string or list of strings.", what),
		gqlstatus.New("22G03").Because("22N01", text, accepted, valueTypeName(value)),
	}
}
