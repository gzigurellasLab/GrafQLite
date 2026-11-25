package graph

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
)

// propIdx is a derived secondary index over nodes for equality point lookups: label -> key -> valueKey -> sorted node
// IDs. It is rebuilt lazily after any mutation and never persisted (the snapshot stores only canonical data, so an
// index always matches its storage).
type propIdx map[string]map[string]map[string][]uint64

type memoryTextPostings map[string][]uint64

func (s *InMemoryStorage) NodeIDsByLabelPropText(label, key, operator, needle string) []uint64 {
	ids, _ := s.NodeIDsByLabelPropTextWithWork(label, key, operator, needle)
	return ids
}

func (s *InMemoryStorage) NodeIDsByLabelPropTextWithWork(label, key, operator, needle string) ([]uint64, int64) {
	s.textIndexMu.Lock()
	defer s.textIndexMu.Unlock()
	if s.textNodes == nil {
		s.textNodes = make(map[string]memoryTextPostings)
	}
	indexKey := label + "\x00" + key
	postings, built := s.textNodes[indexKey]
	if !built {
		postings = make(memoryTextPostings)
		for _, id := range s.ScanNodesByLabel(label) {
			if node := s.GetNode(id); node != nil {
				if value, ok := node.Props[key].(string); ok {
					addMemoryTextPostings(postings, value, id)
				}
			}
		}
		s.textNodes[indexKey] = postings
	}
	return memoryTextPostingCandidates(postings, operator, needle)
}

func (s *InMemoryStorage) RelIDsByTypePropText(typ, key, operator, needle string) []uint64 {
	ids, _ := s.RelIDsByTypePropTextWithWork(typ, key, operator, needle)
	return ids
}

func (s *InMemoryStorage) RelIDsByTypePropTextWithWork(typ, key, operator, needle string) ([]uint64, int64) {
	s.textIndexMu.Lock()
	defer s.textIndexMu.Unlock()
	if s.textRels == nil {
		s.textRels = make(map[string]memoryTextPostings)
	}
	indexKey := typ + "\x00" + key
	postings, built := s.textRels[indexKey]
	if !built {
		postings = make(memoryTextPostings)
		for _, id := range s.ScanRelsByType(typ) {
			if relationship := s.GetRel(id); relationship != nil {
				if value, ok := relationship.Props[key].(string); ok {
					addMemoryTextPostings(postings, value, id)
				}
			}
		}
		s.textRels[indexKey] = postings
	}
	return memoryTextPostingCandidates(postings, operator, needle)
}

func addMemoryTextPostings(postings memoryTextPostings, value string, id uint64) {
	runes := []rune(value)
	keys := map[string]struct{}{"V": {}}
	for width := 1; width <= 2 && width <= len(runes); width++ {
		keys["P"+string(runes[:width])] = struct{}{}
		keys["S"+string(runes[len(runes)-width:])] = struct{}{}
	}
	for start := 0; start < len(runes); start++ {
		keys["C"+string(runes[start:start+1])] = struct{}{}
		if start+2 <= len(runes) {
			keys["C"+string(runes[start:start+2])] = struct{}{}
		}
	}
	for key := range keys {
		postings[key] = append(postings[key], id)
	}
}

func memoryTextPostingCandidates(postings memoryTextPostings, operator, needle string) ([]uint64, int64) {
	runes := []rune(needle)
	if len(runes) == 0 {
		if operator == "STARTS WITH" || operator == "ENDS WITH" || operator == "CONTAINS" {
			return append([]uint64(nil), postings["V"]...), int64(1 + len(postings["V"]))
		}
		return nil, 0
	}
	var keys []string
	switch operator {
	case "STARTS WITH":
		width := min(2, len(runes))
		keys = []string{"P" + string(runes[:width])}
	case "ENDS WITH":
		width := min(2, len(runes))
		keys = []string{"S" + string(runes[len(runes)-width:])}
	case "CONTAINS":
		if len(runes) == 1 {
			keys = []string{"C" + string(runes)}
		} else {
			seen := make(map[string]struct{}, len(runes)-1)
			for start := 0; start+2 <= len(runes); start++ {
				gram := string(runes[start : start+2])
				key := "C" + gram
				if _, exists := seen[key]; !exists {
					seen[key] = struct{}{}
					keys = append(keys, key)
				}
			}
		}
	default:
		return nil, 0
	}
	work := int64(len(keys))
	smallest := 0
	for i := 1; i < len(keys); i++ {
		if len(postings[keys[i]]) < len(postings[keys[smallest]]) {
			smallest = i
		}
	}
	candidates := append([]uint64(nil), postings[keys[smallest]]...)
	work += int64(len(candidates))
	for i, key := range keys {
		if i == smallest {
			continue
		}
		var comparisons int64
		candidates, comparisons = intersectSortedMemoryTextPostings(candidates, postings[key])
		work += comparisons
		if len(candidates) == 0 {
			return nil, work
		}
	}
	return candidates, work
}

func intersectSortedMemoryTextPostings(left, right []uint64) ([]uint64, int64) {
	result := make([]uint64, 0, min(len(left), len(right)))
	var comparisons int64
	for leftIndex, rightIndex := 0, 0; leftIndex < len(left) && rightIndex < len(right); {
		comparisons++
		switch {
		case left[leftIndex] == right[rightIndex]:
			result = append(result, left[leftIndex])
			leftIndex++
			rightIndex++
		case left[leftIndex] < right[rightIndex]:
			leftIndex++
		default:
			rightIndex++
		}
	}
	return result, comparisons
}

type propertyValueEntry struct {
	encoded string
	value   any
}

// SupportsOrderedPropertyRanges reports that this engine maintains sorted
// property-value postings, so range predicates can seek rather than scan.
func (s *InMemoryStorage) SupportsOrderedPropertyRanges() bool { return true }

func (s *InMemoryStorage) buildPropIndex() {
	idx := make(propIdx)
	values := make(map[string]map[string]map[string]any)
	add := func(label, key string, vk []byte, id uint64) {
		l1 := idx[label]
		if l1 == nil {
			l1 = map[string]map[string][]uint64{}
			idx[label] = l1
		}
		l2 := l1[key]
		if l2 == nil {
			l2 = map[string][]uint64{}
			l1[key] = l2
		}
		l2[string(vk)] = append(l2[string(vk)], id)
		byKey := values[label]
		if byKey == nil {
			byKey = map[string]map[string]any{}
			values[label] = byKey
		}
		byValue := byKey[key]
		if byValue == nil {
			byValue = map[string]any{}
			byKey[key] = byValue
		}
		byValue[string(vk)] = s.GetNode(id).Props[key]
	}
	for _, id := range s.AllNodeIDs() { // sorted, so each bucket is in ascending ID order
		n := s.GetNode(id)
		vkCache := make(map[string][]byte, len(n.Props))
		for k, v := range n.Props {
			vk, ok := vkCache[k]
			if !ok {
				vk = valueKey(v)
				vkCache[k] = vk
			}
			for _, label := range n.Labels { // index under every label the node carries
				add(label, k, vk, id)
			}
		}
	}
	s.propIndex = idx
	s.propValues = values
	s.propOrder = buildPropertyValueOrder(values)
}

// NodeIDsByLabelProp returns the IDs of nodes that carry label and have Props[key] == value, using the secondary index
// for an O(1)-ish point lookup instead of a full label scan. Callers must still verify any remaining constraints; the
// result is a candidate set only. Returns nil when no node matches.
func (s *InMemoryStorage) NodeIDsByLabelProp(label, key string, value any) []uint64 {
	if s.propIndex == nil {
		s.buildPropIndex()
	}
	return propertyEqualityIDs(s.propIndex[label][key], s.propOrder[label][key], value)
}

// NodeIDsByLabelPropRange returns candidates in ascending property-value order,
// allowing a matching ORDER BY to consume the index order. Equal encodings retain
// their deterministic ascending entity-ID posting order.
func (s *InMemoryStorage) NodeIDsByLabelPropRange(label, key, operator string, bound any) []uint64 {
	if s.propIndex == nil {
		s.buildPropIndex()
	}
	var ids []uint64
	for _, encoded := range propertyRangeKeys(s.propOrder[label][key], operator, bound) {
		ids = append(ids, s.propIndex[label][key][encoded]...)
	}
	return ids
}

// BuildIndex forces construction of the secondary index now (a no-op when it is already built). Publishing a committed
// version always calls this so that concurrent readers only ever read the index, never build it on shared state.
func (s *InMemoryStorage) BuildIndex() {
	if s.propIndex == nil {
		s.buildPropIndex()
	}
}

// NodeCountByLabel reports how many nodes currently carry label. It is an O(1) stat from the primary label index,
// exposed so query planning can estimate the selectivity of a label-only pattern start.
func (s *InMemoryStorage) NodeCountByLabel(label string) int { return len(s.byLabel[label]) }

// PropPointCount reports how many nodes carry label and have Props[key] == value, using the secondary index for an
// O(1)-ish estimate. Exposed so query planning can rank candidate starting points by selectivity without a full scan.
func (s *InMemoryStorage) PropPointCount(label, key string, value any) int {
	return len(s.NodeIDsByLabelProp(label, key, value))
}

func (s *InMemoryStorage) buildRelPropIndex() {
	idx := make(propIdx)
	valuesByType := make(map[string]map[string]map[string]any)
	for _, id := range s.AllRelIDs() {
		rel := s.GetRel(id)
		if rel == nil {
			continue
		}
		for key, value := range rel.Props {
			types := idx[rel.Type]
			if types == nil {
				types = map[string]map[string][]uint64{}
				idx[rel.Type] = types
			}
			values := types[key]
			if values == nil {
				values = map[string][]uint64{}
				types[key] = values
			}
			encoded := string(valueKey(value))
			values[encoded] = append(values[encoded], id)
			byKey := valuesByType[rel.Type]
			if byKey == nil {
				byKey = map[string]map[string]any{}
				valuesByType[rel.Type] = byKey
			}
			byValue := byKey[key]
			if byValue == nil {
				byValue = map[string]any{}
				byKey[key] = byValue
			}
			byValue[encoded] = value
		}
	}
	s.relPropIndex = idx
	s.relPropValues = valuesByType
	s.relPropOrder = buildPropertyValueOrder(valuesByType)
}

func (s *InMemoryStorage) RelIDsByTypeProp(typ, key string, value any) []uint64 {
	if s.relPropIndex == nil {
		s.buildRelPropIndex()
	}
	return propertyEqualityIDs(s.relPropIndex[typ][key], s.relPropOrder[typ][key], value)
}

func propertyEqualityIDs(postings map[string][]uint64, entries []propertyValueEntry, bound any) []uint64 {
	var ids []uint64
	for _, entry := range entries {
		if indexValuesEqual(entry.value, bound) {
			ids = append(ids, postings[entry.encoded]...)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func indexValuesEqual(left, right any) bool {
	return IndexValuesMayEqual(left, right)
}

// IndexValuesMayEqual returns whether two values can compare equal in Cypher.
// Property lookups use it to merge exact postings for values (notably nested
// numeric lists) whose encodings differ while their query values compare equal.
// A nil nested value is treated as a possible match because Cypher equality may
// become null; the executor still evaluates the predicate and removes it.
func IndexValuesMayEqual(left, right any) bool {
	return indexValuesMayEqual(left, right, true)
}

func indexValuesMayEqual(left, right any, topLevel bool) bool {
	if left == nil || right == nil {
		if topLevel {
			return left == nil && right == nil
		}
		return true
	}
	if comparison, comparable := CompareIndexValues(left, right); comparable {
		return comparison == 0
	}
	leftValue, rightValue := reflect.ValueOf(left), reflect.ValueOf(right)
	if (leftValue.Kind() == reflect.Slice || leftValue.Kind() == reflect.Array) &&
		(rightValue.Kind() == reflect.Slice || rightValue.Kind() == reflect.Array) {
		if leftValue.Len() != rightValue.Len() {
			return false
		}
		for index := 0; index < leftValue.Len(); index++ {
			if !indexValuesMayEqual(leftValue.Index(index).Interface(), rightValue.Index(index).Interface(), false) {
				return false
			}
		}
		return true
	}
	if leftValue.Kind() == reflect.Map && rightValue.Kind() == reflect.Map &&
		leftValue.Type().Key() == rightValue.Type().Key() {
		if leftValue.Len() != rightValue.Len() {
			return false
		}
		for _, key := range leftValue.MapKeys() {
			rightItem := rightValue.MapIndex(key)
			if !rightItem.IsValid() || !indexValuesMayEqual(leftValue.MapIndex(key).Interface(), rightItem.Interface(), false) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(left, right)
}

// RelIDsByTypePropRange returns candidates in ascending property-value order;
// equal encodings retain their deterministic ascending relationship-ID order.
func (s *InMemoryStorage) RelIDsByTypePropRange(typ, key, operator string, bound any) []uint64 {
	if s.relPropIndex == nil {
		s.buildRelPropIndex()
	}
	var ids []uint64
	for _, encoded := range propertyRangeKeys(s.relPropOrder[typ][key], operator, bound) {
		ids = append(ids, s.relPropIndex[typ][key][encoded]...)
	}
	return ids
}

func buildPropertyValueOrder(values map[string]map[string]map[string]any) map[string]map[string][]propertyValueEntry {
	ordered := make(map[string]map[string][]propertyValueEntry, len(values))
	for token, properties := range values {
		byProperty := make(map[string][]propertyValueEntry, len(properties))
		for property, distinct := range properties {
			entries := make([]propertyValueEntry, 0, len(distinct))
			for encoded, value := range distinct {
				entries = append(entries, propertyValueEntry{encoded: encoded, value: value})
			}
			sort.Slice(entries, func(i, j int) bool {
				leftFamily, rightFamily := propertyValueFamily(entries[i].value), propertyValueFamily(entries[j].value)
				if leftFamily != rightFamily {
					return leftFamily < rightFamily
				}
				if comparison, ok := CompareIndexValues(entries[i].value, entries[j].value); ok && comparison != 0 {
					return comparison < 0
				}
				return entries[i].encoded < entries[j].encoded
			})
			byProperty[property] = entries
		}
		ordered[token] = byProperty
	}
	return ordered
}

func propertyRangeKeys(entries []propertyValueEntry, operator string, bound any) []string {
	switch operator {
	case "<", "<=", ">", ">=":
	case "STARTS WITH", "ENDS WITH", "CONTAINS":
		needle, ok := bound.(string)
		if !ok {
			return nil
		}
		keys := make([]string, 0)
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
				keys = append(keys, entry.encoded)
			}
		}
		return keys
	default:
		return nil
	}
	family := propertyValueFamily(bound)
	if family == 0 {
		return nil
	}
	start := sort.Search(len(entries), func(index int) bool { return propertyValueFamily(entries[index].value) >= family })
	end := start + sort.Search(len(entries)-start, func(offset int) bool { return propertyValueFamily(entries[start+offset].value) > family })
	if start == end {
		return nil
	}
	searchOffset := sort.Search(end-start, func(offset int) bool {
		comparison, ok := CompareIndexValues(entries[start+offset].value, bound)
		return ok && (comparison > 0 || (comparison == 0 && (operator == "<" || operator == ">=")))
	})
	if operator == "<" || operator == "<=" {
		return propertyEntryKeys(entries[start : start+searchOffset])
	}
	return propertyEntryKeys(entries[start+searchOffset : end])
}

func propertyEntryKeys(entries []propertyValueEntry) []string {
	keys := make([]string, len(entries))
	for index, entry := range entries {
		keys[index] = entry.encoded
	}
	return keys
}

func propertyValueFamily(value any) int {
	if _, ok := numericIndexValue(value); ok {
		return 1
	}
	if _, ok := value.(string); ok {
		return 2
	}
	if ordered, ok := value.(IndexOrderValue); ok {
		return ordered.IndexOrderFamily()
	}
	return 0
}

// IndexOrderValue lets higher-level value packages participate in ordered
// property postings without introducing a dependency from graph to Cypher.
// Values from different families are never compared to each other.
type IndexOrderValue interface {
	IndexOrderFamily() int
	CompareIndexOrderValue(any) (int, bool)
}

func CompareIndexValues(left, right any) (int, bool) {
	leftOrdered, leftIsOrdered := left.(IndexOrderValue)
	rightOrdered, rightIsOrdered := right.(IndexOrderValue)
	if leftIsOrdered || rightIsOrdered {
		if !leftIsOrdered || !rightIsOrdered || leftOrdered.IndexOrderFamily() != rightOrdered.IndexOrderFamily() {
			return 0, false
		}
		return leftOrdered.CompareIndexOrderValue(right)
	}
	if a, ok := left.(string); ok {
		b, ok := right.(string)
		if !ok {
			return 0, false
		}
		switch {
		case a < b:
			return -1, true
		case a > b:
			return 1, true
		default:
			return 0, true
		}
	}
	leftInt, leftIntOK := integerIndexValue(left)
	rightInt, rightIntOK := integerIndexValue(right)
	if leftIntOK && rightIntOK {
		switch {
		case leftInt < rightInt:
			return -1, true
		case leftInt > rightInt:
			return 1, true
		default:
			return 0, true
		}
	}
	leftValue, leftOK := numericIndexValue(left)
	rightValue, rightOK := numericIndexValue(right)
	if !leftOK || !rightOK {
		return 0, false
	}
	switch {
	case leftValue < rightValue:
		return -1, true
	case leftValue > rightValue:
		return 1, true
	default:
		return 0, true
	}
}

// integerIndexValue normalizes signed and unsigned integer property values
// without losing precision above 2^53, where float64 can no longer distinguish
// adjacent integers.
func integerIndexValue(value any) (int64, bool) {
	reflected := reflect.ValueOf(value)
	if !reflected.IsValid() {
		return 0, false
	}
	switch reflected.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return reflected.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		unsigned := reflected.Uint()
		if unsigned > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(unsigned), true
	default:
		return 0, false
	}
}

func numericIndexValue(value any) (float64, bool) {
	reflected := reflect.ValueOf(value)
	if !reflected.IsValid() {
		return 0, false
	}
	switch reflected.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(reflected.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(reflected.Uint()), true
	case reflect.Float32, reflect.Float64:
		return reflected.Float(), true
	default:
		return 0, false
	}
}

func IndexComparisonMatches(comparison int, operator string) bool {
	switch operator {
	case "<":
		return comparison < 0
	case "<=":
		return comparison <= 0
	case ">":
		return comparison > 0
	case ">=":
		return comparison >= 0
	default:
		return false
	}
}

// valueKey returns a collision-free canonical byte encoding of a property value suitable as a map key.
func valueKey(v any) []byte { return AppendValue(nil, v) }

// Clone returns an independent deep copy of the current state (a new engine instance). IDs, counters, and indexes are
// preserved so the two engines behave identically thereafter but share no underlying maps or elements.
func (s *InMemoryStorage) Clone() StorageEngine {
	ng := newInMemory()
	for _, id := range s.AllNodeIDs() {
		n := s.GetNode(id)
		if err := ng.AdoptNode(n.ID, n.Labels, n.Props); err != nil {
			panic(fmt.Sprintf("graph: clone node %d failed on already-validated state: %v", n.ID, err))
		}
	}
	for _, id := range s.AllRelIDs() {
		r := s.GetRel(id)
		if err := ng.AdoptRel(r.ID, r.Type, r.Start, r.End, r.Props); err != nil {
			panic(fmt.Sprintf("graph: clone rel %d failed on already-validated state: %v", r.ID, err))
		}
	}
	for id, v := range s.vectors { // deep-copy vectors so rollback snapshots capture them independently
		if err := ng.SetVector(id, v); err != nil {
			panic(fmt.Sprintf("graph: clone vector for node %d failed on already-validated state: %v", id, err))
		}
	}
	if s.nextNodeID > ng.nextNodeID {
		ng.nextNodeID = s.nextNodeID
	}
	if s.nextRelID > ng.nextRelID {
		ng.nextRelID = s.nextRelID
	}
	if len(s.typeOrder) > 0 {
		ng.typeOrder = make(map[string]int, len(s.typeOrder))
		for typ, order := range s.typeOrder {
			ng.typeOrder[typ] = order
		}
		ng.nextTypeID = s.nextTypeID
	}
	return ng
}
