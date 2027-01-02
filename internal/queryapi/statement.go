package queryapi

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// work is what the body of a request asks for.
type work struct {
	text       string
	parameters map[string]any
}

var errBadRequest = &failure{invalidRequest, "Bad Request"}

// readStatement reads a body. Its errors are a *failure.
func readStatement(body io.Reader, read readParameter) (work, error) {
	var sent struct {
		Statement  *string        `json:"statement"`
		Parameters map[string]any `json:"parameters"`
	}
	decoder := json.NewDecoder(body)
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sent); err != nil && !errors.Is(err, io.EOF) {
		return work{}, errBadRequest
	}
	_, _ = io.Copy(io.Discard, body) // the server sees only then that a client leaves
	if sent.Statement == nil || *sent.Statement == "" {
		return work{}, &failure{invalidRequest, "statement cannot be null or empty"}
	}
	parameters := make(map[string]any, len(sent.Parameters))
	for name, value := range sent.Parameters {
		var err error
		if parameters[name], err = read(value); err != nil {
			return work{}, err
		}
	}
	return work{*sent.Statement, parameters}, nil
}

// readParameter returns the Cypher value of JSON.
type readParameter func(any) (any, error)

// plainParameter returns the Cypher value of JSON without types.
func plainParameter(value any) (any, error) {
	var err error
	switch value := value.(type) {
	case json.Number:
		if strings.ContainsAny(string(value), ".eE") {
			number, err := value.Float64()
			if err != nil {
				return nil, errBadRequest
			}
			return number, nil
		}
		number, err := value.Int64()
		if err != nil {
			return nil, errBadRequest
		}
		return number, nil
	case []any:
		for i := range value {
			if value[i], err = plainParameter(value[i]); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		for key := range value {
			if value[key], err = plainParameter(value[key]); err != nil {
				return nil, err
			}
		}
	}
	return value, nil
}
