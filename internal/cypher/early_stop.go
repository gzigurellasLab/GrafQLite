package cypher

import (
	"maps"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const (
	// enoughRowsParam has the number of rows that the caller of runClauses
	// needs, and boundColumnsParam the names of the variables before the clauses,
	// which runClauses replaces with those after them.
	enoughRowsParam   = "__gql.enoughRows"
	boundColumnsParam = "__gql.boundColumns"
	// innerRowsParam says that other clauses of the same query take the rows.
	innerRowsParam = "__gql.innerRows"
	// mostRowsParam has the place for the most rows of a step of a MATCH.
	mostRowsParam = "__gql.mostRows"
	// largestBatch limits the rows that wait for a filter that few of them pass.
	largestBatch = 4096
	// firstUnwindBlock is large enough for most lists.
	firstUnwindBlock = 15
	// mostStepRows limits the size of the blocks whose start rows find many
	// others.
	mostStepRows = 16 * largestBatch
)

func withParam(params Params, name string, value any) Params {
	params = maps.Clone(params)
	if params == nil {
		params = Params{}
	}
	params[name] = value
	return params
}

// firstRows returns the rows that a LIMIT needs, the number of clauses that
// they come from, and the names of their variables. It runs the clauses before
// the LIMIT for more and more start elements of the first match, or lines of a
// CSV file, until there are enough rows. It returns 0 clauses if the query does
// not allow this.
func firstRows(g *graph.Graph, ctx *EvalCtx, clauses []Clause, input []row, needed int, p Params) ([]row, int, []string, error) {
	if len(clauses) == 0 || g == nil {
		return nil, 0, nil, nil
	}
	count := 1
	for count < len(clauses) && passesRows(clauses[count]) {
		count++
	}
	if count < len(clauses) {
		if call, ok := clauses[count].(SubqueryClause); ok && call.InTransactions {
			return rowsOfTransactions(g, ctx, clauses, count, input, p)
		}
	}
	enough := enoughRows(ctx, clauses[count:], input, needed)
	grouped := enough == nil && count < len(clauses) && groupsItsRows(clauses[count])
	ordered := firstInOrder(ctx, clauses[count:], input)
	if enough == nil && !grouped && ordered == nil {
		return nil, 0, nil, nil
	}
	blocks := newRowBlocks(g, ctx, clauses[:count], input, p)
	if blocks == nil {
		return nil, 0, nil, nil
	}
	blocks.keepJoinedNodes()
	if grouped {
		// The clause that groups takes the other rows from the context, so that
		// they are never all in memory.
		rows, columns, err := blocks.forGrouping(ctx)
		return rows, count, columns, err
	}
	defer blocks.close()
	if ordered != nil {
		rows, err := ordered.of(ctx, blocks)
		if err != nil {
			return nil, 0, nil, err
		}
		columns, err := blocks.columns()
		return rows, count, columns, err
	}
	var rows []row
	for size := 1; ; size = min(2*size, largestBatch) {
		if done, err := enough(rows); done || err != nil {
			if err != nil {
				return nil, 0, nil, err
			}
			break
		}
		found, more, err := blocks.next(size)
		if err != nil {
			return nil, 0, nil, err
		}
		if !more {
			break
		}
		rows = append(rows, found...)
	}
	columns, err := blocks.columns()
	return rows, count, columns, err
}

// rowBlocks runs clauses that pass their rows, see passesRows, for some rows of
// the first clause after the other.
type rowBlocks struct {
	g       *graph.Graph
	clauses []Clause // after those that make the start rows
	params  Params
	// start returns up to count start rows, and none at the end.
	start  func(count int) ([]row, error)
	close  func()
	hidden []string   // names of the start rows that the query does not have
	before *rowBlocks // makes the input of the start rows, if not nil
	maker  Clause     // makes the start rows, if not nil
	known  []string   // names of the variables before the clauses
	names  []string   // and after them, once they ran
	ran    bool
	size   int // of the last block
	most   int // rows at once for the last block
}

// newRowBlocks returns nil if the first clause does not allow it.
func newRowBlocks(g *graph.Graph, ctx *EvalCtx, clauses []Clause, input []row, p Params) *rowBlocks {
	blocks := &rowBlocks{g: g, close: func() {}, known: ctx.boundCols}
	blocks.params = make(Params, len(p)+1)
	maps.Copy(blocks.params, p)
	blocks.params[boundColumnsParam], blocks.params[mostRowsParam] = &blocks.names, &blocks.most
	clauses = separatePatterns(clauses)
	if at := slices.IndexFunc(clauses, makesRows); at >= 0 {
		return blocksOfMakers(ctx, blocks, clauses, at, input)
	}
	switch first := clauses[0].(type) {
	case MatchClause:
		if _, filtered := p[EntityAccessFilterParam]; filtered || len(input) != 1 {
			return nil
		}
		starts := newStartElements(g, first, input[0], p)
		if starts == nil {
			return nil
		}
		first.Patterns = append([]Pattern{starts.pattern}, first.Patterns[1:]...)
		blocks.clauses = append([]Clause{first}, clauses[1:]...)
		blocks.start = func(count int) ([]row, error) { return starts.next(count), nil }
		blocks.hidden = starts.hidden
	default:
		return nil
	}
	return blocks
}

// makesRows tells whether a clause can make many rows of one, which then need
// blocks of their own.
func makesRows(clause Clause) bool {
	_, unwind := asUnwind(clause)
	_, load := clause.(LoadCSVClause)
	match, _ := clause.(MatchClause)
	return unwind || load || match.partOfMatch.follows
}

// blocksOfMakers returns the blocks of clauses with some that make rows, of
// which the first is at the given place.
func blocksOfMakers(ctx *EvalCtx, blocks *rowBlocks, clauses []Clause, at int, input []row) *rowBlocks {
	if at > 0 {
		before := newRowBlocks(blocks.g, ctx, clauses[:at], input, blocks.params)
		if before == nil {
			before = blocks.with(nil, clauses[:at])
			before.known = ctx.boundCols
			rows := onlyOnce(input)
			before.start = func(int) ([]row, error) { return rows() }
		}
		blocks.before = before
	}
	for {
		maker := clauses[at]
		rows := onlyOnce(input)
		if blocks.before != nil {
			rows = blocks.before.block
			blocks.close = blocks.before.close
		} else {
			blocks.known = columnsAfter(blocks.known, maker)
		}
		blocks.maker = maker
		if unwind, ok := asUnwind(maker); ok {
			blocks.start = (&unwindRows{ctx: ctx, clause: unwind, input: rows}).next
		} else if _, match := maker.(MatchClause); match {
			blocks.start = (&passedRows{input: rows}).next
			blocks.maker = nil
		} else {
			lines := &csvRows{ctx: ctx, clause: maker.(LoadCSVClause), input: rows}
			closeBefore := blocks.close
			blocks.start, blocks.close = lines.next, func() { lines.close(); closeBefore() }
		}
		own := clauses[at:]
		if blocks.maker != nil {
			own = own[1:]
		}
		clauses = clauses[at+1:]
		if at = slices.IndexFunc(clauses, makesRows); at < 0 {
			blocks.clauses = own
			return blocks
		}
		blocks.clauses = own[:len(own)-len(clauses)+at]
		blocks = blocks.with(blocks, nil)
	}
}

// keepJoinedNodes lets the blocks share the nodes of a pattern without a
// relationship. The graph must not change between the blocks.
func (b *rowBlocks) keepJoinedNodes() {
	for blocks := b; blocks != nil; blocks = blocks.before {
		blocks.clauses = slices.Clone(blocks.clauses)
		for i, clause := range blocks.clauses {
			if match, ok := clause.(MatchClause); ok && len(match.Patterns) == 1 {
				match.joined = &joinedNodes{}
				blocks.clauses[i] = match
			}
		}
	}
}

func (b *rowBlocks) with(before *rowBlocks, clauses []Clause) *rowBlocks {
	next := &rowBlocks{g: b.g, close: func() {}, params: maps.Clone(b.params), before: before, clauses: clauses}
	next.params[boundColumnsParam], next.params[mostRowsParam] = &next.names, &next.most
	return next
}

// next returns the rows for the next start rows, and false if there are none.
func (b *rowBlocks) next(count int) ([]row, bool, error) {
	batch, err := b.start(count)
	if err != nil || len(batch) == 0 {
		return nil, false, err
	}
	found, err := b.run(batch)
	return found, true, err
}

func (b *rowBlocks) run(start []row) ([]row, error) {
	if b.before != nil && b.known == nil {
		names, err := b.before.columns()
		if err != nil {
			return nil, err
		}
		if b.known = slices.Clone(names); b.maker != nil {
			b.known = columnsAfter(b.known, b.maker)
		}
	}
	b.ran, b.names, b.most = true, slices.Clone(b.known), 0
	found, _, err := runClauses(b.g, b.clauses, b.params, start)
	for _, r := range found {
		for _, name := range b.hidden {
			delete(r, name)
		}
	}
	return found, err
}

func (b *rowBlocks) forGrouping(ctx *EvalCtx) ([]row, []string, error) {
	for blocks := b; blocks != nil; blocks = blocks.before {
		if _, unwind := asUnwind(blocks.maker); unwind {
			blocks.size = firstUnwindBlock
		}
	}
	ctx.moreRows = b
	rows, err := b.block()
	if err != nil {
		return nil, nil, err
	}
	columns, err := b.columns()
	return rows, columns, err
}

// block returns the next rows, and none at the end.
func (b *rowBlocks) block() ([]row, error) {
	for {
		b.size = min(2*b.size+1, largestBatch)
		rows, more, err := b.next(b.size)
		if most := max(b.most, len(rows)); most > mostStepRows/2 {
			b.size = int(float64(b.size) * mostStepRows / float64(2*most))
		}
		if len(rows) != 0 || err != nil || !more {
			return rows, err
		}
	}
}

// columns returns the names of the variables of the rows.
func (b *rowBlocks) columns() ([]string, error) {
	if !b.ran {
		if _, err := b.run(nil); err != nil {
			return nil, err
		}
	}
	return slices.DeleteFunc(b.names, func(name string) bool { return slices.Contains(b.hidden, name) }), nil
}

// passesRows tells whether a clause makes its rows from one input row after
// the other and does not write.
func passesRows(clause Clause) bool {
	switch clause := clause.(type) {
	case MatchClause, WhereClause, FilterClause, UnwindClause, ForClause, LetClause, LoadCSVClause, watchClause:
		return true
	case SubqueryClause:
		return !clause.InTransactions && !hasWriteClauses(clause.Clauses)
	case WithClause:
		return !clause.Distinct && clause.Order == nil && clause.Skip == nil && clause.Limit == nil && !groupsRows(clause.Projection)
	}
	return false
}

func groupsItsRows(clause Clause) bool {
	switch clause := clause.(type) {
	case ReturnClause:
		return groupsRows(clause.Projection)
	case WithClause:
		return groupsRows(clause.Projection)
	}
	return false
}

func groupsRows(projection Projection) bool {
	return projection.GroupBySet || projection.GroupByAll || len(projection.GroupBy) != 0 || hasAggregate(projection)
}

// enoughRows returns a function that tells whether the clauses, or the caller
// if needed is not 0, need no more rows. It returns nil if they need all.
func enoughRows(ctx *EvalCtx, clauses []Clause, input []row, needed int) func([]row) (bool, error) {
	if len(clauses) == 0 {
		if needed == 0 {
			return nil
		}
		return func(rows []row) (bool, error) { return len(rows) >= needed, nil }
	}
	var projection Projection
	switch clause := clauses[0].(type) {
	case ReturnClause:
		projection = clause.Projection
	case WithClause:
		projection = clause.Projection
	default:
		return nil
	}
	if projection.Order != nil || groupsRows(projection) {
		return nil
	}
	if projection.Limit == nil {
		if needed == 0 || len(clauses) != 1 || projection.Where != nil {
			return nil
		}
	} else {
		limit, err := evalBound(ctx, input, projection.Limit)
		if err != nil {
			return nil
		}
		needed = limit
	}
	if projection.Skip != nil {
		skip, err := evalBound(ctx, input, projection.Skip)
		if err != nil || skip > skip+needed {
			return nil
		}
		needed += skip
	}
	if !projection.Distinct {
		return func(rows []row) (bool, error) { return len(rows) >= needed, nil }
	}
	projection.Skip, projection.Limit, projection.Where, projection.watched = nil, nil, nil, nil
	return func(rows []row) (bool, error) {
		if len(rows) < needed {
			return false, nil
		}
		distinct, err := projectRows(ctx, rows, projection)
		return len(distinct) >= needed, err
	}
}

// orderedRows picks the rows that ORDER BY with a LIMIT needs.
type orderedRows struct {
	projection Projection // returns them
	needed     int
}

// firstInOrder returns nil if the first clause needs all rows or can return
// other values for the same row.
func firstInOrder(ctx *EvalCtx, clauses []Clause, input []row) *orderedRows {
	if len(clauses) == 0 {
		return nil
	}
	var projection Projection
	switch clause := clauses[0].(type) {
	case ReturnClause:
		projection = clause.Projection
	case WithClause:
		projection = clause.Projection
	default:
		return nil
	}
	if projection.Order == nil || projection.Limit == nil || projection.Distinct || groupsRows(projection) || projection.watched != nil {
		return nil
	}
	for _, expression := range append(projection.expressions(), projection.Order.expressions()...) {
		if !givesSameValue(expression) {
			return nil
		}
	}
	needed := 0
	for _, bound := range []Expr{projection.Skip, projection.Limit} {
		if bound == nil {
			continue
		}
		rows, err := evalBound(ctx, input, bound)
		if err != nil || rows > 1e9 || !givesSameValue(bound) {
			return nil
		}
		needed += rows
	}
	projection.Skip, projection.Where, projection.Limit = nil, nil, LitExpr{Val: int64(needed)}
	return &orderedRows{projection, needed}
}

// of returns the needed rows of the blocks. Rows that are equal in the order
// keep theirs, because the projection sorts them so.
func (o *orderedRows) of(ctx *EvalCtx, blocks *rowBlocks) ([]row, error) {
	var rows []row
	for {
		found, err := blocks.block()
		if err != nil || len(found) == 0 {
			return rows, err
		}
		if rows = append(rows, found...); len(rows) < 2*o.needed+largestBatch {
			continue
		}
		_, first, err := projectCore(ctx, rows, o.projection)
		if err != nil {
			return nil, err
		}
		rows = make([]row, len(first))
		for i, kept := range first {
			rows[i] = kept.src
		}
	}
}

// givesSameValue tells whether an expression has the same value each time that
// it is evaluated for a row.
func givesSameValue(expression Expr) bool {
	same := true
	walk(expression, func(e Expr) bool {
		switch e := e.(type) {
		case SubqueryExpr, PatternCompExpr: // can take long, too
			same = false
		case CallExpr:
			_, custom := lookupUserFunction(e.Name)
			same = same && !custom && e.Name != "rand" && e.Name != "randomuuid" && !strings.HasSuffix(e.Name, ".realtime")
		}
		return same
	})
	return same
}

// startElements gives the elements where the scan of a match starts as input
// rows of the match.
type startElements struct {
	pattern Pattern // with a name for each element that the rows have
	hidden  []string
	next    func(count int) []row
}

func newStartElements(g *graph.Graph, match MatchClause, input row, p Params) *startElements {
	if match.Optional || match.Search != nil || len(match.PlannerHints) != 0 || match.RangeIndexOrder != nil || match.PreservedInputOrder != nil ||
		match.OrderedOutputLimit != 0 || len(match.Patterns) == 0 {
		return nil
	}
	pattern := match.Patterns[0]
	if len(pattern.Elements) != 1 && !plainPath(pattern) || pattern.PathMode != "" || pattern.PathSelector != "" || pattern.Quantified != nil || pattern.Prefix != nil {
		return nil
	}
	start, ok := pattern.Elements[0].(NodeElem)
	if _, bound := input[start.Var]; !ok || bound || len(start.DynamicLabels) != 0 {
		return nil
	}
	ctx := NewEvalCtx(g, p)
	ctx.indexPredicates, ctx.indexMembershipPredicates, ctx.rangeIndexPredicates = match.IndexPredicates, match.IndexMembershipPredicates, match.RangeIndexPredicates
	ctx.spatialIndexPredicates, ctx.idPredicates = match.SpatialIndexPredicates, match.IDPredicates
	if len(pattern.Elements) > 1 {
		relationship := pattern.Elements[1].(RelElem)
		if _, bound := input[relationship.Var]; bound {
			return nil
		}
		if len(pattern.Elements) == 3 && !relationship.VarLength {
			_, found := relationshipCandidates(g, ctx, input, start, relationship)
			_, _, _, _, inRange := relationshipSchemaRangeIndexProbeForRow(g, ctx, input, relationship, ctx.rangeIndexPredicates[relationship.Var])
			_, _, _, _, _, composite := relationshipSchemaCompositeRangeIndexProbeForRow(g, ctx, input, relationship, ctx.indexPredicates[relationship.Var], ctx.indexMembershipPredicates[relationship.Var], ctx.rangeIndexPredicates[relationship.Var])
			_, spatial := relationshipSchemaSpatialIndexCandidatesForRow(g, ctx, input, relationship, ctx.spatialIndexPredicates[relationship.Var])
			if found || inRange || composite || spatial {
				return nil
			}
		}
	}
	starts := &startElements{pattern: pattern}
	starts.pattern.Elements = slices.Clone(pattern.Elements)
	if ids, indexed := idsInRange(g, ctx, input, start); indexed {
		starts.nodes(input, listedIDs(ids), g)
		return starts
	}
	if nodeHasUsableIndexAccessForRow(g, ctx, input, start) || ctx.comparesWithNull(input, start.Props, ctx.indexPredicates[start.Var]) {
		return nil
	}
	if ids, listed := staticLabelExpressionCandidateIDs(g, start.LabelExpr); listed {
		starts.nodes(input, listedIDs(ids), g)
		return starts
	}
	label, nodes := "", g.NodeCount()
	for _, name := range start.Labels {
		if count := g.NodeCountByLabel(name); label == "" || count < nodes {
			label, nodes = name, count
		}
	}
	if types, relationships := scannedTypes(g, pattern, input); types != nil && relationships < nodes {
		starts.relationships(input, types, g)
		return starts
	}
	g.IndexCatalog().CountLookup("NODE")
	starts.nodes(input, func(from uint64, count int) []uint64 { return g.NodeIDsFrom(label, from, count) }, g)
	return starts
}

// idsInRange returns the nodes that an index on one property finds for a
// comparison. They can be many, other than those of an equality.
func idsInRange(g *graph.Graph, ctx *EvalCtx, r row, node NodeElem) ([]uint64, bool) {
	if _, _, _, _, _, composite := nodeSchemaCompositeRangeIndexProbeForRow(g, ctx, r, node, ctx.indexPredicates[node.Var], ctx.indexMembershipPredicates[node.Var], ctx.rangeIndexPredicates[node.Var]); composite {
		return nil, false
	}
	if _, _, _, _, member := nodeSchemaMembershipIndexProbeForRow(g, ctx, r, node, ctx.indexMembershipPredicates[node.Var]); member {
		return nil, false
	}
	if _, _, equal := nodeSchemaIndexProbeForRow(g, ctx, r, node, ctx.indexPredicates[node.Var]); equal {
		return nil, false
	}
	if _, known := ctx.idsOf(node.Var, r); known {
		return nil, false
	}
	label, key, predicate, value, found := nodeSchemaRangeIndexProbeForRow(g, ctx, r, node, ctx.rangeIndexPredicates[node.Var])
	if !found || predicate.TextIndex {
		return nil, false
	}
	countRangeRead(g, "NODE", label, key, nil, false)
	return slices.Sorted(slices.Values(g.NodeIDsInRange(label, key, propertyRange(ctx, r, predicate, value)))), true
}

// scannedTypes returns the types of the relationships of a pattern with one
// relationship, and their number: [""] stands for all types.
func scannedTypes(g *graph.Graph, pattern Pattern, input row) ([]string, int) {
	if len(pattern.Elements) != 3 {
		return nil, 0
	}
	start, relationship, end := pattern.Elements[0].(NodeElem), pattern.Elements[1].(RelElem), pattern.Elements[2].(NodeElem)
	if _, bound := input[end.Var]; bound || relationship.VarLength || len(relationship.DynamicTypes) != 0 || end.Var != "" && end.Var == start.Var {
		return nil, 0
	}
	if len(relationship.Types) == 0 {
		return []string{""}, g.RelCount()
	}
	types, count := slices.Compact(slices.Sorted(slices.Values(relationship.Types))), 0
	for _, name := range types {
		count += g.RelCountByType(name)
	}
	return types, count
}

// name gives an element a name that no query can have, if it has none.
func (s *startElements) name(index int, name string) string {
	if name != "" {
		return name
	}
	name = [...]string{" start", " relationship", " end"}[index]
	switch element := s.pattern.Elements[index].(type) {
	case NodeElem:
		element.Var = name
		s.pattern.Elements[index] = element
	case RelElem:
		element.Var = name
		s.pattern.Elements[index] = element
	}
	s.hidden = append(s.hidden, name)
	return name
}

func (s *startElements) nodes(input row, idsFrom func(from uint64, count int) []uint64, g *graph.Graph) {
	name, from := s.name(0, s.pattern.Elements[0].(NodeElem).Var), uint64(0)
	s.next = func(count int) []row {
		var rows []row
		for ids := idsFrom(from, count); len(ids) != 0 && len(rows) == 0; ids = idsFrom(from, count) {
			for _, id := range ids {
				from = id + 1
				if node := g.Node(id); node != nil {
					r := cloneRow(input)
					r[name] = node
					rows = append(rows, r)
				}
			}
		}
		return rows
	}
}

func (s *startElements) relationships(input row, types []string, g *graph.Graph) {
	relationship := s.pattern.Elements[1].(RelElem)
	names := [3]string{s.name(0, s.pattern.Elements[0].(NodeElem).Var), s.name(1, relationship.Var), s.name(2, s.pattern.Elements[2].(NodeElem).Var)}
	from := uint64(0)
	s.next = func(count int) []row {
		var rows []row
		for len(types) != 0 && len(rows) == 0 {
			ids := g.RelIDsFrom(types[0], from, count)
			if len(ids) == 0 {
				types, from = types[1:], 0
			}
			for _, id := range ids {
				from = id + 1
				rel := g.Rel(id)
				if rel == nil {
					continue
				}
				ends := [][2]uint64{{rel.Start, rel.End}}
				if relationship.Dir == DirIncoming {
					ends[0] = [2]uint64{rel.End, rel.Start}
				} else if relationship.Dir == DirEither && rel.Start != rel.End {
					ends = append(ends, [2]uint64{rel.End, rel.Start})
				}
				for _, nodes := range ends {
					r := cloneRow(input)
					r[names[0]], r[names[1]], r[names[2]] = g.Node(nodes[0]), rel, g.Node(nodes[1])
					rows = append(rows, r)
				}
			}
		}
		return rows
	}
}

func listedIDs(ids []uint64) func(from uint64, count int) []uint64 {
	return func(from uint64, count int) []uint64 {
		at, _ := slices.BinarySearch(ids, from)
		return ids[at:min(len(ids), at+count)]
	}
}
