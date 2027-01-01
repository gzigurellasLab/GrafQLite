package queryapi

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// work is what the body of a request asks for.
type work struct {
	text       string // empty for none
	parameters map[string]any
	counters   bool           // the client wants to know what has changed
	options    map[string]any // as in Bolt
}

// sentStatement is the body of a request in an open transaction.
type sentStatement struct {
	Statement       *text          `json:"statement"`
	Parameters      map[string]any `json:"parameters"`
	IncludeCounters *text          `json:"includeCounters"`
}

// sentWork is the body of a request that starts a transaction. Neo4j gives no error for an unknown type of transaction.
type sentWork struct {
	sentStatement
	AccessMode       *text          `json:"accessMode"`
	Bookmarks        []text         `json:"bookmarks"`
	ImpersonatedUser text           `json:"impersonatedUser"`
	MaxExecutionTime any            `json:"maxExecutionTime"` // in seconds
	TxMetadata       map[string]any `json:"txMetadata"`
	TxType           text           `json:"txType"`

	NotificationsFilter struct {
		MinimumSeverityLevel *string  `json:"minimumSeverityLevel"`
		DisabledCategories   []string `json:"disabledCategories"`
	} `json:"notificationsFilter"`
}

// text is a string that can also be given as a number or a boolean.
type text string

func (t *text) UnmarshalJSON(sent []byte) error {
	if sent[0] == '[' || sent[0] == '{' {
		return errBadRequest
	}
	if sent[0] == '"' {
		return json.Unmarshal(sent, (*string)(t))
	}
	*t = text(sent)
	return nil
}

var (
	severities = []string{"WARNING", "INFORMATION", "OFF"}
	categories = []string{"HINT", "UNRECOGNIZED", "UNSUPPORTED", "PERFORMANCE", "TOPOLOGY", "SECURITY", "DEPRECATION", "GENERIC", "SCHEMA"}
)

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
	if err != nil {
		return work{}, err
	}
	result := work{parameters: parameters}
	if sent.Statement != nil {
		result.text = string(*sent.Statement)
	}
	if sent.IncludeCounters != nil {
		switch strings.ToLower(string(*sent.IncludeCounters)) {
		case "true":
			result.counters = true
		case "false":
		default:
			return work{}, errBadRequest
		}
	}
	return result, nil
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
		switch strings.ToLower(string(*sent.AccessMode)) {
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
			bookmarks[i] = string(bookmark)
		}
		options["bookmarks"] = bookmarks
	}
	if sent.ImpersonatedUser != "" {
		options["imp_user"] = string(sent.ImpersonatedUser)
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
	filter := sent.NotificationsFilter
	if severity := filter.MinimumSeverityLevel; severity != nil {
		if !slices.Contains(severities, *severity) {
			return nil, errBadRequest
		}
		options["notifications_minimum_severity"] = *severity
	}
	if filter.DisabledCategories != nil {
		disabled := make([]any, len(filter.DisabledCategories))
		for i, category := range filter.DisabledCategories {
			if !slices.Contains(categories, category) {
				return nil, errBadRequest
			}
			disabled[i] = category
		}
		options["notifications_disabled_classifications"] = disabled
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
