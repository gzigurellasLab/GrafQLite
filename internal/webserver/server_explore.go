package webserver

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"net/http"
	"strconv"
)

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
