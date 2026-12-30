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
			ms = append(ms, diffNodeProps(id, bn, an, before.PropertyDeltas(), after.PropertyDeltas())...)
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
			ms = append(ms, diffRelProps(id, br, ar, before.PropertyDeltas(), after.PropertyDeltas())...)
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

// diffRelProps emits property mutations that take relationship br to ar. Relationships carry only properties (labels are node-only), so this is the relationship analogue of diffNodeProps minus label handling.
func diffRelProps(id uint64, br, ar *graph.Relationship, beforeD, afterD map[graph.PropertyDeltaKey]any) []Mutation {
	var ms []Mutation
	for k, v := range ar.Props {
		bv, ok := br.Props[k]
		if !ok || !reflect.DeepEqual(bv, v) {
			m := Mutation{Op: opSetProp, Entity: entityRel, ID: id, Key: k, Value: v}
			if d, ok := afterD[graph.PropertyDeltaKey{Entity: "rel", ID: id, Key: k}]; ok {
				if _, existed := beforeD[graph.PropertyDeltaKey{Entity: "rel", ID: id, Key: k}]; !existed {
					m.Additive = true
					m.Delta = d
				}
			}
			ms = append(ms, m)
		}
	}
	for k := range br.Props {
		if _, ok := ar.Props[k]; !ok {
			ms = append(ms, Mutation{Op: opRemoveProp, Entity: entityRel, ID: id, Key: k})
		}
	}
	return ms
}

// diffNodeProps emits label and property mutations that take node bn to an.
func diffNodeProps(id uint64, bn, an *graph.Node, beforeD, afterD map[graph.PropertyDeltaKey]any) []Mutation {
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

	for k, v := range an.Props {
		bv, ok := bn.Props[k]
		if !ok || !reflect.DeepEqual(bv, v) {
			m := Mutation{Op: opSetProp, Entity: entityNode, ID: id, Key: k, Value: v}
			if d, ok := afterD[graph.PropertyDeltaKey{Entity: "node", ID: id, Key: k}]; ok {
				if _, existed := beforeD[graph.PropertyDeltaKey{Entity: "node", ID: id, Key: k}]; !existed {
					m.Additive = true
					m.Delta = d
				}
			}
			ms = append(ms, m)
		}
	}
	for k := range bn.Props {
		if _, ok := an.Props[k]; !ok {
			ms = append(ms, Mutation{Op: opRemoveProp, Entity: entityNode, ID: id, Key: k})
		}
	}
	return ms
}

func copySlice(in []string) []string {
	out := make([]string, len(in))
	copy(out, in)
	return out
}
