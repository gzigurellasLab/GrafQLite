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
	Clauses  []Clause
	Union    *Query
	UnionAll bool
}

// Clause is one top-level statement clause.
type Clause interface{ isClause() }

// MatchClause binds pattern variables to graph elements.
type MatchClause struct {
	Optional bool // OPTIONAL MATCH
	Patterns []Pattern
	Where    Expr
}

// CreateClause creates graph elements and binds new variables.
type CreateClause struct {
	Patterns []Pattern
}

// MergeClause matches-or-creates a pattern, with optional ON MATCH / ON
// CREATE updates.
type MergeClause struct {
	Pattern  Pattern
	OnMatch  []SetItem
	OnCreate []SetItem
}

// SetItem is a SET update: property assignment, property-map merge, or label
// addition.
type SetItem struct {
	Kind          SetKind
	Target        Expr // property lhs for SetProp, node/rel for SetAllProps/AddLabel
	Key           string
	Value         Expr // rhs value (SetProp/SetAllProps)
	Labels        []string
	DynamicLabels []Expr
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
	Target        Expr // node/rel when removing label; prop expr when removing property
	Key           string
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
	Items    []ReturnItem
	Star     bool
	Distinct bool
	Order    *OrderClause
	Skip     Expr
	Limit    Expr
	Where    Expr // WITH only
}

// ReturnClause projects values and finishes the query pipeline.
type ReturnClause struct {
	Projection
}

// WithClause projects values and starts a new pipeline stage.
type WithClause struct {
	Projection
}

// UnwindClause expands a list into one row per element.
type UnwindClause struct {
	Expr Expr
	As   string
}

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
	Expr  Expr
	Alias string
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
	InQuery      bool // true when another clause follows this call in the query.
}

// SubqueryClause executes an inline CALL { ... } pipeline, preserving the
// outer row as the correlation scope and exposing returned columns downstream.
type SubqueryClause struct {
	Clauses []Clause
}

// RemoveClause applies a list of REMOVE updates.
type RemoveClause struct{ Items []RemoveItem }

// Pattern is a path of alternating NodeElem and RelElem elements, always
// beginning and ending with a node.
type Pattern struct {
	Elements []PatternElem
	PathVar  string // optional p = (a)-[r]->(b)
}

// PatternElem is either a NodeElem or a RelElem.
type PatternElem interface{ isElem() }

// NodeElem is a single node pattern: (var:Label:Label2 {props}).
type NodeElem struct {
	Var           string
	Labels        []string
	DynamicLabels []Expr
	Props         map[string]Expr // equality constraints (MATCH) / values (CREATE)
}

// RelElem is a single relationship pattern:
// -[var:Type1|Type2 {props}]->, optionally variable-length.
type RelElem struct {
	Var          string
	Types        []string
	DynamicTypes []Expr
	Props        map[string]Expr
	Dir          Direction
	MinHops      int // -1 = unbound
	MaxHops      int // -1 = unbound (only valid with MinHops set)
	VarLength    bool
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

// PatternCompExpr is a pattern comprehension: [(a)-[r]->(b) WHERE p | result]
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
	When Expr
	Then Expr
}

// BinExpr is a binary operation.
type BinExpr struct {
	Op string
	L  Expr
	R  Expr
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

// ExistsExpr is the EXISTS(expr) predicate.
type ExistsExpr struct{ Arg Expr }

// PredCallExpr is a list predicate: all/any/none/single(x IN list WHERE p).
type PredCallExpr struct {
	Name  string
	Var   string
	List  Expr
	Where Expr
}

// StarExpr is the '*' argument (RETURN *).
type StarExpr struct{}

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

// HasLabelExpr tests whether a node has the given labels: n:Label.
type HasLabelExpr struct {
	Var    string
	Labels []string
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
func (PatternCompExpr) isExpr() {}
func (CaseExpr) isExpr()        {}
func (BinExpr) isExpr()         {}
func (UnExpr) isExpr()          {}
func (CallExpr) isExpr()        {}
func (ExistsExpr) isExpr()      {}
func (PredCallExpr) isExpr()    {}
func (HasLabelExpr) isExpr()    {}
func (ReduceExpr) isExpr()      {}
func (SubqueryExpr) isExpr()    {}
func (PatternExpr) isExpr()     {}
func (StarExpr) isExpr()        {}
