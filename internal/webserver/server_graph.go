package webserver

import (
	"fmt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"net/http"
	"sort"
	"strconv"
)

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
