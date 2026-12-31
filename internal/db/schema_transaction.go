package db

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// A transaction cannot contain both schema commands and writes.
var (
	ErrSchemaAfterWrite = errors.New("Tried to execute Schema modification after executing Write query")
	ErrWriteAfterSchema = errors.New("Tried to execute Write query after executing Schema modification")
)

var (
	schemaCommandRE = regexp.MustCompile(`(?i)^(?:(?:CREATE|DROP)\s+(?:(?:RANGE|TEXT|POINT|LOOKUP|FULLTEXT|VECTOR|BTREE)\s+)?(?:INDEX|CONSTRAINT)\b\s*[^=\s]|ALTER\s+CURRENT\s+GRAPH\s+TYPE\b|CALL\s+db\.index\.vector\.createNodeIndex\b)`)
	showCommandRE   = regexp.MustCompile(`(?i)^SHOW\s`)
	// The administration commands that no Cypher clause can start like.
	administrationRE = regexp.MustCompile(`(?i)^(?:(?:CREATE|DROP|ALTER|RENAME|START|STOP|ENABLE)\s+(?:OR\s+REPLACE\s+)?(?:(?:COMPOSITE|IMMUTABLE|CURRENT)\s+)?(?:USERS?|ROLE|DATABASE|ALIAS|SERVER|AUTH\s+RULE)|GRANT|DENY|REVOKE)\s+[^=\s]`)
	explainPrefixRE  = regexp.MustCompile(`(?is)^(?:CYPHER\s.*?)?\bEXPLAIN\s`)
)

func commandText(query string) string {
	text, err := cypher.StripComments(query)
	if err != nil || explainPrefixRE.MatchString(strings.TrimSpace(text)) {
		return ""
	}
	return stripQueryExecutionPrefix(text)
}

// IsDatabaseCommand reports whether a query is a schema or SHOW command, which
// the database executes itself instead of the Cypher engine.
func IsDatabaseCommand(query string) bool {
	text := commandText(query)
	return schemaCommandRE.MatchString(text) || showCommandRE.MatchString(text)
}

// SchemaCommandText returns a schema command without comments and without the
// CYPHER, PROFILE and EXPLAIN prefixes.
func SchemaCommandText(query string) (string, bool) {
	text, err := cypher.StripComments(query)
	if err != nil {
		return "", false
	}
	text = stripQueryExecutionPrefix(text)
	return text, schemaCommandRE.MatchString(text)
}

var (
	useCommandRE       = regexp.MustCompile("(?is)^USE\\s+((?:`(?:[^`]|``)+`|[\\p{L}_][\\p{L}\\p{N}_.-]*)(?:\\s*\\.\\s*`(?:[^`]|``)+`)*)\\s*(\\s.+)$")
	graphTypeCommandRE = regexp.MustCompile(`(?i)^(?:SHOW|ALTER)\s+CURRENT\s+GRAPH\s+TYPE\b`)
	profilePrefixRE    = regexp.MustCompile(`(?i)\bPROFILE\s+`)
)

// NormalizeCommand prepares a schema, SHOW or administration command. It removes
// a USE clause, whose database it returns, and PROFILE before a schema command,
// which has no profile. It returns every other query unchanged.
func NormalizeCommand(query string) (command, database string) {
	text, err := cypher.StripComments(query)
	if err != nil {
		return query, ""
	}
	text = strings.TrimSpace(text)
	if explainPrefixRE.MatchString(text) {
		return query, ""
	}
	body := stripQueryExecutionPrefix(text)
	prefix := text[:len(text)-len(body)]
	if match := useCommandRE.FindStringSubmatch(body); match != nil {
		parsed, err := cypher.Parse("USE " + match[1] + " RETURN 1")
		if err != nil {
			return query, ""
		}
		name, _, err := cypher.ResolveUseDatabase(parsed, nil)
		if err != nil {
			return query, ""
		}
		body, database = strings.TrimSpace(match[2]), name
	}
	if !schemaCommandRE.MatchString(body) && !showCommandRE.MatchString(body) && !administrationRE.MatchString(body) {
		return query, ""
	}
	if schemaCommandRE.MatchString(body) && !graphTypeCommandRE.MatchString(body) {
		prefix = profilePrefixRE.ReplaceAllString(prefix, "")
	}
	return prefix + body, database
}

// IsShowCommand reports whether a query is a SHOW command.
func IsShowCommand(query string) bool {
	return showCommandRE.MatchString(commandText(query)) && !cypher.IsCombinedShow(query)
}

// schemaState is the part of the schema that a transaction can change.
type schemaState struct {
	constraints   []uniqueConstraint
	indexes       []propertyIndex
	lookupIndexes []propertyIndex
	fulltext      []graph.FulltextIndex
	vector        []graph.VectorIndex
	graphType     graphTypeCatalog
}

// schemaState reads the schema. The caller holds constraintsMu.
func (d *DB) schemaState() schemaState {
	return schemaState{d.constraints, d.indexes, d.lookupIndexes, d.fulltext, d.vector, d.graphType}
}

// workingBackend shows a transaction's working copy as the committed graph.
type workingBackend struct {
	storeBackend
	txn *WorkingTxn
}

func (b workingBackend) Graph() *graph.Graph              { return b.txn.Work }
func (b workingBackend) Snapshot() (uint64, *graph.Graph) { return b.txn.BaseLSN, b.txn.Work }
func (b workingBackend) CommitTx(uint64, []storage.Mutation) error {
	return errors.New("a command inside a transaction cannot commit")
}

// unsavedSchemaStore reads the saved schema and drops changes. COMMIT saves them.
type unsavedSchemaStore struct{ schemaStore }

func (unsavedSchemaStore) Save(string, []byte) error { return nil }

// workingSchema is a transaction's private schema.
type workingSchema struct {
	view *DB         // executes commands on the working copy and the private schema
	base schemaState // the committed schema that the view started from
}

func (d *DB) newWorkingSchema(txn *WorkingTxn) *workingSchema {
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	base := d.schemaState()
	view := &DB{
		ds: workingBackend{d.ds, txn}, databaseName: d.databaseName, tokens: d.tokens,
		constraints: base.constraints, indexes: base.indexes, lookupIndexes: base.lookupIndexes,
		fulltext: base.fulltext, vector: base.vector, graphType: base.graphType,
		catalog: graph.NewIndexCatalog(), schemaStore: unsavedSchemaStore{d.schemaStore},
		info: d.info, writeLocks: d.writeLocks, explainedPlans: make(map[string]struct{}),
	}
	view.catalog.CopyFrom(d.catalog)
	view.readOnly.Store(d.readOnly.Load())
	return &workingSchema{view, base}
}

// StartWrite records that the transaction executes a write query.
func (txn *WorkingTxn) StartWrite() error {
	if txn.usedSchema {
		return ErrWriteAfterSchema
	}
	txn.usedWrite = true
	return nil
}

// Kind names what the transaction has done, as error messages show it.
func (txn *WorkingTxn) Kind() string {
	switch {
	case txn.usedSchema:
		return "Schema modification"
	case txn.usedWrite:
		return "Write query"
	}
	return "Read query"
}

// QueryWorkingCommand executes a schema or SHOW command inside a transaction.
// Only the transaction sees the change until CommitWorking publishes it.
func (d *DB) QueryWorkingCommand(txn *WorkingTxn, query string, params cypher.Params) (*cypher.Result, error) {
	changesSchema := schemaCommandRE.MatchString(commandText(query))
	if changesSchema {
		if txn.usedWrite {
			return nil, ErrSchemaAfterWrite
		}
		txn.usedSchema = true
	}
	schema := txn.schema
	if schema == nil {
		schema = d.newWorkingSchema(txn)
	}
	own := make(cypher.Params, len(params))
	for key, value := range params {
		own[key] = value
	}
	// The view supplies its own values.
	for _, name := range []string{"__gql.schemaTokens", "__gql.statsIndexes", "__gql.statsConstraints", "__gql.statsIndexRows", "__gql.indexNames"} {
		delete(own, name)
	}
	result, err := schema.view.QueryParams(query, own)
	if err == nil && changesSchema {
		txn.schema = schema
		txn.Work.SetIndexCatalog(schema.view.catalog)
	}
	return result, err
}

// WorkingIndexNames returns the index names that a transaction sees, if they
// can differ from the committed ones.
func (txn *WorkingTxn) WorkingIndexNames() ([]string, bool) {
	if txn.schema == nil {
		return nil, false
	}
	return txn.schema.view.IndexNames(), true
}

// commitSchema publishes a transaction's schema changes together.
func (d *DB) commitSchema(schema *workingSchema) error {
	if err := d.ensureWritable(); err != nil {
		return err
	}
	next := schema.view.schemaState()
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	current := d.schemaState()
	if !reflect.DeepEqual(current, schema.base) {
		return fmt.Errorf("another transaction changed the schema: %w", storage.ErrConflict)
	}
	// Other transactions can have committed data since the command ran.
	if !reflect.DeepEqual(current.constraints, next.constraints) {
		if err := validateConstraints(everythingIn(d.ds.Graph()), next.constraints); err != nil {
			return err
		}
	}
	if !reflect.DeepEqual(current.graphType, next.graphType) {
		if err := validateGraphType(everythingIn(d.ds.Graph()), next.graphType); err != nil {
			return err
		}
	}
	if err := saveSchemaChanges(d.schemaStore, current, next); err != nil {
		return err
	}
	d.constraints, d.indexes, d.lookupIndexes = next.constraints, next.indexes, next.lookupIndexes
	d.fulltext, d.vector, d.graphType = next.fulltext, next.vector, next.graphType
	d.catalog.CopyFrom(schema.view.catalog)
	return nil
}

// saveSchemaChanges saves the catalogs that differ. If one fails, it restores
// those that it already saved.
func saveSchemaChanges(store schemaStore, current, next schemaState) error {
	catalogs := []struct {
		changed bool
		save    func(schemaState) error
	}{
		{!reflect.DeepEqual(current.constraints, next.constraints), func(s schemaState) error { return persistConstraintsTo(store, s.constraints) }},
		{!reflect.DeepEqual(current.indexes, next.indexes), func(s schemaState) error { return persistIndexesTo(store, s.indexes) }},
		{!reflect.DeepEqual(current.lookupIndexes, next.lookupIndexes), func(s schemaState) error {
			return persistSchemaListTo(store, lookupIndexesCatalogName, s.lookupIndexes)
		}},
		{!reflect.DeepEqual(current.fulltext, next.fulltext), func(s schemaState) error { return persistSchemaListTo(store, fulltextCatalogName, s.fulltext) }},
		{!reflect.DeepEqual(current.vector, next.vector), func(s schemaState) error { return persistSchemaListTo(store, vectorCatalogName, s.vector) }},
		{!reflect.DeepEqual(current.graphType, next.graphType), func(s schemaState) error { return persistGraphTypeTo(store, s.graphType) }},
	}
	for index, catalog := range catalogs {
		if !catalog.changed {
			continue
		}
		err := catalog.save(next)
		if err == nil {
			continue
		}
		for _, saved := range catalogs[:index] {
			if saved.changed {
				if restoreErr := saved.save(current); restoreErr != nil {
					return fmt.Errorf("save the schema: %v; restore the previous schema: %w", err, restoreErr)
				}
			}
		}
		return fmt.Errorf("save the schema: %w", err)
	}
	return nil
}
