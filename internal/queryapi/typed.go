package queryapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// typedValues is a minor version of JSON with types. Version 1.1 knows vectors
// and version 1.2 knows UUIDs.
type typedValues int

const (
	withVectors typedValues = 1
	withUUIDs   typedValues = 2
)

func unsupported(kind string) error {
	return &failure{invalidRequest, "Type " + kind + " is not supported."}
}

// append adds a value as an object with its type.
func (v typedValues) append(out []byte, value any) ([]byte, error) {
	value, err := fromBolt(value)
	if err != nil {
		return out, err
	}
	typed := func(kind string) []byte { return append(out, `{"$type":"`+kind+`","_value":`...) }
	text := func(kind, text string) ([]byte, error) { return append(appendText(typed(kind), text), '}'), nil }
	closed := func(out []byte, err error) ([]byte, error) { return append(out, '}'), err }
	switch value := value.(type) {
	case nil:
		return append(typed("Null"), "null}"...), nil
	case bool:
		return append(strconv.AppendBool(typed("Boolean"), value), '}'), nil
	case int64:
		return text("Integer", strconv.FormatInt(value, 10))
	case float64:
		return text("Float", cypher.FormatFloat(value))
	case string:
		return text("String", value)
	case []byte:
		return text("Base64", base64.StdEncoding.EncodeToString(value))
	case graph.ByteArray:
		return text("Base64", base64.StdEncoding.EncodeToString(value))
	case []any:
		return closed(appendList(typed("List"), value, v.append))
	case path:
		return closed(appendList(typed("Path"), value, v.append))
	case map[string]any:
		return closed(appendMap(typed("Map"), value, v.append))
	case node:
		out = appendText(append(typed("Node"), `{"_element_id":`...), value.id)
		out, _ = appendList(append(out, `,"_labels":`...), value.labels, plain)
		out, err = appendMap(append(out, `,"_properties":`...), value.properties, v.append)
		return append(out, "}}"...), err
	case relationship:
		out = appendText(append(typed("Relationship"), `{"_element_id":`...), value.id)
		out = appendText(append(out, `,"_start_node_element_id":`...), value.start)
		out = appendText(append(out, `,"_end_node_element_id":`...), value.end)
		out = appendText(append(out, `,"_type":`...), value.kind)
		out, err = appendMap(append(out, `,"_properties":`...), value.properties, v.append)
		return append(out, "}}"...), err
	case cypher.DateValue:
		return text("Date", value.String())
	case cypher.TimeValue:
		return text("Time", value.String())
	case cypher.LocalTimeValue:
		return text("LocalTime", value.String())
	case cypher.LocalDateTimeValue:
		return text("LocalDateTime", value.String())
	case cypher.DateTimeValue:
		if written := value.String(); strings.Contains(written, "[") {
			return text("ZonedDateTime", written)
		}
		return text("OffsetDateTime", value.String())
	case cypher.DurationValue:
		return text("Duration", value.String())
	case cypher.PointValue:
		return text("Point", pointText(value))
	case graph.Vector:
		if v < withVectors {
			return v.unknown(out, "VECTOR")
		}
		out = append(typed("Vector"), `{"coordinatesType":"`+strings.Replace(value.CoordinateType(), "INTEGER", "INT", 1)+`","coordinates":`...)
		out, err = appendList(out, value.Coordinates(), appendCoordinate)
		return append(out, "}}"...), err
	case cypher.UUIDValue:
		if v < withUUIDs {
			return v.unknown(out, "UUID")
		}
		return text("UUID", value.String())
	}
	return out, errors.New("a value has no form in JSON with types")
}

func appendCoordinate(out []byte, coordinate any) ([]byte, error) {
	switch coordinate := coordinate.(type) {
	case int64:
		return appendText(out, strconv.FormatInt(coordinate, 10)), nil
	case float32:
		return appendText(out, cypher.FormatFloat32(coordinate)), nil
	case float64:
		return appendText(out, cypher.FormatFloat(coordinate)), nil
	}
	return out, errors.New("a vector has a wrong coordinate")
}

// unknown is for a value of a later version: an error until version 1.1.
func (v typedValues) unknown(out []byte, kind string) ([]byte, error) {
	if v < withVectors {
		return out, unsupported(kind)
	}
	out = append(out, `{"$type":"Unsupported","_value":`...)
	return append(appendText(out, `Type "`+kind+`" is not supported in the current MimeType.`), '}'), nil
}

// read returns the Cypher value of an object with its type. A parameter can
// also be null alone.
func (v typedValues) read(sent any) (any, error) {
	if sent == nil {
		return nil, nil
	}
	return v.value(sent)
}

func (v typedValues) value(sent any) (any, error) {
	object, ok := sent.(map[string]any)
	if !ok {
		return nil, errBadRequest
	}
	kind, value := object["$type"], object["_value"]
	for key := range object {
		if key != "$type" && key != "_value" {
			return nil, errBadRequest
		}
	}
	name, ok := kind.(string)
	if !ok {
		return nil, unsupported("null")
	}
	read := typedReaders[name]
	if read == nil || name == "Vector" && v < withVectors || name == "UUID" && v < withUUIDs {
		return nil, unsupported(name)
	}
	result, err := read(v, value)
	var refused *failure
	if err != nil && !errors.As(err, &refused) {
		return nil, errBadRequest
	}
	return result, err
}

var errWrongValue = errors.New("a value does not have the form of its type")

// typedReaders is filled by init because lists contain other values.
var typedReaders map[string]func(typedValues, any) (any, error)

func init() {
	typedReaders = map[string]func(typedValues, any) (any, error){
		"Null": func(_ typedValues, value any) (any, error) {
			if value != nil {
				return nil, errWrongValue
			}
			return nil, nil
		},
		"Boolean": fromText(func(text string) (any, error) {
			switch strings.ToLower(text) {
			case "true":
				return true, nil
			case "false":
				return false, nil
			}
			return nil, errWrongValue
		}),
		"Integer": fromText(func(text string) (any, error) { return strconv.ParseInt(text, 10, 64) }),
		"Float":   fromText(readFloat),
		"String":  fromText(func(text string) (any, error) { return text, nil }),
		"Base64":  fromText(func(text string) (any, error) { return base64.StdEncoding.DecodeString(text) }),
		"List": func(v typedValues, value any) (any, error) {
			items, ok := value.([]any)
			if !ok {
				return nil, errWrongValue
			}
			list := make([]any, len(items))
			var err error
			for i, item := range items {
				if list[i], err = v.value(item); err != nil {
					return nil, err
				}
			}
			return list, nil
		},
		"Map": func(v typedValues, value any) (any, error) {
			entries, ok := value.(map[string]any)
			if !ok {
				return nil, errWrongValue
			}
			result := make(map[string]any, len(entries))
			var err error
			for key, entry := range entries {
				if result[key], err = v.value(entry); err != nil {
					return nil, err
				}
			}
			return result, nil
		},
		"Date":           temporal("date", dateForm),
		"Time":           temporal("time", clockForm+offsetForm),
		"LocalTime":      temporal("localtime", clockForm),
		"LocalDateTime":  temporal("localdatetime", dateForm+"T"+clockForm),
		"OffsetDateTime": temporal("datetime", dateForm+"T"+clockForm+offsetForm),
		"ZonedDateTime":  fromText(readZoned),
		"Duration":       temporal("duration", ".*"),
		"Point":          fromText(readPoint),
		"UUID":           fromText(func(text string) (any, error) { return cypher.UUIDFromText(text) }),
		"Vector":         func(_ typedValues, value any) (any, error) { return readVector(value) },
	}
}

// fromText reads a value from its text. A number or a boolean is a text too.
func fromText(read func(string) (any, error)) func(typedValues, any) (any, error) {
	return func(_ typedValues, value any) (any, error) {
		text, ok := textIn(value)
		if !ok {
			return nil, errWrongValue
		}
		return read(text)
	}
}

func textIn(value any) (string, bool) {
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return string(value), true
	case bool:
		return strconv.FormatBool(value), true
	}
	return "", false
}

var floatForm = regexp.MustCompile(`^[+-]?(\d+\.?\d*|\.\d+)([eE][+-]?\d+)?$`)

func readFloat(text string) (any, error) {
	switch strings.TrimLeft(text, "+-") {
	case "NaN":
		return math.NaN(), nil
	case "Infinity":
		return math.Inf(1 - 2*strings.Count(text, "-")), nil
	}
	if !floatForm.MatchString(text) {
		return nil, errWrongValue
	}
	number, err := strconv.ParseFloat(text, 64)
	if errors.Is(err, strconv.ErrRange) {
		err = nil // infinite, as in Java
	}
	return number, err
}

// The forms of ISO 8601 that the API accepts are fewer than those of Cypher.
const (
	dateForm   = `(?:\d{4}|[+-]\d{4,9})-\d\d-\d\d`
	clockForm  = `\d\d:\d\d(?::\d\d(?:\.\d{1,9})?)?`
	offsetForm = `(?:Z|[+-]\d\d:\d\d(?::\d\d)?)`
)

func temporal(function, form string) func(typedValues, any) (any, error) {
	pattern := regexp.MustCompile(`(?i)^` + form + `$`)
	return fromText(func(text string) (any, error) {
		if !pattern.MatchString(text) {
			return nil, errWrongValue
		}
		return cypher.TemporalFromText(function, text)
	})
}

var zonedForm = regexp.MustCompile(`(?i)^(` + dateForm + "T" + clockForm + offsetForm + `)\[([^\[\]]+)\]$`)

func readZoned(text string) (any, error) {
	parts := zonedForm.FindStringSubmatch(text)
	if parts == nil {
		return nil, errWrongValue
	}
	value, err := cypher.TemporalFromText("datetime", parts[1])
	if err != nil {
		return nil, err
	}
	zone, known := cypher.ZoneByID(parts[2])
	if !known {
		return nil, errWrongValue
	}
	return cypher.NewDateTimeValue(value.(cypher.DateTimeValue).Time().In(zone)), nil
}

var pointForm = regexp.MustCompile(`^SRID=(\d+);\s*POINT(?: Z)?\s*\(\s*(\S+)\s+(\S+?)(?:\s+(\S+?))?\s*\)$`)

func readPoint(text string) (any, error) {
	parts := pointForm.FindStringSubmatch(text)
	if parts == nil {
		return nil, errWrongValue
	}
	srid, err := strconv.ParseInt(parts[1], 10, 32)
	if err != nil {
		return nil, err
	}
	var coordinates [3]float64
	for i, part := range parts[2:] {
		if part == "" {
			continue
		}
		number, err := readFloat(part)
		if err != nil {
			return nil, err
		}
		coordinates[i] = number.(float64)
	}
	return cypher.PointValue{X: coordinates[0], Y: coordinates[1], Z: coordinates[2], SRID: srid, HasZ: parts[4] != ""}, nil
}

// coordinateBits is the size of the numbers in a vector.
var coordinateBits = map[string]int{"INT8": 8, "INT16": 16, "INT32": 32, "INT64": 64, "FLOAT32": 32, "FLOAT64": 64}

func readVector(value any) (any, error) {
	object, ok := value.(map[string]any)
	if !ok {
		return nil, errWrongValue
	}
	kind, ok := object["coordinatesType"].(string)
	if !ok {
		return nil, unsupported("null")
	}
	bits := coordinateBits[kind]
	if bits == 0 {
		return nil, unsupported(kind)
	}
	sent, ok := object["coordinates"].([]any)
	if !ok || len(object) != 2 {
		return nil, errWrongValue
	}
	coordinates := make([]any, len(sent))
	for i := range sent {
		text, ok := textIn(sent[i])
		if !ok {
			return nil, errWrongValue
		}
		var err error
		if strings.HasPrefix(kind, "INT") {
			coordinates[i], err = strconv.ParseInt(text, 10, bits)
		} else if coordinates[i], err = readFloat(text); err == nil && bits == 32 {
			coordinates[i] = float32(coordinates[i].(float64))
		}
		if err != nil {
			return nil, err
		}
	}
	vector, err := cypher.NewVector(strings.Replace(kind, "INT", "INTEGER", 1), coordinates)
	if err != nil {
		return nil, &failure{errorcode.Of(err), errorcode.Message(err.Error())}
	}
	return vector, nil
}
