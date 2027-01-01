package cypher

import (
	"fmt"
	"hash/fnv"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// QueryStatisticsParam holds the *QueryStatistics of the database.
const QueryStatisticsParam = "__gql.queryStatistics"

// maxCollectedInvocations limits the memory of the collected queries. A new
// query then replaces the oldest one.
const maxCollectedInvocations = 8192

// QueryStatistics collects the queries of one database between
// db.stats.collect('QUERIES') and db.stats.stop('QUERIES').
type QueryStatistics struct {
	mu          sync.Mutex
	collecting  bool
	until       time.Time // zero without a limit
	invocations []QueryInvocation
	plans       map[string]map[string]any // of each collected query
}

// QueryInvocation is one execution of a query.
type QueryInvocation struct {
	Query     string
	Params    Params
	Started   time.Time
	Compiling time.Duration
	Executing time.Duration
	// Plan is the plan that EXPLAIN shows for the query. Only the first
	// invocation of a query needs one.
	Plan map[string]any
}

// Collecting reports whether to add queries.
func (s *QueryStatistics) Collecting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isCollecting()
}

func (s *QueryStatistics) isCollecting() bool {
	return s.collecting && (s.until.IsZero() || time.Now().Before(s.until))
}

// Knows reports whether the query has been collected before.
func (s *QueryStatistics) Knows(query string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, known := s.plans[query]
	return known
}

// Add stores what one execution of a query took. It ignores the calls of
// db.stats itself.
func (s *QueryStatistics) Add(invocation QueryInvocation) {
	if callsStatistics(invocation.Query) {
		return
	}
	described := Params{}
	for name, value := range invocation.Params {
		if !strings.HasPrefix(name, "__gql") {
			described[name] = describeParameter(value)
		}
	}
	invocation.Params = described
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.isCollecting() {
		return
	}
	if len(s.invocations) == maxCollectedInvocations {
		s.invocations = slices.Delete(s.invocations, 0, 1)
	}
	if s.plans == nil {
		s.plans = map[string]map[string]any{}
	}
	if _, known := s.plans[invocation.Query]; !known {
		s.plans[invocation.Query] = invocation.Plan
	}
	invocation.Plan = nil
	s.invocations = append(s.invocations, invocation)
}

func callsStatistics(query string) bool {
	parsed, err := Parse(query)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(parsed.Clauses, func(clause Clause) bool {
		call, ok := clause.(CallClause)
		return ok && strings.HasPrefix(strings.ToLower(call.Proc), "db.stats.")
	})
}

// describeParameter keeps the size of a list or map instead of its content.
func describeParameter(value any) any {
	switch value := value.(type) {
	case []any:
		return fmt.Sprintf("§LIST[%d]", len(value))
	case map[string]any:
		return fmt.Sprintf("§MAP[%d]", len(value))
	case string:
		if text := []rune(value); len(text) > 100 {
			return string(text[:100])
		}
	}
	return value
}

func (s *QueryStatistics) start(limit time.Duration) (started bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isCollecting() {
		return false
	}
	s.collecting, s.until = true, time.Time{}
	if limit > 0 {
		s.until = time.Now().Add(limit)
	}
	return true
}

func (s *QueryStatistics) stop() (stopped bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	stopped = s.isCollecting()
	s.collecting = false
	return stopped
}

func (s *QueryStatistics) clear() (cleared bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isCollecting() {
		return false
	}
	s.invocations, s.plans = nil, nil
	return true
}

// rows returns the section QUERIES: one row for each query, with its first
// invocations. A nil anonymizer shows names and parameters.
func (s *QueryStatistics) rows(maxInvocations int64, hidden *anonymizer) [][]any {
	s.mu.Lock()
	invocations, plans := slices.Clone(s.invocations), maps.Clone(s.plans)
	s.mu.Unlock()
	var queries []string
	byQuery := map[string][]QueryInvocation{}
	for _, invocation := range invocations {
		if byQuery[invocation.Query] == nil {
			queries = append(queries, invocation.Query)
		}
		byQuery[invocation.Query] = append(byQuery[invocation.Query], invocation)
	}
	rows := [][]any{}
	for _, query := range queries {
		rows = append(rows, []any{"QUERIES", collectedQuery(query, plans[query], byQuery[query], maxInvocations, hidden)})
	}
	return rows
}

func collectedQuery(query string, plan map[string]any, invocations []QueryInvocation, maxInvocations int64, hidden *anonymizer) map[string]any {
	var compiling, executing []int64
	described := []any{}
	for _, invocation := range invocations {
		compiling = append(compiling, invocation.Compiling.Microseconds())
		executing = append(executing, invocation.Executing.Microseconds())
		if int64(len(described)) >= maxInvocations {
			continue
		}
		entry := map[string]any{
			"startTimestampMillis":     invocation.Started.UnixMilli(),
			"elapsedCompileTimeInUs":   invocation.Compiling.Microseconds(),
			"elapsedExecutionTimeInUs": invocation.Executing.Microseconds(),
		}
		if len(invocation.Params) != 0 {
			entry["params"] = map[string]any(invocation.Params)
			if hidden != nil {
				entry["params"] = hashOf(invocation.Params)
			}
		}
		described = append(described, entry)
	}
	if hidden != nil {
		query = hidden.query(query)
	}
	estimates := []any{}
	return map[string]any{
		"query":              query,
		"queryExecutionPlan": statsPlan(plan, &estimates),
		"estimatedRows":      estimates,
		"invocations":        described,
		"invocationSummary": map[string]any{
			"invocationCount":   int64(len(invocations)),
			"compileTimeInUs":   summaryOf(compiling),
			"executionTimeInUs": summaryOf(executing),
		},
	}
}

func summaryOf(times []int64) map[string]any {
	sum := int64(0)
	for _, time := range times {
		sum += time
	}
	return map[string]any{"min": slices.Min(times), "max": slices.Max(times), "avg": sum / int64(len(times))}
}

// hashOf tells apart different parameters without showing them.
func hashOf(params Params) string {
	hash := fnv.New32a()
	fmt.Fprint(hash, params) // fmt sorts the keys of a map
	return strconv.FormatUint(uint64(hash.Sum32()), 16)
}

// statsPlan returns the operators of a plan with their numbers, and adds the
// estimate of each operator in the same order.
func statsPlan(plan map[string]any, estimates *[]any) map[string]any {
	name, _ := plan["operatorType"].(string)
	name, _, _ = strings.Cut(name, "@")
	described := map[string]any{"id": int64(len(*estimates)), "operator": name}
	*estimates = append(*estimates, planEstimatedRows(plan))
	children, _ := plan["children"].([]any)
	for i, side := range []string{"lhs", "rhs"} {
		if i < len(children) {
			child, _ := children[i].(map[string]any)
			described[side] = statsPlan(child, estimates)
		}
	}
	return described
}

// statsOption reads a whole number that is not negative from the options, the
// second argument of a db.stats procedure.
func statsOption(args []any, name string, otherwise int64, procedure string) (int64, error) {
	if len(args) < 2 {
		return otherwise, nil
	}
	given, _ := args[1].(map[string]any)
	value, ok := given[name]
	if !ok {
		return otherwise, nil
	}
	kind := "integer"
	if number, ok := value.(int64); ok {
		if number >= 0 {
			return number, nil
		}
		kind = "positive integer"
	}
	return 0, &IndexError{invalidArgumentsCode, fmt.Sprintf("Option `%s` requires %s argument, got `%s`", name, kind, neo4jStringify(value)), gqlstatus.New("52N37", procedure)}
}

// systemStatistics serves the system database, which has no graph.
var systemStatistics QueryStatistics

func (t *Tx) queryStatistics() *QueryStatistics {
	if statistics, ok := t.params[QueryStatisticsParam].(*QueryStatistics); ok {
		return statistics
	}
	return &systemStatistics
}

func statsDuration(seconds int64) time.Duration {
	return time.Duration(min(seconds, math.MaxInt64/int64(time.Second))) * time.Second
}
