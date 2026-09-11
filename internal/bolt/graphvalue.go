package bolt

// The Cypher executor renders graph entities in result rows as display maps and lists
// rather than raw entity pointers: a node is {"id","labels","properties"}, a relationship
// is {"id","start","end","type","properties"}, and a path is an alternating list of those.
// To hand standard neo4j drivers proper NODE/RELATIONSHIP/PATH values (not generic maps),
// the Bolt encoder recognizes these shapes and re-emits them as the corresponding PackStream
// structs ('N', 'R'/'r', 'P'). These helpers implement that recognition + reconstruction.

func isStringList(v any) bool {
	switch l := v.(type) {
	case []string:
		return true
	case []any:
		for _, e := range l {
			if _, ok := e.(string); !ok {
				return false
			}
		}
		return true
	}
	return false
}

// packLabelList packs a label list that may arrive as either []string or []any.
func packLabelList(p *Packer, v any) {
	switch l := v.(type) {
	case []string:
		p.PackListStart(len(l))
		for _, s := range l {
			p.PackString(s)
		}
	case []any:
		p.PackListStart(len(l))
		for _, e := range l {
			if str, ok := e.(string); ok {
				p.PackString(str)
			}
		}
	default:
		p.PackListStart(0)
	}
}

func isRenderedNode(m map[string]any) bool {
	if _, ok := m["id"].(int64); !ok {
		return false
	}
	if !isStringList(m["labels"]) {
		return false
	}
	_, ok := m["properties"].(map[string]any)
	return ok
}

func isRenderedRel(m map[string]any) bool {
	for _, k := range []string{"id", "start", "end"} {
		if _, ok := m[k].(int64); !ok {
			return false
		}
	}
	if _, ok := m["type"].(string); !ok {
		return false
	}
	_, ok := m["properties"].(map[string]any)
	return ok
}

// isRenderedPath reports whether elems is the engine's rendered path form: an odd-length,
// non-empty list whose even positions are node maps and odd positions are relationship maps.
func isRenderedPath(elems []any) bool {
	if len(elems) == 0 || len(elems)%2 == 0 {
		return false
	}
	m, ok := elems[0].(map[string]any)
	if !ok || !isRenderedNode(m) {
		return false
	}
	for i := 1; i < len(elems); i++ {
		rm, ok := elems[i].(map[string]any)
		if !ok {
			return false
		}
		wantRel := i%2 == 1
		if wantRel != isRenderedRel(rm) {
			return false
		}
	}
	return true
}

// encodeGraphValue encodes v if it is a rendered graph value (node/rel/path map or list),
// returning true. It handles both raw entities and the engine's display renderings so the
// encoder works regardless of which form arrives in a result row.
func encodeGraphValue(p *Packer, v any) bool {
	switch x := v.(type) {
	case map[string]any:
		if isRenderedNode(x) {
			p.PackStructStart(tagNode, 3)
			p.PackInt(x["id"].(int64))
			packLabelList(p, x["labels"])
			encodeProps(p, x["properties"].(map[string]any))
			return true
		}
		if isRenderedRel(x) {
			p.PackStructStart(tagRelationship, 5)
			p.PackInt(x["id"].(int64))
			p.PackInt(x["start"].(int64))
			p.PackInt(x["end"].(int64))
			p.PackString(x["type"].(string))
			encodeProps(p, x["properties"].(map[string]any))
			return true
		}
	case []any:
		if isRenderedPath(x) {
			encodeRenderedPath(p, x)
			return true
		}
	}
	return false
}

// encodeRelNode emits the relationship form used INSIDE a path (tag 'r'): [id, type, props].
func encodeRelNode(p *Packer, m map[string]any) {
	p.PackStructStart('r', 3)
	p.PackInt(m["id"].(int64))
	p.PackString(m["type"].(string))
	encodeProps(p, m["properties"].(map[string]any))
}

// encodeRenderedPath reconstructs a Bolt PATH from the engine's alternating node/rel list:
// [nodes:'N' (deduped in order), rnodes:'r' (deduped in order), indexes:even-length pairs].
func encodeRenderedPath(p *Packer, elems []any) {
	// Collect ordered, deduplicated nodes and relationships by their rendered id.
	var nodeList []map[string]any
	nodePos := map[int64]int{}
	var relList []map[string]any
	relPos := map[int64]int{}

	for i := 0; i < len(elems); i++ {
		m := elems[i].(map[string]any)
		if isRenderedNode(m) {
			id := m["id"].(int64)
			if pos, ok := nodePos[id]; !ok {
				nodePos[id] = len(nodeList)
				nodeList = append(nodeList, m)
				_ = pos
			}
		} else {
			id := m["id"].(int64)
			if _, ok := relPos[id]; !ok {
				relPos[id] = len(relList)
				relList = append(relList, m)
			}
		}
	}

	p.PackStructStart(tagPath, 3)
	// nodes
	p.PackListStart(len(nodeList))
	for _, n := range nodeList {
		p.PackStructStart(tagNode, 3)
		p.PackInt(n["id"].(int64))
		packLabelList(p, n["labels"])
		encodeProps(p, n["properties"].(map[string]any))
	}
	// rnodes (tag 'r')
	p.PackListStart(len(relList))
	for _, r := range relList {
		encodeRelNode(p, r)
	}
	// indexes: for each hop [signedRelIndex(1-based), nextNodeIndex]
	steps := make([]int64, 0, len(relList)*2)
	for i := 0; i+1 < len(elems); i += 2 {
		cur := elems[i].(map[string]any)["id"].(int64)
		rm := elems[i+1].(map[string]any)
		rID := rm["id"].(int64)
		next := elems[i+2].(map[string]any)["id"].(int64)
		idx := int64(relPos[rID]) + 1 // 1-based index into the rel list
		start, end := rm["start"].(int64), rm["end"].(int64)
		if start == cur && end == next {
			steps = append(steps, idx) // natural direction: start->end
		} else if end == cur && start == next {
			steps = append(steps, -idx) // reversed: end->start
		} else {
			steps = append(steps, idx)
		}
		steps = append(steps, int64(nodePos[next]))
	}
	p.PackListStart(len(steps))
	for _, s := range steps {
		p.PackInt(s)
	}
}
