package webserver

import (
	"encoding/json"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
	"net/http"
	"sort"
	"strconv"
)

func (s *Server) node(id uint64) (labels []string, props map[string]any, err error) {
	res, err := s.db.QueryParams("MATCH (n) WHERE id(n) = $id RETURN labels(n) AS labels, properties(n) AS properties", cypher.Params{"id": int64(id)})
	if err != nil {
		return nil, nil, err
	}
	if len(res.Rows) == 0 {
		return nil, nil, fmt.Errorf("node %d not found", id)
	}
	props, _ = res.WireRows()[0][1].(map[string]any)
	return stringList(res.Rows[0][0]), props, nil
}

func resultID(res *cypher.Result) uint64 {
	if res == nil || len(res.Rows) == 0 || len(res.Rows[0]) == 0 {
		return 0
	}
	id, _ := asUint64(res.Rows[0][0])
	return id
}

func decodeJSON(r *http.Request, dst any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	decoder.UseNumber()
	if err := decoder.Decode(dst); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	return nil
}

// properties are the properties or the parameters of a request.
type properties map[string]any

func (p *properties) UnmarshalJSON(text []byte) error {
	values, err := cypher.ParamsFromJSON(text)
	*p = properties(values)
	return err
}

// values returns the properties, which are not nil without any.
func (p properties) values() map[string]any {
	if p == nil {
		return map[string]any{}
	}
	return p
}

func validateLabels(labels []string) error {
	for _, label := range labels {
		if err := validateToken(label, "label"); err != nil {
			return err
		}
	}
	return nil
}

func validateToken(token, kind string) error {
	if token == "" {
		return fmt.Errorf("%s cannot be empty", kind)
	}
	for i, r := range token {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return fmt.Errorf("invalid %s %q: use letters, digits, or underscore", kind, token)
		}
	}
	return nil
}

func labelDiff(oldLabels, newLabels []string) (remove, add []string) {
	oldSet := make(map[string]bool, len(oldLabels))
	newSet := make(map[string]bool, len(newLabels))
	for _, label := range oldLabels {
		oldSet[label] = true
	}
	for _, label := range newLabels {
		newSet[label] = true
	}
	for label := range oldSet {
		if !newSet[label] {
			remove = append(remove, label)
		}
	}
	for label := range newSet {
		if !oldSet[label] {
			add = append(add, label)
		}
	}
	sort.Strings(remove)
	sort.Strings(add)
	return remove, add
}

func pathID(r *http.Request) (uint64, error) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid element id: %w", err)
	}
	return id, nil
}

func asUint64(value any) (uint64, bool) {
	switch n := value.(type) {
	case int64:
		return uint64(n), n >= 0
	case int:
		return uint64(n), n >= 0
	case float64:
		return uint64(n), n >= 0 && n == float64(uint64(n))
	case json.Number:
		parsed, err := strconv.ParseUint(string(n), 10, 64)
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseUint(n, 10, 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func idText(id uint64) string { return strconv.FormatUint(id, 10) }

func stringList(value any) []string {
	out := []string{}
	switch values := value.(type) {
	case []any:
		for _, value := range values {
			if stringValue, ok := value.(string); ok {
				out = append(out, stringValue)
			}
		}
	case []string:
		out = append(out, values...)
	}
	return out
}

func propertyMap(value any) map[string]any {
	props, _ := value.(map[string]any)
	return cypher.JSONMap(props)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	text, err := json.Marshal(value)
	if err != nil {
		status, text = http.StatusInternalServerError, []byte(`{"error":"the result cannot be written as JSON"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(text, '\n'))
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, errorResponse{Error: errorcode.Message(err.Error())})
}

// writeQueryError sends the error of a query, with the code that Neo4j has for
// it and the place in the query.
func writeQueryError(w http.ResponseWriter, query string, err error) {
	place, _ := cypher.ErrorPlace(err, query)
	writeJSON(w, http.StatusBadRequest, errorResponse{Error: errorcode.Message(err.Error()) + place, Code: errorcode.Of(err)})
}

type errorResponse struct {
	Error string `json:"error"`
	Code  string `json:"code,omitempty"`
}
