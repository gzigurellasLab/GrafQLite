package cypher

import (
	"fmt"
)

// checkArgTypes rejects calls where a statically-known argument kind is
// incompatible with the function's signature (Neo4j compile-time
// InvalidArgumentType).
func checkArgTypes(s *semScope, c CallExpr) error {
	if len(c.Args) == 0 {
		return nil
	}
	kind := staticKind(s, c.Args[0])
	if kind == "" {
		return nil
	}
	switch c.Name {
	case "length":
		if kind == "node" || kind == "rel" {
			return fmt.Errorf("cypher: length() requires a path or string, not %s", kind)
		}
	case "type":
		if kind != "rel" {
			return fmt.Errorf("cypher: type() requires a relationship, not %s", kind)
		}
	case "size":
		if kind == "path" || kind == "node" || kind == "rel" {
			return fmt.Errorf("cypher: size() requires a list, string, or map, not %s", kind)
		}
	}
	return nil
}

// staticKind returns the statically-known graph-element kind of e ("node",
// "rel", "path"), or "" when it cannot be determined.
func staticKind(s *semScope, e Expr) string {
	switch v := e.(type) {
	case VarExpr:
		if sv, ok := s.vars[v.Name]; ok {
			return sv.kind
		}
		return ""
	case PropExpr:
		return ""
	}
	return ""
}

// inferredKind computes the static type of a projection expression for
// variable-rebinding checks (e.g. a list cannot later be used as a node).
func inferredKind(s *semScope, e Expr) string {
	switch v := e.(type) {
	case VarExpr:
		if sv, ok := s.vars[v.Name]; ok {
			return sv.kind
		}
		return "value"
	case ListExpr:
		return "list"
	case MapExpr:
		return "map"
	case MapProjectionExpr:
		return "map"
	case LitExpr:
		switch v.Val.(type) {
		case nil:
			return "null" // null is compatible with any element type
		default:
			return "scalar" // bool/int/float/string literals cannot be nodes or rels
		}
	}
	return "value"
}

// containsStr reports whether s is present in xs.
func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// callOutputs lists the default output columns of a built-in procedure.
func callOutputs(proc string) []string {
	switch proc {
	case "db.labels":
		return []string{"label"}
	case "db.relationshipTypes":
		return []string{"relationshipType"}
	case "db.propertyKeys":
		return []string{"propertyKey"}
	}
	return nil
}

func cloneVars(m map[string]semVar) map[string]semVar {
	out := make(map[string]semVar, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
