package cypher

import (
	"fmt"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// vectorSeekPlan is the recognized shape of a vector-similarity query: a single-node MATCH on some labels whose result is
// ordered by `<nodeVar>.<prop> <-> <queryValue>` and truncated with LIMIT. When present, the executor can generate candidate
// rows via an approximate nearest-neighbour search instead of scanning every labelled node and sorting them all.
type vectorSeekPlan struct {
	NodeVar  string   // bound variable for the anchor node (e.g. "d") — first element of Pattern, ordered by <->
	Anchor   NodeElem // the anchored node pattern; its labels are used to pre-filter ANN candidates
	Pattern  Pattern  // full match pattern; expanded forward from each ANN candidate seeded on the anchor
	Query    Expr     // expression evaluating to the query vector (right operand of <->)
	Limit    int64    // requested number of results; candidates are oversampled by seekOversample
	Property string   // property holding the node's embedding (left operand of <>)
}

// seekOversample is how many ANN candidates we fetch per requested row, to compensate for WHERE filters and label checks that
// drop some candidates before Top-K. It keeps recall high while still bounding work well below a full scan on large graphs.
const seekOversample = 32

// maxSeekCandidates caps the ANN window so an unbounded (no-LIMIT) or huge-LIMIT query cannot request an absurd number of
// candidates; beyond this we fall back to fetching as many as exist.
const maxSeekCandidates = 100000

// detectVectorSeek inspects a clause list for the vector-similarity pattern and returns the plan when found (ok=true). It is
// conservative: it only fires on a single-node, label-optional MATCH followed by an ORDER BY on a `<->` expression referencing
// that node's property and a LIMIT, so ordinary graph queries are never re-routed.
func detectVectorSeek(clauses []Clause) (vectorSeekPlan, bool) {
	var plan vectorSeekPlan
	found := false

	// Find the MATCH clause and capture its full pattern, which must be anchored on a named node (its first element). The anchor
	// is the node ordered by <->; remaining elements are expanded forward from each ANN candidate seeded on it.
	for _, c := range clauses {
		m, ok := c.(MatchClause)
		if !ok || m.Optional || len(m.Patterns) != 1 {
			continue
		}
		pat := m.Patterns[0]
		if pat.Quantified != nil || len(pat.Elements) == 0 {
			continue
		}
		node, isNode := pat.Elements[0].(NodeElem)
		if !isNode || node.Var == "" {
			continue // only patterns anchored on a named first node are eligible for ANN candidate generation
		}
		plan.NodeVar = node.Var
		plan.Anchor = node
		plan.Pattern = pat
		found = true
		break
	}
	if !found {
		return plan, false
	}

	// Find a RETURN/WITH that orders by `<nodeVar>.<prop> <-> <value>` and applies a LIMIT.
	for _, c := range clauses {
		var proj *Projection
		switch cc := c.(type) {
		case ReturnClause:
			proj = &cc.Projection
		case WithClause:
			proj = &cc.Projection
		default:
			continue
		}
		if proj.Order == nil || len(proj.Order.Items) != 1 || proj.Limit == nil {
			continue
		}
		item := proj.Order.Items[0]
		be, ok := item.Expr.(BinExpr)
		if !ok || be.Op != "<->" {
			continue // the first sort key must itself be the similarity expression
		}
		pe, ok := be.L.(PropExpr)
		if !ok {
			continue
		}
		ve, ok := pe.Target.(VarExpr)
		if !ok || ve.Name != plan.NodeVar {
			continue // left operand must be a property of the matched node variable
		}
		lit, ok := evalConstInt(proj.Limit)
		if !ok {
			return vectorSeekPlan{}, false // non-constant LIMIT: cannot pre-size the ANN window safely
		}
		plan.Query = be.R
		plan.Property = pe.Key
		plan.Limit = int64(lit)
		return plan, true
	}
	return plan, false
}

// VectorSeek is an iterator over node IDs ranked by vector distance to a query. It wraps the engine's ANN search so callers can
// stream candidates with Open/Next/Close rather than receiving a whole slice up front. Results are nearest-first (ascending
// cosine distance).
type VectorSeek struct {
	g     *graph.Graph
	hits  []graph.VectorHit
	pos   int
	query []float32
}

// NewVectorSeek constructs an unopened seek iterator bound to g. Call Open before Next.
func NewVectorSeek(g *graph.Graph) *VectorSeek { return &VectorSeek{g: g} }

// Open runs the ANN search for query, fetching up to k candidates (ef controls recall/effort). It returns any error from the
// underlying index build/search; on success Next yields the ranked hits until exhausted.
func (s *VectorSeek) Open(query []float32, k int, ef, m, efConstruction int) error {
	if len(query) == 0 {
		return fmt.Errorf("cypher: vector seek requires a non-empty query vector")
	}
	hits, err := s.g.SearchVector(query, graph.VectorQuery{K: k, Ef: ef, M: m, EfConstruction: efConstruction})
	if err != nil {
		return err
	}
	s.query = query
	s.hits = hits
	s.pos = 0
	return nil
}

// Next returns the next nearest candidate node ID and its distance to the query vector. ok is false once all candidates are
// exhausted.
func (s *VectorSeek) Next() (id uint64, dist float64, ok bool) {
	if s.pos >= len(s.hits) {
		return 0, 0, false
	}
	h := s.hits[s.pos]
	s.pos++
	return h.ID, h.Distance, true
}

// Close releases the seek's candidate buffer. It is safe to call multiple times or on a never-opened seek.
func (s *VectorSeek) Close() { s.hits = nil; s.pos = 0 }

// evalConstInt evaluates a static LIMIT expression that is a non-negative integer literal and reports its value. It returns
// false when the expression is not such a literal so callers can fall back to the general execution path.
func evalConstInt(e Expr) (int, bool) {
	le, ok := e.(LitExpr)
	if !ok {
		return 0, false
	}
	switch n := le.Val.(type) {
	case int64:
		v := int(n)
		return v, v >= 0
	case int:
		return n, n >= 0
	case float64:
		if n < 0 {
			return 0, false
		}
		v := int(n)
		return v, float64(v) == n
	default:
		return 0, false
	}
}

// patternAnchoredAt reports whether pattern p is anchored on a named node bound to variable v as its first element — the shape of
// MATCH that vectorSeekCandidates can replace with ANN candidate generation (the rest of the pattern expands forward from it).
func patternAnchoredAt(p Pattern, v string) bool {
	if len(p.Elements) == 0 {
		return false
	}
	ne, ok := p.Elements[0].(NodeElem)
	return ok && ne.Var == v
}

// vectorSeekCandidates generates the candidate rows for a recognized vector-similarity plan: it evaluates the query value to a
// numeric vector, runs an approximate nearest-neighbour search over a widened window (so post-filtering by WHERE or labels
// cannot starve the Top-K), and binds each surviving node to the matched variable. Rows are returned nearest-first; the caller
// still applies WHERE, projection, ORDER BY and LIMIT so the final result is identical to a full scan.
func vectorSeekCandidates(g *graph.Graph, p Params, plan vectorSeekPlan) ([]row, error) {
	ctx := NewEvalCtx(g, p)
	qv, err := evalExpr(row{}, ctx, plan.Query)
	if err != nil {
		return nil, err
	}
	vec, ok := toFloat32Vec(qv)
	if !ok {
		return nil, fmt.Errorf("cypher: vector-similarity query value is not a numeric list")
	}

	k := int(plan.Limit)
	window := k * seekOversample
	if window < 32 {
		window = 32
	}
	if window > maxSeekCandidates {
		window = maxSeekCandidates
	}
	ef := window
	if ef < 64 {
		ef = 64
	}

	var allowed map[uint64]bool
	if len(plan.Anchor.Labels) > 0 {
		for _, lbl := range plan.Anchor.Labels {
			set := make(map[uint64]bool, g.NodeCountByLabel(lbl))
			for _, id := range g.NodesByLabel(lbl) {
				set[id] = true
			}
			if allowed == nil {
				allowed = set
			} else {
				for id := range allowed {
					if !set[id] {
						delete(allowed, id)
					}
				}
			}
		}
	}

	m, efConstruction := 0, 0
	if catalog := g.IndexCatalog(); catalog != nil && len(plan.Anchor.Labels) > 0 {
		if index, ok := catalog.FindVector(plan.Anchor.Labels[0], plan.Property); ok {
			m, efConstruction = index.HNSWM, index.HNSWEFConstruction
		}
	}
	s := NewVectorSeek(g)
	if err := s.Open(vec, window, ef, m, efConstruction); err != nil {
		return nil, err
	}
	defer s.Close()

	var rows []row
	for {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		id, _, more := s.Next()
		if !more {
			break
		}
		n := g.Node(id)
		if n == nil || (allowed != nil && !allowed[id]) {
			continue
		}
		seeded := make(row, 1)
		seeded[plan.NodeVar] = n
		// Expand the rest of the anchored pattern forward from this candidate. For a bare single-node match this returns just the
		// seeded row; for a traversal it also binds the connected nodes and relationships. The anchor's own labels/props are
		// re-verified by the matcher, so candidates that fail them yield no frames.
		frames, err := matchPattern(g, ctx, []row{seeded}, plan.Pattern)
		if err != nil {
			return nil, err
		}
		for _, fr := range frames {
			rows = append(rows, fr.r)
		}
	}
	return rows, nil
}
