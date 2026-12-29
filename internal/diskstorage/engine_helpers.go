package diskstorage

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Record field indexes. Node record = [valid, firstOut, firstIn, payloadOff, payloadLen]. Relationship record =
// [valid, start, end, nextOut, prevOut, nextIn, prevIn, payloadOff, payloadLen]. These drive adjacency-chain traversal and
// splicing without any per-record interpretation at the call site.
const (
	nodeValidIdx  = 0
	firstOutIdx   = 1 // node: head of outgoing chain
	firstInIdx    = 2 // node: head of incoming chain
	relStartIdx   = 1
	relEndIdx     = 2
	nextOutIdx    = 3 // rel: next relationship in the start node's outgoing chain
	prevOutIdx    = 4 // rel: previous relationship in the start node's outgoing chain
	nextInIdx     = 5 // rel: next relationship in the end node's incoming chain
	prevInIdx     = 6 // rel: previous relationship in the end node's incoming chain
	relPayloadOff = 7
	relPayloadLen = 8
)

// readRelField returns one adjacency field of a relationship record.
func readRelField(e *DiskStorageEngine, relID uint64, idx int) uint64 {
	rec, err := e.readRelRaw(relID)
	if err != nil {
		return nullID
	}
	return rec[idx]
}

// setRelField updates one field of a relationship record and persists it.
func setRelField(e *DiskStorageEngine, relID uint64, idx int, val uint64) error {
	rec, err := e.readRelRaw(relID)
	if err != nil {
		return err
	}
	rec[idx] = val
	return e.writeRelRaw(relID, rec)
}

// setNodeField updates one field of a node record and persists it.
func setNodeField(e *DiskStorageEngine, nodeID uint64, idx int, val uint64) error {
	rec, err := e.readNodeRaw(nodeID)
	if err != nil {
		return err
	}
	rec[idx] = val
	return e.writeNodeRaw(nodeID, rec)
}

// getOwnedNode returns the cached (or decoded) node object, or nil if no valid node exists at id.
func (e *DiskStorageEngine) getOwnedNode(id uint64) *graph.Node { n, _ := e.getNodeObj(id); return n }

// getOwnedRel returns the cached (or decoded) relationship object, or nil if no valid rel exists at id.
func (e *DiskStorageEngine) getOwnedRel(id uint64) *graph.Relationship {
	r, _ := e.getRelObj(id)
	return r
}

// validateProps mirrors the reference backend's property validation: keys must be non-empty and values must be representable.
func validateProps(p graph.Properties) error {
	if p == nil {
		return nil
	}
	for k, v := range p {
		if k == "" {
			return fmt.Errorf("diskstorage: property key must be non-empty")
		}
		if err := graph.ValidateValue(v); err != nil {
			return err
		}
	}
	return nil
}

// cloneProps returns a shallow copy so callers may keep mutating their own map.
func cloneProps(p graph.Properties) graph.Properties {
	if p == nil {
		return nil
	}
	cp := make(graph.Properties, len(p))
	for k, v := range p {
		cp[k] = v
	}
	return cp
}
