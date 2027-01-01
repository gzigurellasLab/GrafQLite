package cypher

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// JSONColumns returns the names of the columns, which are none for a query
// without a result.
func (r *Result) JSONColumns() []string {
	return append([]string{}, r.Columns...)
}

// JSONRows returns the rows with values that encoding/json can write, see
// JSONValue.
func (r *Result) JSONRows() [][]any {
	rows := make([][]any, len(r.Rows))
	for i, row := range r.Rows {
		rows[i] = make([]any, len(row))
		for j, value := range row {
			rows[i][j] = JSONValue(value)
		}
	}
	return rows
}

// JSONValue returns a value that encoding/json can write:
//   - a FLOAT is a number with a decimal point or an exponent, or the string
//     "NaN", "Infinity" or "-Infinity",
//   - temporal values and points are strings, as toString() writes them,
//   - a vector is an object with its type and its coordinates,
//   - a byte array is a string in Base64,
//   - nodes and relationships are objects with their id and their properties,
//   - a path is a list of them.
func JSONValue(value any) any {
	switch value := graph.Expand(render(value)).(type) {
	case float64:
		return jsonFloat(value)
	case float32:
		return jsonFloat(value)
	case interface{ String() string }:
		return value.String()
	case graph.Vector:
		return map[string]any{"type": value.CoordinateType(), "coordinates": JSONValue(value.Coordinates())}
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = JSONValue(item)
		}
		return out
	case map[string]any:
		return JSONMap(value)
	default:
		return value
	}
}

// JSONMap returns a map or the properties of an element with the values of
// JSONValue. It is never nil.
func JSONMap(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = JSONValue(value)
	}
	return out
}

type jsonFloat float64

func (f jsonFloat) MarshalJSON() ([]byte, error) {
	number := float64(f)
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return json.Marshal(formatFloat(number))
	}
	text, err := json.Marshal(number)
	if err == nil && !strings.ContainsAny(string(text), ".e") {
		text = append(text, ".0"...)
	}
	return text, err
}

// ParamsFromJSON reads the parameters of a query from a JSON object. A number
// without a decimal point and without an exponent is an INTEGER.
func ParamsFromJSON(text []byte) (Params, error) {
	decoder := json.NewDecoder(strings.NewReader(string(text)))
	decoder.UseNumber()
	var values map[string]any
	if err := decoder.Decode(&values); err != nil {
		if errors.As(err, new(*json.UnmarshalTypeError)) {
			return nil, fmt.Errorf("the parameters must be a JSON object")
		}
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("text after the JSON object")
	}
	params := make(Params, len(values))
	for name, value := range values {
		converted, err := FromJSON(value)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		params[name] = converted
	}
	return params, nil
}

// FromJSON replaces the json.Number values of a decoded JSON value.
func FromJSON(value any) (any, error) {
	var err error
	switch value := value.(type) {
	case json.Number:
		if strings.ContainsAny(value.String(), ".eE") {
			return value.Float64()
		}
		return strconv.ParseInt(value.String(), 10, 64)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			if out[i], err = FromJSON(item); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			if out[key], err = FromJSON(item); err != nil {
				return nil, err
			}
		}
		return out, nil
	default:
		return value, nil
	}
}
