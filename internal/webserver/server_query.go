package webserver

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"net/http"
	"strings"
	"time"
)

func (s *Server) query(w http.ResponseWriter, r *http.Request) {
	var request queryRequest
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	request.Query = strings.TrimSpace(request.Query)
	if request.Query == "" {
		writeError(w, http.StatusBadRequest, fmt.Errorf("query cannot be empty"))
		return
	}
	request.Params = normalizeMap(request.Params)
	parsed, err := cypher.Parse(request.Query)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	started := time.Now()
	res, err := s.db.QueryParams(request.Query, cypher.Params(request.Params))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rows := res.Rows
	if rows == nil {
		rows = make([][]any, 0)
	}
	truncated := len(rows) > maxQueryRows
	if truncated {
		rows = rows[:maxQueryRows]
	}
	collector := newGraphCollector(s.db)
	typedRows := res.WireRows()
	if len(typedRows) > maxQueryRows {
		typedRows = typedRows[:maxQueryRows]
	}
	for _, row := range typedRows {
		for _, value := range row {
			collector.add(value)
		}
	}
	writeJSON(w, http.StatusOK, queryResponse{
		Columns: res.Columns, Rows: rows, Graph: collector.response(),
		DurationMS: time.Since(started).Milliseconds(), Truncated: truncated, Mutated: cypher.HasWrite(parsed),
	})
}
