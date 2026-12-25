package webserver

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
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
	if request.Offset < 0 {
		request.Offset = 0
	}
	if request.Limit <= 0 || request.Limit > maxQueryRows {
		request.Limit = maxQueryRows
	}
	parsed, err := cypher.Parse(request.Query)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if s.db.ReadOnly() && cypher.HasWrite(parsed) {
		writeError(w, http.StatusConflict, fmt.Errorf("read-only database: write queries are not allowed"))
		return
	}
	started := time.Now()
	res, err := s.db.QueryParams(request.Query, cypher.Params(request.Params))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	allRows := res.Rows
	if allRows == nil {
		allRows = make([][]any, 0)
	}
	totalRows := len(allRows)
	start := request.Offset
	if start > totalRows {
		start = totalRows
	}
	end := start + request.Limit
	if end < start || end > totalRows {
		end = totalRows
	}
	rows := allRows[start:end]
	if rows == nil {
		rows = make([][]any, 0)
	}
	collector := newGraphCollector(s.db)
	typedRows := res.WireRows()
	if start < len(typedRows) {
		typedEnd := end
		if typedEnd > len(typedRows) {
			typedEnd = len(typedRows)
		}
		typedRows = typedRows[start:typedEnd]
	} else {
		typedRows = nil
	}
	for _, row := range typedRows {
		for _, value := range row {
			collector.add(value)
		}
	}
	writeJSON(w, http.StatusOK, queryResponse{
		Columns: res.Columns, Rows: rows, Graph: collector.response(),
		DurationMS: time.Since(started).Milliseconds(),
		Offset:     request.Offset, Limit: request.Limit, TotalRows: totalRows,
		HasMore: end < totalRows, CanPage: !cypher.HasWrite(parsed), ServerLimit: maxQueryRows, Truncated: end < totalRows,
		Mutated: cypher.HasWrite(parsed),
	})
}
