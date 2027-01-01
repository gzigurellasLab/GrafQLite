package cypher

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// queryWatch gets the rows of the operators of a query while it runs. The
// executor runs a query clause by clause, and not operator by operator. So only
// the operators after which a step of a clause has all its rows are watched.
type queryWatch struct {
	// planned gets the operators before the first row.
	planned func([]watchedOperator) error
	// row gets one row of an operator. number counts the rows of the operator.
	row func(ctx *EvalCtx, operator *watchedOperator, number int64, values row) error

	operators map[int64]*watchedOperator
}

const queryWatchParam = "__gql.queryWatch"

// watchedOperator is an operator of a plan, with the number that EXPLAIN shows.
type watchedOperator struct {
	id            int64
	name, details string
	// variables are those of its rows. They are nil if it is not watched.
	variables []string
	rows      int64 // so far
}

// clausePlace names a clause of the plan of one part of a query.
type clausePlace struct{ part, clause int }

// operatorPlace is the argument of an operator that is the last one of a clause.
const operatorPlace = "__gqlClausePlace"

// plannedParts collects the clauses that the plan describes, for each part of a
// query such as the left side of a UNION.
type plannedParts map[int][]Clause

const plannedPartsParam = "__gql.plannedParts"

func (parts plannedParts) mark(operator map[string]any, q *Query, clause int) {
	if parts != nil && operator != nil && clause >= 0 && q.part != 0 {
		operator[operatorPlace] = clausePlace{q.part, clause}
	}
}

// watchedRows are the numbers of the operators that have the rows of each step
// of a clause.
type watchedRows struct {
	watch *queryWatch
	// unfiltered is a step of MATCH ... WHERE. The next ones are steps of WITH
	// and RETURN. after has the rows after the whole clause.
	unfiltered, projected, sorted, limited, after []int64
}

// watchClause shows the rows of the clause before it.
type watchClause struct {
	watch     *queryWatch
	operators []int64
}

func (watchClause) isClause() {}

// prepare plans a query, and returns it with the places that show rows.
func (w *queryWatch) prepare(g *graph.Graph, q *Query, params Params) (*Query, error) {
	parts := 0
	var numbered func(*Query) *Query
	numbered = func(q *Query) *Query {
		if q == nil {
			return nil
		}
		parts++
		own := *q
		own.part = parts
		own.UnionLeft, own.Union, own.NextQuery = numbered(q.UnionLeft), numbered(q.Union), numbered(q.NextQuery)
		return &own
	}
	q = numbered(q)
	clauses := plannedParts{}
	params = maps.Clone(params)
	params[plannedPartsParam] = clauses
	plan := describeQueryPlan(g, q, params)
	showIDSeeks(plan, q)
	nameUniqueIndexSeeks(plan, g.IndexCatalog())
	plan = endWithoutRows(plan, q)
	NumberOperators(plan)

	w.operators = map[int64]*watchedOperator{}
	w.collect(plan)
	places := map[clausePlace]*watchedRows{}
	w.findOperators(plan, clauses, places)
	operators := make([]watchedOperator, 0, len(w.operators))
	for _, id := range slices.Sorted(maps.Keys(w.operators)) {
		operators = append(operators, *w.operators[id])
	}
	if err := w.planned(operators); err != nil {
		return nil, err
	}
	var watched func(*Query) *Query
	watched = func(q *Query) *Query {
		if q == nil {
			return nil
		}
		own := *q
		own.UnionLeft, own.Union, own.NextQuery = watched(q.UnionLeft), watched(q.Union), watched(q.NextQuery)
		planned := clauses[q.part]
		own.Clauses = nil
		var late []Clause // what has to come after NEXT
		for index, clause := range planned {
			watching, after := watchedClauses(clause, places[clausePlace{q.part, index}])
			own.Clauses = append(append(own.Clauses, watching...), late...)
			late = nil
			// The executor knows by the last clause what a part returns.
			switch {
			case len(after) == 0 || index+1 == len(planned):
			case !isNext(planned[index+1]):
				own.Clauses = append(own.Clauses, after...)
			case !returnsNoTable(planned[:index+1]):
				late = after
			}
		}
		return &own
	}
	return watched(q), nil
}

func (w *queryWatch) collect(plan map[string]any) {
	id := operatorID(plan)
	details, _ := plan["args"].(map[string]any)["Details"].(string)
	w.operators[id] = &watchedOperator{id: id, name: plan["operatorType"].(string), details: details}
	for _, child := range planChildren(plan) {
		w.collect(child)
	}
}

func operatorID(operator map[string]any) int64 {
	return operator["args"].(map[string]any)["Id"].(int64)
}

func (w *queryWatch) findOperators(plan map[string]any, clauses plannedParts, places map[clausePlace]*watchedRows) {
	if place, marked := plan[operatorPlace].(clausePlace); marked {
		rows := &watchedRows{watch: w}
		places[place] = rows
		w.findSteps(rows, operatorsOfClause(plan), clauses[place.part][place.clause])
	}
	for _, child := range planChildren(plan) {
		w.findOperators(child, clauses, places)
	}
}

// operatorsOfClause returns an operator that ends a clause and those below it,
// until the one that ends the clause before.
func operatorsOfClause(last map[string]any) []map[string]any {
	operators := []map[string]any{last}
	for operator := last; ; {
		children := planChildren(operator)
		if len(children) == 0 {
			return operators
		}
		operator = children[0]
		if _, marked := operator[operatorPlace]; marked {
			return operators
		}
		operators = append(operators, operator)
	}
}

func (w *queryWatch) findSteps(rows *watchedRows, operators []map[string]any, clause Clause) {
	watch := func(operators *[]int64, operator map[string]any) {
		id := operatorID(operator)
		*operators = append(*operators, id)
		w.variablesOf(id, operator)
	}
	last := operators[0]
	projection, projects := planProjection(clause)
	if !projects {
		watch(&rows.after, last)
		if match, ok := clause.(MatchClause); ok && len(operators) > 1 && filtersAtTheEnd(match, last) {
			watch(&rows.unfiltered, operators[1])
		}
		return
	}
	if projection.Where != nil {
		watch(&rows.after, last)
		if last["operatorType"] != "Filter" {
			return
		}
		operators = operators[1:]
	}
	limited, sorted := false, false
	for index, operator := range operators {
		switch operator["operatorType"] {
		case "Skip", "Limit", "Top", "PartialTop":
			if !limited {
				watch(&rows.limited, operator)
			}
			limited = true
		case "Sort", "PartialSort":
			if !sorted {
				watch(&rows.sorted, operator)
			}
			sorted = true
		default:
			if index == 0 && projection.Where == nil && operator["operatorType"] == "ProduceResults" {
				watch(&rows.limited, operator)
				continue
			}
			watch(&rows.projected, operator)
			return
		}
	}
}

func (w *queryWatch) variablesOf(id int64, operator map[string]any) {
	variables := []string{}
	for _, name := range planIdentifiers(operator["identifiers"]) {
		if !isUnnamed(name) {
			variables = append(variables, name)
		}
	}
	w.operators[id].variables = variables
}

// filtersAtTheEnd reports whether an operator has the whole condition of a
// MATCH, which the executor can then check after the MATCH.
func filtersAtTheEnd(match MatchClause, operator map[string]any) bool {
	if match.Optional || match.Search != nil || match.Where == nil || operator["operatorType"] != "Filter" {
		return false
	}
	for _, pattern := range match.Patterns {
		if pattern.ShortestPath != "" || pattern.PathSelector != "" || pattern.Quantified != nil {
			return false
		}
	}
	whole := map[string]any{"args": map[string]any{}}
	setPlanDetails(whole, filterText(match.Where))
	arguments, _ := operator["args"].(map[string]any)
	return arguments["Details"] == whole["args"].(map[string]any)["Details"]
}

// watchedClauses returns what runs in place of a clause, and after it.
func watchedClauses(clause Clause, rows *watchedRows) (watched, after []Clause) {
	if rows == nil {
		rows = &watchedRows{}
	}
	switch projecting := clause.(type) {
	case ReturnClause:
		projecting.watched = rows
		return []Clause{projecting}, nil
	case WithClause:
		projecting.watched = rows
		return []Clause{projecting}, nil
	}
	watched = []Clause{clause}
	match, matches := clause.(MatchClause)
	if matches && len(match.combined) != 0 {
		watched = nil
		for _, part := range match.combined {
			watched = append(watched, part)
		}
	}
	if matches && len(rows.unfiltered) != 0 {
		condition := match.Where
		match.Where = nil
		watched = []Clause{match, watchClause{rows.watch, rows.unfiltered}, WhereClause{condition}}
	}
	if len(rows.after) != 0 {
		after = []Clause{watchClause{rows.watch, rows.after}}
	}
	return watched, after
}

func (c watchClause) show(ctx *EvalCtx, rows []row) error {
	for _, id := range c.operators {
		for _, values := range rows {
			if err := c.watch.show(ctx, id, values); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *queryWatch) show(ctx *EvalCtx, id int64, values row) error {
	if err := ctx.checkCancelled(); err != nil {
		return err
	}
	operator := w.operators[id]
	number := operator.rows
	operator.rows++
	return w.row(ctx, operator, number, values)
}

// showProjected shows the rows of one step of a projection.
func (rows *watchedRows) showProjected(ctx *EvalCtx, operators []int64, columns []string, projected []projRow, withInput bool) error {
	for _, id := range operators {
		for _, output := range projected {
			values := make(row, len(columns))
			if withInput && output.aggCtx == nil {
				maps.Copy(values, output.src)
			}
			for index, column := range columns {
				values[column] = output.vals[index]
			}
			if err := rows.watch.show(ctx, id, values); err != nil {
				return err
			}
		}
	}
	return nil
}

// errWatchedEnough ends a query of which nobody needs the other rows.
var errWatchedEnough = errors.New("cypher: the query was watched long enough")

func (o *watchedOperator) String() string { return fmt.Sprintf("operator %d (%s)", o.id, o.name) }
