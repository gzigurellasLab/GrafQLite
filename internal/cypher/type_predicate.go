package cypher

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func normalizeCypherPredicateType(source string) string {
	typ := strings.ToUpper(strings.Join(strings.Fields(source), " "))
	switch typ {
	case "PROPERTY VALUE", "ANY PROPERTY VALUE":
		typ = "PROPERTY VALUE"
	}
	if strings.HasPrefix(typ, "ANY<") && strings.HasSuffix(typ, ">") {
		typ = strings.TrimSpace(typ[len("ANY<") : len(typ)-1])
	}
	for alias, canonical := range map[string]string{
		"ANY VALUE": "ANY", "BOOL": "BOOLEAN", "INT": "INTEGER",
		"SIGNED INTEGER": "INTEGER", "VARCHAR": "STRING",
		"TIMESTAMP WITHOUT TIME ZONE": "LOCAL DATETIME",
		"TIMESTAMP WITHOUT TIMEZONE":  "LOCAL DATETIME",
		"TIMESTAMP WITH TIME ZONE":    "ZONED DATETIME",
		"TIMESTAMP WITH TIMEZONE":     "ZONED DATETIME",
		"TIME WITHOUT TIME ZONE":      "LOCAL TIME", "TIME WITHOUT TIMEZONE": "LOCAL TIME",
		"TIME WITH TIME ZONE": "ZONED TIME", "TIME WITH TIMEZONE": "ZONED TIME",
	} {
		pattern := regexp.MustCompile(`\b` + regexp.QuoteMeta(alias) + `\b`)
		typ = pattern.ReplaceAllString(typ, canonical)
	}
	if strings.HasPrefix(typ, "ARRAY<") && strings.HasSuffix(typ, ">") {
		typ = "LIST<" + strings.TrimSpace(typ[len("ARRAY<"):len(typ)-1]) + ">"
	} else if strings.HasSuffix(typ, " ARRAY") || strings.HasSuffix(typ, " LIST") {
		width := len(" ARRAY")
		if strings.HasSuffix(typ, " LIST") {
			width = len(" LIST")
		}
		typ = "LIST<" + strings.TrimSpace(typ[:len(typ)-width]) + ">"
	}
	return strings.Join(strings.Fields(typ), " ")
}

func validateCypherPredicateType(source string) error {
	typ := normalizeCypherPredicateType(source)
	if typ == "" {
		return fmt.Errorf("empty type")
	}
	if alternatives := splitCypherTypeUnion(typ); len(alternatives) > 1 {
		nullable := predicateTypeNullable(alternatives[0])
		for _, alternative := range alternatives {
			if predicateTypeNullable(alternative) != nullable {
				return fmt.Errorf("closed union members must have the same nullability")
			}
			if err := validateCypherPredicateType(alternative); err != nil {
				return err
			}
		}
		return nil
	}
	if strings.HasSuffix(typ, " NOT NULL") {
		typ = strings.TrimSpace(strings.TrimSuffix(typ, " NOT NULL"))
	} else if strings.HasSuffix(typ, "!") {
		typ = strings.TrimSpace(strings.TrimSuffix(typ, "!"))
	}
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		inner := strings.TrimSpace(typ[len("LIST<") : len(typ)-1])
		if inner == "" {
			return fmt.Errorf("LIST requires an inner type")
		}
		return validateCypherPredicateType(inner)
	}
	if typ == "VECTOR" {
		return nil
	}
	if strings.HasPrefix(typ, "VECTOR<") {
		close := strings.IndexByte(typ, '>')
		if close < 0 {
			return fmt.Errorf("unterminated VECTOR coordinate type")
		}
		coordinate := strings.TrimSpace(typ[len("VECTOR<"):close])
		if !validCypherVectorCoordinateType(coordinate) {
			return fmt.Errorf("invalid VECTOR coordinate type %q", coordinate)
		}
		remainder := strings.TrimSpace(typ[close+1:])
		if remainder == "" {
			return nil
		}
		if !strings.HasPrefix(remainder, "(") || !strings.HasSuffix(remainder, ")") {
			return fmt.Errorf("invalid VECTOR dimension syntax")
		}
		return validateCypherVectorDimension(strings.TrimSpace(remainder[1 : len(remainder)-1]))
	}
	if strings.HasPrefix(typ, "VECTOR(") && strings.HasSuffix(typ, ")") {
		parts := strings.Split(typ[len("VECTOR("):len(typ)-1], ",")
		if len(parts) == 0 || len(parts) > 2 {
			return fmt.Errorf("invalid VECTOR dimension syntax")
		}
		if err := validateCypherVectorDimension(strings.TrimSpace(parts[0])); err != nil {
			return err
		}
		if len(parts) == 2 && !validCypherVectorCoordinateType(strings.TrimSpace(parts[1])) {
			return fmt.Errorf("invalid VECTOR coordinate type %q", strings.TrimSpace(parts[1]))
		}
		return nil
	}
	switch typ {
	case "ANY", "NOTHING", "NULL", "PROPERTY VALUE", "BOOLEAN", "STRING", "UUID",
		"INTEGER", "FLOAT", "DATE", "LOCAL TIME", "ZONED TIME", "LOCAL DATETIME",
		"ZONED DATETIME", "DURATION", "POINT", "MAP", "NODE", "ANY NODE",
		"VERTEX", "ANY VERTEX", "RELATIONSHIP", "ANY RELATIONSHIP", "EDGE", "ANY EDGE", "PATH":
		return nil
	default:
		return fmt.Errorf("unknown or unsupported type %q", typ)
	}
}

func predicateTypeNullable(typ string) bool {
	return !predicateTypeNotNull(typ)
}

func predicateTypeNotNull(typ string) bool {
	typ = strings.TrimSpace(typ)
	return strings.HasSuffix(typ, " NOT NULL") || strings.HasSuffix(typ, "!")
}

func stripPredicateTypeNullability(typ string) string {
	typ = strings.TrimSpace(typ)
	if strings.HasSuffix(typ, " NOT NULL") {
		return strings.TrimSpace(strings.TrimSuffix(typ, " NOT NULL"))
	}
	return strings.TrimSpace(strings.TrimSuffix(typ, "!"))
}

func validCypherVectorCoordinateType(typ string) bool {
	switch typ {
	case "INTEGER8", "INTEGER16", "INTEGER32", "INTEGER64", "FLOAT32", "FLOAT64":
		return true
	default:
		return false
	}
}

func validateCypherVectorDimension(source string) error {
	dimension, err := strconv.Atoi(source)
	if err != nil || dimension < 1 || dimension > 4096 {
		return fmt.Errorf("VECTOR dimension must be an integer from 1 through 4096")
	}
	return nil
}

func matchesCypherType(value any, source string) bool {
	typ := normalizeCypherPredicateType(source)
	if typ == "" {
		return false
	}
	if alternatives := splitCypherTypeUnion(typ); len(alternatives) > 1 {
		for _, alternative := range alternatives {
			if matchesCypherType(value, alternative) {
				return true
			}
		}
		return false
	}
	notNull := predicateTypeNotNull(typ)
	if notNull {
		typ = stripPredicateTypeNullability(typ)
	}
	if value == nil {
		return !notNull && typ != "NOTHING"
	}
	if strings.HasPrefix(typ, "LIST<") && strings.HasSuffix(typ, ">") {
		items, ok := cypherPredicateListItems(value)
		if !ok {
			return false
		}
		itemType := strings.TrimSpace(typ[len("LIST<") : len(typ)-1])
		itemNotNull := predicateTypeNotNull(itemType)
		if itemNotNull {
			itemType = stripPredicateTypeNullability(itemType)
		}
		for _, item := range items {
			if item == nil {
				if itemNotNull {
					return false
				}
				continue
			}
			if !matchesCypherType(item, itemType) {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(typ, "VECTOR") {
		return matchesCypherVectorType(value, typ)
	}
	switch typ {
	case "ANY":
		return true
	case "PROPERTY VALUE":
		return matchesCypherPropertyValue(value)
	case "NULL":
		return value == nil
	case "INTEGER":
		_, ok := cypherPredicateInteger(value)
		return ok
	case "FLOAT":
		switch value.(type) {
		case float32, float64:
			return true
		default:
			return false
		}
	case "STRING":
		_, ok := value.(string)
		return ok
	case "BOOLEAN":
		_, ok := value.(bool)
		return ok
	case "UUID":
		_, ok := value.(UUIDValue)
		return ok
	case "LIST":
		_, ok := value.([]any)
		return ok
	case "MAP":
		_, ok := value.(map[string]any)
		return ok
	case "NODE", "ANY NODE", "VERTEX", "ANY VERTEX":
		_, ok := value.(*graph.Node)
		return ok
	case "RELATIONSHIP", "ANY RELATIONSHIP", "EDGE", "ANY EDGE":
		_, ok := value.(*graph.Relationship)
		return ok
	case "PATH":
		_, ok := value.(PathValue)
		return ok
	case "DATE":
		_, ok := value.(DateValue)
		return ok
	case "LOCAL DATETIME":
		_, ok := value.(LocalDateTimeValue)
		return ok
	case "ZONED DATETIME", "DATETIME":
		_, ok := value.(DateTimeValue)
		return ok
	case "LOCAL TIME":
		_, ok := value.(LocalTimeValue)
		return ok
	case "ZONED TIME", "TIME":
		_, ok := value.(TimeValue)
		return ok
	case "DURATION":
		_, ok := value.(DurationValue)
		return ok
	case "POINT":
		_, ok := value.(PointValue)
		return ok
	default:
		return false
	}
}

func cypherPredicateListItems(value any) ([]any, bool) {
	if items, ok := value.([]any); ok {
		return items, true
	}
	reflected := reflect.ValueOf(value)
	if !reflected.IsValid() || (reflected.Kind() != reflect.Slice && reflected.Kind() != reflect.Array) {
		return nil, false
	}
	// BYTEARRAY is a pass-through value in Cypher, not a LIST type.
	if reflected.Type().Elem().Kind() == reflect.Uint8 {
		return nil, false
	}
	items := make([]any, reflected.Len())
	for index := range items {
		items[index] = reflected.Index(index).Interface()
	}
	return items, true
}

func cypherPredicateInteger(value any) (int64, bool) {
	switch number := value.(type) {
	case int:
		return int64(number), true
	case int8:
		return int64(number), true
	case int16:
		return int64(number), true
	case int32:
		return int64(number), true
	case int64:
		return number, true
	case uint:
		if uint64(number) <= math.MaxInt64 {
			return int64(number), true
		}
	case uint8:
		return int64(number), true
	case uint16:
		return int64(number), true
	case uint32:
		return int64(number), true
	case uint64:
		if number <= math.MaxInt64 {
			return int64(number), true
		}
	}
	return 0, false
}

func matchesCypherPropertyValue(value any) bool {
	// Keep the Cypher predicate identical to the value rules enforced by graph
	// storage: property lists must be flat, non-null, and homogeneous.
	return graph.ValidateValue(value) == nil
}

func matchesCypherVectorType(value any, typ string) bool {
	values, ok := vectorCoordinates(value)
	if !ok || len(values) == 0 {
		return false
	}
	typ = strings.TrimSpace(typ)
	if typ == "VECTOR" {
		return true
	}
	coordinate, dimension := "", 0
	if vector, isTyped := value.(graph.Vector); isTyped {
		coordinate = vector.CoordinateType()
	}
	if _, legacyFloat32 := value.(graph.Float32List); legacyFloat32 && coordinate == "" {
		coordinate = "FLOAT32"
	}
	wantedCoordinate := coordinate
	if strings.HasPrefix(typ, "VECTOR<") {
		close := strings.IndexByte(typ, '>')
		if close < 0 {
			return false
		}
		wantedCoordinate = strings.TrimSpace(typ[len("VECTOR<"):close])
		remainder := strings.TrimSpace(typ[close+1:])
		if remainder != "" {
			if !strings.HasPrefix(remainder, "(") || !strings.HasSuffix(remainder, ")") {
				return false
			}
			parsed, err := strconv.Atoi(strings.TrimSpace(remainder[1 : len(remainder)-1]))
			if err != nil || parsed <= 0 {
				return false
			}
			dimension = parsed
		}
	} else if strings.HasPrefix(typ, "VECTOR(") && strings.HasSuffix(typ, ")") {
		parts := strings.Split(typ[len("VECTOR("):len(typ)-1], ",")
		parsed, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || parsed <= 0 {
			return false
		}
		dimension = parsed
		if len(parts) == 2 {
			wantedCoordinate = strings.TrimSpace(parts[1])
		} else if len(parts) != 1 {
			return false
		}
	} else {
		return false
	}
	if dimension != 0 && dimension != len(values) {
		return false
	}
	if wantedCoordinate == "" {
		return true
	}
	if coordinate != wantedCoordinate {
		return false
	}
	for _, coordinateValue := range values {
		switch wantedCoordinate {
		case "FLOAT32", "FLOAT64":
			switch coordinateValue.(type) {
			case float32, float64:
			default:
				return false
			}
		case "INTEGER8", "INTEGER16", "INTEGER32", "INTEGER64":
			if _, ok := coordinateValue.(int64); !ok {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func vectorCoordinates(value any) ([]any, bool) {
	switch vector := value.(type) {
	case graph.Float32List:
		values := make([]any, len(vector))
		for index, coordinate := range vector {
			values[index] = coordinate
		}
		return values, true
	case graph.Vector:
		return vector.Coordinates(), true
	default:
		return nil, false
	}
}

func splitCypherTypeUnion(typ string) []string {
	var alternatives []string
	depth, start := 0, 0
	for index, char := range typ {
		switch char {
		case '<':
			depth++
		case '>':
			depth--
		case '|':
			if depth == 0 {
				alternatives = append(alternatives, strings.TrimSpace(typ[start:index]))
				start = index + 1
			}
		}
	}
	if start > 0 {
		alternatives = append(alternatives, strings.TrimSpace(typ[start:]))
	}
	return alternatives
}
