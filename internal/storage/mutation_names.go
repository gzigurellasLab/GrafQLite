package storage

import "github.com/gzigurellasLab/GrafQLite/internal/graph"

// MutationNames collects the names that mutations give to a graph.
type MutationNames struct {
	Labels, RelationshipTypes, PropertyKeys map[string]bool
}

func (n *MutationNames) prepare() {
	if n.Labels == nil {
		n.Labels, n.RelationshipTypes, n.PropertyKeys = map[string]bool{}, map[string]bool{}, map[string]bool{}
	}
}

// Add adds the names of labels, relationship types and properties.
func (n *MutationNames) Add(mutations []Mutation) {
	n.prepare()
	for _, mutation := range mutations {
		switch mutation.Op {
		case opCreateNode:
			for _, label := range mutation.Labels {
				n.Labels[label] = true
			}
		case opAddLabel:
			n.Labels[mutation.Key] = true
		case opCreateRel:
			n.RelationshipTypes[mutation.Type] = true
		case opSetProp:
			n.PropertyKeys[mutation.Key] = true
		}
		for key := range mutation.Props {
			n.PropertyKeys[key] = true
		}
	}
}

// AddPropertyKeys adds the property keys of all nodes and relationships.
func (n *MutationNames) AddPropertyKeys(g *graph.Graph) {
	n.prepare()
	for _, node := range g.Nodes() {
		for key := range node.Props {
			n.PropertyKeys[key] = true
		}
	}
	for _, relationship := range g.Rels() {
		for key := range relationship.Props {
			n.PropertyKeys[key] = true
		}
	}
}
