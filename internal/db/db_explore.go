package db

import (
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"sort"
	"strconv"
	"strings"
)

// ExploreFilter describes the explorer's deliberately small search language.
// Text is a case-insensitive substring over the node ID and primitive property
// values. Property filters are also substring matches, but scoped to a named
// property. Labels and relationship types use exact token matches.
type ExploreFilter struct {
	Labels            []string
	Text              string
	ID                *uint64
	Properties        map[string]string
	RelationshipTypes []string
}

// ExplorePage is a bounded node page together with the metadata needed to
// render stable pagination controls in the web editor.
type ExplorePage struct {
	Nodes   []*graph.Node
	Total   int
	HasMore bool
}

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
// label and a textual search over the ID or primitive property values. It is a
// compatibility wrapper; the web API uses ExploreNodesPage for structured
// filters and total-count metadata.
func (d *DB) ExploreNodes(labels []string, search string, offset, limit int) (nodes []*graph.Node, more bool) {
	page := d.ExploreNodesPage(ExploreFilter{Labels: labels, Text: search}, offset, limit)
	return page.Nodes, page.HasMore
}

// ExploreNodesPage evaluates the explorer filters and returns a bounded,
// deterministic page. Label and ID-only searches use the graph's existing
// primary indexes/point lookup where possible; substring searches still scan
// candidate properties because range indexes cannot answer arbitrary contains
// queries without changing their semantics.
func (d *DB) ExploreNodesPage(filter ExploreFilter, offset, limit int) ExplorePage {
	page := ExplorePage{Nodes: []*graph.Node{}}
	if limit <= 0 {
		return page
	}
	if offset < 0 {
		offset = 0
	}
	filter.Text = strings.ToLower(strings.TrimSpace(filter.Text))
	relationshipNodes := d.exploreRelationshipNodes(filter.RelationshipTypes)
	visit := func(id uint64) bool {
		n := d.ds.Graph().Node(id)
		if n == nil || n.Deleted {
			return true
		}
		if !matchesExploreNode(n, filter, relationshipNodes) {
			return true
		}
		page.Total++
		if page.Total > offset && len(page.Nodes) < limit {
			page.Nodes = append(page.Nodes, d.Node(id))
		}
		return true
	}

	if filter.ID != nil {
		visit(*filter.ID)
	} else if candidates := d.exploreCandidateNodeIDs(filter); candidates != nil {
		for _, id := range candidates {
			visit(id)
		}
	} else {
		d.ds.Graph().ForEachNodeID(visit)
	}
	page.HasMore = page.Total > offset+len(page.Nodes)
	return page
}

// RelationshipsBetween returns only relationships whose two endpoints are in
// the supplied bounded node set.
func (d *DB) RelationshipsBetween(nodeIDs map[uint64]bool, limit int) (rels []*graph.Relationship, more bool) {
	return d.RelationshipsBetweenFiltered(nodeIDs, nil, limit)
}

// RelationshipsBetweenFiltered is the relationship-type-aware variant used by
// the explorer. An empty type filter preserves the historical behavior.
func (d *DB) RelationshipsBetweenFiltered(nodeIDs map[uint64]bool, types []string, limit int) (rels []*graph.Relationship, more bool) {
	if limit <= 0 {
		return []*graph.Relationship{}, false
	}
	for _, id := range d.ds.Graph().AllRelIDs() {
		rel := d.ds.Graph().Rel(id)
		if rel == nil || rel.Deleted || !nodeIDs[rel.Start] || !nodeIDs[rel.End] || (len(types) > 0 && !containsString(types, rel.Type)) {
			continue
		}
		if len(rels) >= limit {
			return rels, true
		}
		rels = append(rels, d.Relationship(id))
	}
	return rels, false
}

func (d *DB) exploreCandidateNodeIDs(filter ExploreFilter) []uint64 {
	if len(filter.Labels) == 0 {
		return nil
	}
	seen := make(map[uint64]bool)
	for _, label := range filter.Labels {
		for _, id := range d.ds.Graph().NodesByLabel(label) {
			seen[id] = true
		}
	}
	ids := make([]uint64, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (d *DB) exploreRelationshipNodes(types []string) map[uint64]bool {
	if len(types) == 0 {
		return nil
	}
	matched := make(map[uint64]bool)
	for _, typ := range types {
		for _, id := range d.ds.Graph().RelIDsByType(typ) {
			rel := d.ds.Graph().Rel(id)
			if rel == nil || rel.Deleted {
				continue
			}
			matched[rel.Start] = true
			matched[rel.End] = true
		}
	}
	return matched
}

func matchesExploreNode(node *graph.Node, filter ExploreFilter, relationshipNodes map[uint64]bool) bool {
	if len(filter.Labels) > 0 && !containsAnyString(node.Labels, filter.Labels) {
		return false
	}
	if len(filter.RelationshipTypes) > 0 && !relationshipNodes[node.ID] {
		return false
	}
	if filter.ID != nil && node.ID != *filter.ID {
		return false
	}
	for key, value := range filter.Properties {
		property, ok := propertyByName(node.Props, key)
		if !ok || !exploreValueContains(property, strings.ToLower(value)) {
			return false
		}
	}
	if filter.Text == "" {
		return true
	}
	if strings.Contains(strconv.FormatUint(node.ID, 10), filter.Text) {
		return true
	}
	for _, value := range node.Props {
		if exploreValueContains(value, filter.Text) {
			return true
		}
	}
	return false
}

func propertyByName(props graph.Properties, wanted string) (any, bool) {
	for key, value := range props {
		if strings.EqualFold(key, wanted) {
			return value, true
		}
	}
	return nil, false
}

func exploreValueContains(value any, needle string) bool {
	if needle == "" {
		return true
	}
	var text string
	switch value := value.(type) {
	case nil:
		text = "null"
	case string:
		text = value
	case bool:
		text = strconv.FormatBool(value)
	case int64:
		text = strconv.FormatInt(value, 10)
	case float64:
		text = strconv.FormatFloat(value, 'f', -1, 64)
	case graph.Temporal:
		text = value.TemporalString()
	case []any:
		for _, item := range value {
			if exploreValueContains(item, needle) {
				return true
			}
		}
		return false
	case graph.Float32List:
		for _, item := range value {
			if exploreValueContains(float64(item), needle) {
				return true
			}
		}
		return false
	case graph.Vector:
		for _, item := range value.Coordinates() {
			if exploreValueContains(item, needle) {
				return true
			}
		}
		return false
	default:
		return false
	}
	return strings.Contains(strings.ToLower(text), needle)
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
	d.constraintsMu.RLock()
	for _, value := range d.tokens.Labels {
		seenLabels[value] = struct{}{}
	}
	for _, value := range d.tokens.RelationshipTypes {
		seenTypes[value] = struct{}{}
	}
	for _, value := range d.tokens.Properties {
		seenProperties[value] = struct{}{}
	}
	d.constraintsMu.RUnlock()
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
