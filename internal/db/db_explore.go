package db

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"sort"
	"strconv"
	"strings"
)

func (d *DB) Stats() Stats {
	g := d.ds.Graph()
	return Stats{Nodes: g.NodeCount(), Relationships: g.RelCount(), Labels: g.Labels(), Types: g.Types()}
}

// Node returns a point-in-time copy of a node. It is intended for read-only
// adapters such as the local web editor and avoids exposing the storage graph
// to callers outside this package.
func (d *DB) Node(id uint64) *graph.Node {
	n := d.ds.Graph().Node(id)
	if n == nil || n.Deleted {
		return nil
	}
	copyNode := *n
	copyNode.Labels = append([]string(nil), n.Labels...)
	copyNode.Props = cloneProperties(n.Props)
	return &copyNode
}

// Relationship returns a point-in-time copy of a relationship.
func (d *DB) Relationship(id uint64) *graph.Relationship {
	r := d.ds.Graph().Rel(id)
	if r == nil || r.Deleted {
		return nil
	}
	copyRel := *r
	copyRel.Props = cloneProperties(r.Props)
	return &copyRel
}

// ExploreNodes returns a bounded, deterministic page of nodes matching a
// label and a textual search over the id or property values. The scan stops as
// soon as the requested page and one look-ahead item are found, so callers do
// not receive an unbounded graph snapshot.
func (d *DB) ExploreNodes(labels []string, search string, offset, limit int) (nodes []*graph.Node, more bool) {
	if limit <= 0 {
		return []*graph.Node{}, false
	}
	search = strings.ToLower(search)
	matched := 0
	d.ds.Graph().ForEachNodeID(func(id uint64) bool {
		n := d.ds.Graph().Node(id)
		if n == nil || n.Deleted {
			return true
		}
		if len(labels) > 0 && !containsAnyString(n.Labels, labels) {
			return true
		}
		if search != "" {
			idText := strconv.FormatUint(id, 10)
			propsText := strings.ToLower(fmt.Sprint(n.Props))
			if !strings.Contains(idText, search) && !strings.Contains(propsText, search) {
				return true
			}
		}
		if matched < offset {
			matched++
			return true
		}
		if len(nodes) >= limit {
			more = true
			return false
		}
		nodes = append(nodes, d.Node(id))
		matched++
		return true
	})
	return nodes, more
}

// RelationshipsBetween returns only relationships whose two endpoints are in
// the supplied bounded node set.
func (d *DB) RelationshipsBetween(nodeIDs map[uint64]bool, limit int) (rels []*graph.Relationship, more bool) {
	if limit <= 0 {
		return []*graph.Relationship{}, false
	}
	for _, id := range d.ds.Graph().AllRelIDs() {
		rel := d.ds.Graph().Rel(id)
		if rel == nil || rel.Deleted || !nodeIDs[rel.Start] || !nodeIDs[rel.End] {
			continue
		}
		if len(rels) >= limit {
			return rels, true
		}
		rels = append(rels, d.Relationship(id))
	}
	return rels, false
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func containsAnyString(values, wanted []string) bool {
	for _, candidate := range wanted {
		if containsString(values, candidate) {
			return true
		}
	}
	return false
}

func cloneProperties(props graph.Properties) graph.Properties {
	if props == nil {
		return graph.Properties{}
	}
	out := make(graph.Properties, len(props))
	for key, value := range props {
		out[key] = value
	}
	return out
}

// Stats is a point-in-time summary of database contents.
type Stats struct {
	Nodes         int      `json:"nodes"`
	Relationships int      `json:"relationships"`
	Labels        []string `json:"labels"`
	Types         []string `json:"types"`
}

// SchemaTokens returns the currently materialized schema-token names. It is a
// snapshot used by Bolt authorization to distinguish editor writes to existing
// tokens from publisher writes that introduce new tokens.
func (d *DB) SchemaTokens() (labels, types, properties []string) {
	g := d.ds.Graph()
	seenLabels := make(map[string]struct{})
	seenTypes := make(map[string]struct{})
	seenProperties := make(map[string]struct{})
	for _, n := range g.Nodes() {
		for _, label := range n.Labels {
			seenLabels[label] = struct{}{}
		}
		for key := range n.Props {
			seenProperties[key] = struct{}{}
		}
	}
	for _, r := range g.Rels() {
		seenTypes[r.Type] = struct{}{}
		for key := range r.Props {
			seenProperties[key] = struct{}{}
		}
	}
	for value := range seenLabels {
		labels = append(labels, value)
	}
	for value := range seenTypes {
		types = append(types, value)
	}
	for value := range seenProperties {
		properties = append(properties, value)
	}
	sort.Strings(labels)
	sort.Strings(types)
	sort.Strings(properties)
	return labels, types, properties
}

// Query parses and executes a Cypher statement. Mutating statements are committed durably; read
// statements observe the committed graph.
