package queryapi

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
)

// work is what the body of a request asks for.
type work struct {
	text       string // empty for none
	parameters map[string]any
	options    map[string]any // as in Bolt
}

// sentStatement is the body of a request in an open transaction.
type sentStatement struct {
	Statement  *string        `json:"statement"`
	Parameters map[string]any `json:"parameters"`
}

// sentWork is the body of a request that starts a transaction. Neo4j gives no error for an unknown type of transaction.
type sentWork struct {
	sentStatement
	AccessMode       *string        `json:"accessMode"`
	Bookmarks        []string       `json:"bookmarks"`
	ImpersonatedUser string         `json:"impersonatedUser"`
	MaxExecutionTime any            `json:"maxExecutionTime"` // in seconds
	TxMetadata       map[string]any `json:"txMetadata"`
	TxType           string         `json:"txType"`
}

var errBadRequest = &failure{invalidRequest, "Bad Request"}

var errNoStatement = &failure{invalidRequest, "statement cannot be null or empty"}

// readWork reads a body, which can be empty. Its errors are a *failure.
func readWork(body io.Reader, read readParameter) (work, error) {
	var sent sentWork
	if err := readBody(body, &sent); err != nil {
		return work{}, err
	}
	result, err := sent.work(read)
	if err == nil {
		result.options, err = sent.options(read)
	}
	return result, err
}

// readStatement is readWork for a transaction that is open.
func readStatement(body io.Reader, read readParameter) (work, error) {
	var sent sentStatement
	if err := readBody(body, &sent); err != nil {
		return work{}, err
	}
	return sent.work(read)
}

func readBody(body io.Reader, sent any) error {
	decoder := json.NewDecoder(body)
	decoder.UseNumber()
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(sent); err != nil && !errors.Is(err, io.EOF) {
		return errBadRequest
	}
	_, _ = io.Copy(io.Discard, body) // the server sees only then that a client leaves
	return nil
}

func (sent *sentStatement) work(read readParameter) (work, error) {
	parameters, err := readAll(sent.Parameters, read)
	if err != nil || sent.Statement == nil {
		return work{}, err
	}
	return work{text: *sent.Statement, parameters: parameters}, nil
}

func readAll(sent map[string]any, read readParameter) (map[string]any, error) {
	values := make(map[string]any, len(sent))
	for name, value := range sent {
		var err error
		if values[name], err = read(value); err != nil {
			return nil, err
		}
	}
	return values, nil
}

// options returns the options of the transaction.
func (sent *sentWork) options(read readParameter) (map[string]any, error) {
	options := map[string]any{}
	if sent.AccessMode != nil {
		switch strings.ToLower(*sent.AccessMode) {
		case "read":
			options["mode"] = "r"
		case "write":
		default:
			return nil, errBadRequest
		}
	}
	if len(sent.Bookmarks) != 0 {
		bookmarks := make([]any, len(sent.Bookmarks))
		for i, bookmark := range sent.Bookmarks {
			bookmarks[i] = bookmark
		}
		options["bookmarks"] = bookmarks
	}
	if sent.ImpersonatedUser != "" {
		options["imp_user"] = sent.ImpersonatedUser
	}
	if sent.MaxExecutionTime != nil {
		text, _ := textIn(sent.MaxExecutionTime)
		seconds, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, errBadRequest
		}
		if milliseconds := math.Ceil(seconds * 1000); milliseconds >= 0 && milliseconds < math.MaxInt64 {
			options["tx_timeout"] = int64(milliseconds)
		}
	}
	metadata, err := readAll(sent.TxMetadata, read)
	if err != nil {
		return nil, err
	}
	if len(metadata) != 0 {
		options["tx_metadata"] = metadata
	}
	return options, nil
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
