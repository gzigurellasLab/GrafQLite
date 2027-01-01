package queryapi

import (
	"maps"
	"slices"
	"strconv"
)

// olderGraph has each element of a row once.
type olderGraph struct {
	nodes         []node
	relationships []relationship
	seenNodes     map[string]bool // by their element ids
	seenBetween   map[string]bool
}

// graphOf returns the elements in a row, also those in lists, maps, and paths.
func graphOf(row []any) *olderGraph {
	g := &olderGraph{seenNodes: map[string]bool{}, seenBetween: map[string]bool{}}
	g.add(row)
	return g
}

func (g *olderGraph) add(value any) {
	value, _ = fromBolt(value) // its error comes with the other values
	switch value := value.(type) {
	case node:
		if !g.seenNodes[value.id] {
			g.seenNodes[value.id] = true
			g.nodes = append(g.nodes, value)
		}
	case relationship:
		if !g.seenBetween[value.id] {
			g.seenBetween[value.id] = true
			g.relationships = append(g.relationships, value)
		}
	case path:
		g.add([]any(value))
	case []any:
		for _, item := range value {
			g.add(item)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			g.add(value[key])
		}
	}
}

// missing returns the ids of the nodes at the ends of relationships that are not
// in the row itself.
func (g *olderGraph) missing() []string {
	var ids []string
	for _, r := range g.relationships {
		for _, id := range []string{r.start, r.end} {
			if !g.seenNodes[id] && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func (g *olderGraph) append(text []byte, value appendValue) ([]byte, error) {
	var err error
	text = append(text, `{"nodes":[`...)
	for i, n := range g.nodes {
		if i > 0 {
			text = append(text, ',')
		}
		text = appendNamed(text, n.number, n.id)
		text, _ = appendList(append(text, `,"labels":`...), n.labels, plain)
		if text, err = appendMap(append(text, `,"properties":`...), n.properties, value); err != nil {
			return text, err
		}
		text = append(text, '}')
	}
	text = append(text, `],"relationships":[`...)
	for i, r := range g.relationships {
		if i > 0 {
			text = append(text, ',')
		}
		text = appendFields(appendNamed(text, r.number, r.id), []field{
			{"type", r.kind}, {"startNode", strconv.FormatInt(r.startNumber, 10)}, {"startNodeElementId", r.start},
			{"endNode", strconv.FormatInt(r.endNumber, 10)}, {"endNodeElementId", r.end},
		}, ',')
		if text, err = appendMap(append(text, `,"properties":`...), r.properties, value); err != nil {
			return text, err
		}
		text = append(text, '}')
	}
	return append(text, "]}"...), nil
}

// appendNamed begins an element with its ids, which are both texts.
func appendNamed(text []byte, number int64, id string) []byte {
	return appendFields(text, []field{{"id", strconv.FormatInt(number, 10)}, {"elementId", id}}, '{')
}

// nodesWith returns the nodes that a user can see among those with some ids.
func (s *session) nodesWith(ids []string, options map[string]any) (map[string]node, error) {
	list := make([]any, len(ids))
	for i, id := range ids {
		list[i] = id
	}
	if _, err := s.run("MATCH (n) WHERE elementId(n) IN $ids RETURN n", map[string]any{"ids": list}, options); err != nil {
		return nil, err
	}
	found := map[string]node{}
	for {
		row, summary, err := s.next()
		if err != nil || summary != nil {
			return found, err
		}
		value, err := fromBolt(row[0])
		if err != nil {
			return nil, err
		}
		if n, ok := value.(node); ok {
			found[n.id] = n
		}
	}
}
