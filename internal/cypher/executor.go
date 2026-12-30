package cypher

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// ResolveUseDatabase returns the database selected by a leading USE clause.
// It supports identifier, string-literal, parameter, graph.byName(), and
// manager-generated graph.byElementId() forms; an absent USE returns
// selected=false.
func ResolveUseDatabase(q *Query, params Params) (database string, selected bool, err error) {
	if q == nil {
		return "", false, nil
	}
	for index, clause := range q.Clauses {
		use, ok := clause.(UseClause)
		if !ok {
			continue
		}
		if index != 0 {
			return "", false, fmt.Errorf("cypher: USE must be the first clause in a query")
		}
		name, err := resolveUseExpression(use.Graph, params)
		if err != nil {
			return "", false, err
		}
		database, selected = name, true
		break
	}
	if q.UnionLeft != nil {
		database, selected, err = ResolveUseDatabase(q.UnionLeft, params)
		if err != nil {
			return "", false, err
		}
	}
	if q.Union != nil {
		other, otherSelected, err := ResolveUseDatabase(q.Union, params)
		if err != nil {
			return "", false, err
		}
		if selected && otherSelected && !strings.EqualFold(database, other) {
			return "", false, fmt.Errorf("cypher: UNION branches must select the same database")
		}
		if !selected && otherSelected {
			database, selected = other, true
		}
	}
	if q.NextQuery != nil {
		other, otherSelected, err := ResolveUseDatabase(q.NextQuery, params)
		if err != nil {
			return "", false, err
		}
		if selected && otherSelected && !strings.EqualFold(database, other) {
			return "", false, fmt.Errorf("cypher: sequential query parts must select the same database")
		}
		if !selected && otherSelected {
			database, selected = other, true
		}
	}
	return database, selected, nil
}

func resolveUseExpression(expression Expr, params Params) (string, error) {
	switch value := expression.(type) {
	case VarExpr:
		return value.Name, nil
	case LitExpr:
		name, ok := value.Val.(string)
		if ok && strings.TrimSpace(name) != "" {
			return name, nil
		}
	case ParamExpr:
		name, ok := params[value.Name].(string)
		if ok && strings.TrimSpace(name) != "" {
			return name, nil
		}
		return "", fmt.Errorf("cypher: USE parameter $%s must resolve to a non-empty string", value.Name)
	case PropExpr:
		if namespace, ok := value.Target.(VarExpr); ok {
			return namespace.Name + "." + value.Key, nil
		}
	case CallExpr:
		if strings.EqualFold(value.Name, "graph.byName") || strings.EqualFold(value.Name, "graph.byElementId") {
			return resolveUseExpressionForRow(expression, params, nil)
		}
	}
	return "", fmt.Errorf("cypher: USE requires a database name or string parameter")
}

func resolveUseExpressionForRow(expression Expr, params Params, bindings map[string]any) (string, error) {
	if call, ok := expression.(CallExpr); ok && (strings.EqualFold(call.Name, "graph.byName") || strings.EqualFold(call.Name, "graph.byElementId")) {
		if len(call.Args) != 1 {
			return "", fmt.Errorf("cypher: %s() in USE requires one argument", call.Name)
		}
		value, err := evalExpr(row(bindings), NewEvalCtx(graph.New(), params), call.Args[0])
		if err != nil {
			return "", err
		}
		input, ok := value.(string)
		if !ok || strings.TrimSpace(input) == "" {
			return "", fmt.Errorf("cypher: %s() in USE requires a non-empty string", call.Name)
		}
		if strings.EqualFold(call.Name, "graph.byName") {
			return input, nil
		}
		name, ok := databaseFromElementID(input)
		if !ok {
			return "", fmt.Errorf("cypher: graph.byElementId() cannot resolve element id %q", input)
		}
		return name, nil
	}
	if variable, ok := expression.(VarExpr); ok && bindings != nil {
		if value, exists := bindings[variable.Name]; exists {
			name, ok := value.(string)
			if !ok || strings.TrimSpace(name) == "" {
				return "", fmt.Errorf("cypher: USE variable %q must resolve to a non-empty string", variable.Name)
			}
			return name, nil
		}
	}
	return resolveUseExpression(expression, params)
}

type Result struct {
	Columns              []string
	Rows                 [][]any
	RawRows              [][]any
	Statuses             []any
	Plan                 map[string]any
	Profile              map[string]any
	OperatorMeasurements []OperatorMeasurement
	// SystemUpdates counts the changes an administration command made to the
	// system catalog. Role, privilege, and database commands do not set it yet.
	SystemUpdates int
	unionProfile  *unionProfileMeasurement
}

type unionProfileMeasurement struct {
	Rows       int64
	TimeMicros int64
	DBHits     int64
	Left       *unionProfileMeasurement
	Right      *unionProfileMeasurement
}

type OperatorMeasurement struct {
	Rows                        int64
	TimeMicros                  int64
	DBHits                      int64
	OrderedOutputLimit          int64
	OrderedOutputLimitReadAhead int64
	ProjectionDBHits            int64
	ProjectionPropertyDBHits    int64
	SortPropertyDBHits          int64
	MatchPatternHits            []MatchPatternHits
	SortTimeMicros              int64
	ProjectionRows              int64
	OrderedTopRows              int64
	SkipRows                    int64
	LimitRows                   int64
	HasPagination               bool
	FilterRows                  int64
	FilterInputRows             int64
	FilterDBHits                int64
	FilterTimeMicros            int64
	HasFilter                   bool
	InlineFilters               map[string]InlineFilterMeasurement
	SubqueryMeasurements        []OperatorMeasurement
}

type InlineFilterMeasurement struct {
	InputRows  int64
	Rows       int64
	DBHits     int64
	TimeMicros int64
	// LabelTokenHits is the label-token share of DBHits, which only PIPELINED
	// reports.
	LabelTokenHits int64
}

type inlineFilterProfile struct {
	mu     sync.Mutex
	values map[string]InlineFilterMeasurement
}

func (p *inlineFilterProfile) record(expression string, inputRows, rows, dbHits, timeMicros int64) {
	p.recordLabelTest(expression, inputRows, rows, dbHits, 0, timeMicros)
}

func (p *inlineFilterProfile) recordLabelTest(expression string, inputRows, rows, dbHits, labelTokenHits, timeMicros int64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.values == nil {
		p.values = make(map[string]InlineFilterMeasurement)
	}
	value := p.values[expression]
	value.InputRows += inputRows
	value.Rows += rows
	value.DBHits += dbHits
	value.LabelTokenHits += labelTokenHits
	value.TimeMicros += timeMicros
	p.values[expression] = value
	p.mu.Unlock()
}

func (p *inlineFilterProfile) snapshot() map[string]InlineFilterMeasurement {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	values := make(map[string]InlineFilterMeasurement, len(p.values))
	for expression, value := range p.values {
		values[expression] = value
	}
	return values
}

type MatchPatternHits struct {
	IndependentStaticNodeScan    bool
	NodeScan                     int64
	Expand                       int64
	VariableLengthAdjacencyOpens int64
	OptionalExpandDBHits         int64
	OptionalExpandProfiled       bool
	RelationshipIndexRows        int64
	RelationshipIndexDBHits      int64
	RelationshipExpansions       map[int]RelationshipExpansionMeasurement
	TypeScanRows                 int64
	TypeScanMatchedRows          int64
	TypeScanMatchedRowsRecorded  bool
	TypeScanTokenHits            int64
	TypeScanEndpointLabelHits    int64
	// TypeScanEndpointLabelTokenHits is the label-token share of
	// TypeScanEndpointLabelHits, which only PIPELINED reports.
	TypeScanEndpointLabelTokenHits int64
	RelationshipTypeSelfLoop       bool
	Other                          int64
	NodeRows                       int64
	MatchedRows                    int64
	NodeIndexProbeRows             int64
	BoundTargetLabelRows           int64
	BoundTargetLabelDBHits         int64
	BoundTargetExpandDBHits        int64
	OptionalJoinMatchedRows        int64
	OrderedOutputLimitProbeHits    int64
	distinctBoundPairsByPattern    map[int]map[profiledBoundPair]int64
}

type profiledBoundPair struct {
	start     uint64
	end       uint64
	typ       string
	direction int
}

type RelationshipExpansionMeasurement struct {
	Rows                                          int64
	DBHits                                        int64
	OrderedOutputLimitProbeHits                   int64
	CandidateRelationships                        int64
	InputRows                                     int64
	InputRowsConsumed                             int64
	DistinctInputNodes                            int64
	DistinctExpansionEndpoints                    int64
	RelationshipGroupProbes                       int64
	DistinctBoundPairs                            int64
	DistinctBoundPairRelations                    int64
	DistinctBoundPairsWithPriorRelationshipGroups int64
	DistinctInputNodesWithPriorRelationshipGroups int64
	BoundInputRows                                int64
	MatchedInputRows                              int64
	EndpointLabelHits                             int64
	EndpointNodeRecordHits                        int64
	// AdjacencyReads is the store work of a Neo4j 5.26 SLOTTED Expand(All) over
	// the same input rows. PartialAdjacency marks an expansion that stopped
	// early, whose reads are therefore not known.
	AdjacencyReads   int64
	PartialAdjacency bool
}

type subqueryProfileCollector struct {
	mu           sync.Mutex
	measurements [][]OperatorMeasurement
}

func (c *subqueryProfileCollector) add(measurements []OperatorMeasurement) {
	if c == nil || len(measurements) == 0 {
		return
	}
	c.mu.Lock()
	c.measurements = append(c.measurements, cloneOperatorMeasurements(measurements))
	c.mu.Unlock()
}

func (c *subqueryProfileCollector) snapshot() []OperatorMeasurement {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return aggregateOperatorMeasurementSets(c.measurements)
}

func cloneOperatorMeasurements(source []OperatorMeasurement) []OperatorMeasurement {
	cloned := append([]OperatorMeasurement(nil), source...)
	for index := range cloned {
		cloned[index].MatchPatternHits = append([]MatchPatternHits(nil), source[index].MatchPatternHits...)
		for patternIndex := range cloned[index].MatchPatternHits {
			if source[index].MatchPatternHits[patternIndex].RelationshipExpansions != nil {
				cloned[index].MatchPatternHits[patternIndex].RelationshipExpansions = make(map[int]RelationshipExpansionMeasurement, len(source[index].MatchPatternHits[patternIndex].RelationshipExpansions))
				for segment, profile := range source[index].MatchPatternHits[patternIndex].RelationshipExpansions {
					cloned[index].MatchPatternHits[patternIndex].RelationshipExpansions[segment] = profile
				}
			}
		}
		cloned[index].SubqueryMeasurements = cloneOperatorMeasurements(source[index].SubqueryMeasurements)
		if source[index].InlineFilters != nil {
			cloned[index].InlineFilters = make(map[string]InlineFilterMeasurement, len(source[index].InlineFilters))
			for expression, value := range source[index].InlineFilters {
				cloned[index].InlineFilters[expression] = value
			}
		}
	}
	return cloned
}

func aggregateOperatorMeasurementSets(sets [][]OperatorMeasurement) []OperatorMeasurement {
	length := 0
	for _, set := range sets {
		length = max(length, len(set))
	}
	if length == 0 {
		return nil
	}
	result := make([]OperatorMeasurement, length)
	var nestedSets = make([][][]OperatorMeasurement, length)
	for _, set := range sets {
		for index, measurement := range set {
			target := &result[index]
			target.Rows += measurement.Rows
			target.TimeMicros += measurement.TimeMicros
			target.DBHits += measurement.DBHits
			target.OrderedOutputLimit = max(target.OrderedOutputLimit, measurement.OrderedOutputLimit)
			target.OrderedOutputLimitReadAhead = max(target.OrderedOutputLimitReadAhead, measurement.OrderedOutputLimitReadAhead)
			if len(target.MatchPatternHits) < len(measurement.MatchPatternHits) {
				target.MatchPatternHits = append(target.MatchPatternHits, make([]MatchPatternHits, len(measurement.MatchPatternHits)-len(target.MatchPatternHits))...)
			}
			for patternIndex, hits := range measurement.MatchPatternHits {
				target.MatchPatternHits[patternIndex].IndependentStaticNodeScan = target.MatchPatternHits[patternIndex].IndependentStaticNodeScan || hits.IndependentStaticNodeScan
				target.MatchPatternHits[patternIndex].NodeScan += hits.NodeScan
				target.MatchPatternHits[patternIndex].NodeIndexProbeRows += hits.NodeIndexProbeRows
				target.MatchPatternHits[patternIndex].Expand += hits.Expand
				target.MatchPatternHits[patternIndex].OptionalExpandDBHits += hits.OptionalExpandDBHits
				target.MatchPatternHits[patternIndex].OptionalExpandProfiled = target.MatchPatternHits[patternIndex].OptionalExpandProfiled || hits.OptionalExpandProfiled
				target.MatchPatternHits[patternIndex].VariableLengthAdjacencyOpens += hits.VariableLengthAdjacencyOpens
				target.MatchPatternHits[patternIndex].RelationshipIndexRows += hits.RelationshipIndexRows
				target.MatchPatternHits[patternIndex].RelationshipIndexDBHits += hits.RelationshipIndexDBHits
				if len(hits.RelationshipExpansions) > 0 {
					bySegment := target.MatchPatternHits[patternIndex].RelationshipExpansions
					if bySegment == nil {
						bySegment = make(map[int]RelationshipExpansionMeasurement, len(hits.RelationshipExpansions))
						target.MatchPatternHits[patternIndex].RelationshipExpansions = bySegment
					}
					for segment, profile := range hits.RelationshipExpansions {
						current := bySegment[segment]
						current.Rows += profile.Rows
						current.DBHits += profile.DBHits
						current.OrderedOutputLimitProbeHits += profile.OrderedOutputLimitProbeHits
						current.CandidateRelationships += profile.CandidateRelationships
						current.InputRows += profile.InputRows
						current.InputRowsConsumed += profile.InputRowsConsumed
						current.DistinctInputNodes += profile.DistinctInputNodes
						current.DistinctExpansionEndpoints += profile.DistinctExpansionEndpoints
						current.RelationshipGroupProbes += profile.RelationshipGroupProbes
						current.DistinctBoundPairs += profile.DistinctBoundPairs
						current.DistinctBoundPairRelations += profile.DistinctBoundPairRelations
						current.DistinctBoundPairsWithPriorRelationshipGroups += profile.DistinctBoundPairsWithPriorRelationshipGroups
						current.DistinctInputNodesWithPriorRelationshipGroups += profile.DistinctInputNodesWithPriorRelationshipGroups
						current.BoundInputRows += profile.BoundInputRows
						current.MatchedInputRows += profile.MatchedInputRows
						current.EndpointLabelHits += profile.EndpointLabelHits
						current.EndpointNodeRecordHits += profile.EndpointNodeRecordHits
						current.AdjacencyReads += profile.AdjacencyReads
						current.PartialAdjacency = current.PartialAdjacency || profile.PartialAdjacency
						bySegment[segment] = current
					}
				}
				target.MatchPatternHits[patternIndex].TypeScanRows += hits.TypeScanRows
				target.MatchPatternHits[patternIndex].TypeScanMatchedRows += hits.TypeScanMatchedRows
				target.MatchPatternHits[patternIndex].TypeScanMatchedRowsRecorded = target.MatchPatternHits[patternIndex].TypeScanMatchedRowsRecorded || hits.TypeScanMatchedRowsRecorded
				target.MatchPatternHits[patternIndex].TypeScanTokenHits += hits.TypeScanTokenHits
				target.MatchPatternHits[patternIndex].TypeScanEndpointLabelHits += hits.TypeScanEndpointLabelHits
				target.MatchPatternHits[patternIndex].TypeScanEndpointLabelTokenHits += hits.TypeScanEndpointLabelTokenHits
				target.MatchPatternHits[patternIndex].Other += hits.Other
				target.MatchPatternHits[patternIndex].NodeRows += hits.NodeRows
				target.MatchPatternHits[patternIndex].MatchedRows += hits.MatchedRows
				target.MatchPatternHits[patternIndex].BoundTargetLabelRows += hits.BoundTargetLabelRows
				target.MatchPatternHits[patternIndex].BoundTargetLabelDBHits += hits.BoundTargetLabelDBHits
				target.MatchPatternHits[patternIndex].BoundTargetExpandDBHits += hits.BoundTargetExpandDBHits
				target.MatchPatternHits[patternIndex].OrderedOutputLimitProbeHits += hits.OrderedOutputLimitProbeHits
				target.MatchPatternHits[patternIndex].OptionalJoinMatchedRows += hits.OptionalJoinMatchedRows
				target.MatchPatternHits[patternIndex].RelationshipTypeSelfLoop = target.MatchPatternHits[patternIndex].RelationshipTypeSelfLoop || hits.RelationshipTypeSelfLoop
			}
			target.SortTimeMicros += measurement.SortTimeMicros
			target.ProjectionRows += measurement.ProjectionRows
			target.SkipRows += measurement.SkipRows
			target.LimitRows += measurement.LimitRows
			target.FilterRows += measurement.FilterRows
			target.FilterInputRows += measurement.FilterInputRows
			target.FilterDBHits += measurement.FilterDBHits
			target.FilterTimeMicros += measurement.FilterTimeMicros
			target.HasPagination = target.HasPagination || measurement.HasPagination
			target.HasFilter = target.HasFilter || measurement.HasFilter
			for expression, value := range measurement.InlineFilters {
				if target.InlineFilters == nil {
					target.InlineFilters = make(map[string]InlineFilterMeasurement)
				}
				current := target.InlineFilters[expression]
				current.InputRows += value.InputRows
				current.Rows += value.Rows
				current.DBHits += value.DBHits
				current.TimeMicros += value.TimeMicros
				current.LabelTokenHits += value.LabelTokenHits
				target.InlineFilters[expression] = current
			}
			if len(measurement.SubqueryMeasurements) != 0 {
				nestedSets[index] = append(nestedSets[index], measurement.SubqueryMeasurements)
			}
		}
	}
	for index := range result {
		result[index].SubqueryMeasurements = aggregateOperatorMeasurementSets(nestedSets[index])
	}
	return result
}

type ProjectionProfileStats struct {
	ProjectionRows           int64
	OrderedTopRows           int64
	ProjectionPropertyDBHits int64
	SortPropertyDBHits       int64
	SkipRows                 int64
	LimitRows                int64
	FilterRows               int64
	FilterInputRows          int64
	FilterDBHits             int64
	FilterTimeMicros         int64
	HasFilter                bool
}

const profileMeasurementsParam = "__gql.profileMeasurements"
const profileDBHitsParam = "__gql.profileDBHits"
const profileSortTimeParam = "__gql.profileSortTime"
const profileFilterInputRowsParam = "__gql.profileFilterInputRows"
const profileFilterDBHitsParam = "__gql.profileFilterDBHits"
const profileFilterTimeParam = "__gql.profileFilterTime"
const profileMatchPatternHitsParam = "__gql.profileMatchPatternHits"
const profileBoundRelationshipInputsParam = "__gql.profileBoundRelationshipInputs"
const profileDependentMatchAfterWithParam = "__gql.profileDependentMatchAfterWith"
const profileInlineFiltersParam = "__gql.profileInlineFilters"
const profileSubqueryCollectorParam = "__gql.profileSubqueryCollector"
const profilePlanForMatchExecutionParam = "__gql.profilePlanForMatchExecution"
const boundedTargetLabelScanAfterLimitParam = "__gql.boundedTargetLabelScanAfterLimit"

// ExplainedQueryPlanParam tells the executor that this database handle has
// already prepared the same query with EXPLAIN, mirroring Neo4j's cached-plan
// execution path for PROFILE and ordinary subsequent executions.
const ExplainedQueryPlanParam = "__gql.explainedQueryPlan"

// TransactionBatchCommitParam is reserved for database adapters that persist
// each successful CALL ... IN TRANSACTIONS batch before continuing.
const TransactionBatchCommitParam = "__gql.transactionBatchCommit"
const TransactionBatchRefreshParam = "__gql.transactionBatchRefresh"
const localTransactionCommitJournalParam = "__gql.localTransactionCommitJournal"

const subqueryImportedVariablesParam = "__gql.subqueryImportedVariables"

// paramsWithSubqueryImports marks the scope-clause variables that remain
// visible across WITH projections inside this one CALL subquery.
func paramsWithSubqueryImports(params Params, imported []string) Params {
	copyParams := make(Params, len(params)+1)
	for key, value := range params {
		copyParams[key] = value
	}
	if imported != nil {
		copyParams[subqueryImportedVariablesParam] = append([]string(nil), imported...)
	} else {
		copyParams[subqueryImportedVariablesParam] = []string(nil)
	}
	return copyParams
}

// TransactionBatchCommitFunc persists the candidate graph for an inner batch.
type TransactionBatchCommitFunc func(before, candidate *graph.Graph) error

// TransactionBatchRefreshFunc returns the latest committed graph after a
// transient batch commit error so ON ERROR RETRY can reevaluate against fresh data.
type TransactionBatchRefreshFunc func() *graph.Graph

// WireRows returns typed rows when the projection retained them, otherwise the
// rendered rows. This lets Bolt preserve temporal/spatial values without
// changing CLI, MCP, or TCK output semantics.
func (r *Result) WireRows() [][]any {
	if len(r.RawRows) != 0 {
		return r.RawRows
	}
	return r.Rows
}

// RowCount returns the number of rows.
func (r *Result) RowCount() int { return len(r.Rows) }

// HasCreate reports whether the query mutates the graph.
func HasCreate(q *Query) bool { return HasWrite(q) }

// HasTransactionalSubquery reports whether execution contains a subquery that
// commits independently from the surrounding statement.
func HasTransactionalSubquery(q *Query) bool {
	if q == nil {
		return false
	}
	for _, clause := range q.Clauses {
		switch value := clause.(type) {
		case UnionClause:
			if HasTransactionalSubquery(value.Query) {
				return true
			}
		case SubqueryClause:
			if value.InTransactions || HasTransactionalSubquery(&Query{Clauses: value.Clauses}) {
				return true
			}
		case ForeachClause:
			if hasTransactionalClause(value.Updates) {
				return true
			}
		}
	}
	return HasTransactionalSubquery(q.UnionLeft) || HasTransactionalSubquery(q.Union) || HasTransactionalSubquery(q.NextQuery)
}

// HasLoadCSV reports whether a query or any non-transactional nested clause
// reads an external CSV source.
func HasLoadCSV(q *Query) bool {
	if q == nil {
		return false
	}
	for _, clause := range q.Clauses {
		switch value := clause.(type) {
		case LoadCSVClause:
			return true
		case UnionClause:
			if HasLoadCSV(value.Query) {
				return true
			}
		case SubqueryClause:
			if HasLoadCSV(&Query{Clauses: value.Clauses}) {
				return true
			}
		case ForeachClause:
			if hasLoadCSVClauses(value.Updates) {
				return true
			}
		}
	}
	return HasLoadCSV(q.UnionLeft) || HasLoadCSV(q.Union) || HasLoadCSV(q.NextQuery)
}

func hasLoadCSVClauses(clauses []Clause) bool {
	return HasLoadCSV(&Query{Clauses: clauses})
}

func hasTransactionalClause(clauses []Clause) bool {
	return HasTransactionalSubquery(&Query{Clauses: clauses})
}

// HasWrite reports whether any clause mutates the graph. A call to a registered write-mode
// procedure also counts as a write, so such calls execute against an atomic working copy that
// commits only on success (matching Neo4j's transactional CALL semantics).
func HasWrite(q *Query) bool {
	if q == nil {
		return false
	}
	if hasWriteClauses(q.Clauses) {
		return true
	}
	return HasWrite(q.UnionLeft) || HasWrite(q.Union) || HasWrite(q.NextQuery)
}

func hasWriteClauses(clauses []Clause) bool {
	for _, c := range clauses {
		switch cc := c.(type) {
		case CreateClause, MergeClause, SetClause, RemoveClause, DeleteClause, ForeachClause:
			return true
		case CallClause:
			if procedureIsWrite(cc.Proc) {
				return true
			}
		case SubqueryClause:
			if hasWriteClauses(cc.Clauses) {
				return true
			}
		case UnionClause:
			if HasWrite(cc.Query) {
				return true
			}
		case ConditionalClause:
			for _, branch := range cc.Branches {
				if HasWrite(branch.Query) {
					return true
				}
			}
			if HasWrite(cc.Else) {
				return true
			}
		}
	}
	return false
}

// Exec runs a parsed query against the graph g without parameters.
func Exec(g *graph.Graph, q *Query) (*Result, error) { return ExecParams(g, q, nil) }

// ExecParams runs a parsed query against g with parameters. Write queries
// execute atomically against a clone, so a failure leaves g unchanged.
func ExecParams(g *graph.Graph, q *Query, p Params) (*Result, error) {
	return execParams(g, q, p, nil, nil)
}

// ExecParamsFromRows executes a query with an explicit set of input rows.
// It is used by table-producing administration commands that hand off their
// YIELD columns to the ordinary Cypher clause pipeline.
func ExecParamsFromRows(g *graph.Graph, q *Query, p Params, input []map[string]any) (*Result, error) {
	return ExecParamsFromRowsWithInitialVariables(g, q, p, input, nil)
}

// ExecParamsFromRowsWithInitialVariables is like ExecParamsFromRows, but also
// declares the input-row columns when input is empty. This preserves the
// semantic scope of table sources such as SHOW ... YIELD over zero rows.
func ExecParamsFromRowsWithInitialVariables(g *graph.Graph, q *Query, p Params, input []map[string]any, declaredVariables []string) (*Result, error) {
	rows := make([]row, len(input))
	nameSet := map[string]bool{}
	for _, name := range declaredVariables {
		nameSet[name] = true
	}
	for i, values := range input {
		rows[i] = row{}
		for key, value := range values {
			rows[i][key] = value
			nameSet[key] = true
		}
	}
	names := make([]string, 0, len(nameSet))
	for name := range nameSet {
		names = append(names, name)
	}
	sort.Strings(names)
	return execParams(g, q, p, rows, names)
}

// cypherVersionOf returns the version that the query names, or the default of
// the database.
func cypherVersionOf(q *Query, p Params) string {
	if q.CypherVersion != "" {
		return q.CypherVersion
	}
	if configured, ok := p[CypherVersionParam].(string); ok && configured != "" {
		return configured
	}
	return "5"
}

func execParams(g *graph.Graph, q *Query, p Params, input []row, initialVariables []string) (result *Result, err error) {
	defer recoverPanic(&err)
	version := cypherVersionOf(q, p)
	if err := analyzeQueryForVersion(q, initialVariables, version); err != nil {
		return nil, err
	}
	if err := validatePlannerIndexHints(g, q); err != nil {
		return nil, syntaxError(err)
	}
	if database, selected, err := ResolveUseDatabase(q, p); err != nil {
		return nil, err
	} else if selected {
		resolved, _ := p[ResolvedDatabaseParam].(string)
		if resolved == "" {
			return nil, fmt.Errorf("cypher: USE %q requires database-manager routing", database)
		}
	}
	if q.RequiresCypher25 && !strings.HasPrefix(strings.TrimSpace(version), "25") {
		return nil, syntaxError(fmt.Errorf("cypher: this syntax requires Cypher 25"))
	}
	if !strings.HasPrefix(strings.TrimSpace(version), "25") {
		if err := checkReadsAfterWrites(q); err != nil {
			return nil, syntaxError(err)
		}
	}
	if err := validatePlannerOptions(q); err != nil {
		return nil, err
	}
	versionParams := make(Params, len(p)+1)
	for key, value := range p {
		versionParams[key] = value
	}
	versionParams[CypherVersionParam] = version
	p = versionParams
	if q.Explain {
		planned := optimizeQuery(g, q, p)
		return &Result{Columns: queryOutputColumns(q), Plan: describeQueryPlan(g, planned, p), Statuses: missingHintedIndexStatuses(g, q)}, nil
	}
	if q.Profile {
		profileParams := make(Params, len(p)+3)
		for key, value := range p {
			profileParams[key] = value
		}
		profileParams[profileMeasurementsParam] = true
		profileParams[profileDBHitsParam] = &atomic.Int64{}
		profileParams[profiledPropertyReadsParam] = newProfiledPropertyReadTracker(effectiveQueryRuntime(q) == "slotted")
		p = profileParams
	}
	collector, hasCollector := p[QueryStatusCollectorParam].(*QueryStatusCollector)
	ownsCollector := !hasCollector
	if ownsCollector {
		collector = &QueryStatusCollector{}
		collector.Add(missingHintedIndexStatuses(g, q)...)
		collectorParams := make(Params, len(p)+1)
		for key, value := range p {
			collectorParams[key] = value
		}
		collectorParams[QueryStatusCollectorParam] = collector
		p = collectorParams
	}
	if input == nil {
		if spec, ok := nodeCountStoreQueryForParams(q, p); ok {
			started := time.Now()
			count := executeNodeCountStore(g, spec)
			result := &Result{Columns: []string{spec.column}, Rows: [][]any{{count}}, RawRows: [][]any{{count}}}
			if ownsCollector {
				result.Statuses = append(result.Statuses, collector.Snapshot()...)
			}
			if q.Profile {
				result.OperatorMeasurements = []OperatorMeasurement{
					{Rows: 1, DBHits: 1},
					{Rows: 1},
				}
				plan := describeQueryProfilePlan(g, q, p)
				result.Profile = describeQueryProfileFromPlan(plan, q, result.OperatorMeasurements, 1, time.Since(started).Microseconds(), g)
			}
			return result, nil
		}
	}
	// Streaming full-scan aggregate fast path: for a single unanchored relationship MATCH followed by a pure-aggregate
	// RETURN (no group keys), stream every matching edge into one aggregate group instead of materializing all rows in
	// memory. This keeps intermediate memory O(1) so a billion-edge scan stays feasible and avoids any temp-table blowup.
	if input == nil && !q.Profile {
		if res, ok, serr := streamFullScanAggregate(g, q, p); ok {
			return res, serr
		}
	}
	queryResources := &queryResourceCleanup{}
	resourceParams := make(Params, len(p)+1)
	for key, value := range p {
		resourceParams[key] = value
	}
	resourceParams[queryResourceCleanupParam] = queryResources
	p = resourceParams
	defer queryResources.close()
	target := g
	if HasWrite(q) {
		target = graph.Clone(g)
	}
	// Keep ordinary outer writes atomic while journaling successful inner
	// commits. On statement failure only those inner commits are published to
	// the caller's graph; on success the complete working image is published.
	// Database adapters provide their own durable-store callback.
	var localBatchJournal *localTransactionCommitJournal
	if HasTransactionalSubquery(q) {
		p, localBatchJournal = paramsWithLocalTransactionBatchCommit(p)
	}
	planned := optimizeQuery(target, q, p)
	var profilePlan map[string]any
	if q.Profile {
		profilePlan = describeQueryProfilePlan(target, planned, p)
		profilePlanParams := make(Params, len(p)+1)
		for key, value := range p {
			profilePlanParams[key] = value
		}
		profilePlanParams[profilePlanForMatchExecutionParam] = profilePlan
		p = profilePlanParams
	}
	started := time.Now()
	res, err := execOnFrom(target, planned, p, input)
	if err != nil {
		if localBatchJournal != nil {
			if commitErr := localBatchJournal.commitTo(g); commitErr != nil {
				return nil, fmt.Errorf("cypher: committing successful transactional batches after query failure: %w (original error: %v)", commitErr, err)
			}
		}
		return nil, err
	}
	if ownsCollector && res != nil {
		res.Statuses = append(res.Statuses, collector.Snapshot()...)
	}
	if q.Profile && res != nil {
		res.Profile = describeQueryProfileFromPlan(profilePlan, planned, res.OperatorMeasurements, int64(res.RowCount()), time.Since(started).Microseconds(), target)
		applyUnionProfileMeasurements(res.Profile, planned, res.unionProfile)
	}
	if target != g {
		graph.ReplaceInto(g, target)
	}
	return res, nil
}

// validatePlannerOptions keeps CYPHER planner options from silently claiming
// support for planner implementations that the embedded engine does not have.
// cost and idp use the statistics-aware planner; dp uses its exhaustive
// dependency-valid pattern ordering. The latter is currently the same search
// strategy as the embedded planner's normal path, but remains explicit so a
// future bounded cost planner can distinguish it without changing parsing.
func validatePlannerOptions(query *Query) error {
	if query == nil {
		return nil
	}
	if planner, ok := query.Options["planner"]; ok {
		switch strings.ToLower(planner) {
		case "cost", "idp", "dp":
		default:
			return fmt.Errorf("cypher: unsupported planner %q (supported: cost, idp, dp)", planner)
		}
	}
	if runtime, ok := query.Options["runtime"]; ok {
		switch strings.ToLower(runtime) {
		case "slotted", "pipelined":
		default:
			return fmt.Errorf("cypher: unsupported runtime %q (supported: pipelined, slotted)", runtime)
		}
	}
	if err := validatePlannerOptions(query.UnionLeft); err != nil {
		return err
	}
	if err := validatePlannerOptions(query.Union); err != nil {
		return err
	}
	if err := validatePlannerOptions(query.NextQuery); err != nil {
		return err
	}
	return nil
}

// effectiveQueryRuntime returns the runtime the query will actually use.
// GrafQLite's row-oriented executor defaults to Neo4j Community's SLOTTED
// runtime; PIPELINED is selected only when explicitly requested.
func effectiveQueryRuntime(query *Query) string {
	if query == nil {
		return "slotted"
	}
	if runtime := strings.ToLower(strings.TrimSpace(query.Options["runtime"])); runtime != "" {
		return runtime
	}
	return "slotted"
}

// ValidateQueryOptions checks parsed CYPHER planner and runtime options before
// adapters that dispatch schema or administrative statements outside Exec.
func ValidateQueryOptions(query *Query) error {
	return validatePlannerOptions(query)
}

func execOn(g *graph.Graph, q *Query, p Params) (*Result, error) {
	return execOnFrom(g, q, p, nil)
}

func execOnFrom(g *graph.Graph, q *Query, p Params, input []row) (*Result, error) {
	if input == nil {
		input = []row{{}}
	}
	if q.NextQuery != nil {
		base := *q
		next := base.NextQuery
		base.NextQuery = nil
		previous, err := execOnFrom(g, &base, p, input)
		if err != nil {
			return nil, err
		}
		continuedInput := make([]row, 0, len(previous.WireRows()))
		for _, values := range previous.WireRows() {
			bindings := make(row, len(previous.Columns))
			for index, column := range previous.Columns {
				if index < len(values) {
					bindings[column] = values[index]
				}
			}
			continuedInput = append(continuedInput, bindings)
		}
		continued, err := execOnFrom(g, next, p, continuedInput)
		if err != nil {
			return nil, err
		}
		continued.OperatorMeasurements = append(previous.OperatorMeasurements, continued.OperatorMeasurements...)
		return continued, nil
	}
	profiled, _ := p[profileMeasurementsParam].(bool)
	var unionStarted time.Time
	if profiled && q.Union != nil {
		unionStarted = time.Now()
	}
	if q.Union != nil && q.UnionLeft == nil {
		lastNext := -1
		for index, clause := range q.Clauses {
			if _, ok := clause.(NextClause); ok {
				lastNext = index
			}
		}
		if lastNext >= 0 {
			// A UNION following NEXT receives the complete preceding result table
			// as input to every arm. Run the pipeline up to NEXT once, then fork
			// that table into the sequential left segment and UNION right branch.
			prefix := make([]Clause, 0, lastNext+1)
			prefix = append(prefix, q.Clauses[:lastNext]...)
			prefix = append(prefix, NextClause{})
			prefixParams := p
			var prefixCollector *subqueryProfileCollector
			var prefixMeasurements []OperatorMeasurement
			if profiled {
				prefixCollector = &subqueryProfileCollector{}
				prefixParams = make(Params, len(p)+1)
				for key, value := range p {
					prefixParams[key] = value
				}
				prefixParams[profileSubqueryCollectorParam] = prefixCollector
			}
			rows, _, err := runClauses(g, prefix, prefixParams, input)
			if err != nil {
				return nil, err
			}
			if prefixCollector != nil {
				prefixMeasurements = prefixCollector.snapshot()
				if outerCollector, ok := p[profileSubqueryCollectorParam].(*subqueryProfileCollector); ok {
					outerCollector.add(prefixMeasurements)
				}
			}
			leftQuery := &Query{
				Clauses:          q.Clauses[lastNext+1:],
				CypherVersion:    q.CypherVersion,
				RequiresCypher25: q.RequiresCypher25,
				Options:          q.Options,
			}
			left, err := execOnFrom(g, leftQuery, p, rows)
			if err != nil {
				return nil, err
			}
			if prefixCollector != nil {
				left.OperatorMeasurements = append(prefixMeasurements, left.OperatorMeasurements...)
			}
			right, err := execOnFrom(g, q.Union, p, rows)
			if err != nil {
				return nil, err
			}
			merged, err := mergeUnion(left, right, q.UnionAll)
			if err != nil {
				return nil, err
			}
			if profiled {
				merged.unionProfile = &unionProfileMeasurement{
					Rows: int64(merged.RowCount()), TimeMicros: time.Since(unionStarted).Microseconds(),
					Left: left.unionProfile, Right: right.unionProfile,
				}
			}
			return merged, nil
		}
	}
	if result, handled, err := executeAdaptiveOrderedLimit(g, q, p, input); handled || err != nil {
		return result, err
	}
	var res *Result
	var err error
	if q.UnionLeft != nil {
		res, err = execOnFrom(g, q.UnionLeft, p, input)
	} else {
		res, err = execClausesFrom(g, q.Clauses, p, input)
	}
	if err != nil {
		return nil, err
	}
	if q.Union != nil {
		left := res
		right, err := execOnFrom(g, q.Union, p, input)
		if err != nil {
			return nil, err
		}
		res, err = mergeUnion(res, right, q.UnionAll)
		if err != nil {
			return nil, err
		}
		if profiled {
			res.unionProfile = &unionProfileMeasurement{
				Rows: int64(res.RowCount()), TimeMicros: time.Since(unionStarted).Microseconds(),
				Left: left.unionProfile, Right: right.unionProfile,
			}
		}
	}
	return res, nil
}

func mergeUnion(left, right *Result, all bool) (*Result, error) {
	if len(left.Columns) != len(right.Columns) {
		return nil, fmt.Errorf("cypher: UNION queries must return the same number of columns")
	}
	if !slices.Equal(left.Columns, right.Columns) {
		// The columns can have another order. The first part decides it.
		positions := make([]int, len(left.Columns))
		for i, column := range left.Columns {
			if positions[i] = slices.Index(right.Columns, column); positions[i] < 0 {
				return nil, fmt.Errorf("cypher: UNION queries must return the same column names")
			}
		}
		ordered := *right
		ordered.Columns, ordered.Rows, ordered.RawRows = left.Columns, reorderColumns(right.Rows, positions), reorderColumns(right.RawRows, positions)
		right = &ordered
	}
	res := &Result{Columns: left.Columns}
	seen := map[string]bool{}
	for _, source := range []*Result{left, right} {
		for index, r := range source.Rows {
			// Rows has the contents of an entity, which tell apart entities with
			// the same ID in two databases. RawRows has the types of all values.
			key := groupingKey(r)
			if index < len(source.RawRows) {
				key += groupingKey(source.RawRows[index])
			}
			if !all && seen[key] {
				continue
			}
			seen[key] = true
			res.Rows = append(res.Rows, r)
			if index < len(source.RawRows) {
				res.RawRows = append(res.RawRows, source.RawRows[index])
			} else {
				res.RawRows = append(res.RawRows, r)
			}
		}
	}
	res.OperatorMeasurements = append(res.OperatorMeasurements, left.OperatorMeasurements...)
	res.OperatorMeasurements = append(res.OperatorMeasurements, right.OperatorMeasurements...)
	operator := "Union"
	if all {
		operator = "UnionAll"
	}
	if left.Plan != nil && right.Plan != nil {
		leftRows, _ := left.Plan["estimatedRows"].(float64)
		rightRows, _ := right.Plan["estimatedRows"].(float64)
		res.Plan = map[string]any{
			"operatorType": operator, "args": map[string]any{},
			"identifiers": stringValues(res.Columns), "estimatedRows": leftRows + rightRows,
			"children": []any{left.Plan, right.Plan},
		}
		addEstimatedRowsArguments(res.Plan)
	}
	if left.Profile != nil && right.Profile != nil {
		leftTime, _ := left.Profile["time"].(int64)
		rightTime, _ := right.Profile["time"].(int64)
		leftHits, _ := left.Profile["dbHits"].(int64)
		rightHits, _ := right.Profile["dbHits"].(int64)
		res.Profile = map[string]any{
			"operatorType": operator, "args": map[string]any{},
			"identifiers": stringValues(res.Columns), "children": []any{left.Profile, right.Profile},
			"estimatedRows": planEstimatedRows(left.Profile) + planEstimatedRows(right.Profile),
			"rows":          int64(res.RowCount()), "time": leftTime + rightTime, "dbHits": leftHits + rightHits,
		}
		addEstimatedRowsArguments(res.Profile)
	}
	return res, nil
}

func reorderColumns(rows [][]any, positions []int) [][]any {
	ordered := make([][]any, len(rows))
	for i, values := range rows {
		ordered[i] = make([]any, len(positions))
		for j, position := range positions {
			ordered[i][j] = values[position]
		}
	}
	return ordered
}

func planEstimatedRows(plan map[string]any) float64 {
	rows, _ := plan["estimatedRows"].(float64)
	return rows
}

// MergeUnionResults combines independently executed query parts using the
// same column validation, DISTINCT, and typed-row behavior as a local UNION.
func MergeUnionResults(left, right *Result, all bool) (*Result, error) {
	return mergeUnion(left, right, all)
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

// optionalMatchRows implements OPTIONAL MATCH for a single pattern against each
// input row. Each row is extended with its matches of pat; a row matching
// nothing is preserved by nulling the pattern's not-yet-bound variables. The WHERE
// predicate filters only which matches are kept, so a row that fails it entirely
// still survives with nulls (per OPTIONAL MATCH semantics).
