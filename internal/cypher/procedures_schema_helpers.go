package cypher

import (
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type derivedPropertySchema struct {
	seen    int
	present map[string]int
	types   map[string]map[string]struct{}
}

func schemaTypeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "Null"
	case string:
		return "STRING NOT NULL"
	case int64, int:
		return "INTEGER NOT NULL"
	case float64, float32:
		return "FLOAT NOT NULL"
	case bool:
		return "BOOLEAN NOT NULL"
	case DateValue:
		return "DATE NOT NULL"
	case LocalTimeValue:
		return "LOCAL TIME NOT NULL"
	case TimeValue:
		return "ZONED TIME NOT NULL"
	case LocalDateTimeValue:
		return "LOCAL DATETIME NOT NULL"
	case DateTimeValue:
		return "ZONED DATETIME NOT NULL"
	case DurationValue:
		return "DURATION NOT NULL"
	case PointValue:
		return "POINT NOT NULL"
	case graph.Float32List:
		return "LIST<FLOAT NOT NULL> NOT NULL"
	case graph.ByteArray:
		return "LIST<INTEGER NOT NULL> NOT NULL"
	case graph.Vector:
		return valueTypeName(v)
	case []any:
		if len(v) == 0 {
			return "LIST<ANY NOT NULL> NOT NULL"
		}
		types := make(map[string]struct{})
		for _, item := range v {
			typeName := schemaTypeName(item)
			if typeName == "Null" {
				continue
			}
			types[strings.TrimSuffix(typeName, " NOT NULL")] = struct{}{}
		}
		if _, hasInteger := types["INTEGER"]; hasInteger {
			if _, hasFloat := types["FLOAT"]; hasFloat {
				delete(types, "INTEGER")
			}
		}
		if len(types) == 0 {
			return "LIST<ANY NOT NULL> NOT NULL"
		}
		items := make([]string, 0, len(types))
		for typeName := range types {
			items = append(items, typeName+" NOT NULL")
		}
		sort.Strings(items)
		return "LIST<" + strings.Join(items, " | ") + "> NOT NULL"
	default:
		return "ANY NOT NULL"
	}
}

// schemaTypeNameForVersion preserves Neo4j 5's Java-oriented names for the
// legacy derived-schema procedures. Cypher 25 reports the modern GQL type
// spellings instead.
func schemaTypeNameForVersion(value any, version string) string {
	if strings.HasPrefix(strings.TrimSpace(version), "25") {
		return schemaTypeName(value)
	}
	switch v := value.(type) {
	case nil:
		return "Null"
	case string:
		return "String"
	case int64, int:
		return "Long"
	case float64:
		return "Double"
	case float32:
		return "Float"
	case bool:
		return "Boolean"
	case DateValue:
		return "Date"
	case LocalTimeValue:
		return "LocalTime"
	case TimeValue:
		return "Time"
	case LocalDateTimeValue:
		return "LocalDateTime"
	case DateTimeValue:
		return "DateTime"
	case DurationValue:
		return "Duration"
	case PointValue:
		return "Point"
	case graph.Float32List:
		return "FloatArray"
	case graph.Vector:
		switch strings.ToUpper(v.CoordinateType()) {
		case "FLOAT32":
			return "FloatArray"
		case "FLOAT64":
			return "DoubleArray"
		default:
			return "Any"
		}
	case graph.ByteArray:
		return "ByteArray"
	case []any:
		if len(v) == 0 {
			return "Any"
		}
		name := schemaTypeNameForVersion(v[0], version)
		if !strings.HasSuffix(name, "Array") {
			name += "Array"
		}
		for _, item := range v[1:] {
			if schemaTypeNameForVersion(item, version) != strings.TrimSuffix(name, "Array") {
				return "Any"
			}
		}
		return name
	default:
		return "Any"
	}
}

func schemaCypherVersion(tx *Tx) string {
	if tx != nil {
		if version, ok := tx.ContextValue(CypherVersionParam); ok {
			if value, ok := version.(string); ok && value != "" {
				return value
			}
		}
	}
	return "5"
}

func schemaCategoryName(prefix string, names []string) string {
	if len(names) == 0 {
		return "<any-labels>"
	}
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return prefix + strings.Join(parts, ":")
}

func derivedSchemaRows(tx *Tx, nodes []*graph.Node, rels []*graph.Relationship, nodeSchema bool, version string) [][]any {
	categories := make(map[string]*derivedPropertySchema)
	labelsByKey := make(map[string][]string)
	add := func(entity any, key string, labels []string, properties graph.Properties) {
		category := categories[key]
		if category == nil {
			category = &derivedPropertySchema{present: map[string]int{}, types: map[string]map[string]struct{}{}}
			categories[key] = category
			labelsByKey[key] = labels
		}
		category.seen++
		for property, value := range properties {
			if !tx.shows(entity, property) {
				continue
			}
			category.present[property]++
			if category.types[property] == nil {
				category.types[property] = map[string]struct{}{}
			}
			if typ := schemaTypeNameForVersion(value, version); typ != "Null" {
				category.types[property][typ] = struct{}{}
			}
		}
	}
	if nodeSchema {
		for _, entity := range nodes {
			if entity == nil || entity.Deleted {
				continue
			}
			labels := append([]string(nil), entity.Labels...)
			sort.Strings(labels)
			add(entity, strings.Join(labels, "\x00"), labels, entity.Props)
		}
	} else {
		for _, entity := range rels {
			if entity != nil && !entity.Deleted {
				add(entity, entity.Type, []string{entity.Type}, entity.Props)
			}
		}
	}
	keys := make([]string, 0, len(categories))
	for key := range categories {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rows := make([][]any, 0)
	for _, key := range keys {
		category := categories[key]
		properties := make([]string, 0, len(category.types))
		for property := range category.types {
			properties = append(properties, property)
		}
		sort.Strings(properties)
		for _, property := range properties {
			types := make([]string, 0, len(category.types[property]))
			for typ := range category.types[property] {
				types = append(types, typ)
			}
			sort.Strings(types)
			propertyTypes := make([]any, len(types))
			for i, typ := range types {
				propertyTypes[i] = typ
			}
			mandatory := category.present[property] == category.seen
			if nodeSchema {
				labels := labelsByKey[key]
				labelValues := make([]any, len(labels))
				for i, label := range labels {
					labelValues[i] = label
				}
				rows = append(rows, []any{schemaCategoryName(":", labels), labelValues, property, propertyTypes, mandatory})
			} else {
				rows = append(rows, []any{schemaCategoryName(":", []string{key}), property, propertyTypes, mandatory})
			}
		}
	}
	return rows
}
