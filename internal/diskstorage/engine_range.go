package diskstorage

import (
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

type rangeValueEntry struct {
	value any
	id    uint64
}

func rangeIndexKey(token, property string) string { return token + "\x00" + property }

func rangeFamily(value any) int {
	if ordered, ok := value.(graph.IndexOrderValue); ok {
		return ordered.IndexOrderFamily()
	}
	if _, ok := graph.CompareIndexValues(value, int64(0)); ok {
		return 1
	}
	if _, ok := value.(string); ok {
		return 2
	}
	return 0
}

func sortRangeEntries(entries []rangeValueEntry) {
	sort.Slice(entries, func(i, j int) bool {
		leftFamily, rightFamily := rangeFamily(entries[i].value), rangeFamily(entries[j].value)
		if leftFamily != rightFamily {
			return leftFamily < rightFamily
		}
		if comparison, ok := graph.CompareIndexValues(entries[i].value, entries[j].value); ok && comparison != 0 {
			return comparison < 0
		}
		return entries[i].id < entries[j].id
	})
}

func rangeCandidates(entries []rangeValueEntry, operator string, bound any) []uint64 {
	if operator == "STARTS WITH" || operator == "ENDS WITH" || operator == "CONTAINS" {
		needle, ok := bound.(string)
		if !ok {
			return nil
		}
		ids := make([]uint64, 0)
		for _, entry := range entries {
			value, ok := entry.value.(string)
			if !ok {
				continue
			}
			matched := false
			switch operator {
			case "STARTS WITH":
				matched = strings.HasPrefix(value, needle)
			case "ENDS WITH":
				matched = strings.HasSuffix(value, needle)
			case "CONTAINS":
				matched = strings.Contains(value, needle)
			}
			if matched {
				ids = append(ids, entry.id)
			}
		}
		return ids
	}
	if operator != "<" && operator != "<=" && operator != ">" && operator != ">=" {
		return nil
	}
	family := rangeFamily(bound)
	if family == 0 {
		return nil
	}
	start := sort.Search(len(entries), func(i int) bool { return rangeFamily(entries[i].value) >= family })
	end := start + sort.Search(len(entries)-start, func(i int) bool { return rangeFamily(entries[start+i].value) > family })
	if start == end {
		return nil
	}
	cut := sort.Search(end-start, func(offset int) bool {
		comparison, comparable := graph.CompareIndexValues(entries[start+offset].value, bound)
		if !comparable {
			return false
		}
		if operator == "<" || operator == ">=" {
			return comparison >= 0
		}
		return comparison > 0
	})
	var selected []rangeValueEntry
	switch operator {
	case "<", "<=":
		selected = entries[start : start+cut]
	case ">", ">=":
		selected = entries[start+cut : end]
	}
	ids := make([]uint64, len(selected))
	for i, entry := range selected {
		ids[i] = entry.id
	}
	return ids
}

func (e *DiskStorageEngine) NodeIDsByLabelPropRange(label, key, operator string, bound any) []uint64 {
	e.derivedIndexMu.Lock()
	defer e.derivedIndexMu.Unlock()
	if e.rangeNodes == nil {
		e.rangeNodes = map[string][]rangeValueEntry{}
	}
	indexKey := rangeIndexKey(label, key)
	entries, built := e.rangeNodes[indexKey]
	if !built {
		for _, id := range e.ScanNodesByLabel(label) {
			if node := e.GetNode(id); node != nil {
				if value, exists := node.Props[key]; exists && rangeFamily(value) != 0 {
					entries = append(entries, rangeValueEntry{value: value, id: id})
				}
			}
		}
		sortRangeEntries(entries)
		e.rangeNodes[indexKey] = entries
	}
	return rangeCandidates(entries, operator, bound)
}

func (e *DiskStorageEngine) RelIDsByTypePropRange(typ, key, operator string, bound any) []uint64 {
	e.derivedIndexMu.Lock()
	defer e.derivedIndexMu.Unlock()
	if e.rangeRels == nil {
		e.rangeRels = map[string][]rangeValueEntry{}
	}
	indexKey := rangeIndexKey(typ, key)
	entries, built := e.rangeRels[indexKey]
	if !built {
		for _, id := range e.ScanRelsByType(typ) {
			if rel := e.GetRel(id); rel != nil {
				if value, exists := rel.Props[key]; exists && rangeFamily(value) != 0 {
					entries = append(entries, rangeValueEntry{value: value, id: id})
				}
			}
		}
		sortRangeEntries(entries)
		e.rangeRels[indexKey] = entries
	}
	return rangeCandidates(entries, operator, bound)
}

func (e *DiskStorageEngine) SupportsOrderedPropertyRanges() bool { return true }
