package cypher

import (
	"fmt"
	"sort"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

// matchFrame is one intermediate match: the variable bindings plus the
// concrete nodes/relationships traversed so far (for path construction).
type matchFrame struct {
	r    row
	path []any // alternating node, rel, node, ...
}

// matchPattern expands each input row by matching a path pattern against the
// graph, producing all satisfying frames with concrete paths.
func matchPattern(g *graph.Graph, ctx *EvalCtx, rows []row, pat Pattern) ([]matchFrame, error) {
	cur := make([]matchFrame, 0, len(rows))
	for _, r := range rows {
		cur = append(cur, matchFrame{r: r})
	}
	for i := 0; i < len(pat.Elements); i++ {
		switch e := pat.Elements[i].(type) {
		case NodeElem:
			var err error
			cur, err = expandNode(g, ctx, cur, e)
			if err != nil {
				return nil, err
			}
			if ctx.matchErr != nil {
				return nil, ctx.matchErr
			}
		case RelElem:
			next := pat.Elements[i+1].(NodeElem)
			var err error
			cur, err = expandRel(g, ctx, cur, e, next)
			if err != nil {
				return nil, err
			}
			if ctx.matchErr != nil {
				return nil, ctx.matchErr
			}
			i++ // next node handled inside expandRel
		}
	}
	return cur, nil
}

// nodeIndexProbe extracts a static (label,key,value) equality probe from a node pattern when exactly one
// label and at least one literal property constraint are present. It lets expandNode narrow candidates via
// the secondary index instead of scanning the whole label. Among usable constraints it consults index
// cardinality to probe the most selective one first, so planning benefits directly from the stats. Only
// literal values are usable, since any other expression depends on the per-row bindings.
func nodeIndexProbe(g *graph.Graph, ne NodeElem) (string, string, any, bool) {
	return nodeIndexProbeForRow(g, nil, nil, ne)
}

// nodeIndexProbeForRow is the row-aware form used during execution. Literal
// properties are always eligible; a per-row expression (for example
// {id: row.id} after UNWIND) is also eligible once it has been evaluated.
func nodeIndexProbeForRow(g *graph.Graph, ctx *EvalCtx, r row, ne NodeElem) (string, string, any, bool) {
	if len(ne.Labels) != 1 || len(ne.DynamicLabels) > 0 || len(ne.Props) == 0 {
		return "", "", nil, false
	}
	label := ne.Labels[0]
	keys := make([]string, 0, len(ne.Props))
	for k := range ne.Props {
		value, ok := literalOrRowValue(ctx, r, ne.Props[k])
		if ok && value != nil {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return "", "", nil, false
	}
	sort.Strings(keys) // deterministic tie-break on equal cardinality
	bestKey := keys[0]
	bestValue, _ := literalOrRowValue(ctx, r, ne.Props[bestKey])
	bestCount := g.PropPointCount(label, bestKey, bestValue)
	for _, k := range keys[1:] {
		value, _ := literalOrRowValue(ctx, r, ne.Props[k])
		if c := g.PropPointCount(label, k, value); c < bestCount {
			bestKey, bestCount, bestValue = k, c, value
		}
	}
	return label, bestKey, bestValue, true
}

func literalOrRowValue(ctx *EvalCtx, r row, expr Expr) (any, bool) {
	if lit, ok := expr.(LitExpr); ok {
		return lit.Val, lit.Val != nil
	}
	if ctx == nil {
		return nil, false
	}
	v, err := evalExpr(r, ctx, expr)
	return v, err == nil && v != nil
}

func expandNode(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, ne NodeElem) ([]matchFrame, error) {
	var out []matchFrame
	for _, fr := range frames {
		if bound, ok := fr.r[ne.Var]; ok && ne.Var != "" {
			n, isNode := bound.(*graph.Node)
			if isNode && nodeMatches(n, ne, fr.r, ctx) {
				fr.path = append(fr.path, n)
				out = append(out, fr)
			}
			continue
		}
		var ids []uint64
		if label, key, value, ok := nodeIndexProbeForRow(g, ctx, fr.r, ne); ok { // implies exactly one label
			// A point lookup narrows candidates via the secondary index; nodeMatches below still verifies
			// every constraint. An empty result is not proof of no match — value equality can coerce across
			// numeric types while index keys are exact — so fall back to scanning that single label.
			if cand := g.NodeIDsByLabelProp(label, key, value); len(cand) > 0 {
				ids = cand
			} else {
				ids = g.NodesByLabel(label)
			}
		} else if len(ne.Labels) == 1 && len(ne.DynamicLabels) == 0 {
			ids = g.NodesByLabel(ne.Labels[0])
		} else {
			all := g.Nodes()
			ids = make([]uint64, len(all))
			for j, n := range all {
				ids[j] = n.ID
			}
		}
		for _, id := range ids {
			if err := ctx.checkCancelled(); err != nil {
				return nil, err
			}
			n := g.Node(id)
			if !nodeMatches(n, ne, fr.r, ctx) {
				continue
			}
			nr := cloneRow(fr.r)
			if ne.Var != "" {
				nr[ne.Var] = n
			}
			path := append(append([]any(nil), fr.path...), n)
			out = append(out, matchFrame{r: nr, path: path})
		}
	}
	return out, nil
}

func expandRel(g *graph.Graph, ctx *EvalCtx, frames []matchFrame, re RelElem, next NodeElem) ([]matchFrame, error) {
	var out []matchFrame
	for _, fr := range frames {
		// The current node is the last element of the concrete path (works
		// for both named and anonymous node patterns).
		pv, ok := fr.path[len(fr.path)-1].(*graph.Node)
		if !ok {
			continue
		}
		// Handle variable-length relationships.
		if re.VarLength {
			frames, err := expandVarLength(g, ctx, fr, pv, re, next)
			if err != nil {
				return nil, err
			}
			out = append(out, frames...)
			continue
		}
		var dir graph.Direction
		switch re.Dir {
		case DirOutgoing:
			dir = graph.Outgoing
		case DirIncoming:
			dir = graph.Incoming
		default:
			dir = graph.Either
		}
		for _, rel := range g.Neighbors(pv.ID, dir, relTypes(re)) {
			if err := ctx.checkCancelled(); err != nil {
				return nil, err
			}
			if !orientationOk(rel, pv.ID, re.Dir) {
				continue
			}
			// A relationship may appear only once within a single path.
			if relUsed(fr.path, rel.ID) {
				continue
			}
			// An already-bound relationship variable acts as a filter: only the
			// specific bound relationship satisfies the pattern element.
			if brv, rok := fr.r[re.Var]; rok && re.Var != "" {
				if brel, isRel := brv.(*graph.Relationship); isRel && rel.ID != brel.ID {
					continue
				}
			}
			if !relMatches(rel, re, fr.r, ctx) {
				continue
			}
			other := rel.End
			if other == pv.ID {
				other = rel.Start
			}
			on := g.Node(other)
			if on == nil || !nodeMatches(on, next, fr.r, ctx) {
				continue
			}
			if bn, bound := fr.r[next.Var]; bound && next.Var != "" {
				if bn.(*graph.Node) != on {
					continue
				}
			}
			nr := cloneRow(fr.r)
			if re.Var != "" {
				nr[re.Var] = rel
			}
			if next.Var != "" {
				nr[next.Var] = on
			}
			path := append(append([]any(nil), fr.path...), rel, on)
			out = append(out, matchFrame{r: nr, path: path})
		}
	}
	return out, nil
}

// expandVarLength matches a variable-length relationship [*min..max] between
// the previous node and a next node matching `next`. A breadth-first walk
// avoids infinite loops on cyclic graphs (each hop extends distinct paths).
// relUsed reports whether a relationship with the given id already appears in
// the concrete path (relationship uniqueness within a single path).
func relUsed(path []any, relID uint64) bool {
	for _, el := range path {
		if r, ok := el.(*graph.Relationship); ok && r.ID == relID {
			return true
		}
	}
	return false
}

func expandVarLength(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, re RelElem, next NodeElem) ([]matchFrame, error) {
	minH, maxH := re.MinHops, re.MaxHops
	if minH < 0 {
		minH = 1 // bare * (or *..n) matches one or more
	}
	if maxH < 0 {
		maxH = -1 // unbounded
	}
	var out []matchFrame
	// A bound list of relationships drives the traversal: follow exactly those
	// relationships, in order (Neo4j's [rels*] construct).
	if re.Var != "" {
		if lst, isList := fr.r[re.Var].([]any); isList {
			return expandVarLengthFromList(g, ctx, fr, start, re, next, lst)
		}
	}
	// BFS. Neo4j variable-length traversal never reuses a relationship
	// (which bounds the search and terminates on cycles while still allowing
	// node revisits). We track visited relationship IDs per path, seeded with
	// every relationship already present earlier in the concrete path so that a
	// later segment cannot reuse one bound by an earlier segment.
	type state struct {
		node  *graph.Node
		rels  []*graph.Relationship
		nodes []*graph.Node
		seen  map[uint64]bool
	}
	seed := make(map[uint64]bool)
	for _, el := range fr.path {
		if r, ok := el.(*graph.Relationship); ok {
			seed[r.ID] = true
		}
	}
	queue := []state{{node: start, seen: seed}}
	for len(queue) > 0 {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		cur := queue[0]
		queue = queue[1:]
		h := len(cur.rels)
		if h >= minH && nodeMatches(cur.node, next, fr.r, ctx) {
			// If the end node variable is already bound, the path must end there.
			endOk := true
			if bn, bound := fr.r[next.Var]; bound && next.Var != "" {
				if bn.(*graph.Node) != cur.node {
					endOk = false
				}
			}
			if endOk {
				// The start node is already the tail of fr.path; extend with
				// rel+node per hop.
				ext := make(PathValue, 0, 2*h)
				for i := range cur.rels {
					ext = append(ext, cur.rels[i], cur.nodes[i])
				}
				pval := append(append(PathValue(nil), fr.path...), ext...)
				nr := cloneRow(fr.r)
				if re.Var != "" {
					// A variable-length relationship variable binds to a list
					// of the relationships in the segment.
					rels := make([]any, len(cur.rels))
					for i := range cur.rels {
						rels[i] = cur.rels[i]
					}
					nr[re.Var] = rels
				}
				if next.Var != "" {
					nr[next.Var] = cur.node
				}
				out = append(out, matchFrame{r: nr, path: pval})
			}
		}
		if maxH >= 0 && h >= maxH {
			continue
		}
		var dir graph.Direction
		switch re.Dir {
		case DirOutgoing:
			dir = graph.Outgoing
		case DirIncoming:
			dir = graph.Incoming
		default:
			dir = graph.Either
		}
		for _, rel := range g.Neighbors(cur.node.ID, dir, relTypes(re)) {
			if err := ctx.checkCancelled(); err != nil {
				return nil, err
			}
			if cur.seen[rel.ID] {
				continue // relationship already used in this path
			}
			if !orientationOk(rel, cur.node.ID, re.Dir) {
				continue
			}
			if !relMatches(rel, re, fr.r, ctx) {
				continue
			}
			other := rel.End
			if other == cur.node.ID {
				other = rel.Start
			}
			on := g.Node(other)
			if on == nil {
				continue
			}
			nrels := append(append([]*graph.Relationship(nil), cur.rels...), rel)
			nnodes := append(append([]*graph.Node(nil), cur.nodes...), on)
			nseen := make(map[uint64]bool, len(cur.seen)+1)
			for id := range cur.seen {
				nseen[id] = true
			}
			nseen[rel.ID] = true
			queue = append(queue, state{node: on, rels: nrels, nodes: nnodes, seen: nseen})
		}
	}
	return out, nil
}

// expandVarLengthFromList follows an explicit, already-bound list of relationships in order (Neo4j's [rels*] construct) and
// returns the single matching frame when the walk is valid and the terminal node matches. It never reuses a relationship from the
// bound list out of order, so at most one frame can result.
func expandVarLengthFromList(g *graph.Graph, ctx *EvalCtx, fr matchFrame, start *graph.Node, re RelElem, next NodeElem, lst []any) ([]matchFrame, error) {
	var out []matchFrame
	cur := start
	extR := make([]*graph.Relationship, 0, len(lst))
	extN := make([]*graph.Node, 0, len(lst))
	ok := true
	for _, item := range lst {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		rel, isRel := item.(*graph.Relationship)
		if !isRel || !orientationOk(rel, cur.ID, re.Dir) {
			ok = false
			break
		}
		other := rel.End
		if other == cur.ID {
			other = rel.Start
		}
		on := g.Node(other)
		if on == nil {
			ok = false
			break
		}
		extR = append(extR, rel)
		extN = append(extN, on)
		cur = on
	}
	if !ok || !nodeMatches(cur, next, fr.r, ctx) {
		return out, nil
	}
	endOk := true
	if bn, bound := fr.r[next.Var]; bound && next.Var != "" {
		if bn.(*graph.Node) != cur {
			endOk = false
		}
	}
	if !endOk {
		return out, nil
	}
	pval := make([]any, 0, len(fr.path)+2*len(extR))
	pval = append(pval, fr.path...)
	for i := range extR {
		pval = append(pval, extR[i], extN[i])
	}
	nr := cloneRow(fr.r)
	if next.Var != "" {
		nr[next.Var] = cur
	}
	out = append(out, matchFrame{r: nr, path: pval})
	return out, nil
}
func relTypes(re RelElem) string {
	// Neighbors takes a single type filter; when multiple types are listed we
	// must filter later in relMatches, so pass empty here.
	if len(re.Types) == 1 && len(re.DynamicTypes) == 0 {
		return re.Types[0]
	}
	return ""
}

func orientationOk(rel *graph.Relationship, from uint64, dir Direction) bool {
	switch dir {
	case DirOutgoing:
		return rel.Start == from
	case DirIncoming:
		return rel.End == from
	default:
		return true
	}
}

func nodeMatches(n *graph.Node, ne NodeElem, r row, ctx *EvalCtx) bool {
	labels := append([]string(nil), ne.Labels...)
	dynamic, err := evalDynamicLabels(r, ctx, ne.DynamicLabels)
	if err != nil {
		ctx.recordMatchError(err)
		return false
	}
	labels = append(labels, dynamic...)
	for _, want := range labels {
		found := false
		for _, have := range n.Labels {
			if have == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for k, e := range ne.Props {
		want, err := evalExpr(r, ctx, e)
		if err != nil || want == nil {
			return false
		}
		have, ok := n.Props[k]
		if !ok || !valuesEqual(have, want) {
			return false
		}
	}
	return true
}

func relMatches(r *graph.Relationship, re RelElem, row row, ctx *EvalCtx) bool {
	types := append([]string(nil), re.Types...)
	dynamic, err := evalDynamicTokens(row, ctx, re.DynamicTypes)
	if err != nil {
		ctx.recordMatchError(err)
		return false
	}
	// A dynamic relationship type expression may evaluate to a list. Neo4j
	// treats a single-item list as that type and a multi-item list as an
	// unsatisfiable conjunction: a relationship has exactly one type.
	if len(re.DynamicTypes) > 0 && len(dynamic) != 1 {
		return false
	}
	types = append(types, dynamic...)
	if len(types) > 0 {
		ok := false
		for _, t := range types {
			if r.Type == t {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	for k, e := range re.Props {
		want, err := evalExpr(row, ctx, e)
		if err != nil || want == nil {
			return false
		}
		have, ok := r.Props[k]
		if !ok || !valuesEqual(have, want) {
			return false
		}
	}
	return true
}

func evalDynamicTokens(r row, ctx *EvalCtx, exprs []Expr) ([]string, error) {
	values := make([]string, 0, len(exprs))
	for _, expr := range exprs {
		value, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		switch token := value.(type) {
		case string:
			if token == "" {
				return nil, fmt.Errorf("cypher: dynamic token must evaluate to a non-empty string")
			}
			values = append(values, token)
		case []any:
			for _, item := range token {
				name, ok := item.(string)
				if !ok || name == "" {
					return nil, fmt.Errorf("cypher: dynamic relationship type must evaluate to strings")
				}
				values = append(values, name)
			}
		case []string:
			for _, name := range token {
				if name == "" {
					return nil, fmt.Errorf("cypher: dynamic relationship type must evaluate to strings")
				}
				values = append(values, name)
			}
		default:
			return nil, fmt.Errorf("cypher: dynamic relationship type must evaluate to a string or list of strings")
		}
	}
	return values, nil
}

func evalDynamicLabels(r row, ctx *EvalCtx, exprs []Expr) ([]string, error) {
	labels := make([]string, 0, len(exprs))
	for _, expr := range exprs {
		value, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		switch values := value.(type) {
		case string:
			if values == "" {
				return nil, fmt.Errorf("cypher: dynamic label must evaluate to a non-empty string")
			}
			labels = append(labels, values)
		case []any:
			for _, item := range values {
				label, ok := item.(string)
				if !ok || label == "" {
					return nil, fmt.Errorf("cypher: dynamic label must evaluate to strings")
				}
				labels = append(labels, label)
			}
		case []string:
			for _, label := range values {
				if label == "" {
					return nil, fmt.Errorf("cypher: dynamic label must evaluate to strings")
				}
				labels = append(labels, label)
			}
		default:
			return nil, fmt.Errorf("cypher: dynamic label must evaluate to a string or list of strings")
		}
	}
	return labels, nil
}

func cloneRow(r row) row {
	nr := make(row, len(r)+1)
	for k, v := range r {
		nr[k] = v
	}
	return nr
}
