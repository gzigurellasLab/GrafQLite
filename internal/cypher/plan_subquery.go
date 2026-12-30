package cypher

import (
	"maps"
	"slices"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

const subqueryPlansParam = "__gql.subqueryPlans"

// subqueryPlans keeps the plans of the subqueries of a statement, which can run
// for each row, by their first clause.
type subqueryPlans struct {
	mu      sync.Mutex
	planner string
	runtime string
	plans   map[*Clause]subqueryPlan
}

type subqueryPlan struct {
	catalog *graph.IndexCatalog
	clauses []Clause
}

func newSubqueryPlans(query *Query) *subqueryPlans {
	return &subqueryPlans{planner: query.Options["planner"], runtime: effectiveQueryRuntime(query), plans: map[*Clause]subqueryPlan{}}
}

// planSubquery returns the planned clauses of a subquery that sees the
// variables of a row.
func planSubquery(g *graph.Graph, clauses []Clause, params Params, input row) []Clause {
	plans, _ := params[subqueryPlansParam].(*subqueryPlans)
	if plans == nil || g == nil || len(clauses) == 0 {
		return clauses
	}
	plans.mu.Lock()
	defer plans.mu.Unlock()
	plan, exists := plans.plans[&clauses[0]]
	if !exists || plan.catalog != g.IndexCatalog() {
		planned := optimizeClausesWithInput(g, clauses, slices.Sorted(maps.Keys(input)), plans.planner, params)
		planned = applyRangeIndexOrderHints(g, planned, params, plans.runtime)
		planned = useStoredCounts(mergeBoundNodeIntoFollowingRelationshipMatch(planned), slices.Collect(maps.Keys(input)), params)
		plan = subqueryPlan{g.IndexCatalog(), planned}
		plans.plans[&clauses[0]] = plan
	}
	return plan.clauses
}

// optimizeClausesWithInput plans clauses that start with variables from outside.
func optimizeClausesWithInput(g *graph.Graph, clauses []Clause, names []string, planner string, params Params) []Clause {
	return OptimizeClausesWithPlanner(g, slices.Insert(slices.Clone(clauses), 0, Clause(importedVariables{names})), planner, params)[1:]
}

// importedVariables stands for the outer variables of a subquery while the
// planner orders its clauses.
type importedVariables struct{ names []string }

func (importedVariables) isClause() {}
