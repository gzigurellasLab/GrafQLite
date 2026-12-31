package db

import (
	"maps"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// collectStatistics runs a query, and adds it to the statistics while
// db.stats.collect is active. A query that runs inside of another one and a
// query that fails do not count.
func (d *DB) collectStatistics(src string, params cypher.Params, run func() (*cypher.Result, error)) (*cypher.Result, error) {
	if _, nested := params[cypher.QueryStatisticsParam]; nested || !d.queryStatistics.Collecting() {
		return run()
	}
	given := maps.Clone(params) // the query adds its own
	invocation := cypher.QueryInvocation{Query: src, Params: given, Started: time.Now()}
	if !d.queryStatistics.Knows(src) {
		invocation.Plan = d.planForStatistics(src, given)
	} else if _, err := cypher.Parse(src); err != nil {
		return run()
	}
	invocation.Compiling = time.Since(invocation.Started)
	started := time.Now()
	result, err := run()
	invocation.Executing = time.Since(started)
	if err == nil {
		d.queryStatistics.Add(invocation)
	}
	return result, err
}

// planForStatistics returns the plan of a query, or nil if EXPLAIN does not
// know the query.
func (d *DB) planForStatistics(src string, params cypher.Params) map[string]any {
	query, err := cypher.Parse("EXPLAIN " + explainedPlanKey(src))
	if err != nil || !query.Explain {
		return nil
	}
	planned := maps.Clone(params)
	if planned == nil {
		planned = cypher.Params{}
	}
	result, err := cypher.ExecParams(d.Begin().g, query, planned)
	if err != nil {
		return nil
	}
	return result.Plan
}
