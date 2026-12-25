package webserver

import (
	"encoding/json"
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

func (s *Server) nodeLabels(id uint64) ([]string, error) {
	res, err := s.db.QueryParams("MATCH (n) WHERE id(n) = $id RETURN labels(n) AS labels", cypher.Params{"id": int64(id)})
	if err != nil {
		return nil, err
	}
	if len(res.Rows) == 0 {
		return nil, fmt.Errorf("node %d not found", id)
	}
	return stringList(res.Rows[0][0]), nil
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

func normalizeMap(values map[string]any) map[string]any {
	if values == nil {
		return map[string]any{}
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = normalizeValue(value)
	}
	return out
}

func normalizeValue(value any) any {
	switch value := value.(type) {
	case json.Number:
		if integer, err := strconv.ParseInt(string(value), 10, 64); err == nil {
			return integer
		}
		if decimal, err := strconv.ParseFloat(string(value), 64); err == nil {
			return decimal
		}
		return string(value)
	case map[string]any:
		return normalizeMap(value)
	case []any:
		out := make([]any, len(value))
		for index, item := range value {
			out[index] = normalizeValue(item)
		}
		return out
	default:
		return value
	}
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

func pathID(path, prefix string) (uint64, error) {
	id, err := strconv.ParseUint(strings.TrimPrefix(path, prefix), 10, 64)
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
	var out []string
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
	if props, ok := value.(map[string]any); ok && props != nil {
		return props
	}
	return map[string]any{}
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func methodNotAllowed(w http.ResponseWriter) { w.WriteHeader(http.StatusMethodNotAllowed) }
