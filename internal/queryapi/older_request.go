package queryapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// olderStatement is an element of the list in a request.
type olderStatement struct {
	text       string
	parameters map[string]any
	contents   []string // of each row: row, graph, or both
	counted    bool     // the client wants to know what has changed
}

// olderStatements reads the statements of a body one after another: Neo4j runs
// those before the first wrong one.
type olderStatements struct {
	decoder *json.Decoder
	started bool
}

var (
	errNotJSON     = &failure{invalidFormat, "Could not parse the incoming JSON"}
	errNotMappable = &failure{invalidFormat, "Could not map the incoming JSON"}
	errNoText      = &failure{invalidFormat, "No statement provided."}
)

func newOlderStatements(body []byte) *olderStatements {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return &olderStatements{decoder: decoder}
}

// next returns the next statement, io.EOF after the last one, or a *failure.
func (s *olderStatements) next() (olderStatement, error) {
	if !s.started {
		s.started = true
		if err := s.start(); err != nil {
			return olderStatement{}, err
		}
	}
	if !s.decoder.More() {
		if _, err := s.decoder.Token(); err != nil {
			return olderStatement{}, errNotJSON
		}
		return olderStatement{}, io.EOF
	}
	var sent json.RawMessage
	if err := s.decoder.Decode(&sent); err != nil {
		return olderStatement{}, errNotJSON
	}
	return readOlderStatement(sent)
}

// start reads {"statements":[. An empty body has no statements.
func (s *olderStatements) start() error {
	var found []string
	depth := 0
	for len(found) < 3 {
		token, err := s.decoder.Token()
		switch {
		case err == nil:
		case errors.Is(err, io.EOF) && len(found) == 0:
			return io.EOF
		case errors.Is(err, io.EOF) && depth == 0:
			found = append(found, "null")
			continue
		default:
			return errNotJSON
		}
		name := tokenName(token)
		if name == "VALUE_STRING" && len(found) == 1 && found[0] == "START_OBJECT" {
			name = "FIELD_NAME"
			if token != "statements" {
				return &failure{invalidFormat, "Unable to deserialize request. Expected first field to be 'statements', but was '" + token.(string) + "'."}
			}
		}
		switch {
		case strings.HasPrefix(name, "START"):
			depth++
		case strings.HasPrefix(name, "END"):
			depth--
		}
		found = append(found, name)
	}
	if list := strings.Join(found, ", "); list != "START_OBJECT, FIELD_NAME, START_ARRAY" {
		return &failure{invalidFormat, "Unable to deserialize request. Expected [START_OBJECT, FIELD_NAME, START_ARRAY], found [" + list + "]."}
	}
	return nil
}

// tokenName returns the name that Neo4j's messages have for a part of JSON.
func tokenName(token json.Token) string {
	switch token := token.(type) {
	case json.Delim:
		return map[json.Delim]string{'{': "START_OBJECT", '}': "END_OBJECT", '[': "START_ARRAY", ']': "END_ARRAY"}[token]
	case string:
		return "VALUE_STRING"
	case json.Number:
		if strings.ContainsAny(string(token), ".eE") {
			return "VALUE_NUMBER_FLOAT"
		}
		return "VALUE_NUMBER_INT"
	case bool:
		if token {
			return "VALUE_TRUE"
		}
		return "VALUE_FALSE"
	}
	return "VALUE_NULL"
}

func readOlderStatement(sent []byte) (olderStatement, error) {
	var fields struct {
		Statement    *text           `json:"statement"`
		Parameters   json.RawMessage `json:"parameters"`
		Contents     []text          `json:"resultDataContents"`
		IncludeStats json.RawMessage `json:"includeStats"`
	}
	if sent[0] != '{' {
		return olderStatement{}, errNoText
	}
	if err := json.Unmarshal(sent, &fields); err != nil {
		return olderStatement{}, errNotMappable
	}
	if fields.Statement == nil {
		return olderStatement{}, errNoText
	}
	statement := olderStatement{text: string(*fields.Statement), parameters: map[string]any{}}
	if len(fields.Parameters) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(fields.Parameters))
		decoder.UseNumber()
		if err := decoder.Decode(&statement.parameters); err != nil {
			return olderStatement{}, errNotMappable
		}
	}
	for name, value := range statement.parameters {
		var err error
		if statement.parameters[name], err = plainParameter(value); err != nil {
			return olderStatement{}, errNotMappable
		}
	}
	switch string(fields.IncludeStats) {
	case "true":
		statement.counted = true
	case "", "null", "false":
	default:
		return olderStatement{}, errNotJSON
	}
	for _, content := range fields.Contents {
		name := strings.ToLower(string(content))
		if name != "row" && name != "graph" {
			return olderStatement{}, &failure{"Neo.DatabaseError.Statement.ExecutionFailed", "Invalid result data content specifier: " + string(content)}
		}
		statement.contents = append(statement.contents, name)
	}
	if len(statement.contents) == 0 {
		statement.contents = []string{"row"}
	}
	return statement, nil
}

// olderOptions returns what the headers say about the transaction, as in Bolt.
func olderOptions(r *http.Request) (map[string]any, error) {
	options := map[string]any{"db": r.PathValue("database")}
	switch mode := r.Header.Get("Access-Mode"); strings.ToUpper(mode) {
	case "", "WRITE":
	case "READ":
		options["mode"] = "r"
	default:
		return options, &failure{invalidFormat, "The header 'access-mode' should be either 'WRITE' or 'READ' but found '" + mode + "'."}
	}
	if header := r.Header.Get("Bookmarks"); header != "" {
		var bookmarks []any
		wrong := &failure{invalidFormat, "Invalid bookmarks header. `bookmarks` must be an array of non-empty string values."}
		if json.Unmarshal([]byte(header), &bookmarks) != nil {
			return options, wrong
		}
		for _, bookmark := range bookmarks {
			if textOf(bookmark) == "" {
				return options, wrong
			}
		}
		options["bookmarks"] = bookmarks
	}
	return options, nil
}
