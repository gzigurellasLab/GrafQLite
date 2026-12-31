package webserver

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func (s *Server) overview(w http.ResponseWriter) {
	stats := s.db.Stats()
	out := overviewResponse{
		Nodes: stats.Nodes, Relationships: stats.Relationships,
		Labels: make([]schemaItem, 0, len(stats.Labels)),
		Types:  make([]schemaItem, 0, len(stats.Types)), ReadOnly: s.db.ReadOnly(),
	}
	for _, label := range stats.Labels {
		out.Labels = append(out.Labels, schemaItem{Name: label, Count: s.schemaCount("label", label)})
	}
	for _, typ := range stats.Types {
		out.Types = append(out.Types, schemaItem{Name: typ, Count: s.schemaCount("type", typ)})
	}
	writeJSON(w, http.StatusOK, out)
}

func defaultManualDocument() manualDocument {
	return manualDocument{Version: 1, Labels: map[string]manualLabelDoc{}, Relationships: map[string]manualEntityDoc{}}
}

func (s *Server) loadManual() (manualDocument, error) {
	data, found, err := s.db.LoadMetadata(db.EditorMetadataName)
	if err != nil {
		return manualDocument{}, err
	}
	if !found || len(data) == 0 {
		return defaultManualDocument(), nil
	}
	manual := defaultManualDocument()
	if err := json.Unmarshal(data, &manual); err != nil {
		return manualDocument{}, fmt.Errorf("load manual metadata: %w", err)
	}
	if manual.Version == 0 {
		manual.Version = 1
	}
	if manual.Labels == nil {
		manual.Labels = map[string]manualLabelDoc{}
	}
	if manual.Relationships == nil {
		manual.Relationships = map[string]manualEntityDoc{}
	}
	return manual, nil
}

func (s *Server) schema(w http.ResponseWriter) {
	manual, err := s.loadManual()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, schemaResponse{Observed: s.db.ObservedSchema(), Manual: manual})
}

func (s *Server) manual(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		manual, err := s.loadManual()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, manual)
	case http.MethodPut:
		var manual manualDocument
		if err := decodeJSON(r, &manual); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if manual.Version == 0 {
			manual.Version = 1
		}
		if manual.Labels == nil {
			manual.Labels = map[string]manualLabelDoc{}
		}
		if manual.Relationships == nil {
			manual.Relationships = map[string]manualEntityDoc{}
		}
		data, err := json.MarshalIndent(manual, "", "  ")
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := s.db.SaveMetadata(db.EditorMetadataName, data); err != nil {
			status := http.StatusInternalServerError
			if s.db.ReadOnly() {
				status = http.StatusConflict
			}
			writeError(w, status, err)
			return
		}
		writeJSON(w, http.StatusOK, manual)
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) schemaCount(kind, name string) int {
	query := `MATCH (n) WHERE $name IN labels(n) RETURN count(n)`
	if kind == "type" {
		query = `MATCH ()-[r]->() WHERE type(r) = $name RETURN count(r)`
	}
	res, err := s.db.QueryParams(query, cypher.Params{"name": name})
	if err != nil || len(res.Rows) == 0 || len(res.Rows[0]) == 0 {
		return 0
	}
	n, ok := asUint64(res.Rows[0][0])
	if !ok {
		return 0
	}
	return int(n)
}
