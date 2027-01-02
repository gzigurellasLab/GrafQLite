package db

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// MixedStatements returns the error of a query of a kind that cannot follow the
// previous ones of its transaction.
func MixedStatements(query, kind, previous string) error {
	query, _ = cypher.HidePasswords(query, nil)
	return commandErrorf("Neo.ClientError.Transaction.ForbiddenDueToTransactionType",
		"Tried to execute %s after executing %s", kind, previous).with(gqlstatus.New("25N01", query))
}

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
	if text == "" { // the engine explains the other commands
		text, _ = SchemaCommandText(query)
		return graphTypeCommandRE.MatchString(text)
	}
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

var graphTypeCommandRE = regexp.MustCompile(`(?i)^(?:SHOW|ALTER)\s+CURRENT\s+GRAPH\s+TYPE\b`)

// NormalizeCommand prepares a schema, SHOW or administration command. It removes
// a USE clause, whose database it returns. It returns every other query unchanged.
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
	if _, use, after, found := cypher.SplitUse(body); found {
		name, err := use.Database(nil)
		if err != nil {
			return query, ""
		}
		body, database = after, name
	}
	if !schemaCommandRE.MatchString(body) && !showCommandRE.MatchString(body) && !administrationRE.MatchString(body) {
		return query, ""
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
	migrations    appliedMigrations
}

// schemaState reads the schema. The caller holds constraintsMu.
func (d *DB) schemaState() schemaState {
	return schemaState{d.constraints, d.indexes, d.lookupIndexes, d.fulltext, d.vector, d.graphType, d.migrations}
}

// setSchema replaces the schema. The caller holds constraintsMu.
func (d *DB) setSchema(s schemaState) {
	d.constraints, d.indexes, d.lookupIndexes = s.constraints, s.indexes, s.lookupIndexes
	d.fulltext, d.vector, d.graphType, d.migrations = s.fulltext, s.vector, s.graphType, s.migrations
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
func (unsavedSchemaStore) Remove(string) error       { return nil }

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
		fulltext: base.fulltext, vector: base.vector, graphType: base.graphType, migrations: base.migrations,
		catalog: graph.NewIndexCatalog(), schemaStore: unsavedSchemaStore{d.schemaStore},
		writeLocks: d.writeLocks, explainedPlans: make(map[string]struct{}),
	}
	view.info.Store(d.info.Load())
	view.catalog.CopyFrom(d.catalog)
	view.readOnly.Store(d.readOnly.Load())
	return &workingSchema{view, base}
}

// StartWrite records that the transaction executes a write query.
func (txn *WorkingTxn) StartWrite(query string) error {
	if txn.usedSchema {
		return MixedStatements(query, "Write query", txn.Kind())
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
			return nil, MixedStatements(query, "Schema modification", txn.Kind())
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
	d.setSchema(next)
	d.catalog.CopyFrom(schema.view.catalog)
	return nil
}

// saveSchemaChanges saves the catalogs that differ, all or none.
func saveSchemaChanges(store schemaStore, current, next schemaState) error {
	err := saveTogether(store, func(store schemaStore) error {
		var failed error
		save := func(current, next any, persist func() error) {
			if failed == nil && !reflect.DeepEqual(current, next) {
				failed = persist()
			}
		}
		save(current.constraints, next.constraints, func() error { return persistConstraintsTo(store, next.constraints) })
		save(current.indexes, next.indexes, func() error { return persistIndexesTo(store, next.indexes) })
		save(current.lookupIndexes, next.lookupIndexes, func() error { return persistSchemaListTo(store, lookupIndexesCatalogName, next.lookupIndexes) })
		save(current.fulltext, next.fulltext, func() error { return persistSchemaListTo(store, fulltextCatalogName, next.fulltext) })
		save(current.vector, next.vector, func() error { return persistSchemaListTo(store, vectorCatalogName, next.vector) })
		save(current.graphType, next.graphType, func() error { return persistGraphTypeTo(store, next.graphType) })
		save(current.migrations, next.migrations, func() error { return persistAppliedMigrationsTo(store, next.migrations) })
		return failed
	})
	if err != nil {
		return fmt.Errorf("save the schema: %w", err)
	}
	return nil
}
