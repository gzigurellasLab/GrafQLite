package webserver

import (
	"encoding/json"
	"math"
	"reflect"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// keepTypes returns the properties of a request with the types of the current
// ones. JSON has no dates, for example, and a browser writes 1.0 as 1 and
// rounds integers above 2^53, so a request that changes one property would
// otherwise change the others too.
func (s *Server) keepTypes(current map[string]any, request properties) map[string]any {
	out := request.values()
	for name, value := range out {
		if before, ok := current[name]; ok {
			out[name] = s.keepType(before, value)
		}
	}
	return out
}

func (s *Server) keepType(current, value any) any {
	if reflect.DeepEqual(asBrowser(cypher.JSONValue(current)), asBrowser(value)) {
		return current
	}
	switch before := current.(type) {
	case float64:
		switch value := value.(type) {
		case int64:
			return float64(value)
		case string:
			if number, ok := map[string]float64{"NaN": math.NaN(), "Infinity": math.Inf(1), "-Infinity": math.Inf(-1)}[value]; ok {
				return number
			}
		}
	case []any:
		items, ok := value.([]any)
		if !ok || len(before) == 0 {
			return value
		}
		out := make([]any, len(items))
		for i, item := range items {
			out[i] = s.keepType(before[min(i, len(before)-1)], item)
		}
		return out
	}
	constructor := constructorOf(current)
	if text, ok := value.(string); ok && constructor != "" {
		result, err := s.db.QueryParams("RETURN "+constructor+"($text) AS value", cypher.Params{"text": text})
		if err == nil {
			return result.WireRows()[0][0]
		}
	}
	return value
}

// constructorOf returns the function that reads the text of a temporal type.
func constructorOf(value any) string {
	switch value.(type) {
	case cypher.DateValue:
		return "date"
	case cypher.TimeValue:
		return "time"
	case cypher.LocalTimeValue:
		return "localtime"
	case cypher.DateTimeValue:
		return "datetime"
	case cypher.LocalDateTimeValue:
		return "localdatetime"
	case cypher.DurationValue:
		return "duration"
	}
	return ""
}

// asBrowser returns a value as a browser reads it: with every number a
// float64.
func asBrowser(value any) (read any) {
	text, err := json.Marshal(value)
	if err == nil {
		err = json.Unmarshal(text, &read)
	}
	if err != nil {
		return nil
	}
	return read
}
