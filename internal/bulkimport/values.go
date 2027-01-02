package bulkimport

import (
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// converter returns the function that reads the values of a type, such as int
// or date[].
func (o *Options) converter(kind string, options map[string]string) (func(string) (any, error), error) {
	if element, isList := strings.CutSuffix(kind, "[]"); isList {
		return o.listConverter(element, options)
	}
	switch kind {
	case "string", "char":
		return func(text string) (any, error) { return text, nil }, nil
	case "int", "integer", "long", "short", "byte":
		return func(text string) (any, error) { return parseInteger(text) }, nil
	case "float", "double":
		return func(text string) (any, error) { return parseFloat(text) }, nil
	case "boolean":
		return func(text string) (any, error) { return strings.EqualFold(strings.TrimSpace(text), "true"), nil }, nil
	case "point":
		return func(text string) (any, error) { return parsePoint(text, options) }, nil
	case "date", "localtime", "localdatetime", "duration":
		return func(text string) (any, error) { return cypher.TemporalFromText(kind, strings.TrimSpace(text)) }, nil
	case "time", "datetime":
		return zonedConverter(kind, options["timezone"])
	case "vector":
		return o.vectorConverter(options)
	}
	return nil, fmt.Errorf("%s is not a type", kind)
}

func parseInteger(text string) (int64, error) {
	digits := strings.TrimSpace(text)
	number, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || digits[0] == '+' {
		return 0, fmt.Errorf("%q is not an INTEGER", text)
	}
	return number, nil
}

func parseFloat(text string) (float64, error) {
	number, ok := cypher.FloatFromText(text)
	if !ok {
		return 0, fmt.Errorf("%q is not a FLOAT", text)
	}
	return number, nil
}

func (o *Options) listConverter(kind string, options map[string]string) (func(string) (any, error), error) {
	convert, err := o.textsConverter(kind+"[]", options)
	return func(text string) (any, error) { return convert(strings.Split(text, string(o.ArrayDelimiter))) }, err
}

// textsConverter returns the function that reads the elements of a list or a
// vector. It is nil for the other types.
func (o *Options) textsConverter(kind string, options map[string]string) (func([]string) (any, error), error) {
	if kind == "vector" {
		return o.coordinatesConverter(options)
	}
	kind, isList := strings.CutSuffix(kind, "[]")
	if !isList {
		return nil, nil
	}
	if kind == "vector" || strings.HasSuffix(kind, "[]") {
		return nil, fmt.Errorf("%s[] is not a type", kind)
	}
	element, err := o.converter(kind, options)
	if err != nil {
		return nil, err
	}
	return func(parts []string) (any, error) {
		values := make([]any, len(parts))
		for i, part := range parts {
			if values[i], err = element(part); err != nil {
				return nil, err
			}
		}
		switch kind {
		case "byte":
			return bytesOf(values)
		case "float":
			numbers := make(graph.Float32List, len(values))
			for i, value := range values {
				numbers[i] = float32(value.(float64))
			}
			return numbers, nil
		}
		return values, nil
	}, nil
}

func bytesOf(values []any) (any, error) {
	out := make(graph.ByteArray, len(values))
	for i, value := range values {
		number := value.(int64)
		if number < -128 || number > 127 {
			return nil, fmt.Errorf("%d is not a byte, which is from -128 to 127", number)
		}
		out[i] = byte(number)
	}
	return out, nil
}

func parsePoint(text string, defaults map[string]string) (any, error) {
	given, err := parseMap(text)
	if err != nil {
		return nil, err
	}
	fields := map[string]any{}
	all := maps.Clone(defaults)
	if all == nil {
		all = map[string]string{}
	}
	maps.Copy(all, given)
	for name, value := range all {
		if name == "crs" {
			fields[name] = value
		} else if name == "srid" {
			if fields[name], err = parseInteger(value); err != nil {
				return nil, err
			}
		} else if fields[name], err = parseFloat(value); err != nil {
			return nil, err
		}
	}
	return cypher.PointFromMap(fields)
}

// zonedConverter returns the function for values that have a time zone, or
// else this one.
func zonedConverter(kind, zone string) (func(string) (any, error), error) {
	if zone == "" {
		return func(text string) (any, error) { return cypher.TemporalFromText(kind, strings.TrimSpace(text)) }, nil
	}
	location, known := cypher.ZoneByID(zone)
	if !known {
		return nil, fmt.Errorf("%s is not a time zone", zone)
	}
	suffix := "[" + zone + "]"
	if _, err := time.LoadLocation(zone); err != nil || kind == "time" {
		suffix = time.Now().In(location).Format("-07:00") // a time has no name of a zone
	}
	return func(text string) (any, error) {
		text = strings.TrimSpace(text)
		if _, err := cypher.TemporalFromText("local"+kind, text); err == nil {
			text += suffix
		}
		return cypher.TemporalFromText(kind, text)
	}, nil
}

var coordinateTypes = map[string]string{
	"byte": "INTEGER8", "short": "INTEGER16", "int": "INTEGER32", "long": "INTEGER64", "float": "FLOAT32", "double": "FLOAT64",
}

func (o *Options) vectorConverter(options map[string]string) (func(string) (any, error), error) {
	convert, err := o.coordinatesConverter(options)
	return func(text string) (any, error) { return convert(strings.Split(text, string(o.VectorDelimiter))) }, err
}

func (o *Options) coordinatesConverter(options map[string]string) (func([]string) (any, error), error) {
	coordinateType := coordinateTypes[strings.ToLower(options["coordinatetype"])]
	dimensions, err := strconv.Atoi(options["dimensions"])
	if coordinateType == "" || err != nil || dimensions < 1 || dimensions > 4096 {
		return nil, errors.New("a vector needs a coordinateType (byte, short, int, long, float, or double) and from 1 to 4096 dimensions, such as vector{coordinateType:float,dimensions:3}")
	}
	if o.VectorDelimiter == o.Delimiter {
		return nil, errors.New("the delimiter of vectors must be another character than the delimiter of fields")
	}
	return func(parts []string) (any, error) {
		if len(parts) != dimensions {
			return nil, fmt.Errorf("%q has %d coordinates, not %d", strings.Join(parts, string(o.VectorDelimiter)), len(parts), dimensions)
		}
		numbers := make([]any, len(parts))
		for i, part := range parts {
			if strings.HasPrefix(coordinateType, "FLOAT") {
				numbers[i], err = parseFloat(part)
			} else {
				numbers[i], err = parseInteger(part)
			}
			if err != nil {
				return nil, err
			}
		}
		return cypher.NewVector(coordinateType, numbers)
	}, nil
}
