package db

import (
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// ObservedSchema describes the shape of the currently stored graph. It is
// descriptive only: it does not enforce future writes.
type ObservedSchema struct {
	Labels        []ObservedLabel        `json:"labels"`
	Relationships []ObservedRelationship `json:"relationships"`
}

type ObservedLabel struct {
	Name   string          `json:"name"`
	Count  int             `json:"count"`
	Fields []ObservedField `json:"fields"`
}

type ObservedRelationship struct {
	Name   string          `json:"name"`
	Count  int             `json:"count"`
	Fields []ObservedField `json:"fields"`
}

type ObservedField struct {
	Name     string   `json:"name"`
	Present  int      `json:"present"`
	Total    int      `json:"total"`
	Types    []string `json:"types"`
	Examples []string `json:"examples"`
}

type observedFieldBuilder struct {
	present  int
	types    map[string]bool
	examples []string
	seen     map[string]bool
}

type observedEntityBuilder struct {
	count  int
	fields map[string]*observedFieldBuilder
}

// ObservedSchema scans the graph once and returns deterministic label,
// relationship, property, type, presence, and example information.
func (d *DB) ObservedSchema() ObservedSchema {
	labels := map[string]*observedEntityBuilder{}
	relationships := map[string]*observedEntityBuilder{}

	d.ds.Graph().ForEachNodeID(func(id uint64) bool {
		node := d.ds.Graph().Node(id)
		if node == nil || node.Deleted {
			return true
		}
		nodeLabels := node.Labels
		if len(nodeLabels) == 0 {
			nodeLabels = []string{"(unlabeled)"}
		}
		for _, label := range nodeLabels {
			builder := labels[label]
			if builder == nil {
				builder = &observedEntityBuilder{fields: map[string]*observedFieldBuilder{}}
				labels[label] = builder
			}
			builder.count++
			observeProperties(builder.fields, node.Props)
		}
		return true
	})

	for _, id := range d.ds.Graph().AllRelIDs() {
		rel := d.ds.Graph().Rel(id)
		if rel == nil || rel.Deleted {
			continue
		}
		builder := relationships[rel.Type]
		if builder == nil {
			builder = &observedEntityBuilder{fields: map[string]*observedFieldBuilder{}}
			relationships[rel.Type] = builder
		}
		builder.count++
		observeProperties(builder.fields, rel.Props)
	}

	return ObservedSchema{
		Labels:        finishObservedLabels(labels),
		Relationships: finishObservedRelationships(relationships),
	}
}

func observeProperties(fields map[string]*observedFieldBuilder, properties graph.Properties) {
	for name, value := range properties {
		field := fields[name]
		if field == nil {
			field = &observedFieldBuilder{types: map[string]bool{}, seen: map[string]bool{}}
			fields[name] = field
		}
		field.present++
		field.types[observedType(value)] = true
		if len(field.examples) < 3 {
			example := observedExample(value)
			if !field.seen[example] {
				field.examples = append(field.examples, example)
				field.seen[example] = true
			}
		}
	}
}

func finishObservedLabels(values map[string]*observedEntityBuilder) []ObservedLabel {
	keys := sortedKeys(values)
	out := make([]ObservedLabel, 0, len(keys))
	for _, key := range keys {
		builder := values[key]
		out = append(out, ObservedLabel{Name: key, Count: builder.count, Fields: finishObservedFields(builder.fields, builder.count)})
	}
	return out
}

func finishObservedRelationships(values map[string]*observedEntityBuilder) []ObservedRelationship {
	keys := sortedKeys(values)
	out := make([]ObservedRelationship, 0, len(keys))
	for _, key := range keys {
		builder := values[key]
		out = append(out, ObservedRelationship{Name: key, Count: builder.count, Fields: finishObservedFields(builder.fields, builder.count)})
	}
	return out
}

func finishObservedFields(values map[string]*observedFieldBuilder, total int) []ObservedField {
	keys := sortedKeys(values)
	out := make([]ObservedField, 0, len(keys))
	for _, key := range keys {
		builder := values[key]
		types := make([]string, 0, len(builder.types))
		for typ := range builder.types {
			types = append(types, typ)
		}
		sort.Strings(types)
		out = append(out, ObservedField{Name: key, Present: builder.present, Total: total, Types: types, Examples: builder.examples})
	}
	return out
}

func sortedKeys[T any](values map[string]T) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func observedType(value any) string {
	if value == nil {
		return "null"
	}
	valueType := reflect.TypeOf(value)
	switch valueType.Kind() {
	case reflect.Bool:
		return "boolean"
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "float"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Map, reflect.Struct:
		return "object"
	default:
		return strings.ToLower(valueType.Name())
	}
}

func observedExample(value any) string {
	switch typed := value.(type) {
	case nil:
		return "null"
	case string:
		return typed
	case bool:
		return strconv.FormatBool(typed)
	case int:
		return strconv.Itoa(typed)
	case int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return fmt.Sprint(typed)
	default:
		return fmt.Sprint(typed)
	}
}
