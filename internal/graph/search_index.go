package graph

import (
	"cmp"

	"slices"

	"github.com/tidwall/btree"
)

// changeSearches adds the value of an element to the text or point index of a
// property, or removes it. Without such an index there is nothing to do.
func (x *propertyIndex) changeSearches(key propertyKey, value any, id uint64, present bool) {
	switch value := value.(type) {
	case string:
		if x.texts.trees[key] != nil {
			x.texts.writable(key, newTextIndex).change(value, id, present)
		}
	case SpatialValue:
		if x.points.trees[key] == nil {
			return
		}
		for _, entry := range appendSpatialValue(nil, id, value) {
			if points := x.points.writable(key, newPointIndex); present {
				points.Set(entry)
			} else {
				points.Delete(entry)
			}
		}
	}
}

// search returns the index of a property. The first search builds it, and the
// versions that come from this one have it too.
func search[T interface {
	comparable
	Copy() T
	Len() int
}](x *propertyIndex, indexes *sharedTrees[propertyKey, T], key propertyKey, build func() T) T {
	x.searching.Lock()
	defer x.searching.Unlock()
	var none T
	if index := indexes.trees[key]; index != none {
		return index
	}
	index := build()
	if indexes.trees == nil {
		indexes.trees = map[propertyKey]T{}
	}
	indexes.trees[key] = index
	return index
}

// textIndex has the elements by each part of one or two characters of their
// text. The first letter of a key tells where the part stands: P at the start,
// S at the end, C anywhere. All texts have the key V.
type textIndex struct {
	parts btree.Map[string, *btree.Set[uint64]] // a copy also copies the sets, when it writes to them
}

func newTextIndex() *textIndex { return &textIndex{} }

func (x *textIndex) Copy() *textIndex { return &textIndex{parts: *x.parts.Copy()} }
func (x *textIndex) Len() int         { return x.parts.Len() }

func textParts(text string) []string {
	runes := []rune(text)
	parts := []string{"V"}
	for width := 1; width <= 2 && width <= len(runes); width++ {
		parts = append(parts, "P"+string(runes[:width]), "S"+string(runes[len(runes)-width:]))
		for start := 0; start+width <= len(runes); start++ {
			parts = append(parts, "C"+string(runes[start:start+width]))
		}
	}
	slices.Sort(parts)
	return slices.Compact(parts)
}

func (x *textIndex) change(text string, id uint64, present bool) {
	sharing.Lock()
	defer sharing.Unlock()
	for _, part := range textParts(text) {
		ids, exists := x.parts.GetMut(part)
		switch {
		case !exists && present:
			ids = newIDs()
			x.parts.Set(part, ids)
			fallthrough
		case present:
			ids.Insert(id)
		case exists:
			if ids.Delete(id); ids.Len() == 0 {
				x.parts.Delete(part)
			}
		}
	}
}

// find returns the elements whose text can match, in the order of their IDs,
// and the number of entries it reads for them.
func (x *textIndex) find(operator, needle string) (found []uint64, work int64) {
	runes := []rune(needle)
	width := min(2, len(runes))
	var parts []string
	switch {
	case !slices.Contains([]string{"STARTS WITH", "ENDS WITH", "CONTAINS"}, operator):
		return nil, 0
	case width == 0:
		parts = []string{"V"}
	case operator == "STARTS WITH":
		parts = []string{"P" + string(runes[:width])}
	case operator == "ENDS WITH":
		parts = []string{"S" + string(runes[len(runes)-width:])}
	default:
		for start := 0; start+width <= len(runes); start++ {
			parts = append(parts, "C"+string(runes[start:start+width]))
		}
		slices.Sort(parts)
		parts = slices.Compact(parts)
	}
	work = int64(len(parts))
	sets := make([]*btree.Set[uint64], len(parts))
	for i, part := range parts {
		ids, exists := x.parts.Get(part)
		if !exists {
			return nil, work
		}
		sets[i] = ids
	}
	slices.SortFunc(sets, func(a, b *btree.Set[uint64]) int { return cmp.Compare(a.Len(), b.Len()) })
	found = sets[0].Keys()
	work += int64(len(found))
	for _, ids := range sets[1:] {
		work += int64(len(found))
		found = slices.DeleteFunc(found, func(id uint64) bool { return !ids.Contains(id) })
	}
	return found, work
}

// pointIndex has points in the order of their first coordinate, for each
// coordinate system.
type pointIndex = btree.BTreeG[spatialValueEntry]

func pointLess(a, b spatialValueEntry) bool {
	if a.hasZ != b.hasZ {
		return b.hasZ
	}
	return cmp.Or(cmp.Compare(a.srid, b.srid), cmp.Compare(a.x, b.x), cmp.Compare(a.id, b.id)) < 0
}

func newPointIndex() *pointIndex {
	return btree.NewBTreeGOptions(pointLess, btree.Options{NoLocks: true})
}

func pointsInBox(points *pointIndex, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	var ids []uint64
	points.Ascend(spatialValueEntry{srid: srid, hasZ: hasZ, x: minX}, func(entry spatialValueEntry) bool {
		if entry.srid != srid || entry.hasZ != hasZ || entry.x > maxX {
			return false
		}
		if entry.y >= minY && entry.y <= maxY && (!hasZ || entry.z >= minZ && entry.z <= maxZ) {
			ids = append(ids, entry.id)
		}
		return true
	})
	slices.Sort(ids)
	return ids
}

func buildTextIndex(values func(add func(id uint64, value any))) *textIndex {
	parts := map[string]*btree.Set[uint64]{}
	values(func(id uint64, value any) {
		text, isText := value.(string)
		if !isText {
			return
		}
		for _, part := range textParts(text) {
			if parts[part] == nil {
				parts[part] = newIDs()
			}
			parts[part].Load(id)
		}
	})
	index := newTextIndex()
	for part, ids := range parts {
		index.parts.Set(part, ids)
	}
	return index
}

func buildPointIndex(values func(add func(id uint64, value any))) *pointIndex {
	var entries []spatialValueEntry
	values(func(id uint64, value any) { entries = appendSpatialValue(entries, id, value) })
	index := newPointIndex()
	for _, entry := range entries {
		index.Set(entry)
	}
	return index
}

// valuesOfNodes calls add with the values of a property of the nodes with a
// label.
func (s *InMemoryStorage) valuesOfNodes(label, key string) func(add func(uint64, any)) {
	return func(add func(uint64, any)) {
		if ids := s.byLabel.trees[label]; ids != nil {
			ids.Scan(func(id uint64) bool {
				if node, _ := s.nodes.tree.Get(id); node != nil {
					add(id, node.Props[key])
				}
				return true
			})
		}
	}
}

func (s *InMemoryStorage) valuesOfRels(typ, key string) func(add func(uint64, any)) {
	return func(add func(uint64, any)) {
		if ids := s.byType.trees[typ]; ids != nil {
			ids.Scan(func(id uint64) bool {
				if relationship, _ := s.rels.tree.Get(id); relationship != nil {
					add(id, relationship.Props[key])
				}
				return true
			})
		}
	}
}

func (s *InMemoryStorage) NodeIDsByLabelPropText(label, key, operator, needle string) []uint64 {
	ids, _ := s.NodeIDsByLabelPropTextWithWork(label, key, operator, needle)
	return ids
}

func (s *InMemoryStorage) NodeIDsByLabelPropTextWithWork(label, key, operator, needle string) ([]uint64, int64) {
	return search(&s.nodeIndex, &s.nodeIndex.texts, propertyKey{label, key}, func() *textIndex {
		return buildTextIndex(s.valuesOfNodes(label, key))
	}).find(operator, needle)
}

func (s *InMemoryStorage) RelIDsByTypePropText(typ, key, operator, needle string) []uint64 {
	ids, _ := s.RelIDsByTypePropTextWithWork(typ, key, operator, needle)
	return ids
}

func (s *InMemoryStorage) RelIDsByTypePropTextWithWork(typ, key, operator, needle string) ([]uint64, int64) {
	return search(&s.relIndex, &s.relIndex.texts, propertyKey{typ, key}, func() *textIndex {
		return buildTextIndex(s.valuesOfRels(typ, key))
	}).find(operator, needle)
}

func (s *InMemoryStorage) NodeIDsByLabelPropSpatialBox(label, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	return pointsInBox(search(&s.nodeIndex, &s.nodeIndex.points, propertyKey{label, property}, func() *pointIndex {
		return buildPointIndex(s.valuesOfNodes(label, property))
	}), srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}

func (s *InMemoryStorage) RelIDsByTypePropSpatialBox(typ, property string, srid int64, hasZ bool, minX, maxX, minY, maxY, minZ, maxZ float64) []uint64 {
	return pointsInBox(search(&s.relIndex, &s.relIndex.points, propertyKey{typ, property}, func() *pointIndex {
		return buildPointIndex(s.valuesOfRels(typ, property))
	}), srid, hasZ, minX, maxX, minY, maxY, minZ, maxZ)
}
