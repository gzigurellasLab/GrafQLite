package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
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

// staticTypeName returns the type of an expression as Neo4j writes it, or ""
// when it is null, unknown or one of several types.
func staticTypeName(s *semScope, e Expr) string {
	switch staticKind(s, e) {
	case "node":
		return "Node"
	case "rel":
		return "Relationship"
	case "path":
		return "Path"
	}
	return displayStaticType(inferStaticCypherType(s, e))
}

func displayStaticType(typ string) string {
	if element, ok := strings.CutPrefix(typ, "LIST<"); ok {
		if element = displayStaticType(strings.TrimSuffix(element, ">")); element == "" {
			element = "Any"
		}
		return "List<" + element + ">"
	}
	switch typ {
	case "BOOLEAN", "INTEGER", "FLOAT", "STRING", "MAP", "NODE", "RELATIONSHIP", "PATH", "POINT", "DURATION", "DATE", "TIME":
		return typ[:1] + strings.ToLower(typ[1:])
	case "DATETIME":
		return "DateTime"
	}
	return ""
}

// checkSetTypes rejects SET items whose target or value has a wrong static type.
func checkSetTypes(s *semScope, item SetItem) error {
	switch item.Kind {
	case SetProp:
		if err := checkUpdatedProperty(s, item.Target, item.Key, item.DynamicKey); err != nil {
			return err
		}
		if property, ok := item.Target.(PropExpr); ok {
			if owner := staticTypeName(s, property.Target); owner == "Node" || owner == "Relationship" {
				return s.typeMismatch(item.Target, "", entityTypes, typeOfProperty)
			}
		}
		return checkEntityType(s, item.Target)
	case SetAddLabels:
		return checkNodeType(s, item.Target)
	default:
		if err := checkEntityType(s, item.Target); err != nil {
			return err
		}
		switch value := staticTypeName(s, item.Value); value {
		case "", "Map":
			return nil
		case "Node", "Relationship":
			if s.isCypher25() {
				return updateMismatch(s, item.Value, "MAP")
			}
			s.noteCopiedEntity(item)
			return nil
		default:
			return updateMismatch(s, item.Value, "MAP", "NODE", "RELATIONSHIP")
		}
	}
}

var entityTypes = []string{"NODE", "RELATIONSHIP"}

func updateMismatch(s *semScope, expression Expr, accepted ...string) error {
	return s.typeMismatch(expression, roleOf(expression), accepted, inferStaticCypherType(s, expression))
}

// checkRemoveTypes rejects REMOVE items whose target has a wrong static type.
func checkRemoveTypes(s *semScope, item RemoveItem) error {
	if !item.RemoveProp {
		return checkNodeType(s, item.Target)
	}
	if err := checkUpdatedProperty(s, item.Target, item.Key, item.DynamicKey); err != nil {
		return err
	}
	if item.DynamicKey != nil && staticTypeName(s, item.Target) == "Map" {
		return checkEntityType(s, item.Target)
	}
	return nil // Neo4j finds a map or a date in REMOVE n.a when the query runs
}

func checkEntityType(s *semScope, target Expr) error {
	switch staticTypeName(s, target) {
	case "", "Node", "Relationship":
		return nil
	}
	return updateMismatch(s, target, entityTypes...)
}

func checkNodeType(s *semScope, target Expr) error {
	if typ := staticTypeName(s, target); typ == "" || typ == "Node" {
		return nil
	}
	return updateMismatch(s, target, "NODE")
}

// checkUpdatedProperty checks that the target has properties, and their name.
func checkUpdatedProperty(s *semScope, updated Expr, key string, dynamicKey Expr) error {
	target := staticTypeName(s, updated)
	list := strings.HasPrefix(target, "List<")
	simple := target == "Boolean" || target == "Integer" || target == "Float" || target == "String" || target == "Path"
	if dynamicKey == nil {
		if list || simple {
			return updateMismatch(s, updated, propertyOwners...)
		}
		if !validTokenName(key) {
			return syntaxError(fmt.Errorf("cypher: %s", invalidTokenName("'"+key+"'")))
		}
		return nil
	}
	if simple {
		return updateMismatch(s, updated, "MAP", "NODE", "RELATIONSHIP")
	}
	if literal, ok := dynamicKey.(LitExpr); ok && !list {
		if literal.Val == nil {
			return syntaxError(fmt.Errorf("cypher: %s", invalidTokenName("Null")))
		}
		if name, ok := literal.Val.(string); ok && !validTokenName(name) {
			return syntaxError(fmt.Errorf("cypher: %s", invalidTokenName("'"+name+"'")))
		}
	}
	typ := staticTypeName(s, dynamicKey)
	if list && typ != "" && typ != "Integer" {
		return s.indexMismatch(dynamicKey, "list index", "INTEGER", inferStaticCypherType(s, dynamicKey))
	}
	if list {
		return checkEntityType(s, updated)
	}
	if typ != "" && typ != "String" {
		return s.indexMismatch(dynamicKey, "node or relationship property key", "STRING", inferStaticCypherType(s, dynamicKey))
	}
	return nil
}

func notAnEntity(value any) error {
	return argumentError("The updated expression should have been a node or a relationship, but got %s", describe(value))
}

func notANode(value any) error {
	return typeError("Expected a node to change its labels, but got %s", describe(value))
}

// updatedKey returns the name of the property that SET or REMOVE changes.
func updatedKey(ctx *EvalCtx, r row, key string, dynamicKey Expr) (string, error) {
	if dynamicKey == nil {
		return key, nil
	}
	value, err := evalExpr(r, ctx, dynamicKey)
	if err != nil {
		return "", err
	}
	key, ok := value.(string)
	if !ok {
		return "", typeError("Expected a STRING as property name, but got %s", describe(value))
	}
	return key, nil
}

// copiedProperties returns the properties that SET n = value and SET n += value
// copy, from a map, a node or a relationship.
func copiedProperties(value any) (map[string]any, error) {
	switch v := value.(type) {
	case map[string]any:
		return v, nil
	case *graph.Node:
		return map[string]any(v.Props), nil
	case *graph.Relationship:
		return map[string]any(v.Props), nil
	}
	return nil, typeError("Expected a map, a node or a relationship, but got %s", describe(value))
}
