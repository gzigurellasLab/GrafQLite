package cypher

import (
	"fmt"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"sort"
)

func fnID(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: id() takes exactly one argument")
	}
	switch el := args[0].(type) {
	case *graph.Node:
		return int64(el.ID), nil
	case *graph.Relationship:
		return int64(el.ID), nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: id() requires a node or relationship, got %s", describe(args[0]))
}

func fnType(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: type() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	rel, ok := args[0].(*graph.Relationship)
	if !ok {
		return nil, fmt.Errorf("cypher: type() requires a relationship, got %s", describe(args[0]))
	}
	// A relationship's type is immutable metadata and survives deletion.
	return rel.Type, nil
}

func fnLabels(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: labels() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	n, ok := args[0].(*graph.Node)
	if !ok {
		return nil, fmt.Errorf("cypher: labels() requires a node, got %s", describe(args[0]))
	}
	if n.Deleted {
		return nil, fmt.Errorf("cypher: labels() cannot be used on a deleted node")
	}
	out := make([]any, len(n.Labels))
	for i := range n.Labels {
		out[i] = n.Labels[i]
	}
	return out, nil
}

func fnKeys(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: keys() takes exactly one argument")
	}
	var keys []string
	switch v := args[0].(type) {
	case *graph.Node:
		for k := range v.Props {
			keys = append(keys, k)
		}
	case *graph.Relationship:
		for k := range v.Props {
			keys = append(keys, k)
		}
	case map[string]any:
		for k := range v {
			keys = append(keys, k)
		}
	case nil:
		return nil, nil
	default:
		return nil, fmt.Errorf("cypher: keys() requires a node, relationship, or map, got %s", describe(args[0]))
	}
	sort.Strings(keys)
	out := make([]any, len(keys))
	for i := range keys {
		out[i] = keys[i]
	}
	return out, nil
}

func fnProperties(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: properties() takes exactly one argument")
	}
	switch v := args[0].(type) {
	case *graph.Node:
		m := make(map[string]any, len(v.Props))
		for k, val := range v.Props {
			m[k] = val
		}
		return m, nil
	case *graph.Relationship:
		m := make(map[string]any, len(v.Props))
		for k, val := range v.Props {
			m[k] = val
		}
		return m, nil
	case map[string]any:
		return v, nil
	case nil:
		return nil, nil
	}
	return nil, fmt.Errorf("cypher: properties() requires a node, relationship, or map, got %s", describe(args[0]))
}

func fnNodes(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: nodes() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	p, ok := args[0].(PathValue)
	if !ok {
		return nil, fmt.Errorf("cypher: nodes() requires a path, got %s", describe(args[0]))
	}
	out := make([]any, 0, len(p)/2)
	for i := 0; i < len(p); i += 2 {
		out = append(out, p[i])
	}
	return out, nil
}

func fnRelationships(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: relationships() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	p, ok := args[0].(PathValue)
	if !ok {
		return nil, fmt.Errorf("cypher: relationships() requires a path, got %s", describe(args[0]))
	}
	out := make([]any, 0, len(p)/2)
	for i := 1; i < len(p); i += 2 {
		out = append(out, p[i])
	}
	return out, nil
}

func fnLength(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: length() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case PathValue:
		return int64(len(v) / 2), nil
	}
	return nil, fmt.Errorf("cypher: length() requires a path, got %s", describe(args[0]))
}

func fnPathLength(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: path_length() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	path, ok := args[0].(PathValue)
	if !ok {
		return nil, fmt.Errorf("cypher: path_length() requires a path, got %s", describe(args[0]))
	}
	return int64(len(path) / 2), nil
}

func fnSize(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: size() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch v := args[0].(type) {
	case []any:
		return int64(len(v)), nil
	case graph.Float32List:
		return int64(len(v)), nil
	case graph.Vector:
		return int64(len(v.Coordinates())), nil
	case string:
		return int64(utf8.RuneCountInString(v)), nil
	}
	return nil, fmt.Errorf("cypher: size() requires a list, vector, or string, got %s", describe(args[0]))
}

func fnCardinality(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: cardinality() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	switch value := args[0].(type) {
	case []any:
		return int64(len(value)), nil
	case map[string]any:
		return int64(len(value)), nil
	case PathValue:
		return int64(len(value)), nil
	default:
		return nil, fmt.Errorf("cypher: cardinality() requires a list, map, or path, got %s", describe(args[0]))
	}
}

func fnHead(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: head() takes exactly one argument")
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[0], nil
}

func fnLast(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: last() takes exactly one argument")
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	return list[len(list)-1], nil
}

func fnTail(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: tail() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	if len(list) <= 1 {
		return []any{}, nil
	}
	return list[1:], nil
}

func fnReverse(args []any) (any, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("cypher: reverse() takes exactly one argument")
	}
	if args[0] == nil {
		return nil, nil
	}
	if s, ok := args[0].(string); ok {
		runes := []rune(s)
		for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
			runes[i], runes[j] = runes[j], runes[i]
		}
		return string(runes), nil
	}
	list, err := asList(args[0])
	if err != nil {
		return nil, err
	}
	out := make([]any, len(list))
	for i := range list {
		out[len(list)-1-i] = list[i]
	}
	return out, nil
}
