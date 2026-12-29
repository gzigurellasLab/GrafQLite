package storage

import (
	"reflect"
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
	var ms []Mutation

	afterNodes := make(map[uint64]struct{}, len(after.AllNodeIDs()))
	for _, id := range after.AllNodeIDs() {
		afterNodes[id] = struct{}{}
	}
	beforeNodes := make(map[uint64]struct{}, len(before.AllNodeIDs()))
	for _, id := range before.AllNodeIDs() {
		beforeNodes[id] = struct{}{}
	}

	// Nodes: emit deletions first (stable order), then creations/modifications.
	var deletedNodes []uint64
	for id := range beforeNodes {
		if _, ok := afterNodes[id]; !ok {
			deletedNodes = append(deletedNodes, id)
		}
	}
	sort.Slice(deletedNodes, func(i, j int) bool { return deletedNodes[i] < deletedNodes[j] })
	for _, id := range deletedNodes {
		ms = append(ms, Mutation{Op: opDeleteNode, ID: id})
	}

	for _, id := range after.AllNodeIDs() { // sorted by AllNodeIDs
		an := after.Node(id)
		bn := before.Node(id)
		if bn == nil {
			ms = append(ms, Mutation{Op: opCreateNode, ID: id, Labels: copySlice(an.Labels), Props: an.Props})
			continue
		}
		ms = append(ms, diffNodeProps(id, bn, an, before.PropertyDeltas(), after.PropertyDeltas())...)
	}

	afterRels := make(map[uint64]struct{}, len(after.AllRelIDs()))
	for _, id := range after.AllRelIDs() {
		afterRels[id] = struct{}{}
	}
	beforeRels := make(map[uint64]struct{}, len(before.AllRelIDs()))
	for _, id := range before.AllRelIDs() {
		beforeRels[id] = struct{}{}
	}

	var deletedRels []uint64
	for id := range beforeRels {
		if _, ok := afterRels[id]; !ok {
			deletedRels = append(deletedRels, id)
		}
	}
	sort.Slice(deletedRels, func(i, j int) bool { return deletedRels[i] < deletedRels[j] })
	for _, id := range deletedRels {
		ms = append(ms, Mutation{Op: opDeleteRel, ID: id})
	}

	for _, id := range after.AllRelIDs() { // sorted by AllRelIDs
		ar := after.Rel(id)
		br := before.Rel(id)
		if br == nil {
			ms = append(ms, Mutation{Op: opCreateRel, ID: id, Type: ar.Type, Start: ar.Start, End: ar.End, Props: ar.Props})
			continue
		}
		ms = append(ms, diffRelProps(id, br, ar, before.PropertyDeltas(), after.PropertyDeltas())...)
	}

	// Vector entities: emit deletions first, then additions/changes (deterministic replay order).
	ms = append(ms, diffVectors(before.AllVectors(), after.AllVectors())...)

	return ms
}

// vectorsEqual reports whether two vectors hold identical values (exact float32 equality), used to detect changed entities.
func vectorsEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// diffVectors emits vector-entity mutations that take beforeVecs to afterVecs: deletions first, then additions/changes, each in stable order for deterministic replay.
func diffVectors(beforeVecs, afterVecs map[uint64][]float32) []Mutation {
	var ms []Mutation
	var deleted []uint64
	for id := range beforeVecs {
		if _, ok := afterVecs[id]; !ok {
			deleted = append(deleted, id)
		}
	}
	sort.Slice(deleted, func(i, j int) bool { return deleted[i] < deleted[j] })
	for _, id := range deleted {
		ms = append(ms, Mutation{Op: opDeleteVector, ID: id})
	}
	var changed []uint64
	for id, v := range afterVecs {
		if old, ok := beforeVecs[id]; !ok || !vectorsEqual(old, v) {
			changed = append(changed, id)
		}
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i] < changed[j] })
	for _, id := range changed {
		ms = append(ms, Mutation{Op: opSetVector, ID: id, VecData: afterVecs[id]})
	}
	return ms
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
