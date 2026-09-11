package cypher

import (
	"fmt"
	"time"

	"graphdb/internal/graph"
)

// Result is the outcome of a query: columns plus rendered rows.
type Result struct {
	Columns []string
	Rows    [][]any
}

// RowCount returns the number of rows.
func (r *Result) RowCount() int { return len(r.Rows) }

// HasCreate reports whether the query mutates the graph.
func HasCreate(q *Query) bool { return HasWrite(q) }

// HasWrite reports whether any clause mutates the graph. A call to a registered write-mode
// procedure also counts as a write, so such calls execute against an atomic working copy that
// commits only on success (matching Neo4j's transactional CALL semantics).
func HasWrite(q *Query) bool {
	for _, c := range q.Clauses {
		switch cc := c.(type) {
		case CreateClause, MergeClause, SetClause, RemoveClause, DeleteClause, ForeachClause:
			return true
		case CallClause:
			if procedureIsWrite(cc.Proc) {
				return true
			}
		}
	}
	return q.Union != nil && HasWrite(q.Union)
}

// Exec runs a parsed query against the graph g without parameters.
func Exec(g *graph.Graph, q *Query) (*Result, error) { return ExecParams(g, q, nil) }

// ExecParams runs a parsed query against g with parameters. Write queries
// execute atomically against a clone, so a failure leaves g unchanged.
func ExecParams(g *graph.Graph, q *Query, p Params) (*Result, error) {
	if err := AnalyzeQuery(q); err != nil {
		return nil, err
	}
	// Streaming full-scan aggregate fast path: for a single unanchored relationship MATCH followed by a pure-aggregate
	// RETURN (no group keys), stream every matching edge into one aggregate group instead of materializing all rows in
	// memory. This keeps intermediate memory O(1) so a billion-edge scan stays feasible and avoids any temp-table blowup.
	if res, ok, serr := streamFullScanAggregate(g, q, p); ok {
		return res, serr
	}
	target := g
	if HasWrite(q) {
		target = graph.Clone(g)
	}
	res, err := execOn(target, optimizeQuery(target, q), p)
	if err != nil {
		return nil, err
	}
	if target != g {
		graph.ReplaceInto(g, target)
	}
	return res, nil
}

func execOn(g *graph.Graph, q *Query, p Params) (*Result, error) {
	res, err := execClauses(g, q.Clauses, p)
	if err != nil {
		return nil, err
	}
	if q.Union != nil {
		right, err := execOn(g, q.Union, p)
		if err != nil {
			return nil, err
		}
		res, err = mergeUnion(res, right, q.UnionAll)
		if err != nil {
			return nil, err
		}
	}
	return res, nil
}

func mergeUnion(left, right *Result, all bool) (*Result, error) {
	if len(left.Columns) != len(right.Columns) {
		return nil, fmt.Errorf("cypher: UNION queries must return the same number of columns")
	}
	for i := range left.Columns {
		if left.Columns[i] != right.Columns[i] {
			return nil, fmt.Errorf("cypher: UNION queries must return the same column names")
		}
	}
	res := &Result{Columns: left.Columns}
	seen := map[string]bool{}
	for _, r := range left.Rows {
		key := sortKeysString(r)
		if !all {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		res.Rows = append(res.Rows, r)
	}
	for _, r := range right.Rows {
		key := sortKeysString(r)
		if !all {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		res.Rows = append(res.Rows, r)
	}
	return res, nil
}

func execClauses(g *graph.Graph, clauses []Clause, p Params) (*Result, error) {
	return execClausesFrom(g, clauses, p, []row{{}})
}

func execClausesFrom(g *graph.Graph, clauses []Clause, p Params, startRows []row) (*Result, error) {
	_, final, err := runClauses(g, clauses, p, startRows)
	if err != nil {
		return nil, err
	}
	if final != nil {
		return final, nil
	}
	// A query without RETURN produces no rows (as in Neo4j).
	return &Result{}, nil
}

// runClauses executes a clause list, returning the intermediate rows and the
// final projected result (nil when there was no RETURN).
func runClauses(g *graph.Graph, clauses []Clause, p Params, startRows []row) ([]row, *Result, error) {
	ctx := NewEvalCtx(g, p)
	rows := startRows
	var final *Result
	qStart := time.Now() // query-level tracing: total duration + result size; fires on every return path.
	var qErr error
	defer func() {
		nrows := 0
		if final != nil {
			nrows = len(final.Rows)
		} else if rows != nil {
			nrows = len(rows)
		}
		logQuery(time.Since(qStart), nrows, qErr)
	}()
	// generate candidate rows via ANN instead of a full scan. WHERE/projection/ORDER/LIMIT then run unchanged on those
	// candidates, so results match scanning exactly but cost far less on large graphs (nothing beyond the ANN window is
	// materialized).
	vsPlan, vsOK := detectVectorSeek(clauses)
	vsUsed := false
	// A predicate anywhere before the projection (folded MATCH ... WHERE or a standalone WHERE) makes lossy post-filtering of an
	// ANN window unsafe for Top-K recall; such queries take the exact scan path instead.
	vsFiltered := false
	if vsOK {
		for _, cc := range clauses {
			if wc, isW := cc.(WhereClause); isW && wc.Expr != nil {
				vsFiltered = true
				break
			}
		}
	}

	for _, clause := range clauses {
		var err error
		clauseStart := time.Now() // per-clause tracing: kind + row counts + duration when a logger is installed (no-op otherwise).
		rowsIn, kind := len(rows), clauseKind(clause)
		switch c := clause.(type) {
		case MatchClause:
			if vsOK && !vsUsed && len(c.Patterns) == 1 && patternAnchoredAt(c.Patterns[0], vsPlan.NodeVar) {
				vsUsed = true
				// Cost-based stage ordering for vector search: with no predicate, ANN seek is the cheap (effectively exact) Top-K
				// path; with a predicate, post-filtering an ANN window cannot guarantee recall under arbitrary predicates, so use
				// the exact label-indexed match + filter. Downstream ORDER BY / LIMIT then rank and truncate correctly either way.
				if c.Where == nil && !vsFiltered {
					rows, err = vectorSeekCandidates(g, p, vsPlan) // ANN fast path (no lossy post-filter)
				} else {
					rows, err = execMatch(g, rows, c, p) // exact filtered scan + its WHERE
				}
			} else {
				rows, err = execMatch(g, rows, c, p)
			}
			if err == nil {
				ctx.boundCols = matchBoundVars(ctx.boundCols, c.Patterns)
			}
		case WhereClause:
			rows, err = execWhere(ctx, rows, c.Expr)
		case CreateClause:
			rows, err = execCreate(g, rows, c, p)
			if err == nil {
				ctx.boundCols = matchBoundVars(ctx.boundCols, c.Patterns)
			}
		case MergeClause:
			rows, err = execMerge(g, rows, c, p)
		case SetClause:
			err = execSet(ctx, g, rows, c)
		case RemoveClause:
			err = execRemove(ctx, g, rows, c)
		case DeleteClause:
			err = execDelete(ctx, g, rows, c)
		case UnwindClause:
			rows, err = execUnwind(ctx, rows, c)
			if err == nil && c.As != "" {
				ctx.boundCols = append(ctx.boundCols, c.As)
			}
		case ForeachClause:
			err = execForeach(ctx, g, rows, c)
		case CallClause:
			rows, err = execCall(g, p, rows, c)
		case ReturnClause:
			var res *Result
			res, err = project(ctx, rows, c.Projection)
			if err == nil {
				final = res
			}
			rows = nil
		case WithClause:
			rows, err = projectRows(ctx, rows, c.Projection)
			if err == nil {
				ctx.boundCols = projectionOutCols(c.Projection, ctx.boundCols)
			}
		}
		if err != nil {
			qErr = err // surfaced by the deferred query-level trace record.
			return nil, nil, err
		}
		logClause(kind, rowsIn, len(rows), time.Since(clauseStart))
	}
	return rows, final, nil
}

// optionalMatchRows implements OPTIONAL MATCH for a single pattern against each
// input row. Each row is extended with its matches of pat; a row matching
// nothing is preserved by nulling the pattern's not-yet-bound variables. The WHERE
// predicate filters only which matches are kept, so a row that fails it entirely
// still survives with nulls (per OPTIONAL MATCH semantics).
func optionalMatchRows(g *graph.Graph, ctx *EvalCtx, rows []row, pat Pattern, where Expr) ([]row, error) {
	var out []row
	for _, r := range rows {
		frames := matchPattern(g, ctx, []row{cloneRow(r)}, pat)
		if pat.PathVar != "" {
			for i := range frames {
				frames[i].r[pat.PathVar] = PathValue(append([]any(nil), frames[i].path...))
			}
		}
		if where != nil {
			var kept []matchFrame
			for i := range frames {
				v, err := evalExpr(frames[i].r, ctx, where)
				if err != nil {
					return nil, err
				}
				b, err := boolVal(v)
				if err != nil {
					return nil, err
				}
				if b {
					kept = append(kept, frames[i])
				}
			}
			frames = kept
		}
		if len(frames) > 0 {
			for i := range frames {
				out = append(out, frames[i].r)
			}
			continue
		}
		sub := cloneRow(r)
		for _, e := range pat.Elements {
			if ne, ok := e.(NodeElem); ok && ne.Var != "" {
				// Keep already-bound variables; only null the new ones.
				if _, bound := sub[ne.Var]; !bound {
					sub[ne.Var] = nil
				}
			}
			if re, ok := e.(RelElem); ok && re.Var != "" {
				if _, bound := sub[re.Var]; !bound {
					sub[re.Var] = nil
				}
			}
		}
		if pat.PathVar != "" {
			if _, bound := sub[pat.PathVar]; !bound {
				sub[pat.PathVar] = nil
			}
		}
		out = append(out, sub)
	}
	return out, nil
}

// execMatch binds pattern variables to graph elements.
func execMatch(g *graph.Graph, rows []row, c MatchClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	for _, pat := range c.Patterns {
		if !c.Optional {
			frames := matchPattern(g, ctx, rows, pat)
			if pat.PathVar != "" {
				for i := range frames {
					frames[i].r[pat.PathVar] = PathValue(append([]any(nil), frames[i].path...))
				}
			}
			rows = make([]row, len(frames))
			for i := range frames {
				rows[i] = frames[i].r
			}
		} else {
			var err error
			rows, err = optionalMatchRows(g, ctx, rows, pat, c.Where)
			if err != nil {
				return nil, err
			}
		}
	}
	if c.Where != nil && !c.Optional {
		var err error
		rows, err = execWhere(ctx, rows, c.Where)
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func execWhere(ctx *EvalCtx, rows []row, expr Expr) ([]row, error) {
	var out []row
	for _, r := range rows {
		v, err := evalExpr(r, ctx, expr)
		if err != nil {
			return nil, err
		}
		b, err := boolVal(v)
		if err != nil {
			return nil, err
		}
		if b {
			out = append(out, r)
		}
	}
	return out, nil
}

// execCreate creates elements for each row, binding new variables.
func execCreate(g *graph.Graph, rows []row, c CreateClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	var out []row
	for _, r := range rows {
		nr := cloneRow(r)
		for _, pat := range c.Patterns {
			if _, err := createPattern(g, ctx, nr, pat, false); err != nil {
				return nil, err
			}
		}
		out = append(out, nr)
	}
	return out, nil
}

// evalProps evaluates a property expression map into stored properties, dropping null values — Neo4j CREATE omits a property whose value is null rather than storing it.
func evalProps(r row, ctx *EvalCtx, m map[string]Expr) (graph.Properties, error) {
	props := make(graph.Properties, len(m))
	for k, e := range m {
		v, err := evalExpr(r, ctx, e)
		if err != nil {
			return nil, err
		}
		if v == nil {
			continue
		}
		props[k] = v
	}
	return props, nil
}

// createRelationships adds one relationship per RelElem in pat between the already-created nodes, enforcing CREATE constraints: a direction must be present (unless merging), exactly one type is required, variable-length relationships are disallowed, and an existing binding may not be re-bound. It returns the created relationships in element order.
func createRelationships(g *graph.Graph, ctx *EvalCtx, r row, pat Pattern, nodes []*graph.Node, mergeCreate bool) ([]*graph.Relationship, error) {
	leftIdx := 0
	var rels []*graph.Relationship
	for _, e := range pat.Elements {
		re, ok := e.(RelElem)
		if !ok {
			continue
		}
		if re.Dir == DirEither && !mergeCreate {
			return nil, fmt.Errorf("cypher: CREATE requires a relationship direction")
		}
		if len(re.Types) == 0 {
			return nil, fmt.Errorf("cypher: CREATE relationship requires a type")
		}
		if len(re.Types) > 1 {
			return nil, fmt.Errorf("cypher: CREATE relationship may have only one type")
		}
		if re.VarLength {
			return nil, fmt.Errorf("cypher: CREATE does not allow variable-length relationships")
		}
		if re.Var != "" {
			if _, bound := r[re.Var]; bound {
				return nil, fmt.Errorf("cypher: CREATE cannot re-bind already-bound relationship %q", re.Var)
			}
		}
		start := nodes[leftIdx]
		end := nodes[leftIdx+1]
		if re.Dir == DirIncoming {
			start, end = end, start
		}
		typ := ""
		if len(re.Types) > 0 {
			typ = re.Types[0]
		}
		props, err := evalProps(r, ctx, re.Props)
		if err != nil {
			return nil, err
		}
		id, err := g.AddRel(typ, start.ID, end.ID, props)
		if err != nil {
			return nil, err
		}
		rel := g.Rel(id)
		if re.Var != "" {
			r[re.Var] = rel
		}
		rels = append(rels, rel)
		leftIdx++
	}
	return rels, nil
}
func createPattern(g *graph.Graph, ctx *EvalCtx, r row, pat Pattern, mergeCreate bool) (PathValue, error) {
	nodes := make([]*graph.Node, 0, (len(pat.Elements)+1)/2)
	for _, e := range pat.Elements {
		ne, ok := e.(NodeElem)
		if !ok {
			continue
		}
		var n *graph.Node
		if ne.Var != "" {
			if bound, ok := r[ne.Var]; ok {
				n, _ = bound.(*graph.Node)
				// Neo4j rejects re-specifying labels/props on an already-bound
				// node in CREATE.
				if n != nil && (len(ne.Labels) > 0 || len(ne.Props) > 0) {
					return nil, fmt.Errorf("cypher: CREATE cannot set labels or properties on already-bound node %q", ne.Var)
				}
			}
		}
		if n == nil {
			props, err := evalProps(r, ctx, ne.Props)
			if err != nil {
				return nil, err
			}
			id, err := g.AddNode(ne.Labels, props)
			if err != nil {
				return nil, err
			}
			n = g.Node(id)
			if _, has := ne.Props[nodeVectorProp]; has {
				syncNodeVector(g, id) // CREATE ... {embedding: [...]} makes the node vector-searchable
			}
			if ne.Var != "" {
				r[ne.Var] = n
			}
		}
		nodes = append(nodes, n)
	}
	rels, err := createRelationships(g, ctx, r, pat, nodes, mergeCreate)
	if err != nil {
		return nil, err
	}
	path := make(PathValue, 0, len(pat.Elements))
	ni, ri := 0, 0
	for _, e := range pat.Elements {
		switch e.(type) {
		case NodeElem:
			path = append(path, nodes[ni])
			ni++
		case RelElem:
			path = append(path, rels[ri])
			ri++
		}
	}
	return path, nil
}

// execMerge matches the pattern; on no match it creates it. ON MATCH / ON
// CREATE updates apply accordingly.
func execMerge(g *graph.Graph, rows []row, c MergeClause, p Params) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	var out []row
	for _, r := range rows {
		frames := matchPattern(g, ctx, []row{cloneRow(r)}, c.Pattern)
		if len(frames) > 0 {
			for i := range frames {
				nr := frames[i].r
				if c.Pattern.PathVar != "" {
					nr[c.Pattern.PathVar] = PathValue(append([]any(nil), frames[i].path...))
				}
				if err := applySetItems(ctx, g, nr, c.OnMatch); err != nil {
					return nil, err
				}
				out = append(out, nr)
			}
			continue
		}
		nr := cloneRow(r)
		// MERGE cannot match-or-create on a null property value.
		for _, el := range c.Pattern.Elements {
			var props map[string]Expr
			if ne, ok := el.(NodeElem); ok {
				props = ne.Props
			} else if re, ok := el.(RelElem); ok {
				props = re.Props
			}
			for _, e := range props {
				v, err := evalExpr(nr, ctx, e)
				if err != nil {
					return nil, err
				}
				if v == nil {
					return nil, fmt.Errorf("cypher: MERGE cannot use a null property value")
				}
			}
		}
		path, err := createPattern(g, ctx, nr, c.Pattern, true)
		if err != nil {
			return nil, err
		}
		if c.Pattern.PathVar != "" {
			nr[c.Pattern.PathVar] = path
		}
		if err := applySetItems(ctx, g, nr, c.OnCreate); err != nil {
			return nil, err
		}
		out = append(out, nr)
	}
	return out, nil
}

// nodeVectorProp is the node property that holds a node's embedding vector. When it stores a numeric list, the node becomes
// searchable via the <-> similarity operator (Neo4j-style vector index on an embedding property); writing or removing it through
// Cypher keeps the ANN store in sync so embeddings can be created and updated from within a query.
const nodeVectorProp = "embedding"

// syncNodeVector re-derives node id's registered vector entity from its current properties: it registers the node when the
// embedding property holds a numeric list and drops it otherwise. Because this runs against the same working copy that carries
// the node write, the vector stays atomic with its node (both are diffed/committed or rolled back together). A value whose
// dimensionality does not match the store's is left unregistered but preserved as ordinary property data.
func syncNodeVector(g *graph.Graph, id uint64) {
	n := g.Node(id)
	if n == nil || n.Deleted {
		return
	}
	if v, ok := toFloat32Vec(n.Props[nodeVectorProp]); ok && len(v) > 0 {
		_ = g.SetVector(id, v)
	} else {
		g.DeleteVector(id)
	}
}

// execSet applies SET updates to every row.
func execSet(ctx *EvalCtx, g *graph.Graph, rows []row, c SetClause) error {
	for _, r := range rows {
		if err := applySetItems(ctx, g, r, c.Items); err != nil {
			return err
		}
	}
	return nil
}

// setPropItem applies a single SET prop = value assignment, deleting the property when the value is null and keeping any node's vector in sync.
func setPropItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil {
		return nil // SET on a null target is ignored (Neo4j behavior).
	}
	val, err := evalExpr(r, ctx, it.Value)
	if err != nil {
		return err
	}
	switch t := tv.(type) {
	case *graph.Node:
		if val == nil {
			g.RemoveNodeProp(t.ID, it.Key) // SET prop = null deletes the property.
		} else if err := g.SetNodeProp(t.ID, it.Key, val); err != nil {
			return err
		}
		if it.Key == nodeVectorProp {
			syncNodeVector(g, t.ID) // SET prop = null deletes the property.
		}
	case *graph.Relationship:
		if val == nil {
			g.RemoveRelProp(t.ID, it.Key)
		} else if err := g.SetRelProp(t.ID, it.Key, val); err != nil {
			return err
		}
	default:
		return fmt.Errorf("cypher: SET property target must be a node or relationship, got %s", describe(tv))
	}
	return nil
}

// setAllPropsItem applies SET n = {map}: it replaces the whole property map of a node or relationship (a null value drops the key) and keeps any node's vector in sync. A null target is ignored (Neo4j behavior).
func setAllPropsItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil {
		return nil // SET on a null target is ignored (Neo4j behavior).
	}
	val, err := evalExpr(r, ctx, it.Value)
	if err != nil {
		return err
	}
	m, ok := val.(map[string]any)
	if !ok {
		return fmt.Errorf("cypher: SET = requires a map, got %s", describe(val))
	}
	cleaned := make(graph.Properties, len(m))
	for k, v := range m {
		if v == nil {
			continue // null values drop the property.
		}
		cleaned[k] = v
	}
	switch t := tv.(type) {
	case *graph.Node:
		if err := g.ReplaceNodeProps(t.ID, cleaned); err != nil {
			return err
		}
		syncNodeVector(g, t.ID) // SET = may add/drop the embedding property wholesale.
	case *graph.Relationship:
		if err := g.ReplaceRelProps(t.ID, cleaned); err != nil {
			return err
		}
	default:
		return fmt.Errorf("cypher: SET target must be a node or relationship, got %s", describe(tv))
	}
	return nil
}

// addNodeLabelsItem applies SET n += labels (or SET labels(n) = ...): it adds each label to the target node. A null target is ignored (Neo4j behavior).
func addNodeLabelsItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil { // SET labels on a null target is ignored (Neo4j behavior).
		return nil
	}
	n, ok := tv.(*graph.Node)
	if !ok {
		return fmt.Errorf("cypher: SET labels target must be a node, got %s", describe(tv))
	}
	for _, l := range it.Labels {
		g.AddNodeLabel(n.ID, l)
	}
	return nil
}

// mergePropsItem applies SET n += {map}: it merges the map into a node's or relationship's properties (a null value removes that key), keeping any node's vector in sync. A null target is ignored (Neo4j behavior).
func mergePropsItem(ctx *EvalCtx, g *graph.Graph, r row, it SetItem) error {
	tv, err := evalExpr(r, ctx, it.Target)
	if err != nil {
		return err
	}
	if tv == nil {
		return nil // SET += on a null target is ignored (Neo4j behavior).
	}
	val, err := evalExpr(r, ctx, it.Value)
	if err != nil {
		return err
	}
	m, ok := val.(map[string]any)
	if !ok {
		return fmt.Errorf("cypher: SET += requires a map, got %s", describe(val))
	}
	switch t := tv.(type) {
	case *graph.Node:
		for k, v := range m {
			if v == nil {
				g.RemoveNodeProp(t.ID, k)
				continue
			}
			if err := g.SetNodeProp(t.ID, k, v); err != nil {
				return err
			}
		}
		syncNodeVector(g, t.ID) // SET += may add/update the embedding property.
	case *graph.Relationship:
		for k, v := range m {
			if v == nil {
				g.RemoveRelProp(t.ID, k)
				continue
			}
			if err := g.SetRelProp(t.ID, k, v); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("cypher: SET target must be a node or relationship, got %s", describe(tv))
	}
	return nil
}
func applySetItems(ctx *EvalCtx, g *graph.Graph, r row, items []SetItem) error {
	for _, it := range items {
		switch it.Kind {
		case SetProp:
			if err := setPropItem(ctx, g, r, it); err != nil {
				return err
			}
		case SetAllProps:
			if err := setAllPropsItem(ctx, g, r, it); err != nil {
				return err
			}
		case SetAddLabels:
			if err := addNodeLabelsItem(ctx, g, r, it); err != nil {
				return err
			}
		case SetMergeProps:
			if err := mergePropsItem(ctx, g, r, it); err != nil {
				return err
			}
		}
	}
	return nil
}

func execRemove(ctx *EvalCtx, g *graph.Graph, rows []row, c RemoveClause) error {
	for _, r := range rows {
		for _, it := range c.Items {
			tv, err := evalExpr(r, ctx, it.Target)
			if err != nil {
				return err
			}
			if tv == nil {
				continue
			}
			if it.RemoveProp {
				switch t := tv.(type) {
				case *graph.Node:
					g.RemoveNodeProp(t.ID, it.Key)
				case *graph.Relationship:
					g.RemoveRelProp(t.ID, it.Key)
				default:
					return fmt.Errorf("cypher: REMOVE property target must be a node or relationship, got %s", describe(tv))
				}
			} else {
				n, ok := tv.(*graph.Node)
				if !ok {
					return fmt.Errorf("cypher: REMOVE label target must be a node, got %s", describe(tv))
				}
				for _, l := range it.Labels {
					g.RemoveNodeLabel(n.ID, l)
				}
			}
		}
	}
	return nil
}

func execDelete(ctx *EvalCtx, g *graph.Graph, rows []row, c DeleteClause) error {
	// Collect every node and relationship named across all items first so deletion is
	// atomic: shared nodes whose in-set relationships are also deleted succeed even when
	// processed together (Neo4j DETACH/DELETE semantics).
	nodeSet := map[uint64]bool{}
	relSet := map[uint64]bool{}
	for _, r := range rows {
		for _, item := range c.Items {
			v, err := evalExpr(r, ctx, item)
			if err != nil {
				return err
			}
			collectDeletables(v, nodeSet, relSet)
		}
	}
	for id := range relSet {
		g.DeleteRel(id)
	}
	for id := range nodeSet {
		if err := g.DeleteNode(id, c.Detach); err != nil {
			return err
		}
	}
	return nil
}

// collectDeletables flattens a deletion target into the sets of nodes and
// relationships to remove without mutating the graph.
func collectDeletables(v any, nodeSet map[uint64]bool, relSet map[uint64]bool) {
	switch t := v.(type) {
	case *graph.Node:
		nodeSet[t.ID] = true
	case *graph.Relationship:
		relSet[t.ID] = true
	case []any:
		for _, e := range t {
			collectDeletables(e, nodeSet, relSet)
		}
	case PathValue:
		for _, e := range t {
			switch el := e.(type) {
			case *graph.Node:
				nodeSet[el.ID] = true
			case *graph.Relationship:
				relSet[el.ID] = true
			}
		}
	}
}

func deleteValue(g *graph.Graph, v any, detach bool) error {
	if v == nil {
		return nil
	}
	switch t := v.(type) {
	case *graph.Node:
		return g.DeleteNode(t.ID, detach)
	case *graph.Relationship:
		g.DeleteRel(t.ID)
		return nil
	case []any:
		for _, e := range t {
			if err := deleteValue(g, e, detach); err != nil {
				return err
			}
		}
		return nil
	case PathValue:
		for i := 0; i < len(t); i++ {
			switch e := t[i].(type) {
			case *graph.Node:
				if err := g.DeleteNode(e.ID, detach); err != nil {
					return err
				}
			case *graph.Relationship:
				g.DeleteRel(e.ID)
			}
		}
		return nil
	}
	return fmt.Errorf("cypher: DELETE target must be a node or relationship, got %s", describe(v))
}

// execCall runs a built-in procedure, producing one row per output value.
func execCall(g *graph.Graph, p Params, rows []row, c CallClause) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	nParams, _ := procParamCount(c.Proc)
	argNames := procArgNames(c.Proc)
	argTypes := procArgTypes(c.Proc)

	var args []any
	if len(c.Args) > 0 {
		if nParams >= 0 && len(c.Args) != nParams {
			return nil, fmt.Errorf("cypher: procedure %q expects %d argument(s), got %d", c.Proc, nParams, len(c.Args))
		}
		for i, a := range c.Args {
			v, err := evalExpr(rows[0], ctx, a)
			if err != nil {
				return nil, err
			}
			if i < len(argTypes) && !procArgTypeMatch(argTypes[i], v) {
				return nil, fmt.Errorf("cypher: argument %d of procedure %q has invalid type", i+1, c.Proc)
			}
			args = append(args, v)
		}
	} else if nParams > 0 && len(argNames) == nParams {
		for _, nm := range argNames {
			if _, ok := p[nm]; !ok {
				return nil, fmt.Errorf("cypher: parameter %q is missing for procedure %q", nm, c.Proc)
			}
		}
		args = procImplicitArgs(c.Proc, p)
	}

	procRows, err := procInvoke(g, c.Proc, args)
	if err != nil {
		return nil, err
	}

	if len(c.Yields) > 0 {
		target := map[string]string{}
		included := map[string]bool{}
		for _, y := range c.Yields {
			nm := y.Col
			if y.Alias != "" {
				nm = y.Alias
			}
			target[y.Col] = nm
			included[y.Col] = true
		}
		var filtered []row
		for _, pr := range procRows {
			nr := row{}
			for col, v := range pr {
				if !included[col] {
					continue
				}
				nr[target[col]] = v
			}
			filtered = append(filtered, nr)
		}
		procRows = filtered
	}

	// An in-query call to a procedure that produces no output yields one empty row so downstream clauses are not filtered out.
	if c.InQuery {
		outs, _ := procOutputs(c.Proc)
		if len(outs) == 0 && len(procRows) == 0 {
			procRows = []row{{}}
		}
	} // Cross procedure output with the current rows.
	empty := len(rows) == 1 && len(rows[0]) == 0
	if empty {
		return procRows, nil
	}
	var out []row
	for _, r := range rows {
		for _, pr := range procRows {
			nr := cloneRow(r)
			for k, v := range pr {
				nr[k] = v
			}
			out = append(out, nr)
		}
	}
	return out, nil
}
func execUnwind(ctx *EvalCtx, rows []row, c UnwindClause) ([]row, error) {
	var out []row
	for _, r := range rows {
		v, err := evalExpr(r, ctx, c.Expr)
		if err != nil {
			return nil, err
		}
		if v == nil {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return nil, fmt.Errorf("cypher: UNWIND requires a list, got %s", describe(v))
		}
		for _, item := range list {
			sub := cloneRow(r)
			sub[c.As] = item
			out = append(out, sub)
		}
	}
	return out, nil
}

func execForeach(ctx *EvalCtx, g *graph.Graph, rows []row, c ForeachClause) error {
	for _, r := range rows {
		v, err := evalExpr(r, ctx, c.List)
		if err != nil {
			return err
		}
		if v == nil {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			return fmt.Errorf("cypher: FOREACH requires a list, got %s", describe(v))
		}
		for _, item := range list {
			sub := cloneRow(r)
			sub[c.Var] = item
			if _, err := execClausesFrom(g, c.Updates, ctx.params, []row{sub}); err != nil {
				return err
			}
		}
	}
	return nil
}
