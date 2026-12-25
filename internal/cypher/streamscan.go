package cypher

import (
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// streamFullScanAggregate is a streaming fast path for full-scan aggregations of the form:
//
//	MATCH <startNode>-[rel]-><endNode> RETURN <aggregate>, ...
//
// where every projection item is a single top-level aggregate (so there are no group keys — exactly one output group).
// Instead of materializing every matched relationship row in memory (which would be O(edges) and infeasible at billions of
// edges), it walks the graph once, folding each matching edge into a running aggregate. It returns ok=false for any query
// that does not match this exact shape, letting the caller fall back to the normal batch executor — which keeps results
// identical on small graphs (the openCypher TCK) while making 1B-edge scans memory-bounded here.
func streamFullScanAggregate(g *graph.Graph, q *Query, p Params) (*Result, bool, error) {
	// This path bypasses the row matcher. Never use it when authenticated
	// visibility filtering is installed; MATCH must evaluate the policy for
	// each endpoint and relationship before aggregating.
	if _, filtered := p[EntityAccessFilterParam]; filtered {
		return nil, false, nil
	}
	rc, n0, re, n2, dir, ok := detectStreamShape(q)
	if !ok {
		return nil, false, nil
	}

	ctx := NewEvalCtx(g, p)

	nItems := len(rc.Projection.Items)
	calls := make([]*CallExpr, nItems)
	accs := make([]*aggAccum, nItems)
	isPlainCount := make([]bool, nItems) // count(*) / count(x): tally only, no retained values (O(1) memory at scale)
	plainCnt := make([]int64, nItems)
	for i, item := range rc.Projection.Items {
		// detectStreamShape guarantees each projection expression is a top-level
		// aggregate CallExpr, so no per-item fallback is needed here.
		call := item.Expr.(CallExpr)
		calls[i] = &call
		accs[i] = &aggAccum{rows: 0}
		isPlainCount[i] = call.Name == "count" && !call.Distinct && (call.Star || len(call.Args) == 1)
	}

	feedEdge := func(r row) error {
		for i := range calls {
			call := calls[i]
			if isPlainCount[i] {
				if call.Star || len(call.Args) == 0 {
					plainCnt[i]++ // count(*)
					continue
				}
				av, err := evalExpr(r, ctx, call.Args[0])
				if err != nil {
					return err
				}
				if av != nil {
					plainCnt[i]++ // count(x): tally non-null without retaining the value
				}
				continue
			}
			accs[i].rows++
			if call.Star || len(call.Args) == 0 {
				continue
			}
			av, err := evalExpr(r, ctx, call.Args[0])
			if err != nil {
				return err
			}
			if av != nil {
				accs[i].values = append(accs[i].values, av)
			}
		}
		return nil
	}

	// Enumerate edges without materializing a Node struct per node (infeasible at billion scale). Endpoint nodes are dereferenced only when
	// the projection binds or constrains them — the common aggregate-over-edges shape binds neither.
	needStart := n0.Var != ""
	nameRel := re.Var != ""
	nameEnd := n2.Var != ""
	needEndCheck := len(n2.Labels) > 0 || len(n2.DynamicLabels) > 0 || n2.Props != nil
	allPlainCount := true
	for _, pc := range isPlainCount {
		if !pc {
			allPlainCount = false
			break
		}
	}
	fast := dir == graph.Outgoing && !needStart && !nameEnd && !needEndCheck && re.Props == nil && len(re.Types) <= 1 && len(re.DynamicTypes) == 0 && allPlainCount
	// Fastest path: a single plain count of outgoing edges (optionally of one type) whose argument is the edge itself — reduce to an O(E)
	// counter with no per-edge callback, row lookup, or Relationship materialization. Valid because in this shape every matched edge binds
	// the relationship non-null, so count(*) / count(<relvar>) equals the number of matching edges.
	if nItems == 1 && fast {
		call := calls[0]
		isEdgeCount := call.Star || countArgIsRelVar(call, re.Var)
		if isEdgeCount {
			wantType := ""
			if len(re.Types) == 1 {
				wantType = re.Types[0]
			}
			_, cancellable := p["__gql.cancel"]
			if d := g.DenseEngine(); d != nil && !cancellable {
				return &Result{Columns: []string{colName(rc.Projection.Items[0])}, Rows: [][]any{{int64(d.CountOutgoing(wantType))}}}, true, nil
			}
		}
	}
	r := make(row) // one scratch row reused across edges (no per-edge allocation at billion scale).
	var scanErr error
	done := false
	if d := g.DenseEngine(); fast && d != nil {
		wantType := ""
		if len(re.Types) == 1 {
			wantType = re.Types[0]
		}
		rel := &graph.Relationship{} // reused across edges (safe: only plain counts run here, retaining nothing).
		d.ForEachOutgoingEdge(func(edgeID, start, end uint64, typ string) bool {
			if err := ctx.checkCancelled(); err != nil {
				scanErr = err
				return false
			}
			if wantType != "" && typ != wantType {
				return true // skip non-matching type without touching the reused rel
			}
			rel.ID, rel.Start, rel.End, rel.Type = edgeID, start, end, typ
			if nameRel {
				r[re.Var] = rel
			}
			if err := feedEdge(r); err != nil {
				scanErr = err // stop iteration; reported below
				return false
			}
			return true
		})
		done = true
	}
	if !done {
		g.ForEachNodeID(func(sid uint64) bool {
			if err := ctx.checkCancelled(); err != nil {
				scanErr = err
				return false
			}
			if needStart {
				r[n0.Var] = g.Node(sid)
			}
			for _, rel := range g.Neighbors(sid, dir, "") {
				if err := ctx.checkCancelled(); err != nil {
					scanErr = err
					return false
				}
				if !orientationOk(rel, sid, re.Dir) {
					continue
				}
				if nameRel {
					r[re.Var] = rel
				}
				endID := rel.End
				if re.Dir == DirIncoming {
					endID = rel.Start
				}
				endNode := g.Node(endID)
				if endNode == nil {
					continue
				}
				if nameEnd {
					r[n2.Var] = endNode
				}
				if !relMatches(rel, re, r, ctx) || (needEndCheck && !nodeMatches(endNode, n2, r, ctx)) {
					continue
				}
				if err := feedEdge(r); err != nil {
					scanErr = err // stop iteration; reported below
					return false
				}
			}
			return true
		})
	}

	if scanErr != nil {
		// The fast path has already evaluated expressions for this query.
		// Report it as handled so the executor does not retry the same UDFs,
		// errors, or cancellation checks through the general matcher.
		return nil, true, scanErr
	}
	cols := make([]string, 0, nItems)
	for _, item := range rc.Projection.Items {
		cols = append(cols, colName(item))
	}
	vals := make([]any, nItems)
	for i := range calls {
		var v any
		if isPlainCount[i] {
			v = int64(plainCnt[i]) // O(1)-memory tally; matches computeAggregate's len(values) for plain count.
		} else {
			c, err := computeAggregate(ctx, calls[i], accs[i])
			if err != nil {
				return nil, true, err
			}
			v = c
		}
		vals[i] = render(v)
	}
	// A single-group aggregate always yields exactly one row (even with zero matches), matching Cypher semantics.
	return &Result{Columns: cols, Rows: [][]any{vals}}, true, nil
}

// detectStreamShape reports whether q is exactly the full-scan aggregate form this scanner streams — MATCH (start)-[rel]->(end) RETURN
// <pure aggregates> with an unambiguous, non-variable-length relationship and an unconstrained start node — and returns the decomposed
// components the streaming loop needs. ok=false means defer to the batch executor; results stay identical because only this exact shape is
// streamed here (which is what keeps 1B-edge scans memory-bounded without changing small-graph output).
func detectStreamShape(q *Query) (rc ReturnClause, n0 NodeElem, re RelElem, n2 NodeElem, dir graph.Direction, ok bool) {
	if q == nil || q.Union != nil || len(q.Clauses) != 2 {
		return rc, n0, re, n2, dir, false
	}
	mc, okM := q.Clauses[0].(MatchClause)
	rc, okR := q.Clauses[1].(ReturnClause)
	if !okM || !okR || mc.Optional || mc.RepeatableElements || mc.Where != nil || mc.Search != nil || len(mc.PlannerHints) != 0 || len(mc.Patterns) != 1 {
		return rc, n0, re, n2, dir, false
	}
	pat := mc.Patterns[0]
	if len(pat.Elements) != 3 || pat.PathVar != "" || pat.PathMode != "" || pat.PathSelector != "" || pat.PathSelectorCount != 0 || pat.PathSelectorCountExpr != nil || pat.SubpathVar != "" || pat.Quantified != nil || pat.Prefix != nil || pat.Where != nil {
		return rc, n0, re, n2, dir, false
	}
	n0, okA := pat.Elements[0].(NodeElem)
	re, okRel := pat.Elements[1].(RelElem)
	n2, okB := pat.Elements[2].(NodeElem)
	if !okA || !okRel || !okB {
		return rc, n0, re, n2, dir, false
	}
	// The start node must be an unconstrained full-scan (no labels, no property predicates); the relationship must not be variable-length;
	// and direction must be unambiguous so each edge has a single well-defined end node. End-node constraints are applied per edge during
	// the stream.
	if len(n0.Labels) != 0 || len(n0.DynamicLabels) != 0 || n0.LabelExpr != nil || n0.Props != nil || n0.Where != nil || re.VarLength || re.Dir == DirEither || re.Where != nil {
		return rc, n0, re, n2, dir, false
	}
	if n2.Where != nil || n2.LabelExpr != nil {
		return rc, n0, re, n2, dir, false
	}
	// A same-variable start/end endpoint ((n)-[r]->(n)) constrains the edge to a self-loop (start == end). The full-scan below cannot express
	// that identity predicate, so defer such patterns to the general matcher.
	if n0.Var != "" && n2.Var == n0.Var {
		return rc, n0, re, n2, dir, false
	}
	// Every projection item must be a single top-level aggregate -> one group, no keys.
	projection := rc.Projection
	if projection.Distinct || projection.GroupBySet || projection.GroupByAll || len(projection.GroupBy) != 0 || projection.Order != nil || projection.Skip != nil || projection.Limit != nil || projection.Where != nil || !isPureAggregate(projection) {
		return rc, n0, re, n2, dir, false
	}
	switch re.Dir {
	case DirOutgoing:
		dir = graph.Outgoing
	case DirIncoming:
		dir = graph.Incoming
	default:
		return rc, n0, re, n2, dir, false
	}
	return rc, n0, re, n2, dir, true
}

// isPureAggregate reports whether every projection item is a single top-level aggregate call — i.e., the projection has no
// group keys and produces exactly one output group.
func isPureAggregate(proj Projection) bool {
	for _, item := range proj.Items {
		if !isTopLevelAggregate(item.Expr) {
			return false
		}
	}
	return true
}

// countArgIsRelVar reports whether an aggregate call's single argument is exactly a reference to varName — i.e. it counts that variable, as in count(rel) or count(n). An empty varName never matches.
func countArgIsRelVar(call *CallExpr, varName string) bool {
	if varName == "" || len(call.Args) != 1 {
		return false
	}
	ve, ok := call.Args[0].(VarExpr)
	return ok && ve.Name == varName
}
