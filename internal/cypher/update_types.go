package cypher

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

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
			return invalidUpdatedProperty(updated, key)
		}
		return nil
	}
	if simple {
		return updateMismatch(s, updated, "MAP", "NODE", "RELATIONSHIP")
	}
	if literal, ok := dynamicKey.(LitExpr); ok && !list {
		if literal.Val == nil {
			return invalidUpdatedProperty(updated, nil)
		}
		if name, ok := literal.Val.(string); ok && !validTokenName(name) {
			return invalidUpdatedProperty(updated, name)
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

func notAnEntity(target Expr, value any) error {
	err := argumentError("The expression `%s` should have been a node or a relationship, but got %s", exprText(target), ValueText(value))
	return describeError(err, "22G03", "22N27", ValueText(value), "`"+exprText(target)+"`", "NODE or RELATIONSHIP")
}

func notANode(value any) error {
	return wrongValueType(value, "NODE", "Expected %s to be a NODE", ValueText(value))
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
		return "", wrongValueType(value, "STRING", "Expected %s to be a STRING", ValueText(value))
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
	return nil, wrongValueType(value, "MAP", "Expected a map, but it was: %s", ValueText(value))
}
