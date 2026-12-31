package db

import "github.com/gzigurellasLab/GrafQLite/internal/cypher"

// QueryWorking executes a query inside a transaction. Its changes are only
// visible to the transaction until CommitWorking publishes them.
func (d *DB) QueryWorking(txn *WorkingTxn, src string, params cypher.Params) (*cypher.Result, error) {
	src, err := cypher.DecodeUnicodeEscapes(src)
	if err != nil {
		return nil, err
	}
	own := make(cypher.Params, len(params)+4)
	for name, value := range params {
		own[name] = value
	}
	if IsDatabaseCommand(src) {
		return d.QueryWorkingCommand(txn, src, own)
	}
	query, err := cypher.Parse(src)
	if err != nil {
		return nil, err
	}
	if err := CheckWorkingQuery(query); err != nil {
		return nil, err
	}
	if name, found, err := cypher.ResolveUseDatabase(query, own); err != nil {
		return nil, err
	} else if found && !useTargetRoutesToDatabase(name, d.databaseName, nil) {
		return nil, &cypher.GraphNotFoundError{Name: name}
	}
	own[cypher.ResolvedDatabaseParam] = d.databaseName
	own[cypher.ShowTableParam] = cypher.ShowTable(d.showTableOf)
	own[cypher.DatabaseListLocksParam] = func() ([][]any, error) { return d.ListLocks(), nil }
	return d.RunWorking(txn, query, src, own)
}
