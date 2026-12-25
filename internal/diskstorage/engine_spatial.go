package diskstorage

import (
	"math"
	"sort"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type spatialValueEntry struct {
	x, y, z float64
	srid    int64
	hasZ    bool
	id      uint64
}

func spatialIndexKey(token, property string) string { return token + "\x00" + property }

func appendSpatialValue(entries []spatialValueEntry, id uint64, value any) []spatialValueEntry {
	point, ok := value.(graph.SpatialValue)
	if !ok {
		return entries
	}
	x, y, z, srid, hasZ := point.SpatialCoordinates()
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) ||
		(hasZ && (math.IsNaN(z) || math.IsInf(z, 0))) {
		return entries
	}
	return append(entries, spatialValueEntry{x: x, y: y, z: z, srid: srid, hasZ: hasZ, id: id})
}

func spatialBoxCandidates(entries []spatialValueEntry, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	if minX > maxX || minY > maxY || (hasZ && minZ > maxZ) {
		return nil
	}
	start := sort.Search(len(entries), func(i int) bool { return entries[i].x >= minX })
	end := sort.Search(len(entries), func(i int) bool { return entries[i].x > maxX })
	ids := make([]uint64, 0, end-start)
	for _, entry := range entries[start:end] {
		if entry.srid != srid || entry.hasZ != hasZ || entry.y < minY || entry.y > maxY {
			continue
		}
		if hasZ && (entry.z < minZ || entry.z > maxZ) {
			continue
		}
		ids = append(ids, entry.id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// NodeIDsByLabelPropSpatialBox lazily builds a sorted-X candidate index over
// persisted point properties. The catalog owns schema eligibility; callers
// still evaluate the exact Cypher predicate for every candidate.
func (e *DiskStorageEngine) NodeIDsByLabelPropSpatialBox(label, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	e.derivedIndexMu.Lock()
	defer e.derivedIndexMu.Unlock()
	if e.spatialNodes == nil {
		e.spatialNodes = map[string][]spatialValueEntry{}
	}
	key := spatialIndexKey(label, property)
	entries, built := e.spatialNodes[key]
	if !built {
		for _, id := range e.ScanNodesByLabel(label) {
			if node := e.GetNode(id); node != nil {
				entries = appendSpatialValue(entries, id, node.Props[property])
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].x == entries[j].x {
				return entries[i].id < entries[j].id
			}
			return entries[i].x < entries[j].x
		})
		e.spatialNodes[key] = entries
	}
	return spatialBoxCandidates(entries, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}

// RelIDsByTypePropSpatialBox is the relationship-type counterpart of
// NodeIDsByLabelPropSpatialBox.
func (e *DiskStorageEngine) RelIDsByTypePropSpatialBox(typ, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	e.derivedIndexMu.Lock()
	defer e.derivedIndexMu.Unlock()
	if e.spatialRels == nil {
		e.spatialRels = map[string][]spatialValueEntry{}
	}
	key := spatialIndexKey(typ, property)
	entries, built := e.spatialRels[key]
	if !built {
		for _, id := range e.ScanRelsByType(typ) {
			if rel := e.GetRel(id); rel != nil {
				entries = appendSpatialValue(entries, id, rel.Props[property])
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].x == entries[j].x {
				return entries[i].id < entries[j].id
			}
			return entries[i].x < entries[j].x
		})
		e.spatialRels[key] = entries
	}
	return spatialBoxCandidates(entries, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}

func (e *DiskStorageEngine) invalidateDerivedIndexes() {
	e.derivedIndexMu.Lock()
	e.spatialNodes = nil
	e.spatialRels = nil
	e.rangeNodes = nil
	e.rangeRels = nil
	e.textNodes = nil
	e.textRels = nil
	e.derivedIndexMu.Unlock()
}
