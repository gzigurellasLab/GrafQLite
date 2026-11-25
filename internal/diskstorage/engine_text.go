package diskstorage

// textPostings maps an anchored or contains gram to sorted entity IDs. It is a
// derived cache, rebuilt from the single-file graph records and invalidated on
// every graph mutation.
type textPostings map[string][]uint64

func (e *DiskStorageEngine) NodeIDsByLabelPropText(label, key, operator, needle string) []uint64 {
	ids, _ := e.NodeIDsByLabelPropTextWithWork(label, key, operator, needle)
	return ids
}

// NodeIDsByLabelPropTextWithWork returns the candidate IDs and the number of
// posting-key reads, posting IDs copied, and posting comparisons performed.
// The latter is used as the Disk backend's measured local PROFILE work.
func (e *DiskStorageEngine) NodeIDsByLabelPropTextWithWork(label, key, operator, needle string) ([]uint64, int64) {
	e.derivedIndexMu.Lock()
	defer e.derivedIndexMu.Unlock()
	if e.textNodes == nil {
		e.textNodes = make(map[string]textPostings)
	}
	indexKey := rangeIndexKey(label, key)
	postings, built := e.textNodes[indexKey]
	if !built {
		postings = make(textPostings)
		for _, id := range e.ScanNodesByLabel(label) {
			if node := e.GetNode(id); node != nil {
				if value, ok := node.Props[key].(string); ok {
					addTextPostings(postings, value, id)
				}
			}
		}
		e.textNodes[indexKey] = postings
	}
	return textPostingCandidatesWithWork(postings, operator, needle)
}

func (e *DiskStorageEngine) RelIDsByTypePropText(typ, key, operator, needle string) []uint64 {
	ids, _ := e.RelIDsByTypePropTextWithWork(typ, key, operator, needle)
	return ids
}

func (e *DiskStorageEngine) RelIDsByTypePropTextWithWork(typ, key, operator, needle string) ([]uint64, int64) {
	e.derivedIndexMu.Lock()
	defer e.derivedIndexMu.Unlock()
	if e.textRels == nil {
		e.textRels = make(map[string]textPostings)
	}
	indexKey := rangeIndexKey(typ, key)
	postings, built := e.textRels[indexKey]
	if !built {
		postings = make(textPostings)
		for _, id := range e.ScanRelsByType(typ) {
			if relationship := e.GetRel(id); relationship != nil {
				if value, ok := relationship.Props[key].(string); ok {
					addTextPostings(postings, value, id)
				}
			}
		}
		e.textRels[indexKey] = postings
	}
	return textPostingCandidatesWithWork(postings, operator, needle)
}

func addTextPostings(postings textPostings, value string, id uint64) {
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

func textPostingCandidates(postings textPostings, operator, needle string) []uint64 {
	ids, _ := textPostingCandidatesWithWork(postings, operator, needle)
	return ids
}

func textPostingCandidatesWithWork(postings textPostings, operator, needle string) ([]uint64, int64) {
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
	work := int64(len(keys)) // one posting-key lookup for each query gram
	// Begin with the rarest posting to minimize the intersection work.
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
		candidates, comparisons = intersectSortedTextPostingsWithWork(candidates, postings[key])
		work += comparisons
		if len(candidates) == 0 {
			return nil, work
		}
	}
	return candidates, work
}

func intersectSortedTextPostings(left, right []uint64) []uint64 {
	result, _ := intersectSortedTextPostingsWithWork(left, right)
	return result
}

func intersectSortedTextPostingsWithWork(left, right []uint64) ([]uint64, int64) {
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
