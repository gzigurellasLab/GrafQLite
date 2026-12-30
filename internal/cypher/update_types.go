package cypher

import (
	"fmt"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// TokenNameError marks a computed label or property name that is not valid.
type TokenNameError struct{ name string }

func (e *TokenNameError) Error() string { return "cypher: " + invalidTokenName("'"+e.name+"'") }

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

func typeMismatch(expected, actual string) error {
	return syntaxError(fmt.Errorf("cypher: Type mismatch: expected %s but was %s", expected, actual))
}

// checkSetTypes rejects SET items whose target or value has a wrong static type.
func checkSetTypes(s *semScope, item SetItem) error {
	target := staticTypeName(s, item.Target)
	switch item.Kind {
	case SetProp:
		if err := checkUpdatedProperty(s, target, item.Key, item.DynamicKey); err != nil {
			return err
		}
		if property, ok := item.Target.(PropExpr); ok {
			if owner := staticTypeName(s, property.Target); owner == "Node" || owner == "Relationship" {
				return typeMismatch("Node or Relationship", "a property value")
			}
		}
		return checkEntityType(target)
	case SetAddLabels:
		return checkNodeType(target)
	default:
		if err := checkEntityType(target); err != nil {
			return err
		}
		switch value := staticTypeName(s, item.Value); value {
		case "", "Map":
			return nil
		case "Node", "Relationship":
			if s.isCypher25() {
				return typeMismatch("Map", value)
			}
			s.noteCopiedEntity(item)
			return nil
		default:
			return typeMismatch("Map, Node or Relationship", value)
		}
	}
}

// checkRemoveTypes rejects REMOVE items whose target has a wrong static type.
func checkRemoveTypes(s *semScope, item RemoveItem) error {
	target := staticTypeName(s, item.Target)
	if !item.RemoveProp {
		return checkNodeType(target)
	}
	if err := checkUpdatedProperty(s, target, item.Key, item.DynamicKey); err != nil {
		return err
	}
	if item.DynamicKey != nil && target == "Map" {
		return checkEntityType(target)
	}
	return nil // Neo4j finds a map or a date in REMOVE n.a when the query runs
}

func checkEntityType(target string) error {
	switch target {
	case "", "Node", "Relationship":
		return nil
	}
	return typeMismatch("Node or Relationship", target)
}

func checkNodeType(target string) error {
	if target == "" || target == "Node" {
		return nil
	}
	return typeMismatch("Node", target)
}

// checkUpdatedProperty checks that the target has properties, and their name.
func checkUpdatedProperty(s *semScope, target, key string, dynamicKey Expr) error {
	list := strings.HasPrefix(target, "List<")
	simple := target == "Boolean" || target == "Integer" || target == "Float" || target == "String" || target == "Path"
	if dynamicKey == nil {
		if list || simple {
			return typeMismatch("Map, Node, Relationship, Point, Duration, Date, Time, LocalTime, LocalDateTime or DateTime", target)
		}
		if !validTokenName(key) {
			return syntaxError(fmt.Errorf("cypher: %s", invalidTokenName("'"+key+"'")))
		}
		return nil
	}
	if simple {
		return typeMismatch("Map, Node or Relationship", target)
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
		return syntaxError(fmt.Errorf("cypher: Type mismatch: list index must be given as Integer, but was %s", typ))
	}
	if list {
		return checkEntityType(target)
	}
	if typ != "" && typ != "String" {
		return syntaxError(fmt.Errorf("cypher: Type mismatch: node or relationship property key must be given as String, but was %s", typ))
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
