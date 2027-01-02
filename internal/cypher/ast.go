// Package cypher implements a Cypher query engine over the property graph,
// following the Neo4j Cypher manual's syntax for clauses, patterns,
// expressions, functions, and aggregations.
package cypher

// Direction of a relationship in a pattern.
type Direction int

const (
	// DirOutgoing matches a -> b (left node is start).
	DirOutgoing Direction = iota
	// DirIncoming matches a <- b (left node is end).
	DirIncoming
	// DirEither matches either orientation.
	DirEither
)

// Query is a parsed Cypher statement: an ordered list of clauses, or a UNION
// of two queries.
type Query struct {
	Clauses []Clause
	// NextQuery is the sequential query part evaluated with this query's full
	// result table as input. It is distinct from NextClause, which can occur
	// before a UNION and feeds each UNION arm.
	NextQuery *Query
	// UnionLeft retains a braced UNION group on the left side of this UNION.
	// A nil value means that Clauses is the left branch, as in a plain query.
	UnionLeft *Query
	Union     *Query
	UnionAll  bool
	unionAt   sourceOffset // where UNION is
	// Source retains this query part's original text without its trailing
	// UNION operator. Database managers use it to route composite UNION parts
	// independently while preserving expressions and query options verbatim.
	Source string
	// imported are the outer variables of the body of a subquery.
	imported []string
	// continued is true if the query gets its input rows from another part.
	continued bool
	// part numbers the parts of a query that is watched, from 1.
	part int
	// text is the whole statement and names what it refers to in the database.
	// The query that Parse returns has them, and not the parts of it.
	text  string
	names []nameRead
	// matches are the MATCH clauses with several patterns, by position.
	matches    map[int]matchRead
	firstUses  map[string]int        // of a part of a UNION, see parser.firstUses
	optionals  map[int]deprecatedUse // by position, see parser.noteOptional
	exhaustive map[int][]string      // by position, see parser.parseWhereOfShortestPath
	// unmatchable are the type expressions that no relationship has, by position.
	unmatchable map[int]LabelExpr
	// unbounded are the patterns of shortestPath with [*], by position.
	unbounded map[int][]token
	// repeated are the relationship variables that a MATCH repeats, by position.
	repeated map[int]repeatedRelationship
	// dynamicReads are the patterns with predicates such as n[$key] = 1, by position.
	dynamicReads map[int]dynamicRead
	// deprecatedNames are the names that Cypher 25 accepts only in backticks.
	deprecatedNames []deprecatedUse
	// onlyInCypher5 is the error for Cypher 25, if the query is valid only in
	// Cypher 5.
	onlyInCypher5 error
	// deprecations are the places that may use something deprecated.
	deprecations map[int]deprecatedUse
	// deprecatedByType is set if only the types tell what is deprecated.
	deprecatedByType bool
	// selectsGraph is set if there is a USE, in a subquery too.
	selectsGraph bool
	// parameters are the names of the parameters, in their order.
	parameters []string
	// searches are the SEARCH subclauses by position.
	searches map[int]searchRead

	// Parsed for Neo4j/Cypher source compatibility. Planner names are validated
	// against the embedded planner's supported modes; runtime remains metadata.
	Explain          bool
	Profile          bool
	CypherVersion    string
	RequiresCypher25 bool
	Options          map[string]string
}

// Clause is one top-level statement clause.
type Clause interface{ isClause() }

// ConditionalClause executes the first WHEN branch whose predicate is true,
// or Else when no predicate matches.
type ConditionalClause struct {
	Branches []ConditionalBranch
	Else     *Query
	elseAt   branchPlace
}

type ConditionalBranch struct {
	Condition Expr
	Query     *Query
	at        branchPlace
}

// branchPlace is where a branch starts, with WHEN or ELSE, and where its query
// does.
type branchPlace struct{ word, query sourceOffset }

func (ConditionalClause) isClause() {}

// UnionClause is the only clause of a subquery that contains UNION. Query is
// the UNION itself. The scope is that of the CALL: each part imports the outer
// variables for itself.
type UnionClause struct {
	Query          *Query
	Scope          []string
	HasScopeClause bool
	// wholeTable is set beside NEXT: each part gets all rows at once, and the
	// result takes their place.
	wholeTable bool
}

func (UnionClause) isClause() {}

// Parts returns the parts of the UNION as subqueries of their own.
func (u UnionClause) Parts() []SubqueryClause {
	var parts []SubqueryClause
	for q := u.Query; q != nil; q = q.Union {
		parts = append(parts, SubqueryClause{Clauses: q.Clauses, Source: q.Source, Scope: u.Scope, HasScopeClause: u.HasScopeClause, unionAt: u.Query.unionAt, wholeTable: u.wholeTable, firstUses: q.firstUses})
	}
	return parts
}

// subqueryUnion returns the UNION that is the body of a subquery.
func subqueryUnion(clauses []Clause) (UnionClause, bool) {
	if len(clauses) != 1 {
		return UnionClause{}, false
	}
	union, ok := clauses[0].(UnionClause)
	return union, ok
}

// MatchClause binds pattern variables to graph elements.
type MatchClause struct {
	// combined are the clauses that the plan shows as this one.
	combined                []MatchClause
	Optional                bool // OPTIONAL MATCH
	RepeatableElements      bool // Cypher 25 MATCH REPEATABLE ELEMENTS permits re-traversal
	Patterns                []Pattern
	PlannerHints            []PlannerHint
	plannerSourceOrder      bool                // planner-only: merged independent sequential MATCH clauses
	plannerBoundNodeLabels  map[string][]string // planner-only labels guaranteed by the input rows
	plannerOptionalInterior bool                // planner-only: retain OPTIONAL endpoint expansion order
	Where                   Expr
	QuantifiedPruneWhere    Expr
	Search                  *SearchClause
	// IndexPredicates are equality predicates pushed from the immediately
	// following WHERE for candidate selection. WHERE is still evaluated later.
	IndexPredicates map[string]map[string]Expr
	// IndexMembershipPredicates are IN predicates and same-property equality
	// disjunctions pushed from WHERE. They can seek single-property RANGE indexes
	// or lead composite RANGE indexes; the original WHERE remains authoritative.
	IndexMembershipPredicates map[string]map[string]Expr
	// RangeIndexPredicates are order comparisons pushed from WHERE; the
	// original predicate is still evaluated after candidate selection.
	RangeIndexPredicates map[string]map[string]IndexRangePredicate
	// RangeIndexOrder records an ORDER BY that the selected range index can
	// deliver directly, including per-key direction for composite indexes.
	RangeIndexOrder *IndexOrder
	// PreservedInputOrder carries a proven range-index order through a MATCH
	// expansion whose adjacency order preserves the required node-id prefix.
	PreservedInputOrder              *IndexOrder
	OrderedOutputLimit               int  // executor-only output bound for a proven ordered MATCH pipeline
	OrderedOutputLimitReadAhead      int  // rows beyond the logical LIMIT that this physical bound may consume
	OrderedOutputLimitProbeGroup     bool // inspect the full final relationship-input group before selecting the output bound
	OrderedOutputLimitProbeReadAhead bool // account for the next pull after a streamed output cap, including end-of-stream detection
	SpatialIndexPredicates           map[string]map[string]SpatialIndexPredicate
	// IDPredicates give the identifiers of the elements of a variable.
	IDPredicates map[string]IDPredicate
	// partOfMatch says that other parts of the same MATCH come before or after
	// this one, see separatePatterns.
	partOfMatch matchPart
	// joined keeps the nodes of the pattern between the blocks of rows.
	joined *joinedNodes
}

type IndexOrder struct {
	Variable             string
	Property             string
	Properties           []string
	NodeIDOrder          []IndexOrderTieBreaker
	PartialTop           bool // the index supplies the leading ORDER BY prefix; a PartialTop orders the remaining keys
	Desc                 bool
	Directions           []bool
	NumericDomain        int8 // +1/-1: non-negative/non-positive; +3/-3: strictly positive/negative; 2: bounded by [-1,1]; 0: unknown
	EarlyStopAfter       int  // safe candidate cap for a directly ordered range seek with LIMIT
	ProbeBeyondEarlyStop bool // charge the next index entry used to observe a PartialTop boundary
	ProfileProbeRow      bool // expose the boundary entry as a seek row when PIPELINED reports it
}

type IndexOrderTieBreaker struct {
	Variable     string
	Desc         bool
	Relationship bool
}

type IndexRangePredicate struct {
	Operator       string
	Value          Expr
	SecondOperator string
	SecondValue    Expr
	TextIndex      bool // a text index finds the elements, or shall do so
}

type SpatialIndexPredicate struct {
	Kind       string // "equality", "distance", or "bbox"
	Operator   string
	Point      Expr
	LowerLeft  Expr
	UpperRight Expr
	Radius     Expr
}

// PlannerHint records a parsed USING hint associated with a MATCH clause.
// Execution/planning can therefore validate and honor the request rather than
// silently discarding it as a standalone no-op clause.
type PlannerHint struct {
	Kind       string // INDEX, SCAN, or JOIN
	IndexType  string // RANGE, TEXT, or POINT; empty means unspecified
	Seek       bool
	Variable   string
	Token      string
	Properties []string
	JoinVars   []string
	impossible bool // of a JOIN, see markImpossibleJoins
	// Where the hint and its variables are.
	at, variableAt sourceOffset
	joinVarsAt     []sourceOffset
}

type plannerHintClause struct{ Hint PlannerHint }

func (plannerHintClause) isClause() {}

// SearchClause is the Cypher 25 SEARCH subclause of MATCH. The binding is
// supplied by the surrounding pattern; SEARCH restricts it to the top-k hits
// of a vector or full-text index and may expose a score column.
type SearchClause struct {
	Binding        string
	Kind           string // VECTOR or FULLTEXT
	IndexName      string
	IndexNameParam string // parameterized index name, mutually exclusive with IndexName
	Query          Expr
	Where          Expr
	Analyzer       Expr
	Skip           Expr
	Limit          Expr
	ScoreAlias     string
	// Where the parts are.
	bindingAt, nameAt, skipAt, limitAt, scoreAt sourceOffset
}

// CreateClause creates graph elements and binds new variables.
type CreateClause struct {
	Patterns []Pattern
	Insert   bool // Cypher 25 INSERT syntax, which has stricter label/type rules than CREATE.
	// references are the variables of the clause in its own properties.
	references []variableUse
	written    writtenPattern
}

// MergeClause matches-or-creates a pattern, with optional ON MATCH / ON
// CREATE updates.
type MergeClause struct {
	Pattern    Pattern
	OnMatch    []SetItem
	OnCreate   []SetItem
	references []variableUse // see CreateClause
	written    writtenPattern
}

// SetItem is a SET update: property assignment, property-map merge, or label
// addition.
type SetItem struct {
	Kind          SetKind
	Target        Expr // property lhs for SetProp, node/rel for SetAllProps/AddLabel
	Key           string
	DynamicKey    Expr // Dynamic property name expression in SET n[key] = value.
	Value         Expr // rhs value (SetProp/SetAllProps)
	Labels        []string
	DynamicLabels []Expr
	valueAt       int // offset of the variable that is the value, or 0
}

// SetKind enumerates SET forms.
type SetKind int

const (
	SetProp       SetKind = iota // SET n.prop = expr
	SetAllProps                  // SET n = {props}
	SetAddLabels                 // SET n:Label:Other
	SetMergeProps                // SET n += {props}
)

// RemoveItem is a REMOVE update: remove a property or a label.
type RemoveItem struct {
	RemoveProp    bool
	Target        Expr // the node or relationship
	Key           string
	DynamicKey    Expr // the property name in REMOVE n[key]
	Labels        []string
	DynamicLabels []Expr
}

// DeleteClause deletes nodes/relationships (DETACH also removes relationships
// of deleted nodes).
type DeleteClause struct {
	Detach bool
	Items  []Expr
}

// WhereClause filters the current rows.
type WhereClause struct {
	Expr Expr
}

// Projection is shared by RETURN and WITH: the projected expressions plus
// DISTINCT / ORDER BY / SKIP / LIMIT. For WITH, Where filters the projected
// rows.
type Projection struct {
	Items      []ReturnItem
	Star       bool
	Distinct   bool
	GroupBySet bool
	GroupByAll bool
	GroupBy    []Expr
	Order      *OrderClause
	Skip       Expr
	Limit      Expr
	Where      Expr // WITH only
	at         sourceOffset
	skipAt     sourceOffset
	limitAt    sourceOffset
	shown      []string // columns of the SHOW commands before RETURN *
	watched    *watchedRows
}

// ReturnClause projects values and finishes the query pipeline.
type ReturnClause struct {
	Projection
}

// WithClause projects values and starts a new pipeline stage.
type WithClause struct {
	Projection
	yieldAt sourceOffset // of the YIELD that ORDER BY and others belong to, see parseShowClause
	page    string       // the first word of a clause such as ORDER BY that has no WITH
}

// UnwindClause expands a list into one row per element.
type UnwindClause struct {
	Expr Expr
	As   string
	asAt sourceOffset
}

// UseClause selects a graph/database. A standalone DB handle validates and
// consumes the clause locally; db.Manager and Bolt route it to the selected
// database or composite constituent.
type UseClause struct {
	Graph Expr
	at    sourceOffset // of USE
	end   sourceOffset // the next clause
}

// LoadCSVClause streams CSV records into the pipeline.
type LoadCSVClause struct {
	URL             Expr
	WithHeaders     bool
	FieldTerminator Expr
	As              string
	asAt            sourceOffset
	terminatorAt    sourceOffset
}

// LetClause binds expressions while preserving the incoming row.
type LetClause struct{ Items []ReturnItem }

// ForClause is the newer spelling of UNWIND.
type ForClause struct {
	Var   string
	varAt sourceOffset
	List  Expr
}

// FilterClause is the newer spelling of a row predicate.
type FilterClause struct{ Expr Expr }

// NextClause is a newer pipeline separator; the executor already has stages.
type NextClause struct {
	start, end int  // where NEXT is in the text
	use        Expr // the graph of a USE after it
}

// FinishClause terminates a query without a result projection.
type FinishClause struct{}

// ForeachClause runs updates per element of a list.
type ForeachClause struct {
	Var     string
	List    Expr
	Updates []Clause
}

// OrderClause sorts rows by one or more expressions.
type OrderClause struct {
	Items []OrderItem
}

// OrderItem sorts by one expression, ascending unless Desc.
type OrderItem struct {
	Expr Expr
	Desc bool
}

// ReturnItem is one projected expression with an optional alias.
type ReturnItem struct {
	Expr    Expr
	Alias   string
	Text    string // the source of Expr, which names a column without an alias
	at      sourceOffset
	aliasAt sourceOffset // where the alias is, or Expr if there is none
}

func (MatchClause) isClause()    {}
func (CreateClause) isClause()   {}
func (MergeClause) isClause()    {}
func (SetClause) isClause()      {}
func (RemoveClause) isClause()   {}
func (DeleteClause) isClause()   {}
func (WhereClause) isClause()    {}
func (ReturnClause) isClause()   {}
func (WithClause) isClause()     {}
func (UnwindClause) isClause()   {}
func (UseClause) isClause()      {}
func (LoadCSVClause) isClause()  {}
func (LetClause) isClause()      {}
func (ForClause) isClause()      {}
func (FilterClause) isClause()   {}
func (NextClause) isClause()     {}
func (FinishClause) isClause()   {}
func (ForeachClause) isClause()  {}
func (CallClause) isClause()     {}
func (SubqueryClause) isClause() {}
func (NoopClause) isClause()     {}

// SetClause applies a list of SET updates.
type SetClause struct{ Items []SetItem }

// NoopClause is an accepted-but-inert statement (e.g. CREATE INDEX), kept for
// syntax compatibility with Neo4j admin commands.
type NoopClause struct{}

// YieldItem names a procedure output column to expose, optionally renamed with an alias.
type YieldItem struct {
	Col   string
	Alias string
	// Where the column and the variable are, which can be the same.
	at, variableAt sourceOffset
}

// CallClause invokes a procedure (CALL proc(args) [YIELD ...]). A standalone call (no
// Yields and InQuery false) exposes every output column; otherwise only the named ones are
// bound for later clauses.
type CallClause struct {
	Proc         string
	Args         []Expr
	ArgsProvided bool // true when the query explicitly included parentheses, even for zero args
	Yields       []YieldItem
	YieldStar    bool
	Standalone   bool   // true when the call is the whole query.
	InQuery      bool   // true when another clause follows this call in the query.
	Optional     bool   // OPTIONAL CALL
	command      string // a SHOW command, whose table is named by Proc
	at           sourceOffset
}

// SubqueryClause executes an inline CALL { ... } pipeline, preserving the
// outer row as the correlation scope and exposing returned columns downstream.
type SubqueryClause struct {
	Clauses []Clause
	// Source retains the exact subquery body so database adapters can dispatch
	// it to remote graphs without attempting to decompile the AST.
	Source string
	// Scope is nil for CALL (*) and legacy CALL { ... }. HasScopeClause
	// distinguishes those forms: explicit scope clauses control imported
	// variables, while legacy CALL may import through an initial WITH.
	Scope          []string
	HasScopeClause bool
	firstUses      map[string]int // see parser.firstUses
	BatchSize      Expr
	Concurrent     bool
	Optional       bool
	InTransactions bool
	Concurrency    Expr
	DisjointMode   string // NONE, AUTO, or expressions supplied in DisjointBy
	DisjointBy     []Expr
	OnError        string // FAIL, CONTINUE, BREAK, or RETRY
	RetryFor       Expr
	RetryThen      string // fallback mode for RETRY
	ReportStatus   string
	reportStatusAt sourceOffset
	// Where the options are, and the text of their values.
	reportAt, disjointAt                         sourceOffset
	batchSizeText, concurrencyText, retryForText string
	unionAt                                      sourceOffset // of a part of a UNION
	wholeTable                                   bool         // see UnionClause
	replacesNames                                bool         // see onOwnGraph
}

// RemoveClause applies a list of REMOVE updates.
type RemoveClause struct{ Items []RemoveItem }

// Pattern is a path of alternating NodeElem and RelElem elements, always
// beginning and ending with a node.
type Pattern struct {
	Elements []PatternElem
	PathVar  string // optional p = (a)-[r]->(b)
	PathMode string // ACYCLIC, TRAIL, or WALK
	at       sourceOffset
	modeAt   sourceOffset // of PathMode
	nodeAt   sourceOffset // of the first node, after the name of the path and the selector
	// PathSelector restricts the paths returned for each start/end node pair.
	// Supported values are ANY, ANY_SHORTEST, SHORTEST, ALL_SHORTEST, and
	// SHORTEST_GROUPS; PathSelectorCount carries the optional numeric argument.
	PathSelector          string
	ShortestPath          string       // the function that wraps the pattern, such as shortestPath
	functionAt            sourceOffset // of ShortestPath
	PathSelectorCount     int
	PathSelectorCountExpr Expr
	SubpathVar            string // the name in parentheses after a selector: ANY (p = (a)-->(b))
	Quantified            *QuantifiedPattern
	Prefix                *Pattern // linear pattern immediately before a quantified path group
	Where                 Expr     // predicate on a parenthesized path pattern
	Reversed              bool     // set by the planner: the query has the elements in the opposite order
	mayBeEmpty            error    // for a MATCH, if every part can be repeated 0 times
}

// QuantifiedPattern represents a repeated parenthesized path pattern such as
// ((a)-[:NEXT]->(b))+ or ((a)-->(b)){2,5}. The matcher expands all alternating
// node/relationship segments and accumulates inner variables as group lists.
type QuantifiedPattern struct {
	Pattern Pattern
	Min     int
	Max     int  // -1 means unbounded
	Where   Expr // predicate over the current repetition's singleton bindings
}

// PatternElem is either a NodeElem or a RelElem.
type PatternElem interface{ isElem() }

// NodeElem is a single node pattern: (var:Label:Label2 {props}).
type NodeElem struct {
	Var           string
	Labels        []string
	DynamicLabels []Expr
	LabelExpr     *LabelExpr      // modern boolean label expression (:A&(:B|!C))
	Props         map[string]Expr // equality constraints (MATCH) / values (CREATE)
	PropsMap      Expr            // parameter with all properties, only in CREATE
	Where         Expr            // inline node predicate in MATCH, e.g. (n WHERE n.age > 18)
}

// LabelExpr is a boolean label/type expression used by modern pattern syntax.
// Op is one of "name", "dynamic", "and", "or", or "not".
type LabelExpr struct {
	Op          string
	Name        string
	Dynamic     Expr
	DynamicMode string // any or all for $any() and $all()
	Left        *LabelExpr
	Right       *LabelExpr
}

// RelElem is a single relationship pattern:
// -[var:Type1|Type2 {props}]->, optionally variable-length.
type RelElem struct {
	Var   string
	Types []string
	// DynamicTypes has the $(expression) types. A type expression such as !A
	// is one element, a LabeledExpr: see relTypeExpression.
	DynamicTypes    []Expr
	Props           map[string]Expr
	PropsMap        Expr // parameter with all properties, only in CREATE
	Where           Expr // inline relationship predicate, including each quantified hop
	Dir             Direction
	MinHops         int // -1 = unbound
	MaxHops         int // -1 = unbound (only valid with MinHops set)
	VarLength       bool
	LegacyVarLength bool // bracket-star syntax such as [r*1..3], unlike modern suffix quantifiers
	at              sourceOffset
}

func (NodeElem) isElem() {}
func (RelElem) isElem()  {}

// Expr is a value-producing expression.
type Expr interface{ isExpr() }

// LitExpr is a literal value.
type LitExpr struct{ Val any }

// ParamExpr references a query parameter: $name
type ParamExpr struct{ Name string }

// VarExpr references a bound variable.
type VarExpr struct{ Name string }

// PropExpr reads a property: expr.key
type PropExpr struct {
	Target Expr
	Key    string
}

// IndexExpr indexes a list (or map by string): expr[expr]
type IndexExpr struct {
	Target Expr
	Index  Expr
}

// SliceExpr slices a list: expr[from..to]
type SliceExpr struct {
	Target Expr
	From   Expr
	To     Expr
}

// ListExpr is a list literal: [a, b, c]
type ListExpr struct{ Elems []Expr }

// MapExpr is a map literal: {k: v}
type MapExpr struct {
	Keys []string
	Vals []Expr
}

// MapProjectionExpr projects properties and expressions from a node,
// relationship, or map: n{.name, age: n.age, .*}.
type MapProjectionExpr struct {
	Source  Expr
	Entries []MapProjectionEntry
}

type MapProjectionEntry struct {
	Key       string
	Expr      Expr
	Shorthand bool
	All       bool
}

func (MapProjectionExpr) isExpr() {}

// ListCompExpr is a list comprehension: [x IN list WHERE p | result]
type ListCompExpr struct {
	Var    string
	In     Expr
	Where  Expr
	Result Expr
}

// MapCompExpr is a Cypher 25 map comprehension. KeyVar is empty for the list
// form ({value IN list | key: value}) and set for the map form
// ({key: value IN map | key: value}).
type MapCompExpr struct {
	KeyVar   string
	ValueVar string
	In       Expr
	Where    Expr
	Key      Expr
	Value    Expr
}

// PatternCompExpr is a pattern comprehension: [(a)-[r]->(b) WHERE p | result].
// It is also shortestPath(...) and allShortestPaths(...) in an expression, with
// the path as its result: see shortestPathExpr.
type PatternCompExpr struct {
	Pattern Pattern
	Where   Expr
	Result  Expr
}

// CaseExpr is a CASE expression (simple or searched).
type CaseExpr struct {
	Operand Expr // nil for searched CASE
	Whens   []CaseWhen
	Else    Expr
}

// CaseWhen is one WHEN/THEN pair.
type CaseWhen struct {
	When                   Expr
	Comparisons            []CaseComparator
	Labeled                *LabelExpr
	LabeledNot             bool
	NormalizationPredicate bool
	NormalizationForm      string
	NormalizationNot       bool
	Then                   Expr
}

// CaseComparator is one comparator/value pair in an extended simple CASE
// branch. A branch may contain several alternatives, evaluated left to right.
type CaseComparator struct {
	Op                     string
	Value                  Expr
	Type                   *ValueType
	Labeled                *LabelExpr
	NormalizationForm      string
	NormalizationPredicate bool
	Negated                bool
}

// BinExpr is a binary operation.
type BinExpr struct {
	Op                string
	L                 Expr
	R                 Expr
	NormalizationForm string
}

// UnExpr is a unary operation (NOT, unary minus).
type UnExpr struct {
	Op string
	X  Expr
}

// CallExpr is a scalar or aggregate function call.
type CallExpr struct {
	Name     string
	Distinct bool
	Star     bool // count(*) / collect(*) style
	Args     []Expr
}

// ExistsExpr is the exists(pattern) predicate. Its argument is a PatternExpr.
type ExistsExpr struct{ Arg Expr }

// PredCallExpr is a list predicate: all/any/none/single(x IN list WHERE p).
type PredCallExpr struct {
	Name  string
	Var   string
	List  Expr
	Where Expr
}

// PatternExpr is a pattern used as a boolean predicate in WHERE: e.g.
// (n)-[:TYPE]->(m) returns true when the pattern matches.
type PatternExpr struct {
	Pattern Pattern
}

// SubqueryExpr is EXISTS { ... } or COUNT { ... } (a correlated subquery
// producing a boolean or count).
type SubqueryExpr struct {
	Kind    string // "exists" or "count"
	Clauses []Clause
}

// ReduceExpr is reduce(acc = init, x IN list | expr).
type ReduceExpr struct {
	AccVar  string
	Init    Expr
	ListVar string
	List    Expr
	Body    Expr
}

// AllReduceExpr reduces a list and checks a predicate after each iteration.
type AllReduceExpr struct {
	AccVar    string
	Init      Expr
	ListVar   string
	List      Expr
	Step      Expr
	Predicate Expr
}

// LabeledExpr tests a node or relationship against a label/type expression.
type LabeledExpr struct {
	Value Expr
	Expr  LabelExpr
	Not   bool
}

// HasLabelExpr tests whether a node has the given labels: n:Label.
type HasLabelExpr struct {
	Var    string
	Labels []string
}

// TypePredicate implements x IS [NOT] :: TYPE.
type TypePredicate struct {
	Value Expr
	Type  *ValueType
	Not   bool
}

func (LitExpr) isExpr()         {}
func (ParamExpr) isExpr()       {}
func (VarExpr) isExpr()         {}
func (PropExpr) isExpr()        {}
func (IndexExpr) isExpr()       {}
func (SliceExpr) isExpr()       {}
func (ListExpr) isExpr()        {}
func (MapExpr) isExpr()         {}
func (ListCompExpr) isExpr()    {}
func (MapCompExpr) isExpr()     {}
func (PatternCompExpr) isExpr() {}
func (CaseExpr) isExpr()        {}
func (BinExpr) isExpr()         {}
func (UnExpr) isExpr()          {}
func (CallExpr) isExpr()        {}
func (ExistsExpr) isExpr()      {}
func (PredCallExpr) isExpr()    {}
func (HasLabelExpr) isExpr()    {}
func (TypePredicate) isExpr()   {}
func (ReduceExpr) isExpr()      {}
func (AllReduceExpr) isExpr()   {}
func (LabeledExpr) isExpr()     {}
func (SubqueryExpr) isExpr()    {}
func (PatternExpr) isExpr()     {}
