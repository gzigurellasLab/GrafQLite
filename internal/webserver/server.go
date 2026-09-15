// Package webserver provides the optional local graph editor used by `gql serve --web`.
package webserver

import (
	"embed"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
	"github.com/gzigurella/GrafQLite/internal/graph"
)

//go:embed static/*
var staticFiles embed.FS

type Server struct{ db *db.DB }

func NewHandler(database *db.DB) http.Handler { return &Server{db: database} }

type graphResponse struct {
	Nodes         []nodeResponse `json:"nodes"`
	Relationships []relResponse  `json:"relationships"`
}

type nodeResponse struct {
	ID         string         `json:"id"`
	Labels     []string       `json:"labels"`
	Properties map[string]any `json:"properties"`
}

type relResponse struct {
	ID         string         `json:"id"`
	Type       string         `json:"type"`
	Start      string         `json:"start"`
	End        string         `json:"end"`
	Properties map[string]any `json:"properties"`
}

type nodeRequest struct {
	Labels     []string       `json:"labels"`
	Properties map[string]any `json:"properties"`
}

type relationshipRequest struct {
	Start      any            `json:"start"`
	End        any            `json:"end"`
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties"`
}

type overviewResponse struct {
	Nodes         int          `json:"nodes"`
	Relationships int          `json:"relationships"`
	Labels        []schemaItem `json:"labels"`
	Types         []schemaItem `json:"types"`
	ReadOnly      bool         `json:"readOnly"`
}

type schemaItem struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type queryRequest struct {
	Query  string         `json:"query"`
	Params map[string]any `json:"params"`
}

type queryResponse struct {
	Columns    []string      `json:"columns"`
	Rows       [][]any       `json:"rows"`
	Graph      graphResponse `json:"graph"`
	DurationMS int64         `json:"durationMs"`
	Truncated  bool          `json:"truncated"`
	Mutated    bool          `json:"mutated"`
}

const manualMetadataName = "manual.json"

type manualDocument struct {
	Version       int                        `json:"version"`
	Labels        map[string]manualLabelDoc  `json:"labels"`
	Relationships map[string]manualEntityDoc `json:"relationships"`
}

type manualLabelDoc struct {
	Description string                    `json:"description,omitempty"`
	Fields      map[string]manualFieldDoc `json:"fields,omitempty"`
}

type manualEntityDoc struct {
	Description string                    `json:"description,omitempty"`
	Fields      map[string]manualFieldDoc `json:"fields,omitempty"`
}

type manualFieldDoc struct {
	Description string `json:"description,omitempty"`
	Type        string `json:"type,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Example     string `json:"example,omitempty"`
	Notes       string `json:"notes,omitempty"`
	Deprecated  bool   `json:"deprecated,omitempty"`
}

type schemaResponse struct {
	Observed db.ObservedSchema `json:"observed"`
	Manual   manualDocument    `json:"manual"`
}

const (
	defaultPageSize      = 50
	maxPageSize          = 500
	connectedPageSize    = 200
	maxConnectedPageSize = 500
	maxQueryRows         = 1000
)

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "index.html", "text/html; charset=utf-8")
	case r.URL.Path == "/app.js":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "app.js", "text/javascript; charset=utf-8")
	case r.URL.Path == "/app.css":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "app.css", "text/css; charset=utf-8")
	case r.URL.Path == "/layout.worker.js":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.serveAsset(w, "layout.worker.js", "text/javascript; charset=utf-8")
	case r.URL.Path == "/api/graph":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		value, err := s.snapshot()
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		writeJSON(w, http.StatusOK, value)
	case r.URL.Path == "/api/overview":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.overview(w)
	case r.URL.Path == "/api/schema":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.schema(w)
	case r.URL.Path == "/api/manual":
		s.manual(w, r)
	case r.URL.Path == "/api/explore":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.explore(w, r)
	case r.URL.Path == "/api/connected":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.connected(w, r)
	case r.URL.Path == "/api/neighbors":
		if r.Method != http.MethodGet {
			methodNotAllowed(w)
			return
		}
		s.neighbors(w, r)
	case r.URL.Path == "/api/query":
		if r.Method != http.MethodPost {
			methodNotAllowed(w)
			return
		}
		s.query(w, r)
	case r.URL.Path == "/api/nodes":
		s.createNode(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/nodes/"):
		s.handleNode(w, r)
	case r.URL.Path == "/api/relationships":
		s.createRelationship(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/relationships/"):
		s.handleRelationship(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveAsset(w http.ResponseWriter, name, contentType string) {
	data, err := staticFiles.ReadFile("static/" + name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("read web asset %s: %w", name, err))
		return
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(data)
}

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
	data, found, err := s.db.LoadMetadata(manualMetadataName)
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
		if err := s.db.SaveMetadata(manualMetadataName, data); err != nil {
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

func (s *Server) explore(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", defaultPageSize, maxPageSize)
	offset := queryInt(r, "offset", 0, 1<<30)
	labels, search := r.URL.Query()["label"], r.URL.Query().Get("q")
	items, hasMore := s.db.ExploreNodes(labels, search, offset, limit)
	graph := graphResponse{Nodes: make([]nodeResponse, 0, len(items)), Relationships: []relResponse{}}
	nodeIDs := make(map[uint64]bool, len(items))
	for _, node := range items {
		graph.Nodes = append(graph.Nodes, nodeResponse{ID: idText(node.ID), Labels: append([]string(nil), node.Labels...), Properties: propertyMap(node.Props)})
		nodeIDs[node.ID] = true
	}
	rels, relsMore := s.db.RelationshipsBetween(nodeIDs, maxPageSize)
	for _, rel := range rels {
		graph.Relationships = append(graph.Relationships, relResponse{ID: idText(rel.ID), Type: rel.Type, Start: idText(rel.Start), End: idText(rel.End), Properties: propertyMap(rel.Props)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"graph": graph, "offset": offset, "limit": limit, "hasMore": hasMore || relsMore})
}

// connected returns relationship-centered pages. Unlike /api/explore, it never
// selects unrelated nodes: every returned node belongs to a returned edge.
// The web client consumes these pages incrementally so a large graph becomes
// visible immediately while the complete graph is still loaded in the
// background.
func (s *Server) connected(w http.ResponseWriter, r *http.Request) {
	limit := queryInt(r, "limit", connectedPageSize, maxConnectedPageSize)
	offset := queryInt(r, "offset", 0, 1<<30)
	if r.URL.Query().Get("nodes") == "1" {
		items, hasMore := s.db.ExploreNodes(nil, "", offset, limit)
		graph := graphResponse{Nodes: make([]nodeResponse, 0, len(items)), Relationships: []relResponse{}}
		for _, node := range items {
			graph.Nodes = append(graph.Nodes, nodeResponse{ID: idText(node.ID), Labels: append([]string(nil), node.Labels...), Properties: propertyMap(node.Props)})
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"graph": graph, "offset": offset, "limit": limit, "hasMore": hasMore,
		})
		return
	}
	res, err := s.db.QueryParams(`MATCH (a)-[r]->(b)
		RETURN id(a) AS aid, labels(a) AS alabels, properties(a) AS aprops,
		       id(b) AS bid, labels(b) AS blabels, properties(b) AS bprops,
		       id(r) AS rid, type(r) AS rtype, properties(r) AS rprops
		ORDER BY id(r) SKIP $offset LIMIT $limit`, cypher.Params{
		"offset": int64(offset), "limit": int64(limit),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	graph, err := neighborRows(res.Rows)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"graph": graph, "offset": offset, "limit": limit,
		"hasMore": len(graph.Relationships) == limit,
	})
}

func (s *Server) neighbors(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.URL.Query().Get("id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("invalid node id: %w", err))
		return
	}
	limit := queryInt(r, "limit", defaultPageSize, maxPageSize)
	offset := queryInt(r, "offset", 0, 1<<30)
	direction := r.URL.Query().Get("direction")
	if direction != "out" && direction != "in" && direction != "both" {
		direction = "both"
	}
	typ := r.URL.Query().Get("type")
	res, err := s.db.QueryParams(`MATCH (a)-[r]->(b)
		WHERE (($direction = "out" AND id(a) = $id)
		   OR ($direction = "in" AND id(b) = $id)
		   OR ($direction = "both" AND (id(a) = $id OR id(b) = $id)))
		  AND ($type = "" OR type(r) = $type)
		RETURN id(a) AS aid, labels(a) AS alabels, properties(a) AS aprops,
		       id(b) AS bid, labels(b) AS blabels, properties(b) AS bprops,
		       id(r) AS rid, type(r) AS rtype, properties(r) AS rprops
		ORDER BY id(r) SKIP $offset LIMIT $limit`, cypher.Params{
		"id": int64(id), "direction": direction, "type": typ, "offset": int64(offset), "limit": int64(limit),
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	graph, err := neighborRows(res.Rows)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"graph": graph, "offset": offset, "limit": limit, "hasMore": len(graph.Relationships) == limit})
}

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

func nodeRows(rows [][]any) (graphResponse, error) {
	out := graphResponse{Nodes: make([]nodeResponse, 0, len(rows)), Relationships: []relResponse{}}
	for _, row := range rows {
		if len(row) < 3 {
			continue
		}
		id, ok := asUint64(row[0])
		if !ok {
			return out, fmt.Errorf("invalid node id in query result")
		}
		out.Nodes = append(out.Nodes, nodeResponse{ID: idText(id), Labels: stringList(row[1]), Properties: propertyMap(row[2])})
	}
	return out, nil
}

func neighborRows(rows [][]any) (graphResponse, error) {
	out := graphResponse{Nodes: []nodeResponse{}, Relationships: []relResponse{}}
	nodeSeen, relSeen := map[uint64]bool{}, map[uint64]bool{}
	for _, row := range rows {
		if len(row) < 9 {
			continue
		}
		aid, oka := asUint64(row[0])
		bid, okb := asUint64(row[3])
		rid, okr := asUint64(row[6])
		if !oka || !okb || !okr {
			return out, fmt.Errorf("invalid neighbor query result")
		}
		if !nodeSeen[aid] {
			out.Nodes = append(out.Nodes, nodeResponse{ID: idText(aid), Labels: stringList(row[1]), Properties: propertyMap(row[2])})
			nodeSeen[aid] = true
		}
		if !nodeSeen[bid] {
			out.Nodes = append(out.Nodes, nodeResponse{ID: idText(bid), Labels: stringList(row[4]), Properties: propertyMap(row[5])})
			nodeSeen[bid] = true
		}
		if !relSeen[rid] {
			typ, _ := row[7].(string)
			out.Relationships = append(out.Relationships, relResponse{ID: idText(rid), Type: typ, Start: idText(aid), End: idText(bid), Properties: propertyMap(row[8])})
			relSeen[rid] = true
		}
	}
	return out, nil
}

type graphCollector struct {
	db    *db.DB
	nodes map[uint64]nodeResponse
	rels  map[uint64]relResponse
}

func newGraphCollector(database *db.DB) *graphCollector {
	return &graphCollector{db: database, nodes: map[uint64]nodeResponse{}, rels: map[uint64]relResponse{}}
}

func (c *graphCollector) add(value any) {
	switch value := value.(type) {
	case *graph.Node:
		c.nodes[value.ID] = nodeResponse{ID: idText(value.ID), Labels: append([]string(nil), value.Labels...), Properties: propertyMap(value.Props)}
	case *graph.Relationship:
		c.rels[value.ID] = relResponse{ID: idText(value.ID), Type: value.Type, Start: idText(value.Start), End: idText(value.End), Properties: propertyMap(value.Props)}
		for _, id := range []uint64{value.Start, value.End} {
			if _, ok := c.nodes[id]; !ok {
				if node := c.db.Node(id); node != nil {
					c.add(node)
				}
			}
		}
	case cypher.PathValue:
		for _, item := range value {
			c.add(item)
		}
	case []any:
		for _, item := range value {
			c.add(item)
		}
	case map[string]any:
		for _, item := range value {
			c.add(item)
		}
	}
}

func (c *graphCollector) response() graphResponse {
	out := graphResponse{Nodes: make([]nodeResponse, 0, len(c.nodes)), Relationships: make([]relResponse, 0, len(c.rels))}
	for _, node := range c.nodes {
		out.Nodes = append(out.Nodes, node)
	}
	for _, rel := range c.rels {
		out.Relationships = append(out.Relationships, rel)
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return out.Nodes[i].ID < out.Nodes[j].ID })
	sort.Slice(out.Relationships, func(i, j int) bool { return out.Relationships[i].ID < out.Relationships[j].ID })
	return out
}

func queryInt(r *http.Request, key string, fallback, max int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil || n < 0 {
		return fallback
	}
	if n > max {
		return max
	}
	return n
}

func (s *Server) snapshot() (graphResponse, error) {
	out := graphResponse{
		Nodes:         make([]nodeResponse, 0),
		Relationships: make([]relResponse, 0),
	}
	nodes, err := s.db.Query("MATCH (n) RETURN id(n) AS id, labels(n) AS labels, properties(n) AS properties")
	if err != nil {
		return out, err
	}
	for _, row := range nodes.Rows {
		if len(row) < 3 {
			continue
		}
		id, ok := asUint64(row[0])
		if !ok {
			return out, fmt.Errorf("invalid node id in query result")
		}
		out.Nodes = append(out.Nodes, nodeResponse{ID: idText(id), Labels: stringList(row[1]), Properties: propertyMap(row[2])})
	}
	rels, err := s.db.Query("MATCH (a)-[r]->(b) RETURN id(r) AS id, type(r) AS type, id(a) AS start, id(b) AS end, properties(r) AS properties")
	if err != nil {
		return out, err
	}
	for _, row := range rels.Rows {
		if len(row) < 5 {
			continue
		}
		id, okID := asUint64(row[0])
		start, okStart := asUint64(row[2])
		end, okEnd := asUint64(row[3])
		if !okID || !okStart || !okEnd {
			return out, fmt.Errorf("invalid relationship endpoint in query result")
		}
		typ, _ := row[1].(string)
		out.Relationships = append(out.Relationships, relResponse{ID: idText(id), Type: typ, Start: idText(start), End: idText(end), Properties: propertyMap(row[4])})
	}
	sort.Slice(out.Nodes, func(i, j int) bool { return out.Nodes[i].ID < out.Nodes[j].ID })
	sort.Slice(out.Relationships, func(i, j int) bool { return out.Relationships[i].ID < out.Relationships[j].ID })
	return out, nil
}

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
