package storage

import (
	"maps"
	"reflect"
	"slices"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// MutationEntityIDs returns the node and relationship identities directly
// changed by a mutation batch, in stable ascending order. Vector payloads are
// node properties outside the graph entity mutation stream.
func MutationEntityIDs(ms []Mutation) (nodes, relationships []uint64) {
	nodeSet, relationshipSet := make(map[uint64]struct{}), make(map[uint64]struct{})
	for _, mutation := range ms {
		switch mutation.Op {
		case opCreateNode, opDeleteNode:
			nodeSet[mutation.ID] = struct{}{}
		case opCreateRel, opDeleteRel:
			relationshipSet[mutation.ID] = struct{}{}
		case opSetProp, opRemoveProp, opAddLabel, opRemoveLabel:
			if mutation.Entity == entityNode {
				nodeSet[mutation.ID] = struct{}{}
			} else {
				relationshipSet[mutation.ID] = struct{}{}
			}
		}
	}
	for id := range nodeSet {
		nodes = append(nodes, id)
	}
	for id := range relationshipSet {
		relationships = append(relationships, id)
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i] < nodes[j] })
	sort.Slice(relationships, func(i, j int) bool { return relationships[i] < relationships[j] })
	return nodes, relationships
}

// DiffGraphs computes the minimal ordered batch of mutations that transforms before into after. It is
// used by the durable write path: a query runs to completion on a clone, and only this delta is logged
// to the WAL before the live graph is swapped in place. Because nodes/rels are enumerated in sorted ID
// order and deletions precede creations for a given entity kind, replaying the batch over any prior
// snapshot reproduces after exactly.
func DiffGraphs(before, after *graph.Graph) []Mutation {
	nodes, rels, vectors, known := graph.ChangedElements(before, after)
	if !known {
		nodes = union(before.AllNodeIDs(), after.AllNodeIDs())
		rels = union(before.AllRelIDs(), after.AllRelIDs())
		vectors = union(slices.Collect(maps.Keys(before.AllVectors())), slices.Collect(maps.Keys(after.AllVectors())))
	}

	var deletions, ms []Mutation
	for _, id := range nodes {
		bn, an := before.Node(id), after.Node(id)
		switch {
		case an == nil && bn != nil:
			deletions = append(deletions, Mutation{Op: opDeleteNode, ID: id})
		case an != nil && bn == nil:
			ms = append(ms, Mutation{Op: opCreateNode, ID: id, Labels: copySlice(an.Labels), Props: an.Props})
		case an != nil:
			ms = append(ms, diffNode(id, bn, an)...)
		}
	}
	all := append(deletions, ms...)

	deletions, ms = nil, nil
	for _, id := range rels {
		br, ar := before.Rel(id), after.Rel(id)
		switch {
		case ar == nil && br != nil:
			deletions = append(deletions, Mutation{Op: opDeleteRel, ID: id})
		case ar != nil && br == nil:
			ms = append(ms, Mutation{Op: opCreateRel, ID: id, Type: ar.Type, Start: ar.Start, End: ar.End, Props: ar.Props})
		case ar != nil:
			ms = append(ms, diffProps(entityRel, id, br.Props, ar.Props)...)
		}
	}
	all = append(append(all, deletions...), ms...)

	deletions, ms = nil, nil
	for _, id := range vectors {
		bv, had := before.GetVector(id)
		av, has := after.GetVector(id)
		switch {
		case had && !has:
			deletions = append(deletions, Mutation{Op: opDeleteVector, ID: id})
		case has && (!had || !slices.Equal(bv, av)):
			ms = append(ms, Mutation{Op: opSetVector, ID: id, VecData: av})
		}
	}
	return append(append(all, deletions...), ms...)
}

func union(a, b []uint64) []uint64 {
	all := slices.Concat(a, b)
	slices.Sort(all)
	return slices.Compact(all)
}

// diffNode emits label and property mutations that take node bn to an.
func diffNode(id uint64, bn, an *graph.Node) []Mutation {
	var ms []Mutation

	beforeLabels := make(map[string]struct{}, len(bn.Labels))
	for _, l := range bn.Labels {
		beforeLabels[l] = struct{}{}
	}
	afterLabels := make(map[string]struct{}, len(an.Labels))
	for _, l := range an.Labels {
		afterLabels[l] = struct{}{}
	}
	var removed, added []string
	for l := range beforeLabels {
		if _, ok := afterLabels[l]; !ok {
			removed = append(removed, l)
		}
	}
	for l := range afterLabels {
		if _, ok := beforeLabels[l]; !ok {
			added = append(added, l)
		}
	}
	sort.Strings(removed)
	sort.Strings(added)
	for _, l := range removed {
		ms = append(ms, Mutation{Op: opRemoveLabel, Entity: entityNode, ID: id, Key: l})
	}
	for _, l := range added {
		ms = append(ms, Mutation{Op: opAddLabel, Entity: entityNode, ID: id, Key: l})
	}

	return append(ms, diffProps(entityNode, id, bn.Props, an.Props)...)
}

func diffProps(entity entityKind, id uint64, before, after graph.Properties) []Mutation {
	var ms []Mutation
	for key, value := range after {
		if old, exists := before[key]; !exists || !reflect.DeepEqual(old, value) {
			ms = append(ms, Mutation{Op: opSetProp, Entity: entity, ID: id, Key: key, Value: value})
		}
	}
	for key := range before {
		if _, exists := after[key]; !exists {
			ms = append(ms, Mutation{Op: opRemoveProp, Entity: entity, ID: id, Key: key})
		}
	}
	return ms
}

func copySlice(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}
