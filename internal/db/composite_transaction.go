package db

import (
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// CompositeTransaction is an explicit transaction on a composite database. It
// has a transaction on each graph that its queries use, and can change one.
type CompositeTransaction struct {
	// Root is the transaction on the database of the session. A composite
	// database itself is empty.
	Root *WorkingTxn
	// Relay is for graphs on other servers of the cluster, or nil.
	Relay *Relay

	manager       *Manager
	name          string
	transactionID string
	metadata      map[string]any
	bearerToken   string
	local         map[string]*compositeMember
	remote        map[string]RemoteTransaction
	written       string // the graph with changes, or ""
}

type compositeMember struct {
	database *DB
	txn      *WorkingTxn
	running  bool
}

// BeginComposite starts a transaction on a composite database. The metadata and
// the token are for the transactions on remote graphs.
func (m *Manager) BeginComposite(name, transactionID string, metadata map[string]any, bearerToken string) (*CompositeTransaction, error) {
	name = m.CanonicalName(m.FoldName(name))
	t := &CompositeTransaction{
		manager: m, name: name, transactionID: transactionID, metadata: metadata, bearerToken: bearerToken,
		local: map[string]*compositeMember{}, remote: map[string]RemoteTransaction{},
	}
	root, err := t.member(name)
	if err != nil {
		return nil, err
	}
	t.Root = root.txn
	return t, nil
}

// ExtendTransaction lets a transaction on a database also use others. It can
// change one of them, which is this database if there are changes already.
func (m *Manager) ExtendTransaction(name string, txn *WorkingTxn, metadata map[string]any, bearerToken string) (*CompositeTransaction, error) {
	name = m.CanonicalName(m.FoldName(name))
	database, err := m.Session(name)
	if err != nil {
		return nil, err
	}
	t := &CompositeTransaction{
		Root: txn, manager: m, name: name, transactionID: txn.transactionID, metadata: metadata, bearerToken: bearerToken,
		local: map[string]*compositeMember{name: {database: database, txn: txn}}, remote: map[string]RemoteTransaction{},
	}
	if txn.schema != nil || len(storage.DiffGraphs(txn.Before, txn.Work)) != 0 {
		t.written = name
	}
	return t, nil
}

func (t *CompositeTransaction) member(name string) (*compositeMember, error) {
	if member := t.local[name]; member != nil {
		return member, nil
	}
	database, err := t.manager.Session(name)
	if err != nil {
		return nil, err
	}
	member := &compositeMember{database: database, txn: database.BeginWorking(t.transactionID)}
	if t.Root != nil {
		member.txn.StartedAt = t.Root.StartedAt
	}
	t.local[name] = member
	return member, nil
}

// On returns the transaction on a local graph.
func (t *CompositeTransaction) On(name string) (*WorkingTxn, error) {
	member, err := t.member(t.manager.CanonicalName(name))
	if err != nil {
		return nil, err
	}
	return member.txn, nil
}

// Working returns what the transaction sees of a database, or nil if it has not
// used the database.
func (t *CompositeTransaction) Working(database *DB) *graph.Graph {
	for _, member := range t.local {
		if member.database == database {
			return member.txn.Work
		}
	}
	return nil
}

// Query executes a query. Params can hold a cypher.RoutedDatabaseAuthorizer.
func (t *CompositeTransaction) Query(query *cypher.Query, source string, params cypher.Params) (*cypher.Result, error) {
	parts, err := t.manager.UnionParts(t.name, query, params)
	if err != nil {
		return nil, err
	}
	if parts != nil {
		return executeUnionParts(query, parts, params, func(part UnionPart, params cypher.Params) (*cypher.Result, error) {
			parsed, err := cypher.Parse(part.Source)
			if err != nil {
				return nil, err
			}
			return t.Query(parsed, part.Source, params)
		})
	}
	name, hasUse, err := cypher.ResolveUseDatabase(query, params)
	if err != nil {
		return nil, err
	}
	if !hasUse {
		name = t.name
	}
	return t.run(name, query, source, params, nil)
}

// run executes a query on a graph. The input is the row of a subquery, or nil.
func (t *CompositeTransaction) run(name string, query *cypher.Query, source string, params cypher.Params, input map[string]any) (*cypher.Result, error) {
	params = t.manager.withDatabaseContext(name, params)
	if t.manager.IsRemoteAlias(name) {
		return t.runRemote(t.manager.FoldName(name), query, source, params, input)
	}
	name = t.manager.CanonicalName(name)
	if t.remote[name] != nil {
		return t.runRemote(name, query, source, params, input)
	}
	if t.local[name] == nil {
		if _, elsewhere, err := t.manager.remoteGraph(name, cypher.HasWrite(query), t.Relay); err != nil {
			return nil, err
		} else if elsewhere {
			return t.runRemote(name, query, source, params, input)
		}
	}
	member, err := t.member(name)
	if err != nil {
		return nil, err
	}
	params = t.manager.withSubqueryRouter(t.manager.withDatabaseLanguage(name, query, params), t.run)
	var rows []map[string]any
	if input != nil {
		rows = []map[string]any{input}
	}
	if member.running {
		// The query that runs on the graph already locks these changes too.
		return cypher.ExecParamsFromRows(member.txn.Work, query, params, rows)
	}
	member.running = true
	defer func() { member.running = false }()
	result, err := member.database.runWorking(member.txn, query, source, params, rows)
	if err != nil || query.Explain || !cypher.HasWrite(query) || t.written == name {
		return result, err
	}
	if len(storage.DiffGraphs(member.txn.Before, member.txn.Work)) == 0 {
		return result, nil
	}
	return result, t.StartChange(name)
}

func (t *CompositeTransaction) runRemote(name string, query *cypher.Query, source string, params cypher.Params, input map[string]any) (*cypher.Result, error) {
	if cypher.HasWrite(query) && !query.Explain {
		if err := t.StartChange(name); err != nil {
			return nil, err
		}
	}
	transaction := t.remote[name]
	if transaction == nil {
		var err error
		if transaction, err = t.manager.beginRemoteTransaction(name, t.metadata, t.Relay, t.bearerToken); err != nil {
			return nil, err
		}
		t.remote[name] = transaction
	}
	source, params, err := prepareRemoteSubquery(source, params, input)
	if err != nil {
		return nil, err
	}
	return transaction.Query(source, params)
}

// StartChange records that the transaction changes a graph. It can change one.
func (t *CompositeTransaction) StartChange(name string) error {
	if !t.manager.IsRemoteAlias(name) {
		if name = t.manager.CanonicalName(name); t.manager.isComposite(name) {
			return storesNoData()
		}
	}
	if t.written != "" && !strings.EqualFold(t.written, name) {
		return NewCommandError("Neo.ClientError.Statement.AccessMode",
			"Writing to more than one database per transaction is not allowed. This transaction has changed `"+t.written+"` and cannot change `"+name+"`.", nil)
	}
	t.written = name
	return nil
}

// Kind is WorkingTxn.Kind for the graph that the transaction changes.
func (t *CompositeTransaction) Kind() string {
	if member := t.local[t.written]; member != nil {
		return member.txn.Kind()
	}
	if t.written != "" {
		return "Write query"
	}
	return t.Root.Kind()
}

// Commit commits the changes, and returns the name of the changed graph or "".
func (t *CompositeTransaction) Commit() (string, error) {
	defer t.Rollback()
	if transaction := t.remote[t.written]; transaction != nil {
		delete(t.remote, t.written)
		return t.written, transaction.Commit()
	}
	if member := t.local[t.written]; member != nil {
		return t.written, member.database.CommitWorking(member.txn)
	}
	return "", nil
}

// Rollback ends the transaction on each graph without a commit.
func (t *CompositeTransaction) Rollback() {
	for _, member := range t.local {
		member.database.ReleaseWorkingTxnLocks(member.txn)
	}
	for _, transaction := range t.remote {
		_ = transaction.Rollback()
	}
	clear(t.local)
	clear(t.remote)
}
