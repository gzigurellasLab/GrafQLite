package graph

import (
	"fmt"
	"slices"
	"sync"

	"github.com/tidwall/btree"
)

// Loader makes a graph from all its elements. It needs much less time and memory
// than adding them to a graph one after another.
type Loader struct {
	s       *InMemoryStorage
	out, in []incidence
}

// NewLoader returns a loader for an empty graph. The elements should come in the
// order of their IDs.
func NewLoader() *Loader { return &Loader{s: newInMemory()} }

// AddNode adds a node, whose ID must be a new one. The loader keeps the labels
// and the properties.
func (l *Loader) AddNode(id uint64, labels []string, props Properties) error {
	if err := validateLabels(labels); err != nil {
		return err
	}
	if err := validateProps(props); err != nil {
		return err
	}
	if _, exists := l.s.nodes.tree.Load(id, &Node{ID: id, Labels: labels, Props: props, Source: l.s.source}); exists {
		return fmt.Errorf("graph: a second node with the ID %d", id)
	}
	for _, label := range labels {
		l.s.byLabel.writable(label, newIDs).Load(id)
	}
	l.s.nextNodeID = max(l.s.nextNodeID, id+1)
	return nil
}

// AddRel adds a relationship, whose ID must be a new one. The loader keeps the
// properties.
func (l *Loader) AddRel(id uint64, typ string, start, end uint64, props Properties) error {
	if err := validField("relationship type", typ); err != nil {
		return err
	}
	if err := validateProps(props); err != nil {
		return err
	}
	if _, exists := l.s.rels.tree.Load(id, &Relationship{ID: id, Type: typ, Start: start, End: end, Props: props, Source: l.s.source}); exists {
		return fmt.Errorf("graph: a second relationship with the ID %d", id)
	}
	l.out = append(l.out, incidence{node: start, other: end, rel: id})
	l.in = append(l.in, incidence{node: end, other: start, rel: id})
	l.s.ensureRelationshipTypeOrder(typ)
	l.s.byType.writable(typ, newIDs).Load(id)
	l.s.nextRelID = max(l.s.nextRelID, id+1)
	return nil
}

// Graph returns the graph. The loader must not be used any more.
func (l *Loader) Graph() *Graph {
	var building sync.WaitGroup
	for _, side := range []struct {
		tree    *btree.BTreeG[incidence]
		entries []incidence
	}{{l.s.out, l.out}, {l.s.in, l.in}} {
		building.Go(func() {
			slices.SortFunc(side.entries, compareIncidences)
			for _, entry := range side.entries {
				side.tree.Load(entry)
			}
		})
	}
	building.Wait()
	return &Graph{e: l.s}
}
