package graph

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// SpatialValue is implemented by Cypher point values without introducing a
// dependency from the graph storage package back to the Cypher package.
type SpatialValue interface {
	SpatialCoordinates() (x, y, z float64, srid int64, hasZ bool)
}

type storedPoint struct {
	x, y, z float64
	srid    int64
	hasZ    bool
}

func (p storedPoint) SpatialCoordinates() (float64, float64, float64, int64, bool) {
	return p.x, p.y, p.z, p.srid, p.hasZ
}

func (p storedPoint) TemporalString() string {
	if p.hasZ {
		return fmt.Sprintf("point({x: %g, y: %g, z: %g, srid: %d})", p.x, p.y, p.z, p.srid)
	}
	return fmt.Sprintf("point({x: %g, y: %g, srid: %d})", p.x, p.y, p.srid)
}

func parseStoredPoint(s string) (storedPoint, bool) {
	if !strings.HasPrefix(s, "point({") || !strings.HasSuffix(s, "})") {
		return storedPoint{}, false
	}
	coordinates := map[string]float64{}
	var srid int64
	hasSRID := false
	fields := strings.Split(strings.TrimSuffix(strings.TrimPrefix(s, "point({"), "})"), ",")
	for _, field := range fields {
		key, raw, ok := strings.Cut(field, ":")
		if !ok {
			return storedPoint{}, false
		}
		key, raw = strings.TrimSpace(key), strings.TrimSpace(raw)
		if key == "srid" {
			var err error
			srid, err = strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return storedPoint{}, false
			}
			hasSRID = true
			continue
		}
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return storedPoint{}, false
		}
		coordinates[key] = value
	}
	x, hasX := coordinates["x"]
	y, hasY := coordinates["y"]
	z, hasZ := coordinates["z"]
	if !hasX || !hasY || len(coordinates) != 2 && len(coordinates) != 3 {
		return storedPoint{}, false
	}
	if !hasSRID {
		srid = 7203
		if hasZ {
			srid = 9157
		}
	}
	return storedPoint{x: x, y: y, z: z, srid: srid, hasZ: hasZ}, true
}

type spatialValueEntry struct {
	x, y, z float64
	srid    int64
	hasZ    bool
	id      uint64
}

func spatialIndexKey(label, property string) string { return label + "\x00" + property }

func appendSpatialValue(entries []spatialValueEntry, id uint64, value any) []spatialValueEntry {
	point, ok := value.(SpatialValue)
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

func (s *InMemoryStorage) NodeIDsByLabelPropSpatialBox(label, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	s.spatialMu.Lock()
	defer s.spatialMu.Unlock()
	if s.spatialNodeIndex == nil {
		s.spatialNodeIndex = map[string][]spatialValueEntry{}
	}
	key := spatialIndexKey(label, property)
	entries, built := s.spatialNodeIndex[key]
	if !built {
		for _, id := range s.AllNodeIDs() {
			node := s.GetNode(id)
			if node == nil || node.Deleted {
				continue
			}
			for _, nodeLabel := range node.Labels {
				if nodeLabel == label {
					entries = appendSpatialValue(entries, id, node.Props[property])
					break
				}
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].x == entries[j].x {
				return entries[i].id < entries[j].id
			}
			return entries[i].x < entries[j].x
		})
		s.spatialNodeIndex[key] = entries
	}
	return spatialBoxCandidates(entries, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}

func (s *DenseStorage) NodeIDsByLabelPropSpatialBox(label, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	s.spatialMu.Lock()
	defer s.spatialMu.Unlock()
	if s.spatialNodeIndex == nil {
		s.spatialNodeIndex = map[string][]spatialValueEntry{}
	}
	key := spatialIndexKey(label, property)
	entries, built := s.spatialNodeIndex[key]
	if !built {
		for _, id := range s.ScanNodesByLabel(label) {
			node := s.GetNode(id)
			if node != nil && !node.Deleted {
				entries = appendSpatialValue(entries, id, node.Props[property])
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].x == entries[j].x {
				return entries[i].id < entries[j].id
			}
			return entries[i].x < entries[j].x
		})
		s.spatialNodeIndex[key] = entries
	}
	return spatialBoxCandidates(entries, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}

func (s *InMemoryStorage) RelIDsByTypePropSpatialBox(typ, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	s.spatialMu.Lock()
	defer s.spatialMu.Unlock()
	if s.spatialRelIndex == nil {
		s.spatialRelIndex = map[string][]spatialValueEntry{}
	}
	key := spatialIndexKey(typ, property)
	entries, built := s.spatialRelIndex[key]
	if !built {
		for _, id := range s.ScanRelsByType(typ) {
			rel := s.GetRel(id)
			if rel != nil && !rel.Deleted {
				entries = appendSpatialValue(entries, id, rel.Props[property])
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].x == entries[j].x {
				return entries[i].id < entries[j].id
			}
			return entries[i].x < entries[j].x
		})
		s.spatialRelIndex[key] = entries
	}
	return spatialBoxCandidates(entries, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}

func (s *DenseStorage) RelIDsByTypePropSpatialBox(typ, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	s.spatialMu.Lock()
	defer s.spatialMu.Unlock()
	if s.spatialRelIndex == nil {
		s.spatialRelIndex = map[string][]spatialValueEntry{}
	}
	key := spatialIndexKey(typ, property)
	entries, built := s.spatialRelIndex[key]
	if !built {
		for _, id := range s.ScanRelsByType(typ) {
			rel := s.GetRel(id)
			if rel != nil && !rel.Deleted {
				entries = appendSpatialValue(entries, id, rel.Props[property])
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].x == entries[j].x {
				return entries[i].id < entries[j].id
			}
			return entries[i].x < entries[j].x
		})
		s.spatialRelIndex[key] = entries
	}
	return spatialBoxCandidates(entries, srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}
