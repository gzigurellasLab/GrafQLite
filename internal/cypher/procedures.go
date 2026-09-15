package cypher

import (
	"fmt"
	"github.com/gzigurella/GrafQLite/internal/graph"
	"github.com/gzigurella/GrafQLite/internal/vectordb"
	"math"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// fulltextAnalyzerNames is the stable analyzer-name surface exposed by
// Neo4j's db.index.fulltext.listAvailableAnalyzers procedure.  gql keeps the
// analyzer registry explicit so clients can negotiate the same DDL/query
// vocabulary while the remaining Lucene gaps stay visible in the matrix.
var fulltextAnalyzerNames = []string{
	"arabic", "armenian", "basque", "brazilian", "bulgarian", "catalan", "cjk", "classic",
	"czech", "danish", "dutch", "email", "english", "finnish", "french", "galician",
	"german", "greek", "hindi", "hungarian", "indonesian", "irish", "italian", "keyword",
	"latvian", "lithuanian", "norwegian", "persian", "portuguese", "romanian", "russian",
	"simple", "sorani", "spanish", "standard", "standard-folding", "standard-no-stop-words",
	"stop", "swedish", "thai", "turkish", "unicode_whitespace", "url", "url_or_email", "whitespace",
}

// dbmsConfigEntry is the stable, read-only configuration surface exposed by
// dbms.listConfig.  gql does not have Neo4j's full server configuration
// registry, but exposing the settings that affect query/database behavior is
// more useful to clients than silently omitting the procedure altogether.
type dbmsConfigEntry struct {
	name, description, value, validValues string
	dynamic                               bool
}

var dbmsConfigEntries = []dbmsConfigEntry{
	{name: "db.checkpoint", value: "PERIODIC", validValues: "One of [PERIODIC, CONTINUOUS, VOLUME, VOLUMETRIC]."},
	{name: "db.checkpoint.interval.time", value: "15m", validValues: "A duration"},
	{name: "db.checkpoint.interval.tx", value: "100000", validValues: "An integer that is minimum `1`."},
	{name: "db.checkpoint.interval.volume", value: "250.00MiB", validValues: "A byte size"},
	{name: "db.checkpoint.iops.limit", value: "600", dynamic: true, validValues: "An integer."},
	{name: "db.filewatcher.enabled", value: "true", validValues: "A boolean"},
	{name: "db.index.fulltext.default_analyzer", value: "standard-no-stop-words"},
	{name: "db.index.fulltext.eventually_consistent", value: "false"},
	{name: "dbms.cypher.forbid_exhaustive_shortestpath", value: "false"},
	{name: "dbms.cypher.forbid_shortestpath_common_nodes", value: "true"},
	{name: "dbms.cypher.hints_error", value: "false"},
	{name: "dbms.cypher.infer_schema_parts", value: "OFF"},
	{name: "dbms.cypher.lenient_create_relationship", value: "false"},
	{name: "dbms.security.auth_enabled", value: "true"},
	{name: "server.bolt.connection_keep_alive", value: "1m"},
	{name: "server.bolt.connection_keep_alive_for_requests", value: "ALL"},
}

var statsState = struct {
	sync.RWMutex
	collecting bool
}{collecting: false}

func statsGraphCounts(tx *Tx) map[string]any {
	relationships := []any{map[string]any{"count": int64(tx.RelCount())}}
	for _, typ := range tx.Types() {
		count := int64(0)
		for _, rel := range tx.Rels() {
			if rel.Type == typ {
				count++
			}
		}
		relationships = append(relationships, map[string]any{"relationshipType": typ, "count": count})
	}
	nodes := []any{map[string]any{"count": int64(tx.NodeCount())}}
	for _, label := range tx.Labels() {
		nodes = append(nodes, map[string]any{"label": label, "count": int64(len(tx.NodeIDsByLabel(label)))})
	}
	indexes := []any{}
	if raw, ok := tx.ContextValue("__gql.statsIndexes"); ok {
		if values, ok := raw.([]any); ok {
			indexes = values
		}
	}
	constraints := []any{}
	if raw, ok := tx.ContextValue("__gql.statsConstraints"); ok {
		if values, ok := raw.([]any); ok {
			constraints = values
		}
	}
	return map[string]any{"relationships": relationships, "nodes": nodes, "indexes": indexes, "constraints": constraints}
}

func statsTokens(tx *Tx) map[string]any {
	keys := map[string]struct{}{}
	for _, node := range tx.Nodes() {
		for key := range node.Props {
			keys[key] = struct{}{}
		}
	}
	for _, rel := range tx.Rels() {
		for key := range rel.Props {
			keys[key] = struct{}{}
		}
	}
	propertyKeys := make([]string, 0, len(keys))
	for key := range keys {
		propertyKeys = append(propertyKeys, key)
	}
	sort.Strings(propertyKeys)
	return map[string]any{"relationshipTypes": tx.Types(), "propertyKeys": propertyKeys, "labels": tx.Labels()}
}

func statsSection(section string) (string, bool) {
	section = strings.ToUpper(strings.TrimSpace(section))
	return section, section == "GRAPH COUNTS" || section == "TOKENS" || section == "QUERIES" || section == "META"
}

func dbmsConfigRows(search string) [][]any {
	search = strings.TrimSpace(strings.ToLower(search))
	rows := make([][]any, 0, len(dbmsConfigEntries))
	for _, entry := range dbmsConfigEntries {
		if search != "" && !strings.Contains(strings.ToLower(entry.name), search) {
			continue
		}
		rows = append(rows, []any{entry.name, entry.description, entry.value, entry.dynamic, entry.value, entry.value, false, entry.validValues})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i][0].(string) < rows[j][0].(string) })
	return rows
}

// IsKnownFulltextAnalyzer reports whether a full-text DDL or query analyzer
// name is part of the Neo4j-compatible vocabulary. The empty string means the
// server default and is therefore valid.
func IsKnownFulltextAnalyzer(name string) bool {
	if name == "" {
		return true
	}
	for _, known := range fulltextAnalyzerNames {
		if name == known {
			return true
		}
	}
	return false
}

// ProcParam declares one input parameter of a procedure: its name and, optionally, an
// expected Cypher type ("INTEGER", "STRING", ...). An empty Type accepts any value.
type ProcParam struct {
	Name     string
	Type     string
	Optional bool
}

func procMinParamCount(name string) (int, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return 0, false
	}
	min := 0
	for _, arg := range p.Args {
		if !arg.Optional {
			min++
		}
	}
	return min, true
}

// ProcOut declares one output column of a procedure.
type ProcOut struct {
	Name string
	Type string
}

// Procedure is the engine's plugin ABI: a named, callable unit that receives evaluated
// arguments plus a transaction handle and yields zero or more rows. Each returned row must
// be a slice of values in the exact order of Outs (or empty when there are no outputs).
// A procedure runs inside the enclosing query's write boundary — for write-mode procedures
// the graph is a working copy that commits only if the whole query succeeds — so Fn may
// perform arbitrary logic and mutation against Tx. This is how built-ins, TCK test
// procedures, and (later) dynamically loaded WASM plugins all plug in behind one interface.
type Procedure struct {
	Name string
	Args []ProcParam
	Outs []ProcOut
	Mode TxMode // default TxReadOnly; set to TxWrite for mutating procedures
	// DisplayMode overrides the derived READ/WRITE label in SHOW PROCEDURES
	// for Neo4j modes such as DBMS.
	DisplayMode string
	BuiltIn     bool // engine-provided (survives ResetProcedures)
	// Description and administrative flags are exposed by SHOW PROCEDURES.
	// Keeping them on the registry entry makes the introspection result derive
	// from the same live metadata used to invoke the procedure.
	Description           string
	WorksOnSystem         bool
	WorksOnSystemDatabase bool
	Admin                 bool
	// Options contains procedure configuration metadata exposed by SHOW
	// PROCEDURES. It is copied at registration boundaries by callers that
	// reuse mutable maps.
	Options map[string]any

	// Fn implements the procedure body. args are length-matched against Args when declared.
	Fn func(tx *Tx, args []any) ([][]any, error)
}

var (
	procMu sync.RWMutex
	procs  = map[string]*Procedure{}
)

func init() { registerBuiltins() }

// ProcSpec describes a row-table procedure: its signature plus the table of rows that define
// its behavior (each row lists argument values followed by output values, in the order of
// Args then Outs). Registering one is equivalent to registering an equal-length function
// whose body matches declared parameters against the supplied arguments. It exists so static
// fixtures — such as the openCypher TCK's "there exists a procedure" step and unit tests — can
// declare procedures declaratively without writing Go; real, logic-bearing procedures should
// use RegisterFn directly.
type ProcSpec struct {
	Name string
	Args []ProcParam
	Outs []ProcOut
	Rows [][]any
}

// RegisterProcedure registers a row-table procedure (a convenience over RegisterRowTable).
func RegisterProcedure(s *ProcSpec) {
	if s == nil || s.Name == "" {
		return
	}
	RegisterRowTable(s.Name, s.Args, s.Outs, s.Rows)
}

// RegisterFn makes a function-based procedure available to CALL clauses. It is the primary
// registration path: built-ins, test procedures and dynamically loaded plugins all use it.
func RegisterFn(p *Procedure) {
	if p == nil || p.Name == "" || p.Fn == nil {
		return
	}
	procMu.Lock()
	storeProcedure(p)
	procMu.Unlock()
}

// storeProcedure inserts a procedure into the registry. Caller must hold procMu (write).
func storeProcedure(p *Procedure) { procs[p.Name] = p }

// ResetProcedures clears user- and test-registered procedures, restoring only the built-ins.
// The TCK harness calls it between scenarios so each "there exists a procedure" step starts
// from a clean slate while db.* remain available.
func ResetProcedures() {
	procMu.Lock()
	procs = map[string]*Procedure{}
	registerBuiltinsLocked()
	procMu.Unlock()
}

// lookupProcedure returns a registered procedure by name, if any.
func lookupProcedure(name string) (*Procedure, bool) {
	procMu.RLock()
	defer procMu.RUnlock()
	p, ok := procs[name]
	return p, ok
}

// isBuiltinProcedure reports whether the engine provides the named built-in procedure.
func isBuiltinProcedure(name string) bool {
	if p, ok := lookupProcedure(name); ok {
		return p.BuiltIn
	}
	return false
}

// procedureIsWrite reports whether the named registered procedure is declared with write mode,
// i.e. its body may mutate the graph. Used by HasWrite to route such calls through the query's
// atomic working-copy boundary so their mutations commit or roll back as a unit.
func procedureIsWrite(name string) bool {
	if p, ok := lookupProcedure(name); ok {
		return p.Mode == TxWrite
	}
	return false
}

// procOutputs returns the ordered output column names for a registered procedure. It reports
// found=false when the procedure is unknown.
func procOutputs(name string) ([]string, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	names := make([]string, len(p.Outs))
	for i, o := range p.Outs {
		names[i] = o.Name
	}
	return names, true
}

// procParamCount returns the number of declared parameters for a procedure.
func procParamCount(name string) (int, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return 0, false
	}
	return len(p.Args), true
}

// procArgNames returns the declared parameter names for a procedure.
func procArgNames(name string) []string {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil
	}
	names := make([]string, len(p.Args))
	for i, a := range p.Args {
		names[i] = a.Name
	}
	return names
}

// procArgTypes returns the declared parameter types (e.g. "INTEGER", "STRING") for a procedure.
func procArgTypes(name string) []string {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil
	}
	types := make([]string, len(p.Args))
	for i, a := range p.Args {
		types[i] = a.Type
	}
	return types
}

// ProcedureSignature returns the Neo4j-style textual signature for a visible
// procedure, derived from the live registry.
func ProcedureSignature(name string) (string, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return "", false
	}
	args := make([]string, len(p.Args))
	for i, arg := range p.Args {
		typ := arg.Type
		if typ == "" {
			typ = "ANY"
		}
		args[i] = arg.Name + " :: " + typ
	}
	outs := make([]string, len(p.Outs))
	for i, out := range p.Outs {
		typ := out.Type
		if typ == "" {
			typ = "ANY"
		}
		outs[i] = out.Name + " :: " + typ
	}
	signature := name + "(" + strings.Join(args, ", ") + ")"
	if len(outs) > 0 {
		signature += " :: (" + strings.Join(outs, ", ") + ")"
	}
	return signature, true
}

// ProcedureMetadata returns the administrative metadata exposed by SHOW
// PROCEDURES. The boolean reports whether the procedure was found.
func ProcedureMetadata(name string) (description string, worksOnSystem, worksOnSystemDatabase, admin bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return "", false, false, false
	}
	return p.Description, p.WorksOnSystem, p.WorksOnSystemDatabase, p.Admin
}

// ProcedureIsAdmin reports whether invoking the named procedure requires the
// administrative role. Bolt authorization uses the same live registry metadata
// that SHOW PROCEDURES exposes, keeping both surfaces aligned.
func ProcedureIsAdmin(name string) bool {
	_, _, _, admin := ProcedureMetadata(name)
	return admin
}

// ProcedureDisplayMode returns a Neo4j SHOW PROCEDURES mode override when the
// procedure is not represented by the graph transaction's READ/WRITE modes.
func ProcedureDisplayMode(name string) (string, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return "", false
	}
	return p.DisplayMode, true
}

// ProcedureOptions returns a defensive copy of a procedure's configuration
// metadata. The boolean reports whether the procedure was found.
func ProcedureOptions(name string) (map[string]any, bool) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, false
	}
	options := make(map[string]any, len(p.Options))
	for k, v := range p.Options {
		options[k] = v
	}
	return options, true
}

// RegisteredProcedureNames returns the currently visible procedures in stable
// order. It is used by administrative adapters without exposing the registry
// map itself.
func RegisteredProcedureNames() []string {
	procMu.RLock()
	defer procMu.RUnlock()
	names := make([]string, 0, len(procs))
	for name := range procs {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// HasWriteProcedure reports whether a visible procedure may mutate its transaction.
func HasWriteProcedure(name string) bool { return procedureIsWrite(name) }

// procImplicitArgs resolves argument values from the query parameters for a procedure called
// without an explicit argument list but with declared parameter names.
func procImplicitArgs(name string, p Params) []any {
	names := procArgNames(name)
	if len(names) == 0 {
		return nil
	}
	args := make([]any, len(names))
	for i, n := range names {
		v, _ := p[n]
		args[i] = v
	}
	return args
}

// procInvoke executes a registered procedure: it builds the transaction handle for its mode,
// calls its body with the evaluated arguments, and converts the resulting value rows into
// named output rows keyed by the declared Outs.
func procInvoke(g *graph.Graph, name string, args []any, params Params) ([]row, error) {
	p, ok := lookupProcedure(name)
	if !ok {
		return nil, fmt.Errorf("cypher: unknown procedure %q", name)
	}
	tx := newTx(g, p.Mode, params)
	valRows, err := p.Fn(tx, args)
	if err != nil {
		return nil, err
	}
	out := make([]row, 0, len(valRows))
	for _, vals := range valRows {
		r := row{}
		for i, o := range p.Outs {
			var v any
			if i < len(vals) {
				v = vals[i]
			}
			r[o.Name] = v
		}
		out = append(out, r)
	}
	return out, nil
}

// --- row-table adapter (TCK test procedures) ------------------------------------

// RegisterRowTable registers a procedure whose behavior is defined by a static table of
// rows: each row lists argument values followed by output values, in the order of Args then
// Outs. Calling it yields every row whose declared parameters match the supplied arguments
// (type-aware equality), one result row per match. This backs the openCypher TCK's "there
// exists a procedure" step without any test code needing to build a function.
func RegisterRowTable(name string, args []ProcParam, outs []ProcOut, rows [][]any) {
	RegisterFn(&Procedure{
		Name: name,
		Args: args,
		Outs: outs,
		Fn: func(tx *Tx, callArgs []any) ([][]any, error) {
			return matchRowTable(args, outs, rows, callArgs), nil
		},
	})
}

func matchRowTable(args []ProcParam, outs []ProcOut, rows [][]any, callArgs []any) [][]any {
	var out [][]any
	for _, r := range rows {
		if len(r) < len(args)+len(outs) {
			continue
		}
		argVals := r[:len(args)]
		outVals := r[len(args) : len(args)+len(outs)]
		match := true
		for i, param := range args {
			if !procValueMatch(param.Type, argVals[i], callArgs[i]) {
				match = false
				break
			}
		}
		if match {
			out = append(out, outVals)
		}
	}
	return out
}

// --- built-in procedures ----------------------------------------------------------

func queryRelationshipVectorIndex(tx *Tx, args []any) ([][]any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: expected index name, k and query vector")
	}
	name, ok := args[0].(string)
	if !ok || strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: index name must be a non-empty string")
	}
	index, ok := tx.VectorIndex(name)
	if !ok || index.EntityType != "RELATIONSHIP" {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: index %q does not exist", name)
	}
	k, ok := args[1].(int64)
	if !ok {
		if value, isInt := args[1].(int); isInt {
			k = int64(value)
		} else {
			return nil, fmt.Errorf("db.index.vector.queryRelationships: k must be an integer")
		}
	}
	if k <= 0 {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: k must be positive")
	}
	query, ok := toFloat32Vec(args[2])
	if !ok || len(query) == 0 {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: query vector must be a non-empty numeric list")
	}
	if index.Dimensions > 0 && len(query) != index.Dimensions {
		return nil, fmt.Errorf("db.index.vector.queryRelationships: query vector has dimension %d, index requires %d", len(query), index.Dimensions)
	}
	metric := vectordb.Cosine
	if index.Similarity == "euclidean" || index.Similarity == "l2" {
		metric = vectordb.L2
	} else if index.Similarity == "inner_product" {
		metric = vectordb.InnerProduct
	}
	type scoredRelationship struct {
		rel    *graph.Relationship
		vector []float32
		dist   float64
		score  float64
	}
	scored := make([]scoredRelationship, 0)
	for _, rel := range tx.Rels() {
		if err := tx.CheckCancelled(); err != nil {
			return nil, err
		}
		if rel == nil || rel.Deleted || !containsString(index.RelationshipTypes, rel.Type) {
			continue
		}
		vector, valid := toFloat32Vec(rel.Props[index.Property])
		if !valid || (index.Dimensions > 0 && len(vector) != index.Dimensions) {
			continue
		}
		distance := vectordb.Distance(metric, query, vector)
		if math.IsInf(distance, 0) {
			continue
		}
		scored = append(scored, scoredRelationship{rel: rel, vector: vector, dist: distance})
	}
	quantizer := (*scalarVectorQuantizer)(nil)
	if quantizedVectorIndex(index) {
		vectors := make([][]float32, 0, len(scored))
		for _, hit := range scored {
			vectors = append(vectors, hit.vector)
		}
		quantizer = newScalarVectorQuantizer(vectors, metric)
	}
	if quantizer != nil {
		for i := range scored {
			if score, ok := quantizer.score(query, scored[i].vector); ok {
				scored[i].score = score
			}
		}
		sort.SliceStable(scored, func(i, j int) bool {
			if scored[i].score == scored[j].score {
				return scored[i].rel.ID < scored[j].rel.ID
			}
			return scored[i].score > scored[j].score
		})
	} else {
		sort.SliceStable(scored, func(i, j int) bool {
			if scored[i].dist == scored[j].dist {
				return scored[i].rel.ID < scored[j].rel.ID
			}
			return scored[i].dist < scored[j].dist
		})
	}
	if int64(len(scored)) > k {
		scored = scored[:k]
	}
	out := make([][]any, 0, len(scored))
	for _, hit := range scored {
		score := vectorSimilarityScore(metric, hit.dist)
		if quantizer != nil {
			score = hit.score
		}
		out = append(out, []any{hit.rel, score})
	}
	return out, nil
}

// vectorSimilarityScore converts the engine's ascending distance into the
// score exposed by Neo4j's vector procedures. Cosine distance is 1-cosine,
// while Neo4j maps it to 1-distance/2 so the public score remains in [0, 1]
// even for opposite vectors. Euclidean distance is squared L2, whose public
// score is 1/(1+distance).
func vectorSimilarityScore(metric vectordb.Metric, distance float64) float64 {
	switch metric {
	case vectordb.Cosine:
		// Neo4j's vector score is materialized as a JVM float. Preserve that
		// precision at the Bolt boundary instead of leaking float64-only
		// rounding differences into differential comparisons.
		score := float64(float32(1 - distance/2))
		if score > 1 {
			return 1
		}
		if score < 0 {
			return 0
		}
		return score
	case vectordb.L2:
		return 1 / (1 + distance)
	case vectordb.InnerProduct:
		if distance <= 0 {
			return 1
		}
		return 1 / (1 + distance)
	default:
		return 0
	}
}

func setVectorPropertyProcedure(tx *Tx, args []any, node bool, procedure string) ([][]any, error) {
	if len(args) != 3 {
		return nil, fmt.Errorf("%s: expected entity, property name and vector", procedure)
	}
	property, ok := args[1].(string)
	if !ok || strings.TrimSpace(property) == "" {
		return nil, fmt.Errorf("%s: property name must be a non-empty string", procedure)
	}
	vector, ok := toFloat32Vec(args[2])
	if !ok || len(vector) == 0 {
		return nil, fmt.Errorf("%s: vector must be a non-empty numeric list", procedure)
	}
	stored := graph.Float32List(vector)
	if node {
		entity, valid := args[0].(*graph.Node)
		if !valid || entity == nil || entity.Deleted {
			return nil, fmt.Errorf("%s: first argument must be a live node", procedure)
		}
		if err := tx.SetNodeProp(entity.ID, property, stored); err != nil {
			return nil, fmt.Errorf("%s: %w", procedure, err)
		}
		if property == nodeVectorProp {
			syncNodeVector(tx.g, entity.ID)
		}
		return nil, nil
	}
	entity, valid := args[0].(*graph.Relationship)
	if !valid || entity == nil || entity.Deleted {
		return nil, fmt.Errorf("%s: first argument must be a live relationship", procedure)
	}
	if err := tx.SetRelProp(entity.ID, property, stored); err != nil {
		return nil, fmt.Errorf("%s: %w", procedure, err)
	}
	return nil, nil
}

type derivedPropertySchema struct {
	seen    int
	present map[string]int
	types   map[string]map[string]struct{}
}

func schemaTypeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "Null"
	case string:
		return "String"
	case int64, int:
		return "Long"
	case float64:
		return "Double"
	case float32:
		return "Float"
	case bool:
		return "Boolean"
	case DateValue:
		return "Date"
	case LocalTimeValue:
		return "LocalTime"
	case TimeValue:
		return "Time"
	case LocalDateTimeValue:
		return "LocalDateTime"
	case DateTimeValue:
		return "DateTime"
	case DurationValue:
		return "Duration"
	case PointValue:
		return "Point"
	case graph.Float32List:
		return "FloatArray"
	case []any:
		if len(v) == 0 {
			return "Array"
		}
		first := schemaTypeName(v[0])
		for _, item := range v[1:] {
			if schemaTypeName(item) != first {
				return "Array"
			}
		}
		return first + "Array"
	default:
		return "Any"
	}
}

func schemaCategoryName(prefix string, names []string) string {
	if len(names) == 0 {
		return "<any-labels>"
	}
	parts := make([]string, len(names))
	for i, name := range names {
		parts[i] = "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return prefix + strings.Join(parts, ":")
}

func derivedSchemaRows(nodes []*graph.Node, rels []*graph.Relationship, nodeSchema bool) [][]any {
	categories := make(map[string]*derivedPropertySchema)
	labelsByKey := make(map[string][]string)
	add := func(key string, labels []string, properties graph.Properties) {
		category := categories[key]
		if category == nil {
			category = &derivedPropertySchema{present: map[string]int{}, types: map[string]map[string]struct{}{}}
			categories[key] = category
			labelsByKey[key] = labels
		}
		category.seen++
		for property, value := range properties {
			category.present[property]++
			if category.types[property] == nil {
				category.types[property] = map[string]struct{}{}
			}
			if typ := schemaTypeName(value); typ != "Null" {
				category.types[property][typ] = struct{}{}
			}
		}
	}
	if nodeSchema {
		for _, entity := range nodes {
			if entity == nil || entity.Deleted {
				continue
			}
			labels := append([]string(nil), entity.Labels...)
			sort.Strings(labels)
			add(strings.Join(labels, "\x00"), labels, entity.Props)
		}
	} else {
		for _, entity := range rels {
			if entity != nil && !entity.Deleted {
				add(entity.Type, []string{entity.Type}, entity.Props)
			}
		}
	}
	keys := make([]string, 0, len(categories))
	for key := range categories {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	rows := make([][]any, 0)
	for _, key := range keys {
		category := categories[key]
		properties := make([]string, 0, len(category.types))
		for property := range category.types {
			properties = append(properties, property)
		}
		sort.Strings(properties)
		for _, property := range properties {
			types := make([]string, 0, len(category.types[property]))
			for typ := range category.types[property] {
				types = append(types, typ)
			}
			sort.Strings(types)
			propertyTypes := make([]any, len(types))
			for i, typ := range types {
				propertyTypes[i] = typ
			}
			mandatory := category.present[property] == category.seen
			if nodeSchema {
				labels := labelsByKey[key]
				labelValues := make([]any, len(labels))
				for i, label := range labels {
					labelValues[i] = label
				}
				rows = append(rows, []any{schemaCategoryName(":", labels), labelValues, property, propertyTypes, mandatory})
			} else {
				rows = append(rows, []any{schemaCategoryName(":", []string{key}), property, propertyTypes, mandatory})
			}
		}
	}
	return rows
}

func registerBuiltins() {
	procMu.Lock()
	registerBuiltinsLocked()
	procMu.Unlock()
}

// storeUnlocked inserts a procedure into the registry without acquiring the lock; callers
// must already hold procMu. Used during built-in registration to avoid re-entrant locking.
func storeUnlocked(p *Procedure) {
	if p.BuiltIn && p.Options == nil {
		p.Options = map[string]any{"deprecated": false}
	}
	procs[p.Name] = p
}

// registerBuiltinsLocked installs the engine's built-in procedures. Caller holds procMu.
func registerBuiltinsLocked() {
	storeUnlocked(&Procedure{
		Name:          "db.ping",
		Description:   "This procedure can be used by client side tooling to test whether they are correctly connected to a database. The procedure is available in all databases and always returns true. A faulty connection can be detected by not being able to call this procedure.",
		Outs:          []ProcOut{{Name: "success", Type: "BOOLEAN"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{true}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.showCurrentUser",
		Description:   "Show the current user.",
		Outs:          []ProcOut{{Name: "username", Type: "STRING"}, {Name: "roles", Type: "LIST<STRING>"}, {Name: "flags", Type: "LIST<STRING>"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			principal, _ := tx.ContextValue("__gql.principal")
			username, _ := principal.(string)
			if username == "" {
				username = "neo4j"
			}
			// Neo4j Community exposes null for roles on this procedure. The
			// authenticated connection state remains the source of truth for
			// authorization; it must not be conflated with this metadata shape.
			return [][]any{{username, nil, []any{}}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.info",
		Description:   "Provides information regarding the database.",
		Outs:          []ProcOut{{Name: "id", Type: "STRING"}, {Name: "name", Type: "STRING"}, {Name: "creationDate", Type: "STRING"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return [][]any{{databaseContextValue(tx, "id", "gql"), databaseContextValue(tx, "name", "gql"), databaseContextValue(tx, "creationDate", "")}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.info",
		Description:   "Provides information regarding the DBMS.",
		Outs:          []ProcOut{{Name: "id", Type: "STRING"}, {Name: "name", Type: "STRING"}, {Name: "creationDate", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			id := databaseContextValue(tx, "id", "gql")
			return [][]any{{"dbms-" + id, "system", databaseContextValue(tx, "creationDate", "")}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.listCapabilities",
		Description:   "List capabilities.",
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "value", Type: "ANY"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.listConfig",
		Description:   "List the currently active configuration settings of Neo4j.",
		Args:          []ProcParam{{Name: "searchString", Type: "STRING", Optional: true}},
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "value", Type: "STRING"}, {Name: "dynamic", Type: "BOOLEAN"}, {Name: "defaultValue", Type: "STRING"}, {Name: "startupValue", Type: "STRING"}, {Name: "explicitlySet", Type: "BOOLEAN"}, {Name: "validValues", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			search := ""
			if len(args) > 0 && args[0] != nil {
				var ok bool
				search, ok = args[0].(string)
				if !ok {
					return nil, fmt.Errorf("dbms.listConfig: searchString must be a string")
				}
			}
			return dbmsConfigRows(search), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.listConnections",
		Description:   "List all accepted network connections at this instance that are visible to the user.",
		Outs:          []ProcOut{{Name: "connectionId", Type: "STRING"}, {Name: "connectTime", Type: "STRING"}, {Name: "connector", Type: "STRING"}, {Name: "username", Type: "STRING"}, {Name: "userAgent", Type: "STRING"}, {Name: "serverAddress", Type: "STRING"}, {Name: "clientAddress", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			if raw, ok := tx.ContextValue("__gql.connections"); ok {
				if values, ok := raw.([]map[string]any); ok {
					rows := make([][]any, 0, len(values))
					for _, value := range values {
						rows = append(rows, []any{value["connectionId"], value["connectTime"], value["connector"], value["username"], value["userAgent"], value["serverAddress"], value["clientAddress"]})
					}
					sort.Slice(rows, func(i, j int) bool { return rows[i][0].(string) < rows[j][0].(string) })
					return rows, nil
				}
			}
			raw, ok := tx.ContextValue("__gql.connection")
			if !ok {
				return nil, nil
			}
			values, ok := raw.(map[string]any)
			if !ok {
				return nil, nil
			}
			return [][]any{{values["connectionId"], values["connectTime"], values["connector"], values["username"], values["userAgent"], values["serverAddress"], values["clientAddress"]}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.retrieve",
		Description:   "Retrieve statistical data about the current database. Valid sections are 'GRAPH COUNTS', 'TOKENS', 'QUERIES', 'META'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}, {Name: "config", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "data", Type: "MAP"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			var data map[string]any
			switch section {
			case "GRAPH COUNTS":
				data = statsGraphCounts(tx)
			case "TOKENS":
				data = statsTokens(tx)
			case "META":
				data = map[string]any{"relationshipTypeCount": len(tx.Types()), "propertyKeyCount": len(statsTokens(tx)["propertyKeys"].([]string)), "labelCount": len(tx.Labels())}
			case "QUERIES":
				data = map[string]any{}
			}
			return [][]any{{section, data}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.status",
		Description:   "Retrieve the status of all available collector daemons, for this database.",
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "status", Type: "STRING"}, {Name: "data", Type: "MAP"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			statsState.RLock()
			status := "idle"
			if statsState.collecting {
				status = "collecting"
			}
			statsState.RUnlock()
			return [][]any{{"QUERIES", status, map[string]any{}}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.retrieveAllAnonymized",
		Description:   "Retrieve all available statistical data about the current database, in an anonymized form.",
		Args:          []ProcParam{{Name: "graphToken", Type: "STRING"}, {Name: "config", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "data", Type: "MAP"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			token := args[0].(string)
			keys := statsTokens(tx)["propertyKeys"].([]string)
			meta := map[string]any{
				"graphToken":            token,
				"relationshipTypeCount": len(tx.Types()),
				"propertyKeyCount":      len(keys),
				"labelCount":            len(tx.Labels()),
			}
			return [][]any{
				{"META", meta},
				{"GRAPH COUNTS", statsGraphCounts(tx)},
				{"TOKENS", statsTokens(tx)},
				{"QUERIES", map[string]any{}},
			}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.collect",
		Description:   "Start data collection of a given data section. Valid sections are 'QUERIES'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}, {Name: "config", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "success", Type: "BOOLEAN"}, {Name: "message", Type: "STRING"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok || section != "QUERIES" {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			statsState.Lock()
			already := statsState.collecting
			statsState.collecting = true
			statsState.Unlock()
			message := "Collection started."
			if already {
				message = "Collection is already ongoing."
			}
			return [][]any{{section, true, message}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.stop",
		Description:   "Stop data collection of a given data section. Valid sections are 'QUERIES'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "success", Type: "BOOLEAN"}, {Name: "message", Type: "STRING"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok || section != "QUERIES" {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			statsState.Lock()
			statsState.collecting = false
			statsState.Unlock()
			return [][]any{{section, true, "Collection stopped."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.stats.clear",
		Description:   "Clear collected data of a given data section. Valid sections are 'QUERIES'",
		Args:          []ProcParam{{Name: "section", Type: "STRING"}},
		Outs:          []ProcOut{{Name: "section", Type: "STRING"}, {Name: "success", Type: "BOOLEAN"}, {Name: "message", Type: "STRING"}},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			section, ok := statsSection(args[0].(string))
			if !ok || section != "QUERIES" {
				return nil, fmt.Errorf("Unknown section %q", args[0])
			}
			statsState.RLock()
			collecting := statsState.collecting
			statsState.RUnlock()
			if collecting {
				return [][]any{{section, false, "Collected data cannot be cleared while collecting."}}, nil
			}
			return [][]any{{section, true, "Data cleared."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.queryJmx",
		Description:   "Query JMX management data by domain and name. For instance, use `*:*` to find all JMX beans.",
		Args:          []ProcParam{{Name: "query", Type: "STRING"}},
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "attributes", Type: "MAP"}},
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			if len(args) == 0 || args[0] == nil {
				return nil, fmt.Errorf("dbms.queryJmx: query must be a non-empty JMX object-name pattern")
			}
			query, ok := args[0].(string)
			if !ok || strings.TrimSpace(query) == "" || !strings.Contains(query, ":") {
				return nil, fmt.Errorf("dbms.queryJmx: invalid JMX name pattern %q", args[0])
			}
			// gql has no JVM management runtime. Valid but unknown domains
			// therefore have the same observable result as Neo4j: no rows.
			return nil, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.clearQueryCaches",
		Description:   "Clears all query caches.",
		Outs:          []ProcOut{{Name: "value", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"Query caches successfully cleared of 0 queries."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.awaitIndex",
		Description:   "Wait for an index to come online (for example: CALL db.awaitIndex(\"MyIndex\", 300)).",
		Args:          []ProcParam{{Name: "indexName", Type: "STRING"}, {Name: "timeOutSeconds", Type: "INTEGER", Optional: true}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:          "db.awaitIndexes",
		Description:   "Wait for all indexes to come online (for example: CALL db.awaitIndexes(300)).",
		Args:          []ProcParam{{Name: "timeOutSeconds", Type: "INTEGER", Optional: true}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:        "db.create.setNodeVectorProperty",
		Description: "Set a vector property on a given node in a more space efficient representation than Cypher's SET.",
		Args:        []ProcParam{{Name: "node", Type: "NODE"}, {Name: "propertyName", Type: "STRING"}, {Name: "vector", Type: "LIST<FLOAT>"}},
		Mode:        TxWrite,
		BuiltIn:     true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return setVectorPropertyProcedure(tx, args, true, "db.create.setNodeVectorProperty")
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.create.setRelationshipVectorProperty",
		Description: "Set a vector property on a given relationship in a more space efficient representation than Cypher's SET.",
		Args:        []ProcParam{{Name: "relationship", Type: "RELATIONSHIP"}, {Name: "propertyName", Type: "STRING"}, {Name: "vector", Type: "LIST<FLOAT>"}},
		Mode:        TxWrite,
		BuiltIn:     true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return setVectorPropertyProcedure(tx, args, false, "db.create.setRelationshipVectorProperty")
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.create.setVectorProperty",
		Description: "Set a vector property on a given node in a more space efficient representation than Cypher's SET.",
		Options:     map[string]any{"deprecated": true},
		Args:        []ProcParam{{Name: "node", Type: "NODE"}, {Name: "propertyName", Type: "STRING"}, {Name: "vector", Type: "LIST<FLOAT>"}},
		Mode:        TxWrite,
		BuiltIn:     true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return setVectorPropertyProcedure(tx, args, true, "db.create.setVectorProperty")
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.index.vector.queryNodes",
		Description: "Query the given node vector index.\nReturns requested number of nearest neighbors to the provided query vector,\nand their similarity score to that query vector, based on the configured similarity function for the index.\nThe similarity score is a value between [0, 1]; where 0 indicates least similar, 1 most similar.\n",
		Args:        []ProcParam{{Name: "indexName", Type: "STRING"}, {Name: "numberOfNearestNeighbors", Type: "INTEGER"}, {Name: "queryVector"}},
		Outs:        []ProcOut{{Name: "node", Type: "NODE"}, {Name: "score", Type: "FLOAT"}},
		Mode:        TxReadOnly,
		BuiltIn:     true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			if len(args) != 3 {
				return nil, fmt.Errorf("db.index.vector.queryNodes: expected index name, k and query vector")
			}
			name, ok := args[0].(string)
			if !ok || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("db.index.vector.queryNodes: index name must be a non-empty string")
			}
			index, ok := tx.VectorIndex(name)
			if !ok {
				return nil, fmt.Errorf("db.index.vector.queryNodes: index %q does not exist", name)
			}
			k := 0
			switch value := args[1].(type) {
			case int64:
				k = int(value)
			case int:
				k = value
			default:
				return nil, fmt.Errorf("db.index.vector.queryNodes: k must be an integer")
			}
			if k <= 0 {
				return nil, fmt.Errorf("db.index.vector.queryNodes: k must be positive")
			}
			vector, ok := toFloat32Vec(args[2])
			if !ok || len(vector) == 0 {
				return nil, fmt.Errorf("db.index.vector.queryNodes: query vector must be a non-empty numeric list")
			}
			if index.Dimensions > 0 && len(vector) != index.Dimensions {
				return nil, fmt.Errorf("db.index.vector.queryNodes: query vector has dimension %d, index requires %d", len(vector), index.Dimensions)
			}
			metric := vectordb.Cosine
			switch index.Similarity {
			case "euclidean", "l2":
				metric = vectordb.L2
			case "inner_product":
				metric = vectordb.InnerProduct
			}
			type scoredNode struct {
				node   *graph.Node
				vector []float32
				dist   float64
				score  float64
			}
			scored := make([]scoredNode, 0)
			for _, node := range tx.Nodes() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				if node == nil || node.Deleted || !hasLabel(node.Labels, index.Label) {
					continue
				}
				candidate, valid := toFloat32Vec(node.Props[index.Property])
				if !valid || (index.Dimensions > 0 && len(candidate) != index.Dimensions) {
					continue
				}
				distance := vectordb.Distance(metric, vector, candidate)
				if math.IsInf(distance, 0) {
					continue
				}
				scored = append(scored, scoredNode{node: node, vector: candidate, dist: distance})
			}
			quantizer := (*scalarVectorQuantizer)(nil)
			if quantizedVectorIndex(index) {
				vectors := make([][]float32, 0, len(scored))
				for _, hit := range scored {
					vectors = append(vectors, hit.vector)
				}
				quantizer = newScalarVectorQuantizer(vectors, metric)
			}
			if quantizer != nil {
				for i := range scored {
					if score, ok := quantizer.score(vector, scored[i].vector); ok {
						scored[i].score = score
					}
				}
				sort.SliceStable(scored, func(i, j int) bool {
					if scored[i].score == scored[j].score {
						return scored[i].node.ID < scored[j].node.ID
					}
					return scored[i].score > scored[j].score
				})
			} else {
				sort.SliceStable(scored, func(i, j int) bool {
					if scored[i].dist == scored[j].dist {
						return scored[i].node.ID < scored[j].node.ID
					}
					return scored[i].dist < scored[j].dist
				})
			}
			if len(scored) > k {
				scored = scored[:k]
			}
			out := make([][]any, 0, len(scored))
			for _, hit := range scored {
				score := vectorSimilarityScore(metric, hit.dist)
				if quantizer != nil {
					score = hit.score
				}
				out = append(out, []any{hit.node, score})
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:        "db.index.vector.queryRelationships",
		Description: "Query the given relationship vector index.\nReturns requested number of nearest neighbors to the provided query vector,\nand their similarity score to that query vector, based on the configured similarity function for the index.\nThe similarity score is a value between [0, 1]; where 0 indicates least similar, 1 most similar.\n",
		Args:        []ProcParam{{Name: "indexName", Type: "STRING"}, {Name: "numberOfNearestNeighbours", Type: "INTEGER"}, {Name: "queryVector"}},
		Outs:        []ProcOut{{Name: "relationship", Type: "RELATIONSHIP"}, {Name: "score", Type: "FLOAT"}},
		Mode:        TxReadOnly,
		BuiltIn:     true,
		Fn:          queryRelationshipVectorIndex,
	})

	storeUnlocked(&Procedure{
		Name:          "db.index.fulltext.queryNodes",
		Description:   "Query the given full-text index. Returns the matching nodes and their Lucene query score, ordered by score.\nValid _key: value_ pairs for the `options` map are:\n\n* 'skip' -- to skip the top N results.\n* 'limit' -- to limit the number of results returned.\n* 'analyzer' -- to use the specified analyzer as a search analyzer for this query.\n\nThe `options` map and any of the keys are optional.\nAn example of the `options` map: `{skip: 30, limit: 10, analyzer: 'whitespace'}`\n",
		Args:          []ProcParam{{Name: "indexName", Type: "STRING"}, {Name: "query", Type: "STRING"}, {Name: "options", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "node", Type: "NODE"}, {Name: "score", Type: "FLOAT"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			if len(args) < 2 || len(args) > 3 {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: expected index name and query")
			}
			indexName, ok := args[0].(string)
			if !ok || strings.TrimSpace(indexName) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: index name must be a non-empty string")
			}
			index, ok := tx.FulltextIndex(indexName)
			if !ok {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: index %q does not exist", indexName)
			}
			if index.EntityType == "RELATIONSHIP" {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: index %q is a relationship index", indexName)
			}
			query, ok := args[1].(string)
			if !ok || strings.TrimSpace(query) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryNodes: query must be a non-empty string")
			}
			skip, limit, analyzer, err := fulltextQueryOptions(args, index.Analyzer)
			if err != nil {
				return nil, err
			}
			terms := fulltextTermsForAnalyzer(query, analyzer)
			if len(terms) == 0 {
				return nil, nil
			}
			type hit struct {
				node  *graph.Node
				text  string
				score float64
			}
			hits := make([]hit, 0)
			corpus := make([]string, 0)
			for _, node := range tx.Nodes() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				if !nodeHasAnyLabel(node, index.Labels) {
					continue
				}
				text := ""
				for _, property := range index.Properties {
					value := node.Props[property]
					if s, ok := value.(string); ok {
						if analyzer == "keyword" {
							text += " " + strings.TrimSpace(s)
						} else {
							text += " " + strings.ToLower(s)
						}
					}
				}
				if text == "" {
					continue
				}
				corpus = append(corpus, text)
				text = fulltextTextForAnalyzer(text, analyzer)
				matched := 0
				if analyzer == "keyword" {
					if strings.EqualFold(strings.TrimSpace(text), strings.TrimSpace(query)) {
						matched = len(terms)
					}
				} else if fulltextUsesWhitespaceMatching(analyzer) {
					words := strings.Fields(text)
					for _, term := range terms {
						for _, word := range words {
							if word == term {
								matched++
								break
							}
						}
					}
				} else if fulltextUsesTokenMatching(analyzer) {
					words := fulltextTerms(text)
					for _, term := range terms {
						for _, word := range words {
							if word == term {
								matched++
								break
							}
						}
					}
				} else {
					for _, term := range terms {
						if strings.Contains(text, term) {
							matched++
						}
					}
				}
				if matched != 0 {
					hits = append(hits, hit{node: node, text: text})
				}
			}
			scores := make([]float64, len(hits))
			for i, hit := range hits {
				scores[i] = fulltextBM25Score(hit.text, terms, analyzer, corpus)
			}
			for i := range hits {
				hits[i].score = scores[i]
			}
			sort.SliceStable(hits, func(i, j int) bool {
				if hits[i].score != hits[j].score {
					return hits[i].score > hits[j].score
				}
				return hits[i].node.ID < hits[j].node.ID
			})
			start, end := fulltextWindow(len(hits), skip, limit)
			hits = hits[start:end]
			out := make([][]any, len(hits))
			for i, h := range hits {
				out[i] = []any{h.node, h.score}
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.index.fulltext.queryRelationships",
		Description:   "Query the given full-text index. Returns the matching relationships and their Lucene query score, ordered by score.\nValid _key: value_ pairs for the `options` map are:\n\n* 'skip' -- to skip the top N results.\n* 'limit' -- to limit the number of results returned.\n* 'analyzer' -- to use the specified analyzer as a search analyzer for this query.\n\nThe `options` map and any of the keys are optional.\nAn example of the `options` map: `{skip: 30, limit: 10, analyzer: 'whitespace'}`\n",
		Args:          []ProcParam{{Name: "indexName", Type: "STRING"}, {Name: "query", Type: "STRING"}, {Name: "options", Type: "MAP", Optional: true}},
		Outs:          []ProcOut{{Name: "relationship", Type: "RELATIONSHIP"}, {Name: "score", Type: "FLOAT"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			if len(args) < 2 || len(args) > 3 {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: expected index name and query")
			}
			name, ok := args[0].(string)
			if !ok || strings.TrimSpace(name) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: index name must be a non-empty string")
			}
			index, ok := tx.FulltextIndex(name)
			if !ok || index.EntityType != "RELATIONSHIP" {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: index %q does not exist", name)
			}
			query, ok := args[1].(string)
			if !ok || strings.TrimSpace(query) == "" {
				return nil, fmt.Errorf("db.index.fulltext.queryRelationships: query must be a non-empty string")
			}
			skip, limit, analyzer, err := fulltextQueryOptions(args, index.Analyzer)
			if err != nil {
				return nil, err
			}
			terms := fulltextTermsForAnalyzer(query, analyzer)
			if len(terms) == 0 {
				return nil, nil
			}
			type hit struct {
				rel   *graph.Relationship
				text  string
				score float64
			}
			hits := make([]hit, 0)
			corpus := make([]string, 0)
			for _, rel := range tx.Rels() {
				if err := tx.CheckCancelled(); err != nil {
					return nil, err
				}
				if rel.Deleted || !containsString(index.RelationshipTypes, rel.Type) {
					continue
				}
				text := fulltextPropertyText(rel.Props, index.Properties)
				if text == "" {
					continue
				}
				corpus = append(corpus, text)
				matched := fulltextMatchedTerms(text, query, terms, analyzer)
				if matched != 0 {
					hits = append(hits, hit{rel: rel, text: text})
				}
			}
			scores := make([]float64, len(hits))
			for i, hit := range hits {
				scores[i] = fulltextBM25Score(hit.text, terms, analyzer, corpus)
			}
			for i := range hits {
				hits[i].score = scores[i]
			}
			sort.SliceStable(hits, func(i, j int) bool {
				if hits[i].score != hits[j].score {
					return hits[i].score > hits[j].score
				}
				return hits[i].rel.ID < hits[j].rel.ID
			})
			start, end := fulltextWindow(len(hits), skip, limit)
			hits = hits[start:end]
			out := make([][]any, len(hits))
			for i, h := range hits {
				out[i] = []any{h.rel, h.score}
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.index.fulltext.listAvailableAnalyzers",
		Description:   "List the available analyzers that the full-text indexes can be configured with.",
		Outs:          []ProcOut{{Name: "analyzer", Type: "STRING"}, {Name: "description", Type: "STRING"}, {Name: "stopwords", Type: "LIST<STRING>"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			rows := make([][]any, 0, len(fulltextAnalyzerNames))
			for _, name := range fulltextAnalyzerNames {
				stopwords := make([]any, 0)
				for _, word := range fulltextStopWordsForAnalyzer(name) {
					stopwords = append(stopwords, word)
				}
				rows = append(rows, []any{name, "Neo4j-compatible full-text analyzer", stopwords})
			}
			return rows, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "dbms.components",
		Description:   "List DBMS components and their versions.",
		Outs:          []ProcOut{{Name: "name", Type: "STRING"}, {Name: "versions", Type: "LIST<STRING>"}, {Name: "edition", Type: "STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"gql", []any{"0.1"}, "community"}}, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.labels",
		Description:   "List all labels attached to nodes within a database according to the user's access rights. The procedure returns empty results if the user is not authorized to view those labels.",
		Outs:          []ProcOut{{Name: "label", Type: "STRING"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			labels := tx.Labels()
			out := make([][]any, 0, len(labels))
			for _, l := range labels {
				out = append(out, []any{l})
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.relationshipTypes",
		Description:   "List all types attached to relationships within a database according to the user's access rights. The procedure returns empty results if the user is not authorized to view those relationship types.",
		Outs:          []ProcOut{{Name: "relationshipType", Type: "STRING"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			types := tx.Types()
			out := make([][]any, 0, len(types))
			for _, t := range types {
				out = append(out, []any{t})
			}
			return out, nil
		},
	})

	storeUnlocked(&Procedure{
		Name:          "db.propertyKeys",
		Description:   "List all property keys in the database.",
		Outs:          []ProcOut{{Name: "propertyKey", Type: "STRING"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			keys := map[string]bool{}
			for _, n := range tx.Nodes() {
				for k := range n.Props {
					keys[k] = true
				}
			}
			for _, r := range tx.Rels() {
				for k := range r.Props {
					keys[k] = true
				}
			}
			sorted := make([]string, 0, len(keys))
			for k := range keys {
				sorted = append(sorted, k)
			}
			sort.Strings(sorted)
			out := make([][]any, 0, len(sorted))
			for _, k := range sorted {
				out = append(out, []any{k})
			}
			return out, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.schema.nodeTypeProperties",
		Description:   "Show the derived property schema of the nodes in tabular form.",
		Outs:          []ProcOut{{Name: "nodeType", Type: "STRING"}, {Name: "nodeLabels", Type: "LIST<STRING>"}, {Name: "propertyName", Type: "STRING"}, {Name: "propertyTypes", Type: "LIST<STRING>"}, {Name: "mandatory", Type: "BOOLEAN"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return derivedSchemaRows(tx.Nodes(), nil, true), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.schema.relTypeProperties",
		Description:   "Show the derived property schema of the relationships in tabular form.",
		Outs:          []ProcOut{{Name: "relType", Type: "STRING"}, {Name: "propertyName", Type: "STRING"}, {Name: "propertyTypes", Type: "LIST<STRING>"}, {Name: "mandatory", Type: "BOOLEAN"}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return derivedSchemaRows(nil, tx.Rels(), false), nil
		},
	})

	// An example write-mode built-in demonstrating the mutation path: it creates a node and
	// returns its id. This proves procedures can execute arbitrary logic against Tx and that
	// such calls route through the query's atomic write boundary.
	storeUnlocked(&Procedure{
		Name:        "db.createNode",
		Description: "Creates a node and returns its internal identifier.",
		Args:        []ProcParam{{Name: "label", Type: "STRING"}, {Name: "name", Type: "ANY"}},
		Outs:        []ProcOut{{Name: "id", Type: "INTEGER"}},
		Mode:        TxWrite,
		BuiltIn:     true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			label := ""
			if len(args) > 0 {
				label, _ = args[0].(string)
			}
			var labels []string
			if label != "" {
				labels = []string{label}
			}
			props := map[string]any{}
			if len(args) > 1 && args[1] != nil {
				props["name"] = args[1]
			}
			id, err := tx.AddNode(labels, props)
			if err != nil {
				return nil, fmt.Errorf("db.createNode: %w", err)
			}
			return [][]any{{int64(id)}}, nil
		},
	})
}

func databaseContextValue(tx *Tx, key, fallback string) string {
	raw, ok := tx.ContextValue("__gql.databaseInfo")
	if !ok {
		return fallback
	}
	if values, ok := raw.(map[string]any); ok {
		if value, ok := values[key].(string); ok && value != "" {
			return value
		}
	}
	return fallback
}

func fulltextTerms(query string) []string {
	parts := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) })
	terms := make([]string, 0, len(parts))
	for _, part := range parts {
		if part != "" {
			terms = append(terms, part)
		}
	}
	return terms
}

func fulltextQueryOptions(args []any, defaultAnalyzer string) (skip, limit int, analyzer string, err error) {
	limit = -1
	analyzer = defaultAnalyzer
	if len(args) < 3 || args[2] == nil {
		return
	}
	options, ok := args[2].(map[string]any)
	if !ok {
		err = fmt.Errorf("full-text query options must be a map")
		return
	}
	if value, present := options["skip"]; present {
		var valid bool
		skip64, valid := toInt64(value)
		if !valid || skip64 < 0 {
			err = fmt.Errorf("full-text query option skip must be a non-negative integer")
			return
		}
		skip = int(skip64)
	}
	if value, present := options["limit"]; present {
		var valid bool
		limit64, valid := toInt64(value)
		if !valid || limit64 < 0 {
			err = fmt.Errorf("full-text query option limit must be a non-negative integer")
			return
		}
		limit = int(limit64)
	}
	if value, present := options["analyzer"]; present {
		var valid bool
		analyzer, valid = value.(string)
		if !valid || analyzer == "" {
			err = fmt.Errorf("full-text query option analyzer must be a non-empty string")
			return
		}
		if !IsKnownFulltextAnalyzer(analyzer) {
			err = fmt.Errorf("full-text query option analyzer %q is not available", analyzer)
			return
		}
	}
	return
}

func fulltextWindow(length, skip, limit int) (start, end int) {
	start = skip
	if start > length {
		start = length
	}
	end = length
	if limit >= 0 && limit < end-start {
		end = start + limit
	}
	return
}

// fulltextBM25Score computes the BM25 score exposed by Neo4j's Lucene
// full-text procedure. Lucene stores field length as an 8-bit SmallFloat norm;
// reproducing that quantization is important because it affects the absolute
// score, not only ranking. The implementation stays self-contained and does
// not link against Lucene.
func fulltextBM25Score(text string, terms []string, analyzer string, corpus []string) float64 {
	document := fulltextTermsForAnalyzer(text, analyzer)
	if len(document) == 0 || len(terms) == 0 || len(corpus) == 0 {
		return 0
	}
	frequencies := make(map[string]int, len(document))
	for _, token := range document {
		frequencies[token]++
	}
	averageLength := float32(0)
	documentFrequency := make(map[string]int, len(terms))
	analyzedCorpus := make([][]string, 0, len(corpus))
	for _, candidate := range corpus {
		tokens := fulltextTermsForAnalyzer(candidate, analyzer)
		if len(tokens) == 0 {
			// Lucene does not create a field entry for a document whose
			// analyzer emits only stopwords. Such documents therefore do
			// not contribute to docCount, avgdl, or term statistics.
			continue
		}
		analyzedCorpus = append(analyzedCorpus, tokens)
		averageLength += float32(len(tokens))
		seen := make(map[string]struct{}, len(tokens))
		for _, token := range tokens {
			seen[token] = struct{}{}
		}
		for _, term := range terms {
			if _, ok := seen[term]; ok {
				documentFrequency[term]++
			}
		}
	}
	if len(analyzedCorpus) == 0 {
		return 0
	}
	averageLength /= float32(len(analyzedCorpus))
	if averageLength == 0 {
		return 0
	}
	const k1 float32 = 1.2
	const b float32 = 0.75
	// Lucene's BM25Similarity uses a float32 idf and a quantized field-length
	// norm. Keep the arithmetic in float32 as well so the observable score
	// matches the JVM implementation rather than a mathematically equivalent
	// float64 calculation.
	score := float32(0)
	for _, term := range terms {
		tf := frequencies[term]
		if tf == 0 {
			continue
		}
		df := float32(documentFrequency[term])
		idf := float32(math.Log(1 + (float64(len(analyzedCorpus))-float64(df)+0.5)/(float64(df)+0.5)))
		length := float32(luceneBM25NormLength(len(document)))
		normInverse := float32(1) / (k1 * ((1 - b) + b*length/averageLength))
		// This is Lucene's monotonic form of tf/(tf + norm):
		// weight - weight/(1 + freq*normInverse).
		weight := idf
		freq := float32(tf)
		score += weight - weight/(1+freq*normInverse)
	}
	return float64(score)
}

// luceneBM25NormLength mirrors SmallFloat.intToByte4 followed by
// SmallFloat.byte4ToInt. Values below 24 are represented exactly; larger
// values use Lucene's four-bit mantissa integer encoding.
func luceneBM25NormLength(length int) int {
	if length < 0 {
		return 0
	}
	const freeValues = 24 // 255 - longToInt4(math.MaxInt32)
	if length < freeValues {
		return length
	}
	encoded := freeValues + luceneLongToInt4(length-freeValues)
	return freeValues + luceneInt4ToLong(encoded-freeValues)
}

func luceneLongToInt4(value int) int {
	if value < 16 {
		return value
	}
	shift := bits.Len(uint(value)) - 4
	encoded := (value >> shift) & 0x07
	return encoded | ((shift + 1) << 3)
}

func luceneInt4ToLong(value int) int {
	bits := value & 0x07
	shift := (value >> 3) - 1
	if shift == -1 {
		return bits
	}
	return (bits | 0x08) << shift
}

func fulltextTermsForAnalyzer(query, analyzer string) []string {
	if analyzer == "keyword" {
		return []string{strings.TrimSpace(strings.ToLower(query))}
	}
	if fulltextUsesWhitespaceMatching(analyzer) {
		parts := strings.Fields(strings.ToLower(query))
		return append([]string(nil), parts...)
	}
	terms := fulltextTerms(query)
	if fulltextUsesStopWords(analyzer) {
		terms = filterFulltextStopWords(terms, analyzer)
	}
	if fulltextUsesEnglishStemming(analyzer) || fulltextUsesLocalizedStemming(analyzer) {
		for i, term := range terms {
			if fulltextUsesEnglishStemming(analyzer) {
				terms[i] = englishStem(term)
			} else {
				terms[i] = localizedFulltextStem(term, analyzer)
			}
		}
	}
	return terms
}

var englishFulltextStopWords = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "but": {},
	"by": {}, "for": {}, "if": {}, "in": {}, "into": {}, "is": {}, "it": {}, "no": {},
	"not": {}, "of": {}, "on": {}, "or": {}, "such": {}, "that": {}, "the": {}, "their": {},
	"then": {}, "there": {}, "these": {}, "they": {}, "this": {}, "to": {}, "was": {},
	"will": {}, "with": {},
}

// These are the high-frequency stopwords used by the corresponding Lucene
// language analyzers.  They cover the stable query/indexing contract without
// pretending that gql has reproduced every version-specific Lucene list.
var localizedFulltextStopWords = map[string]map[string]struct{}{
	"german":  {"aber": {}, "alle": {}, "auch": {}, "auf": {}, "aus": {}, "bei": {}, "bin": {}, "bis": {}, "da": {}, "der": {}, "die": {}, "dies": {}, "ein": {}, "eine": {}, "für": {}, "im": {}, "in": {}, "ist": {}, "mit": {}, "nach": {}, "nicht": {}, "oder": {}, "sich": {}, "sie": {}, "und": {}, "von": {}, "war": {}, "was": {}, "wie": {}, "zu": {}},
	"french":  {"au": {}, "aux": {}, "avec": {}, "ce": {}, "ces": {}, "dans": {}, "de": {}, "des": {}, "du": {}, "elle": {}, "en": {}, "et": {}, "eux": {}, "il": {}, "je": {}, "la": {}, "le": {}, "les": {}, "leur": {}, "mais": {}, "me": {}, "même": {}, "ne": {}, "nos": {}, "notre": {}, "nous": {}, "on": {}, "ou": {}, "par": {}, "pas": {}, "pour": {}, "que": {}, "qui": {}, "se": {}, "sur": {}, "te": {}, "tu": {}, "un": {}, "une": {}, "vous": {}, "y": {}},
	"italian": {"al": {}, "alla": {}, "anche": {}, "che": {}, "chi": {}, "come": {}, "con": {}, "da": {}, "del": {}, "della": {}, "di": {}, "e": {}, "gli": {}, "ha": {}, "il": {}, "in": {}, "la": {}, "le": {}, "lo": {}, "ma": {}, "mi": {}, "nei": {}, "nel": {}, "non": {}, "o": {}, "per": {}, "più": {}, "si": {}, "sono": {}, "su": {}, "tra": {}, "un": {}, "una": {}, "uno": {}, "voi": {}},
	"spanish": {"a": {}, "al": {}, "como": {}, "con": {}, "de": {}, "del": {}, "desde": {}, "el": {}, "ella": {}, "en": {}, "entre": {}, "era": {}, "es": {}, "esta": {}, "este": {}, "la": {}, "las": {}, "le": {}, "lo": {}, "los": {}, "más": {}, "me": {}, "mi": {}, "no": {}, "nos": {}, "o": {}, "para": {}, "pero": {}, "por": {}, "que": {}, "se": {}, "sin": {}, "su": {}, "sus": {}, "te": {}, "tu": {}, "un": {}, "una": {}, "y": {}, "ya": {}},
}

func fulltextStopWordsForAnalyzer(analyzer string) []string {
	wordsSet := fulltextStopWordSet(analyzer)
	if len(wordsSet) == 0 {
		return nil
	}
	words := make([]string, 0, len(wordsSet))
	for word := range wordsSet {
		words = append(words, word)
	}
	sort.Strings(words)
	return words
}

func fulltextUsesEnglishStopWords(analyzer string) bool {
	switch analyzer {
	case "classic", "english", "standard", "standard-folding", "stop":
		return true
	default:
		return false
	}
}

func fulltextStopWordSet(analyzer string) map[string]struct{} {
	if fulltextUsesEnglishStopWords(analyzer) {
		return englishFulltextStopWords
	}
	return localizedFulltextStopWords[analyzer]
}

func fulltextUsesStopWords(analyzer string) bool { return len(fulltextStopWordSet(analyzer)) > 0 }

func filterFulltextStopWords(terms []string, analyzer string) []string {
	stopWords := fulltextStopWordSet(analyzer)
	filtered := make([]string, 0, len(terms))
	for _, term := range terms {
		if _, stop := stopWords[term]; !stop {
			filtered = append(filtered, term)
		}
	}
	return filtered
}

func fulltextTextForAnalyzer(text, analyzer string) string {
	terms := fulltextTerms(text)
	if fulltextUsesStopWords(analyzer) {
		terms = filterFulltextStopWords(terms, analyzer)
	}
	if fulltextUsesEnglishStemming(analyzer) || fulltextUsesLocalizedStemming(analyzer) {
		for i, term := range terms {
			if fulltextUsesEnglishStemming(analyzer) {
				terms[i] = englishStem(term)
			} else {
				terms[i] = localizedFulltextStem(term, analyzer)
			}
		}
	}
	if !fulltextUsesStopWords(analyzer) && !fulltextUsesEnglishStemming(analyzer) && !fulltextUsesLocalizedStemming(analyzer) {
		return text
	}
	return strings.Join(terms, " ")
}

func fulltextPropertyText(props map[string]any, names []string) string {
	var parts []string
	for _, name := range names {
		if value, ok := props[name].(string); ok {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, " ")
}

func fulltextMatchedTerms(text, query string, terms []string, analyzer string) int {
	if analyzer == "keyword" {
		if strings.EqualFold(strings.TrimSpace(text), strings.TrimSpace(query)) {
			return len(terms)
		}
		return 0
	}
	if fulltextUsesWhitespaceMatching(analyzer) {
		words := strings.Fields(strings.ToLower(fulltextTextForAnalyzer(text, analyzer)))
		matched := 0
		for _, term := range terms {
			for _, word := range words {
				if word == term {
					matched++
					break
				}
			}
		}
		return matched
	}
	if fulltextUsesTokenMatching(analyzer) {
		words := fulltextTerms(fulltextTextForAnalyzer(text, analyzer))
		matched := 0
		for _, term := range terms {
			for _, word := range words {
				if word == term {
					matched++
					break
				}
			}
		}
		return matched
	}
	lower := strings.ToLower(fulltextTextForAnalyzer(text, analyzer))
	matched := 0
	for _, term := range terms {
		if strings.Contains(lower, term) {
			matched++
		}
	}
	return matched
}

func fulltextUsesTokenMatching(analyzer string) bool {
	switch analyzer {
	case "keyword", "whitespace", "unicode_whitespace":
		return false
	}
	// Every catalogued Lucene analyzer tokenizes text.  Their language-specific
	// stopword/stemming filters are separate concerns; falling back to substring
	// matching here would make e.g. `graph` incorrectly match `graphology`.
	return analyzer == "" || IsKnownFulltextAnalyzer(analyzer)
}

func fulltextUsesEnglishStemming(analyzer string) bool { return analyzer == "english" }

func fulltextUsesLocalizedStemming(analyzer string) bool {
	switch analyzer {
	case "french", "german", "italian", "spanish":
		return true
	default:
		return false
	}
}

// localizedFulltextStem implements the small, deterministic light-stemming
// family used by Lucene's French, German, Italian and Spanish analyzers. It is
// deliberately kept local to gql: Lucene remains an optional compatibility
// oracle, never a runtime dependency.
func localizedFulltextStem(word, analyzer string) string {
	word = foldFulltextDiacritics(word)
	switch analyzer {
	case "german":
		return germanLightStem(word)
	case "french":
		return frenchLightStem(word)
	case "italian":
		return italianLightStem(word)
	case "spanish":
		return spanishLightStem(word)
	default:
		return word
	}
}

func foldFulltextDiacritics(word string) string {
	word = norm.NFD.String(strings.ToLower(word))
	var out strings.Builder
	out.Grow(len(word))
	for _, r := range word {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		if r == 'ß' {
			out.WriteString("ss")
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func germanLightStem(word string) string {
	if strings.HasSuffix(word, "ern") && len(word) > 5 {
		return word[:len(word)-3]
	}
	if len(word) > 4 && strings.HasSuffix(word, "em") || len(word) > 4 && strings.HasSuffix(word, "en") || len(word) > 4 && strings.HasSuffix(word, "er") || len(word) > 4 && strings.HasSuffix(word, "es") {
		return word[:len(word)-2]
	}
	if len(word) > 3 && strings.HasSuffix(word, "e") {
		return word[:len(word)-1]
	}
	if len(word) > 3 && strings.HasSuffix(word, "s") && germanSTEnding(word[len(word)-2]) {
		return word[:len(word)-1]
	}
	if len(word) > 5 && strings.HasSuffix(word, "est") {
		return word[:len(word)-3]
	}
	if len(word) > 4 && (strings.HasSuffix(word, "er") || strings.HasSuffix(word, "en")) {
		return word[:len(word)-2]
	}
	if len(word) > 4 && strings.HasSuffix(word, "st") && germanSTEnding(word[len(word)-3]) {
		return word[:len(word)-2]
	}
	return word
}

func germanSTEnding(ch byte) bool {
	return strings.ContainsRune("bdfghklmnt", rune(ch))
}

func frenchLightStem(word string) string {
	if len(word) > 5 && strings.HasSuffix(word, "x") {
		if len(word) > 4 && word[len(word)-3] == 'a' && word[len(word)-4] != 'e' {
			word = word[:len(word)-2] + "l" + word[len(word)-1:]
		}
		word = word[:len(word)-1]
	}
	if len(word) > 3 && strings.HasSuffix(word, "x") {
		word = word[:len(word)-1]
	}
	if len(word) > 3 && strings.HasSuffix(word, "s") {
		word = word[:len(word)-1]
	}
	if len(word) > 9 && strings.HasSuffix(word, "issement") {
		word = word[:len(word)-6]
		word = word[:len(word)-1] + "r"
		return frenchLightNorm(word)
	}
	if len(word) > 8 && strings.HasSuffix(word, "issant") {
		word = word[:len(word)-4]
		word = word[:len(word)-1] + "r"
		return frenchLightNorm(word)
	}
	if len(word) > 6 && strings.HasSuffix(word, "ement") {
		word = word[:len(word)-4]
		if len(word) > 3 && strings.HasSuffix(word, "ive") {
			word = word[:len(word)-2] + "f"
		}
		return frenchLightNorm(word)
	}
	if len(word) > 8 && strings.HasSuffix(word, "ation") {
		return frenchLightNorm(word[:len(word)-5])
	}
	if len(word) > 8 && strings.HasSuffix(word, "ition") {
		return frenchLightNorm(word[:len(word)-5])
	}
	return frenchLightNorm(word)
}

func frenchLightNorm(word string) string {
	if len(word) > 4 && strings.HasSuffix(word, "ie") {
		word = word[:len(word)-2]
	}
	if len(word) > 4 && strings.HasSuffix(word, "r") {
		word = word[:len(word)-1]
	}
	if len(word) > 4 && strings.HasSuffix(word, "e") {
		word = word[:len(word)-1]
	}
	if len(word) > 4 && strings.HasSuffix(word, "e") {
		word = word[:len(word)-1]
	}
	if len(word) > 5 && word[len(word)-1] == word[len(word)-2] {
		word = word[:len(word)-1]
	}
	return word
}

func italianLightStem(word string) string {
	if len(word) < 6 {
		return word
	}
	switch word[len(word)-1] {
	case 'e':
		if word[len(word)-2] == 'i' || word[len(word)-2] == 'h' {
			return word[:len(word)-2]
		}
		return word[:len(word)-1]
	case 'i':
		if word[len(word)-2] == 'h' || word[len(word)-2] == 'i' {
			return word[:len(word)-2]
		}
		return word[:len(word)-1]
	case 'a', 'o':
		if word[len(word)-2] == 'i' {
			return word[:len(word)-2]
		}
		return word[:len(word)-1]
	default:
		return word
	}
}

func spanishLightStem(word string) string {
	if len(word) < 5 {
		return word
	}
	switch word[len(word)-1] {
	case 'o', 'a', 'e':
		return word[:len(word)-1]
	case 's':
		if strings.HasSuffix(word, "eses") {
			return word[:len(word)-2]
		}
		if strings.HasSuffix(word, "ces") {
			return word[:len(word)-3] + "z"
		}
		if word[len(word)-2] == 'o' || word[len(word)-2] == 'a' || word[len(word)-2] == 'e' {
			return word[:len(word)-2]
		}
	}
	return word
}

// englishStem covers the suffix reductions used by the English analyzer for
// the common inflections that matter to the full-text query contract. It is
// deliberately applied after tokenization and stop-word removal.
func englishStem(word string) string {
	if len(word) <= 3 {
		return word
	}
	if strings.HasSuffix(word, "ies") && len(word) > 4 {
		return word[:len(word)-3] + "y"
	}
	if strings.HasSuffix(word, "ing") && len(word) > 5 {
		stem := word[:len(word)-3]
		if len(stem) >= 2 && stem[len(stem)-1] == stem[len(stem)-2] {
			stem = stem[:len(stem)-1]
		}
		return stem
	}
	if strings.HasSuffix(word, "ed") && len(word) > 4 {
		stem := word[:len(word)-2]
		if len(stem) >= 2 && stem[len(stem)-1] == stem[len(stem)-2] {
			stem = stem[:len(stem)-1]
		}
		return stem
	}
	if strings.HasSuffix(word, "es") && len(word) > 4 {
		return word[:len(word)-2]
	}
	if strings.HasSuffix(word, "s") && len(word) > 3 {
		return word[:len(word)-1]
	}
	return word
}

func fulltextUsesWhitespaceMatching(analyzer string) bool {
	return analyzer == "whitespace" || analyzer == "unicode_whitespace"
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func nodeHasAnyLabel(node *graph.Node, labels []string) bool {
	if len(labels) == 0 {
		return true
	}
	for _, label := range labels {
		if hasLabel(node.Labels, label) {
			return true
		}
	}
	return false
}

func hasLabel(labels []string, want string) bool {
	for _, label := range labels {
		if label == want {
			return true
		}
	}
	return false
}

// --- argument type checking (shared by explicit-arg calls and row-table matching) -

// procArgTypeMatch reports whether a concrete argument value satisfies a declared parameter type.
func procArgTypeMatch(decl string, got any) bool {
	if got == nil {
		return true
	}
	switch strings.ToUpper(decl) {
	case "INTEGER", "FLOAT", "NUMBER":
		if _, ok := asFloat(got); ok {
			return true
		}
		return false
	case "STRING":
		_, ok := got.(string)
		return ok
	case "BOOLEAN":
		_, ok := got.(bool)
		return ok
	default:
		return true // unknown type: accept
	}
}

// procValueMatch reports whether a supplied argument value satisfies the declared parameter
// type AND equals the expected table value. Used by row-table procedures.
func procValueMatch(decl string, want any, got any) bool {
	want = normalizeProcValue(want)
	got = normalizeProcValue(got)
	if want == nil || got == nil {
		return want == nil && got == nil
	}
	base := decl
	switch base {
	case "INTEGER", "FLOAT", "NUMBER":
		a, aok := asFloat(want)
		b, bok := asFloat(got)
		if !aok || !bok {
			return false
		}
		return a == b
	case "STRING":
		ws, wok := want.(string)
		gs, gok := got.(string)
		return wok && gok && ws == gs
	case "BOOLEAN":
		wb, wok := want.(bool)
		gb, gok := got.(bool)
		return wok && gok && wb == gb
	default:
		if a, aok := asFloat(want); aok {
			b, bok := asFloat(got)
			if bok {
				return a == b
			}
		}
		return fmt.Sprint(want) == fmt.Sprint(got)
	}
}

// asFloat converts an engine numeric value (int64, float64 or a plain number string from a
// TCK table cell) to float64 for numeric comparisons. Reports false when the value is not
// interpretable as a number.
func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case float64:
		return n, true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// normalizeProcValue canonicalizes TCK table cell values so row-table argument matching is
// type-aware: integral strings become int64 and fractional strings become float64.
func normalizeProcValue(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	t := strings.TrimSpace(s)
	if i, err := strconv.ParseInt(t, 10, 64); err == nil {
		return i
	}
	if f, err := strconv.ParseFloat(t, 64); err == nil && !strings.ContainsAny(t, " ") {
		return f
	}
	return v
}
