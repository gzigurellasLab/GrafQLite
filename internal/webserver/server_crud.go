package webserver

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"net/http"
	"strconv"
)

func (s *Server) createNode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var request nodeRequest
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := validateLabels(request.Labels); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if request.Properties == nil {
		request.Properties = map[string]any{}
	}
	request.Properties = normalizeMap(request.Properties)
	res, err := s.db.QueryParams("WITH $labels AS labels, $props AS props CREATE (n) SET n:$(labels), n = props RETURN id(n) AS id", cypher.Params{
		"labels": request.Labels, "props": request.Properties,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatUint(resultID(res), 10)})
}

func (s *Server) createRelationship(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		methodNotAllowed(w)
		return
	}
	var request relationshipRequest
	if err := decodeJSON(r, &request); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	start, okStart := asUint64(request.Start)
	end, okEnd := asUint64(request.End)
	if !okStart || !okEnd {
		writeError(w, http.StatusBadRequest, fmt.Errorf("relationship endpoints must be valid uint64 ids"))
		return
	}
	if request.Type == "" {
		request.Type = "RELATED_TO"
	}
	if err := validateToken(request.Type, "relationship type"); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if request.Properties == nil {
		request.Properties = map[string]any{}
	}
	request.Properties = normalizeMap(request.Properties)
	res, err := s.db.QueryParams("WITH $start AS startID, $end AS endID, $typ AS typ, $props AS props MATCH (a), (b) WHERE id(a) = startID AND id(b) = endID CREATE (a)-[r:$(typ)]->(b) SET r = props RETURN id(r) AS id", cypher.Params{
		"start": int64(start), "end": int64(end), "typ": request.Type, "props": request.Properties,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if len(res.Rows) == 0 {
		writeError(w, http.StatusBadRequest, fmt.Errorf("node %d or %d not found", start, end))
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": strconv.FormatUint(resultID(res), 10)})
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r.URL.Path, "/api/nodes/")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		var request nodeRequest
		if err := decodeJSON(r, &request); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if err := validateLabels(request.Labels); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if request.Properties == nil {
			request.Properties = map[string]any{}
		}
		request.Properties = normalizeMap(request.Properties)
		oldLabels, err := s.nodeLabels(id)
		if err != nil {
			writeError(w, http.StatusNotFound, err)
			return
		}
		removeLabels, addLabels := labelDiff(oldLabels, request.Labels)
		_, err = s.db.QueryParams("WITH $id AS nodeID, $remove AS removeLabels, $add AS addLabels, $props AS props MATCH (n) WHERE id(n) = nodeID REMOVE n:$(removeLabels) SET n = props SET n:$(addLabels)", cypher.Params{
			"id": int64(id), "remove": removeLabels, "add": addLabels, "props": request.Properties,
		})
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		if _, err := s.db.QueryParams("MATCH (n) WHERE id(n) = $id DETACH DELETE n", cypher.Params{"id": int64(id)}); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}

func (s *Server) handleRelationship(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r.URL.Path, "/api/relationships/")
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	switch r.Method {
	case http.MethodPatch:
		var request struct {
			Properties map[string]any `json:"properties"`
		}
		if err := decodeJSON(r, &request); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if request.Properties == nil {
			request.Properties = map[string]any{}
		}
		request.Properties = normalizeMap(request.Properties)
		if _, err := s.db.QueryParams("MATCH ()-[r]->() WHERE id(r) = $id SET r = $props", cypher.Params{"id": int64(id), "props": request.Properties}); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case http.MethodDelete:
		if _, err := s.db.QueryParams("MATCH ()-[r]->() WHERE id(r) = $id DELETE r", cypher.Params{"id": int64(id)}); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		methodNotAllowed(w)
	}
}
