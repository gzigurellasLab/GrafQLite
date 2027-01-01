package cypher

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// row is one set of variable bindings, mapping variable names to values.
type row map[string]any

// Params are query parameters referenced by $name.
type Params map[string]any

// SubqueryRouter routes a CALL subquery whose first clause is USE to another
// database while preserving its correlated input rows.
type SubqueryRouter func(database string, query *Query, source string, params Params, input map[string]any) (*Result, error)

// TransactionSubqueryRouter commits one CALL ... IN TRANSACTIONS batch on a
// routed database and returns its correlated output rows.
type TransactionSubqueryRow struct {
	InputIndex int
	Values     map[string]any
}

type TransactionSubqueryRouter func(database string, query *Query, source string, params Params, inputs []map[string]any) ([]TransactionSubqueryRow, error)

// QueryStatusCollector gathers notifications from routed subqueries so the
// enclosing Bolt result can report statuses produced by remote constituents.
type QueryStatusCollector struct {
	mu       sync.Mutex
	statuses []any
}

func (collector *QueryStatusCollector) Add(statuses ...any) {
	if collector == nil || len(statuses) == 0 {
		return
	}
	collector.mu.Lock()
	collector.statuses = append(collector.statuses, statuses...)
	collector.mu.Unlock()
}

func (collector *QueryStatusCollector) Snapshot() []any {
	if collector == nil {
		return nil
	}
	collector.mu.Lock()
	defer collector.mu.Unlock()
	return append([]any(nil), collector.statuses...)
}

// SubqueryRouterParam is the reserved Params key used by database managers to
// provide composite-database routing to the executor.
const SubqueryRouterParam = "__gql.subqueryRouter"

// TransactionSubqueryRouterParam installs cross-database transactional CALL routing.
const TransactionSubqueryRouterParam = "__gql.transactionSubqueryRouter"

// RoutedDatabaseAuthorizer checks access immediately before a routed CALL
// subquery or transactional batch executes against its selected database.
type RoutedDatabaseAuthorizer func(database string, query *Query, source string, params Params) (Params, error)

const RoutedDatabaseAuthorizerParam = "__gql.routedDatabaseAuthorizer"

// UserFunctionAuthorizer checks a registered user function at the point where
// evaluation reaches the call. This is important for conditional query parts:
// functions in unselected branches must not be authorized as if invoked.
type UserFunctionAuthorizer func(name string) (boosted bool, err error)

const UserFunctionAuthorizerParam = "__gql.userFunctionAuthorizer"

const QueryStatusCollectorParam = "__gql.queryStatusCollector"

// GraphNamesParam supplies the composite constituents visible to graph.names().
const GraphNamesParam = "__gql.graphNames"

// GraphPropertiesParam supplies properties attached to visible composite aliases.
const GraphPropertiesParam = "__gql.graphProperties"

// CypherVersionParam carries the query's explicit language version into
// expression evaluation. Queries without a version prefix use Cypher 5.
const CypherVersionParam = "__gql.cypherVersion"

// TransactionTimeParam carries the fixed clock captured when a Bolt working
// transaction began.
const TransactionTimeParam = "__gql.transactionTime"

// EntityAccessFilter is an optional row-visibility predicate installed by
// authenticated adapters. It is evaluated for graph entities during MATCH so
// access policies constrain returned rows, not only query authorization.
type EntityAccessFilter func(kind string, entity any, g *graph.Graph) (bool, error)

const EntityAccessFilterParam = "__gql.entityAccessFilter"

// EntityPropertyAccessFilter controls visibility of individual properties on
// matched graph entities, independently from entity traversal privileges.
type EntityPropertyAccessFilter func(kind string, entity any, property string, g *graph.Graph) (bool, error)

const EntityPropertyAccessFilterParam = "__gql.entityPropertyAccessFilter"

// EntityPropertyWriteTracker records properties written during the current
// authenticated query so a caller may observe its own writes without gaining
// access to pre-existing values of that property.
type EntityPropertyWriteTracker struct {
	mu      sync.RWMutex
	written map[entityPropertyWrite]struct{}
}

type entityPropertyWrite struct {
	kind     string
	entityID uint64
	property string
}

// EntityPropertyWriteTrackerParam is the reserved query-parameter key for the
// protocol adapter's query-local write tracker.
const EntityPropertyWriteTrackerParam = "__gql.entityPropertyWriteTracker"

func NewEntityPropertyWriteTracker() *EntityPropertyWriteTracker {
	return &EntityPropertyWriteTracker{written: make(map[entityPropertyWrite]struct{})}
}

func (tracker *EntityPropertyWriteTracker) Record(kind string, entity any, property string) {
	if tracker == nil || property == "" {
		return
	}
	var entityID uint64
	switch value := entity.(type) {
	case *graph.Node:
		if !strings.EqualFold(kind, "NODE") {
			return
		}
		entityID = value.ID
	case *graph.Relationship:
		if !strings.EqualFold(kind, "RELATIONSHIP") {
			return
		}
		entityID = value.ID
	default:
		return
	}
	tracker.mu.Lock()
	if tracker.written == nil {
		tracker.written = make(map[entityPropertyWrite]struct{})
	}
	tracker.written[entityPropertyWrite{kind: strings.ToUpper(kind), entityID: entityID, property: property}] = struct{}{}
	tracker.mu.Unlock()
}

func (tracker *EntityPropertyWriteTracker) WasWritten(kind string, entity any, property string) bool {
	if tracker == nil || property == "" {
		return false
	}
	var entityID uint64
	switch value := entity.(type) {
	case *graph.Node:
		if !strings.EqualFold(kind, "NODE") {
			return false
		}
		entityID = value.ID
	case *graph.Relationship:
		if !strings.EqualFold(kind, "RELATIONSHIP") {
			return false
		}
		entityID = value.ID
	default:
		return false
	}
	tracker.mu.RLock()
	_, ok := tracker.written[entityPropertyWrite{kind: strings.ToUpper(kind), entityID: entityID, property: property}]
	tracker.mu.RUnlock()
	return ok
}

// LoadCSVAccess pins a network CSV request to the IP that was checked against
// the caller's LOAD CIDR privileges. An empty address means ALL DATA access.
type LoadCSVAccess struct{ ResolvedIP string }

// LoadCSVAuthorizer is an authenticated adapter hook run for each evaluated
// LOAD CSV source before any filesystem or network access occurs.
type LoadCSVAuthorizer func(string) (LoadCSVAccess, error)

// SchemaAuthorizer decides whether the user may change the schema of a
// database. The action is a privilege, such as "CREATE INDEX".
type SchemaAuthorizer func(database, action string) error

const SchemaAuthorizerParam = "__gql.schemaAuthorizer"

// RoutingTable returns how long, in seconds, the routing table of a database is
// valid, and its servers. An empty name is the database of the session.
type RoutingTable func(context map[string]any, database string) (ttl int64, servers []any, err error)

const RoutingTableParam = "__gql.routingTable"

const LoadCSVAuthorizerParam = "__gql.loadCSVAuthorizer"

// LoadCSVSourceCacheParam carries a query-scoped cache used only when a query
// must be evaluated once for authorization preflight and once for execution.
const LoadCSVSourceCacheParam = "__gql.loadCSVSourceCache"

// LoadCSVSourceCache spools authorized CSV sources to private temporary files
// so authorization preflight and execution observe exactly the same bytes
// without issuing duplicate external requests. Call Close when the query ends.
type LoadCSVSourceCache struct {
	mu     sync.Mutex
	files  map[string]string
	closed bool
}

const queryResourceCleanupParam = "__gql.queryResourceCleanup"

type queryResourceCleanup struct {
	mu       sync.Mutex
	cleanups []func()
	closed   bool
}

func (c *queryResourceCleanup) add(cleanup func()) {
	if c == nil || cleanup == nil {
		return
	}
	c.mu.Lock()
	if !c.closed {
		c.cleanups = append(c.cleanups, cleanup)
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	cleanup()
}

func (c *queryResourceCleanup) close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	cleanups := append([]func(){}, c.cleanups...)
	c.cleanups = nil
	c.mu.Unlock()
	for index := len(cleanups) - 1; index >= 0; index-- {
		cleanups[index]()
	}
}

func NewLoadCSVSourceCache() *LoadCSVSourceCache {
	return &LoadCSVSourceCache{files: make(map[string]string)}
}

func (c *LoadCSVSourceCache) open(source string, access LoadCSVAccess, opener func() (io.Reader, func(), error)) (io.Reader, func(), error) {
	key := source + "\x00" + access.ResolvedIP
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, func() {}, fmt.Errorf("cypher: LOAD CSV source cache is closed")
	}
	if path := c.files[key]; path != "" {
		file, err := os.Open(path)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: reopen cached LOAD CSV source: %w", err)
		}
		return file, func() { _ = file.Close() }, nil
	}
	reader, closeSource, err := opener()
	if err != nil {
		return nil, func() {}, err
	}
	defer closeSource()
	file, err := os.CreateTemp("", "grafqlite-loadcsv-cache-*.csv")
	if err != nil {
		return nil, func() {}, fmt.Errorf("cypher: cache LOAD CSV source: %w", err)
	}
	path := file.Name()
	if _, err := io.Copy(file, reader); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, func() {}, fmt.Errorf("cypher: cache LOAD CSV source: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, func() {}, fmt.Errorf("cypher: rewind cached LOAD CSV source: %w", err)
	}
	c.files[key] = path
	return file, func() { _ = file.Close() }, nil
}

func (c *LoadCSVSourceCache) path(source string, access LoadCSVAccess) string {
	if c == nil {
		return ""
	}
	key := source + "\x00" + access.ResolvedIP
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.files[key]
}

// Close removes every temporary CSV spool owned by this query.
func (c *LoadCSVSourceCache) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	var firstErr error
	for _, path := range c.files {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
	}
	c.files = nil
	return firstErr
}

// ResolvedDatabaseParam is populated by db.Manager so elementId() values are
// globally routeable across databases managed by the same process.
const ResolvedDatabaseParam = "__gql.resolvedUseDatabase"

// LocalDatabaseNameParam installs a LocalDatabaseName.
const LocalDatabaseNameParam = "__gql.localDatabaseName"

// LocalDatabaseName resolves a local alias to its database. It returns "" for
// a remote alias, whose target can have the name of a local database.
type LocalDatabaseName func(name string) string

const DatabaseNameVisibilityParam = "__gql.databaseNameVisibility"

// DatabaseNameVisibility is an internal protocol hook used to enforce
// database-access policy for db.nameFromElementId().
type DatabaseNameVisibility func(string) bool

// Cancellation is an optional cooperative query-cancellation hook. Protocol
// adapters can provide it through the reserved __gql.cancel parameter without
// exposing transport concerns to the evaluator.
type Cancellation interface {
	IsCancelled() bool
}

var ErrQueryTerminated = errors.New("cypher: query terminated")

// EvalCtx carries state needed to evaluate expressions: the graph (for
// pattern comprehension) and query parameters.
type EvalCtx struct {
	checks                             int // calls of checkCancelled
	evaluations                        int // calls of evalExpr
	g                                  *graph.Graph
	params                             Params
	early                              []earlyCondition // of the MATCH that runs
	mostRows                           *int             // the most rows of a step of a MATCH, for rowBlocks
	outer                              row              // the variables that a subquery keeps, see keptVariables
	forgotten                          forgottenVariables
	creates                            []Pattern // of the CREATE or MERGE that runs, see isCreatedLater
	entityAccessFilter                 EntityAccessFilter
	entityPropertyAccessFilter         EntityPropertyAccessFilter
	entityPropertyWriteTracker         *EntityPropertyWriteTracker
	graphNames                         []any
	graphProperties                    map[string]any
	cypherVersion                      string
	now                                time.Time
	txNow                              time.Time
	dbHits                             *atomic.Int64
	profilePlanExecution               bool
	profileFilterEvaluation            bool
	profiledPropertyReads              *profiledPropertyReadTracker
	profiledPropertyReadsPerRow        bool
	inlineFilterProfile                *inlineFilterProfile
	quantifiedInlineLabelProfile       bool
	relationshipScanLabelProfile       bool
	relationshipExpansionLabelProfile  bool
	optionalHashJoinPrefixLabelProfile bool
	optionalHashJoinRelTypeScan        bool
	optionalExpandAdjacencyProfile     bool
	profiledOptionalHashJoinAdjacency  map[uint64]struct{}
	relationshipExpansionLabelHits     int64
	relationshipEndpointNodeDBHits     int64
	relationshipLabelDBHits            bool
	matchPatternHits                   *MatchPatternHits
	matchOutputLimit                   int
	probeOrderedOutputLimitGroup       bool
	probeOrderedOutputLimitReadAhead   bool
	orderedLimitGroupTracker           *orderedLimitGroupTracker
	matchPatternRelationshipIndexes    map[int]int
	profileBoundRelationshipInputs     map[string]bool
	profileDependentMatchAfterWith     bool
	inlinePatternScopeVars             map[string]bool
	matchingInteriorFixedPattern       bool
	boundedTargetLabelScanAfterLimit   bool
	interiorPrefixFirst                bool
	interiorPrefixFirstSet             bool
	interiorMiddleBetweenEndpoints     bool
	interiorMiddlePrefixFirst          bool
	interiorMiddleFirst                bool
	interiorRelationshipRanks          map[int]int
	allowRelationshipTypeScan          bool
	sortTimeMicros                     *atomic.Int64
	projectionStats                    *ProjectionProfileStats
	// matchErr carries an expression error out of the boolean matcher helpers,
	// whose public shape is intentionally a predicate.  Cypher must surface
	// errors from dynamic tokens (for example a null label), not silently turn
	// them into an empty match.
	matchErr                  error
	indexPredicates           map[string]map[string]Expr
	indexMembershipPredicates map[string]map[string]Expr
	idPredicates              map[string]IDPredicate
	// planning makes the values that only a row has known to index lookups.
	planning                 bool
	planned                  map[string]bool // the variables that the planned match binds
	rangeIndexPredicates     map[string]map[string]IndexRangePredicate
	rangeIndexOrder          *IndexOrder
	orderedPathNodeIDs       []IndexOrderTieBreaker
	spatialIndexPredicates   map[string]map[string]SpatialIndexPredicate
	scanHintVariables        map[string]bool
	scanHintRelationshipVars map[string]bool
	plannerHashJoinScanVar   string
	// quantifiedPruneWhere is the enclosing MATCH predicate. allReduce over a
	// quantified-path group variable can reject a prefix before expanding it.
	quantifiedPruneWhere Expr
	// repeatableElements disables relationship-reuse rejection for the current
	// MATCH clause when Cypher 25's REPEATABLE ELEMENTS mode is selected.
	repeatableElements bool
	// sharesRelationships says that the pattern may use the relationships of
	// the other patterns of the MATCH, as shortestPath does.
	sharesRelationships bool
	// acyclic restricts each currently-expanded path to distinct nodes.
	acyclic bool
	// pathSelector carries the enclosing path-level search mode into a bounded
	// variable-length expansion. For a bound target, the BFS can stop after the
	// selected length/count is complete instead of enumerating longer trails.
	pathSelector                    string
	pathSelectorCount               int
	pathSelectorBoundTarget         bool
	pathSelectorGraphShortest       bool
	pathSelectorDeduplicateShortest bool
	// aggResolver, when set, resolves aggregate function calls (used to
	// evaluate expressions containing aggregates during group-by projection).
	aggResolver func(call CallExpr) (any, error)
	// boundCols holds the column names of the current pipeline stage's binding, so a
	// RETURN/WITH * can still declare its output columns when there are zero rows.
	boundCols []string
	// innerRows is set if other clauses of the same query take the rows. They
	// need the entities themselves, to see later changes, and not copies with
	// the properties that the user may read.
	innerRows bool
	current   *currentRow // nil without LOAD CSV
	// moreRows has the other input rows of a projection that groups them. It is
	// nil if the projection has all its rows.
	moreRows *rowBlocks
	// callDepth tracks evalCall nesting depth; argScratch[d] is a reusable argument buffer at that depth, avoiding a fresh slice
	// allocation on every function-call evaluation (a hot path). Buffers are indexed by depth so nested calls never alias one another.
	callDepth  int
	argScratch [][]any
}

type profiledPropertyRead struct {
	kind     string
	graph    *graph.Graph
	entityID uint64
	property string
}

type profiledPropertyEntity struct {
	kind     string
	entityID uint64
}

type profiledPropertyReadTracker struct {
	mu   sync.Mutex
	seen map[profiledPropertyRead]struct{}
	// perRow charges a projection's property reads once per row, as SLOTTED
	// does, instead of once per entity. Reads made by earlier operators stay in
	// seen, because those rows already carry the cached value.
	perRow bool
	row    map[profiledPropertyRead]struct{}
}

func newProfiledPropertyReadTracker(perRow bool) *profiledPropertyReadTracker {
	return &profiledPropertyReadTracker{seen: make(map[profiledPropertyRead]struct{}), perRow: perRow}
}

// freshProfiledPropertyReadTracker starts an empty tracker with the accounting
// mode of the one already in the parameters.
func freshProfiledPropertyReadTracker(p Params) *profiledPropertyReadTracker {
	current, _ := p[profiledPropertyReadsParam].(*profiledPropertyReadTracker)
	return newProfiledPropertyReadTracker(current != nil && current.perRow)
}

// profilePropertyRow makes reads the property cache of the row being projected
// and returns a function that restores the enclosing one.
func (c *EvalCtx) profilePropertyRow(reads map[profiledPropertyRead]struct{}) func() {
	if reads == nil {
		return func() {}
	}
	tracker := c.profiledPropertyReads
	tracker.mu.Lock()
	previous := tracker.row
	tracker.row = reads
	tracker.mu.Unlock()
	return func() {
		tracker.mu.Lock()
		tracker.row = previous
		tracker.mu.Unlock()
	}
}

// newProfiledPropertyRow returns an empty row cache, or nil when property reads
// are not charged per row.
func (c *EvalCtx) newProfiledPropertyRow() map[profiledPropertyRead]struct{} {
	if c == nil || c.dbHits == nil || c.profiledPropertyReads == nil || !c.profiledPropertyReads.perRow {
		return nil
	}
	return make(map[profiledPropertyRead]struct{})
}

// keepProfiledPropertyRows hands the values cached by projected rows on to the
// following clauses.
func (c *EvalCtx) keepProfiledPropertyRows(rows []projRow) {
	if c == nil || c.profiledPropertyReads == nil || !c.profiledPropertyReads.perRow {
		return
	}
	tracker := c.profiledPropertyReads
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	for _, projected := range rows {
		for read := range projected.reads {
			tracker.seen[read] = struct{}{}
		}
	}
}

const profiledPropertyReadsParam = "__gql.profiledPropertyReads"

func (c *EvalCtx) recordMatchError(err error) {
	if c.matchErr == nil {
		c.matchErr = err
	}
}

func NewEvalCtx(g *graph.Graph, p Params) *EvalCtx {
	now := time.Now().UTC() // the default time zone of Neo4j, not that of the server
	ctx := &EvalCtx{g: g, params: p, now: now, txNow: now}
	if transactionTime, ok := p[TransactionTimeParam].(time.Time); ok {
		ctx.txNow = transactionTime.UTC()
	}
	ctx.mostRows, _ = p[mostRowsParam].(*int)
	ctx.entityAccessFilter, _ = p[EntityAccessFilterParam].(EntityAccessFilter)
	ctx.entityPropertyAccessFilter, _ = p[EntityPropertyAccessFilterParam].(EntityPropertyAccessFilter)
	ctx.entityPropertyWriteTracker, _ = p[EntityPropertyWriteTrackerParam].(*EntityPropertyWriteTracker)
	ctx.graphNames, _ = p[GraphNamesParam].([]any)
	ctx.graphProperties, _ = p[GraphPropertiesParam].(map[string]any)
	ctx.cypherVersion, _ = p[CypherVersionParam].(string)
	if ctx.cypherVersion == "" {
		ctx.cypherVersion = "5"
	}
	ctx.dbHits, _ = p[profileDBHitsParam].(*atomic.Int64)
	ctx.profilePlanExecution, _ = p[profileMeasurementsParam].(bool)
	ctx.boundedTargetLabelScanAfterLimit, _ = p[boundedTargetLabelScanAfterLimitParam].(bool)
	if ctx.dbHits != nil {
		ctx.profiledPropertyReads, _ = p[profiledPropertyReadsParam].(*profiledPropertyReadTracker)
		if ctx.profiledPropertyReads == nil {
			ctx.profiledPropertyReads = newProfiledPropertyReadTracker(false)
		}
	}
	ctx.inlineFilterProfile, _ = p[profileInlineFiltersParam].(*inlineFilterProfile)
	ctx.profileBoundRelationshipInputs, _ = p[profileBoundRelationshipInputsParam].(map[string]bool)
	ctx.profileDependentMatchAfterWith, _ = p[profileDependentMatchAfterWithParam].(bool)
	ctx.sortTimeMicros, _ = p[profileSortTimeParam].(*atomic.Int64)
	ctx.current, _ = p[currentRowParam].(*currentRow)
	ctx.orderedLimitGroupTracker, _ = p[orderedLimitGroupTrackerParam].(*orderedLimitGroupTracker)
	return ctx
}

func (c *EvalCtx) recordEntityPropertyWrite(kind string, entity any, property string) {
	if c != nil {
		c.entityPropertyWriteTracker.Record(kind, entity, property)
	}
}

func (c *EvalCtx) recordDBHits(count int64) {
	if count > 0 && c.dbHits != nil {
		c.dbHits.Add(count)
	}
}

func (c *EvalCtx) resetProfiledPropertyReads() {
	if c == nil || c.profiledPropertyReads == nil {
		return
	}
	tracker := c.profiledPropertyReads
	tracker.mu.Lock()
	clear(tracker.seen)
	tracker.mu.Unlock()
}

func (c *EvalCtx) retainProfiledPropertyReads(rows []row) {
	if c == nil || c.profiledPropertyReads == nil {
		return
	}
	entities := make(map[profiledPropertyEntity]struct{})
	var collect func(any, int)
	collect = func(value any, depth int) {
		if depth > 64 {
			return
		}
		switch item := value.(type) {
		case *graph.Node:
			if item != nil {
				entities[profiledPropertyEntity{kind: "node", entityID: item.ID}] = struct{}{}
			}
		case *graph.Relationship:
			if item != nil {
				entities[profiledPropertyEntity{kind: "relationship", entityID: item.ID}] = struct{}{}
			}
		case []any:
			for _, nested := range item {
				collect(nested, depth+1)
			}
		case PathValue:
			for _, nested := range item {
				collect(nested, depth+1)
			}
		case map[string]any:
			for _, nested := range item {
				collect(nested, depth+1)
			}
		}
	}
	for _, binding := range rows {
		for _, value := range binding {
			collect(value, 0)
		}
	}
	tracker := c.profiledPropertyReads
	tracker.mu.Lock()
	for read := range tracker.seen {
		if _, retained := entities[profiledPropertyEntity{kind: read.kind, entityID: read.entityID}]; !retained || read.graph != c.g {
			delete(tracker.seen, read)
		}
	}
	tracker.mu.Unlock()
}

func (c *EvalCtx) recordEntityPropertyRead(entity any, property string) {
	if c.dbHits == nil {
		return
	}
	var read profiledPropertyRead
	switch value := entity.(type) {
	case *graph.Node:
		read = profiledPropertyRead{kind: "node", graph: c.g, entityID: value.ID, property: property}
	case *graph.Relationship:
		read = profiledPropertyRead{kind: "relationship", graph: c.g, entityID: value.ID, property: property}
	default:
		if entity == nil {
			return
		}
		c.recordDBHits(1)
		return
	}
	tracker := c.profiledPropertyReads
	if tracker == nil {
		c.recordDBHits(1)
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if _, exists := tracker.seen[read]; exists {
		return
	}
	cache := tracker.seen
	if tracker.row != nil {
		cache = tracker.row
		if _, exists := cache[read]; exists {
			return
		}
	}
	cache[read] = struct{}{}
	c.recordDBHits(1)
}

// markEntityPropertiesCovered records that a selected covering index already
// supplied the requested property values. PROFILE must not charge later
// projection/filter reads as graph-store hits when Neo4j serves them from the
// index entry itself.
func (c *EvalCtx) markEntityPropertiesCovered(entity any, properties []string) {
	if c == nil || c.dbHits == nil || c.profiledPropertyReads == nil || entity == nil {
		return
	}
	var kind string
	var entityID uint64
	switch value := entity.(type) {
	case *graph.Node:
		kind, entityID = "node", value.ID
	case *graph.Relationship:
		kind, entityID = "relationship", value.ID
	default:
		return
	}
	tracker := c.profiledPropertyReads
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	for _, property := range properties {
		read := profiledPropertyRead{kind: kind, graph: c.g, entityID: entityID, property: property}
		tracker.seen[read] = struct{}{}
	}
}

func evalInlinePatternPredicate(r row, ctx *EvalCtx, expression Expr) (bool, error) {
	before := int64(0)
	if ctx.dbHits != nil {
		before = ctx.dbHits.Load()
	}
	started := time.Now()
	value, err := evalExpr(r, ctx, expression)
	matched := false
	if err == nil {
		matched, err = boolVal(value)
	}
	hits := int64(0)
	if ctx.dbHits != nil {
		hits = ctx.dbHits.Load() - before
	}
	ctx.inlineFilterProfile.record(exprText(expression), 1, boolInt64(matched && err == nil), hits, time.Since(started).Microseconds())
	return matched, err
}

func boolInt64(value bool) int64 {
	if value {
		return 1
	}
	return 0
}

// checkCancelled returns an error if the query must stop: the user has
// cancelled it, or the memory is almost full.
func (c *EvalCtx) checkCancelled() error {
	if token, ok := c.params["__gql.cancel"].(Cancellation); ok && token.IsCancelled() {
		return ErrQueryTerminated
	}
	if c.checks++; c.checks%16 != 0 {
		return nil
	}
	return memlimit.Check()
}

// argBuf returns a reusable argument scratch slice at the given call depth, growing it only when needed. Callers fill every element
// before use; stale tail elements beyond len are invisible to consumers of the returned slice.
func (c *EvalCtx) argBuf(depth int, n int) []any {
	for len(c.argScratch) <= depth {
		c.argScratch = append(c.argScratch, nil)
	}
	b := c.argScratch[depth]
	if cap(b) < n {
		b = make([]any, n)
		c.argScratch[depth] = b
	}
	return b[:n]
}

// evalExpr evaluates e against bindings r and query params p.
// It returns a stored list of numbers as the list that queries see.
func evalExpr(r row, c *EvalCtx, e Expr) (any, error) {
	value, err := evalStored(r, c, e)
	return graph.Expand(value), err
}

// evalStored is evalExpr for a value that is only passed on: it keeps a
// ByteArray and a Float32List as they are.
func evalStored(r row, c *EvalCtx, e Expr) (any, error) {
	c.startRow(r)
	if c != nil {
		// Each clause evaluates something for each row, so this stops them all.
		if c.evaluations++; c.evaluations%1024 == 0 {
			if err := c.checkCancelled(); err != nil {
				return nil, err
			}
		}
	}
	switch v := e.(type) {
	case indexMembershipInExpr:
		return evalStored(r, c, v.expression)
	case LitExpr:
		return v.Val, nil
	case ParamExpr:
		val, ok := c.params[v.Name]
		if !ok {
			return nil, NewMissingParameterError(c.params, v.Name)
		}
		return val, nil
	case VarExpr:
		val, ok := r[v.Name]
		if !ok {
			if c.isCreatedLater(v.Name) {
				return nil, nil
			}
			return nil, undefinedVariable(v.Name)
		}
		return val, nil
	case PropExpr:
		tv, err := evalExpr(r, c, v.Target)
		if err != nil {
			return nil, err
		}
		if err := checkNotDeleted(tv); err != nil {
			return nil, err
		}
		visible, err := propertyVisible(c, tv, v.Key)
		if err != nil || !visible {
			return nil, err
		}
		c.recordEntityPropertyRead(tv, v.Key)
		return propValue(tv, v.Key)
	case IndexExpr:
		tv, err := evalExpr(r, c, v.Target)
		if err != nil {
			return nil, err
		}
		iv, err := evalExpr(r, c, v.Index)
		if err != nil {
			return nil, err
		}
		if key, ok := iv.(string); ok {
			if err := checkNotDeleted(tv); err != nil {
				return nil, err
			}
			visible, err := propertyVisible(c, tv, key)
			if err != nil || !visible {
				return nil, err
			}
		}
		value, err := indexValue(tv, iv)
		return value, knownTypeError(err, v.Target, v.Index)
	case SliceExpr:
		return evalSlice(r, c, v)
	case ListExpr:
		out := make([]any, len(v.Elems))
		for i := range v.Elems {
			val, err := evalStored(r, c, v.Elems[i])
			if err != nil {
				return nil, err
			}
			out[i] = val
		}
		return out, nil
	case MapExpr:
		out := make(map[string]any, len(v.Keys))
		for i := range v.Keys {
			val, err := evalStored(r, c, v.Vals[i])
			if err != nil {
				return nil, err
			}
			out[v.Keys[i]] = val
		}
		return out, nil
	case MapProjectionExpr:
		source, err := evalExpr(r, c, v.Source)
		if err != nil {
			return nil, err
		}
		if source == nil {
			return nil, nil
		}
		out := make(map[string]any)
		if v.Entries != nil {
			for _, entry := range v.Entries {
				if entry.All {
					props, ok := graphEntityProperties(source)
					var err error
					if ok {
						props, err = visibleEntityProperties(c, source)
					} else {
						var value any
						value, err = fnProperties([]any{source})
						if err == nil {
							props, _ = value.(map[string]any)
						}
					}
					if err != nil {
						return nil, err
					}
					// The other entries win, wherever the star is.
					for key, value := range props {
						if _, written := out[key]; !written {
							out[key] = value
						}
					}
					continue
				}
				if entry.Shorthand {
					visible, err := propertyVisible(c, source, entry.Key)
					if err != nil {
						return nil, err
					}
					if !visible {
						out[entry.Key] = nil
						continue
					}
					value, err := propValue(source, entry.Key)
					if err != nil {
						return nil, err
					}
					out[entry.Key] = value
					continue
				}
				value, err := evalStored(r, c, entry.Expr)
				if err != nil {
					return nil, err
				}
				out[entry.Key] = value
			}
		}
		return out, nil
	case ListCompExpr:
		return evalListComp(r, c, v)
	case MapCompExpr:
		return evalMapComp(r, c, v)
	case PatternCompExpr:
		return evalPatternComp(r, c, v)
	case CaseExpr:
		return evalCase(r, c, v)
	case BinExpr:
		value, err := evalBin(r, c, v)
		return value, knownTypeError(err, v.L, v.R)
	case UnExpr:
		value, err := evalUnary(r, c, v)
		return value, knownTypeError(err, v.X)
	case CallExpr:
		value, err := evalCall(r, c, v)
		if isTemporalFunction(v.Name) {
			return value, err // the wrong type is inside of the map, or the error is about the value
		}
		if v.Name == "vector" {
			return value, err // the values in it are only known when the query runs
		}
		return value, knownTypeError(err, v.Args...)
	case PredCallExpr:
		return evalPredCall(r, c, v)
	case ExistsExpr:
		return evalExpr(r, c, v.Arg)
	case ReduceExpr:
		return evalReduce(r, c, v)
	case AllReduceExpr:
		return evalAllReduce(r, c, v)
	case LabeledExpr:
		value, err := evalExpr(r, c, v.Value)
		if err != nil {
			return nil, err
		}
		if value == nil {
			return nil, nil
		}
		var labels []string
		relationshipValue := false
		switch entity := value.(type) {
		case *graph.Node:
			labels = entity.Labels
			if c != nil && c.profileFilterEvaluation {
				c.recordDBHits(1)
			}
		case *graph.Relationship:
			labels = []string{entity.Type}
			relationshipValue = true
		default:
			return nil, labelPredicateMismatchForExpr(value, v.Value)
		}
		previousRelationshipLabelDBHits := false
		if c != nil && relationshipValue {
			previousRelationshipLabelDBHits = c.relationshipLabelDBHits
			c.relationshipLabelDBHits = true
		}
		matched, err := evalLabelExpr(v.Expr, labels, r, c)
		if c != nil && relationshipValue {
			c.relationshipLabelDBHits = previousRelationshipLabelDBHits
		}
		if err != nil {
			return nil, err
		}
		if v.Not {
			matched = !matched
		}
		return matched, nil
	case SubqueryExpr:
		return evalSubquery(r, c, v)
	case PatternExpr:
		frames, err := matchInExpression(c.forgotten.removeFrom(r, v), c, v.Pattern)
		if err != nil {
			return nil, err
		}
		return len(frames) > 0, nil
	case HasLabelExpr:
		switch x := r[v.Var].(type) {
		case nil:
			// A label check on null is null (e.g. an unmatched OPTIONAL MATCH).
			return nil, nil
		case *graph.Node:
			for _, want := range v.Labels {
				if c != nil && c.profileFilterEvaluation {
					c.recordDBHits(1)
				}
				found := false
				for _, have := range x.Labels {
					if have == want {
						found = true
						break
					}
				}
				if !found {
					return false, nil
				}
			}
			return true, nil
		case *graph.Relationship:
			// A relationship label check matches its single type against every label.
			for _, want := range v.Labels {
				// Neo4j profiles one storage hit for each relationship-type predicate
				// evaluated by a residual Filter. Pattern expansion accounts for its
				// own relationship reads separately.
				if c != nil {
					c.recordDBHits(1)
				}
				if x.Type != want {
					return false, nil
				}
			}
			return true, nil
		default:
			return nil, typeError("label check requires a node or relationship, got %s", describe(r[v.Var]))
		}
	case TypePredicate:
		value, err := evalExpr(r, c, v.Value)
		if err != nil {
			return nil, err
		}
		matched := v.Type.matches(value)
		if v.Not {
			matched = !matched
		}
		return matched, nil
	}
	return nil, fmt.Errorf("cypher: unknown expression type %T", e)
}

func evalUnary(r row, c *EvalCtx, v UnExpr) (any, error) {
	x, err := evalExpr(r, c, v.X)
	if err != nil {
		return nil, err
	}
	switch v.Op {
	case "NOT":
		if x == nil {
			return nil, nil
		}
		b, ok := x.(bool)
		if !ok {
			return nil, notPredicate(x)
		}
		return !b, nil
	case "+":
		return x, nil
	case "-":
		if x == nil {
			return nil, nil
		}
		switch n := x.(type) {
		case int64:
			if n == math.MinInt64 {
				return nil, integerOverflow(0, "-", n)
			}
			return -n, nil
		case float64:
			return 0 - n, nil // 0.0 stays 0.0
		}
		return nil, wrongOperands("-", int64(0), x)
	}
	return nil, fmt.Errorf("cypher: unknown unary op %q", v.Op)
}

func evalSubquery(r row, c *EvalCtx, sq SubqueryExpr) (any, error) {
	r = withoutMatchState(c.forgotten.removeFrom(r, sq))
	if sq.Kind != "collect" {
		if count, known := storedRowCount(c.g, sq.Clauses, r, c.params); known {
			c.recordDBHits(1)
			if sq.Kind == "count" {
				return count, nil
			}
			return count > 0, nil
		}
	}
	var rows []row
	var final *Result
	var err error
	var n int
	if union, ok := subqueryUnion(sq.Clauses); ok {
		final, n, err = runSubqueryUnion(c.g, union, c.params, r)
	} else {
		params := c.params
		if usesKeptVariables(sq.Clauses) {
			params = paramsWithSubqueryImports(params, slices.Collect(maps.Keys(keptVariables(sq.Clauses, r))))
		}
		switch sq.Kind {
		case "collect":
			params = withParam(params, innerRowsParam, true)
		case "count":
		default:
			params = withParam(params, enoughRowsParam, 1)
		}
		rows, final, err = runClauses(c.g, planSubquery(c.g, sq.Clauses, c.params, r), params, []row{cloneRow(r)})
		n = len(rows)
	}
	if err != nil {
		return nil, err
	}
	if sq.Kind == "collect" {
		if final == nil || len(final.Columns) == 0 {
			return []any{}, nil
		}
		values := final.WireRows()
		collected := make([]any, 0, len(values))
		for _, valueRow := range values {
			if len(valueRow) == 0 {
				collected = append(collected, nil)
			} else {
				collected = append(collected, valueRow[0])
			}
		}
		return collected, nil
	}
	if final != nil {
		n = final.RowCount()
	}
	if sq.Kind == "count" {
		return int64(n), nil
	}
	return n > 0, nil
}

func evalReduce(r row, c *EvalCtx, re ReduceExpr) (any, error) {
	list, err := evalExpr(r, c, re.List)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	acc, err := evalExpr(r, c, re.Init)
	if err != nil {
		return nil, err
	}
	for _, item := range itemsOf(list) {
		sub := cloneRow(r)
		sub[re.AccVar] = acc
		sub[re.ListVar] = item
		acc, err = evalExpr(sub, c, re.Body)
		if err != nil {
			return nil, err
		}
	}
	return acc, nil
}

func evalAllReduce(r row, ctx *EvalCtx, ar AllReduceExpr) (any, error) {
	list, err := evalExpr(r, ctx, ar.List)
	if err != nil {
		return nil, err
	}
	if list == nil {
		return nil, nil
	}
	acc, err := evalExpr(r, ctx, ar.Init)
	if err != nil {
		return nil, err
	}
	accumulatorType := allReduceAccumulatorType(acc)
	unknown := false
	for _, item := range itemsOf(list) {
		if err := ctx.checkCancelled(); err != nil {
			return nil, err
		}
		bindings := cloneRow(r)
		bindings[ar.AccVar] = acc
		bindings[ar.ListVar] = item
		next, err := evalExpr(bindings, ctx, ar.Step)
		if err != nil {
			return nil, err
		}
		if nextType := allReduceAccumulatorType(next); nextType != "" {
			if accumulatorType == "" {
				accumulatorType = nextType
			} else if nextType != accumulatorType && (nextType != "INTEGER" || accumulatorType != "FLOAT") {
				return nil, fmt.Errorf("cypher: allReduce() reducer returned %s, but accumulator type is %s", nextType, accumulatorType)
			}
		}
		acc = next
		bindings[ar.AccVar] = acc
		predicate, err := evalExpr(bindings, ctx, ar.Predicate)
		if err != nil {
			return nil, err
		}
		matched, err := boolVal(predicate)
		if err != nil {
			return nil, err
		}
		if predicate == nil {
			unknown = true
		} else if !matched {
			return false, nil
		}
	}
	if unknown {
		return nil, nil
	}
	return true, nil
}

// allReduceAccumulatorType returns the concrete Cypher 25 runtime type of an
// accumulator value. NULL is polymorphic: it can flow through an accumulator
// without changing the type established by its initial or first non-NULL
// reducer value.
func allReduceAccumulatorType(value any) string {
	if value == nil {
		return ""
	}
	// An empty list has the bottom element type LIST<NOTHING>. Like a NULL
	// initial accumulator, it has not established a concrete reducer type yet.
	// Let the first non-empty reducer result determine that type.
	if values, ok := value.([]any); ok && len(values) == 0 {
		return ""
	}
	return strings.TrimSuffix(valueTypeName(value), " NOT NULL")
}

func evalCase(r row, ctx *EvalCtx, c CaseExpr) (any, error) {
	var operand any
	if c.Operand != nil {
		var err error
		operand, err = evalExpr(r, ctx, c.Operand)
		if err != nil {
			return nil, err
		}
	}
	for _, w := range c.Whens {
		if c.Operand != nil {
			if len(w.Comparisons) > 0 {
				matched := false
				for _, comparison := range w.Comparisons {
					match, err := evalCaseComparator(operand, c.Operand, comparison, r, ctx)
					if err != nil {
						return nil, err
					}
					if match {
						matched = true
						break
					}
				}
				if matched {
					return evalStored(r, ctx, w.Then)
				}
				continue
			}
			if w.NormalizationPredicate {
				result, err := evalNormalizedPredicate(operand, w.NormalizationForm, w.NormalizationNot)
				if err != nil {
					return nil, err
				}
				if matched, ok := result.(bool); ok && matched {
					return evalStored(r, ctx, w.Then)
				}
				continue
			}
			if w.Labeled != nil {
				var labels []string
				switch entity := operand.(type) {
				case *graph.Node:
					labels = entity.Labels
				case *graph.Relationship:
					labels = []string{entity.Type}
				case nil:
					continue
				default:
					return nil, labelPredicateMismatchForExpr(operand, c.Operand)
				}
				matched, err := evalLabelExpr(*w.Labeled, labels, r, ctx)
				if err != nil {
					return nil, err
				}
				if w.LabeledNot {
					matched = !matched
				}
				if matched {
					return evalStored(r, ctx, w.Then)
				}
				continue
			}
		}
		when, err := evalExpr(r, ctx, w.When)
		if err != nil {
			return nil, err
		}
		if c.Operand != nil {
			// simple CASE: equality with the operand.
			if equal, unknown := equalThreeWay(operand, when); equal && !unknown {
				return evalStored(r, ctx, w.Then)
			}
		} else {
			// Searched CASE: WHEN must be a boolean.
			if when == nil {
				continue
			}
			b, ok := when.(bool)
			if !ok {
				return nil, knownTypeError(notPredicate(when), w.When)
			}
			if b {
				return evalStored(r, ctx, w.Then)
			}
		}
	}
	if c.Else != nil {
		return evalStored(r, ctx, c.Else)
	}
	return nil, nil
}

func evalCaseComparator(operand any, operandExpr Expr, comparison CaseComparator, r row, ctx *EvalCtx) (bool, error) {
	switch comparison.Op {
	case "IS NULL":
		return operand == nil, nil
	case "IS NOT NULL":
		return operand != nil, nil
	case "IS TYPED":
		return comparison.Type.matches(operand), nil
	case "IS NOT TYPED":
		return !comparison.Type.matches(operand), nil
	case "IS LABELED", "IS NOT LABELED":
		var labels []string
		switch entity := operand.(type) {
		case *graph.Node:
			labels = entity.Labels
		case *graph.Relationship:
			labels = []string{entity.Type}
		case nil:
			return false, nil
		default:
			return false, labelPredicateMismatchForExpr(operand, operandExpr)
		}
		matched, err := evalLabelExpr(*comparison.Labeled, labels, r, ctx)
		if err != nil {
			return false, err
		}
		if comparison.Op == "IS NOT LABELED" {
			matched = !matched
		}
		return matched, nil
	case "IS NORMALIZED", "IS NOT NORMALIZED":
		result, err := evalNormalizedPredicate(operand, comparison.NormalizationForm, comparison.Op == "IS NOT NORMALIZED")
		if err != nil || result == nil {
			return false, err
		}
		matched, _ := result.(bool)
		return matched, nil
	default:
		value, err := evalExpr(r, ctx, comparison.Value)
		if err != nil {
			return false, err
		}
		result, err := evalBin(r, ctx, BinExpr{Op: comparison.Op, L: LitExpr{Val: operand}, R: LitExpr{Val: value}})
		if err != nil || result == nil {
			return false, err
		}
		matched, _ := result.(bool)
		return matched, nil
	}
}

func evalSlice(r row, c *EvalCtx, v SliceExpr) (any, error) {
	tv, err := evalExpr(r, c, v.Target)
	if err != nil {
		return nil, err
	}
	if tv == nil {
		return nil, nil
	}
	list := itemsOf(tv)
	lo, hi := 0, len(list)
	if v.From != nil {
		fv, err := evalExpr(r, c, v.From)
		if err != nil {
			return nil, err
		}
		if fv == nil { // a null bound yields a null slice (Neo4j behavior)
			return nil, nil
		}
		if lo, err = sliceBound(fv); err != nil {
			return nil, err
		}
	}
	if v.To != nil {
		tvv, err := evalExpr(r, c, v.To)
		if err != nil {
			return nil, err
		}
		if tvv == nil { // a null bound yields a null slice (Neo4j behavior)
			return nil, nil
		}
		if hi, err = sliceBound(tvv); err != nil {
			return nil, err
		}
	}
	lo = clampIndex(lo, len(list))
	hi = clampIndex(hi, len(list))
	if lo > hi {
		lo = hi
	}
	return list[lo:hi], nil
}
