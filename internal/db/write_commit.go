package db

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// Writes run at the same time, each on a version of its own, and are committed
// one after the other. A write locks what it changes. If another commit has
// changed something of that since the write read it, the write runs again on
// the current version. As it keeps its locks, it succeeds then.

// unknownVersion is the number of a version that can be older than the current
// one.
const unknownVersion = math.MaxUint64

// writer commits writes of one lock owner.
type writer struct {
	owner         uint64
	transactionID string
	rules         lockRules // without the unique ones
	wait          lockWait
	locks         bool // locks also if no other transaction has a lock
	origin        transactionOrigin
}

// committed returns the current version. No commit is under way that began
// before the caller had its locks.
func (d *DB) committed() (uint64, *graph.Graph) {
	d.commitMu.Lock()
	defer d.commitMu.Unlock()
	return d.ds.Snapshot()
}

// lockChanges locks what a write changes and returns the new locks.
func (d *DB) lockChanges(w writer, before, after *graph.Graph) ([]wantedLock, error) {
	return d.writeLocks.acquire(w.owner, w.transactionID, d.locksOf(w, before, after), w.wait)
}

func (d *DB) locksOf(w writer, before, after *graph.Graph) []wantedLock {
	rules := w.rules
	d.constraintsMu.RLock()
	rules.unique = d.uniqueRules()
	d.constraintsMu.RUnlock()
	return locksOf(before, after, rules)
}

// publish commits the changes between before, the version lsn, and after. The
// error is storage.ErrStale if the write has to run again.
func (d *DB) publish(w *writer, lsn uint64, before, after *graph.Graph) error {
	if err := d.ensureWritable(); err != nil {
		if len(storage.DiffGraphs(before, after)) == 0 {
			return nil
		}
		return err
	}
	if !w.locks && d.writeLocks.idle() {
		if done, err := d.publishLocked(w, lsn, before, after, nil); done {
			return err
		}
	}
	// Another transaction has locks or has just committed.
	w.locks = true
	gained, err := d.lockChanges(*w, before, after)
	if err != nil {
		return err
	}
	_, err = d.publishLocked(w, lsn, before, after, gained)
	return err
}

// ensureUnchanged returns an error if nobody may write here and a write has
// changed the graph.
func (d *DB) ensureUnchanged(before, after *graph.Graph) error {
	if err := d.ensureWritable(); err != nil && len(storage.DiffGraphs(before, after)) != 0 {
		return err
	}
	return nil
}

// publishLocked is publish for a write that has its locks. Without locks it is
// done only if nothing else happens at the same time.
func (d *DB) publishLocked(w *writer, lsn uint64, before, after *graph.Graph, gained []wantedLock) (done bool, err error) {
	// The constraints cannot change between the validation and the commit.
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	d.commitMu.Lock()
	defer d.commitMu.Unlock()
	now, current := d.ds.Snapshot()
	if d.changedElsewhere(lsn) {
		return true, storage.ErrStale
	}
	old := now != lsn && !sameVersion(before, current)
	if !w.locks && (old || !d.writeLocks.idle()) {
		return false, nil
	}
	if old {
		if changedSince(before, current, gained) {
			return true, storage.ErrStale
		}
		if after, err = storage.Rebase(current, before, after); err != nil {
			return true, err
		}
		before = current
	}
	if err := validateWrite(before, after, d.constraints, d.graphType); err != nil {
		if old && len(gained) != 0 {
			return true, storage.ErrStale // MERGE can find now what it wanted to create
		}
		return true, err
	}
	delta := storage.DiffGraphs(before, after)
	if len(delta) == 0 {
		return true, nil
	}
	return true, d.commitTxWithChangeCapture(w.origin, now, before, after, delta)
}

// sameVersion tells whether before is a copy of the current version.
func sameVersion(before, current *graph.Graph) bool {
	nodes, relationships, vectors, known := graph.ChangedElements(before, current)
	return known && len(nodes)+len(relationships)+len(vectors) == 0
}

// changedSince tells whether something that a write has just locked differs
// between the version that it read and the current one. The validation finds
// changed values of a constraint.
func changedSince(before, current *graph.Graph, gained []wantedLock) bool {
	return slices.ContainsFunc(gained, func(lock wantedLock) bool {
		switch lock.kind {
		case nodeLock:
			was, had := before.GetVector(lock.id)
			is, has := current.GetVector(lock.id)
			return had != has || !slices.Equal(was, is) || !sameElement(before.Node(lock.id), current.Node(lock.id))
		case relationshipLock:
			return !sameElement(before.Rel(lock.id), current.Rel(lock.id))
		case relationshipsLock:
			if lock.shared {
				return current.Node(lock.id) == nil
			}
			return !slices.Equal(incidentIDs(before, lock.id), incidentIDs(current, lock.id))
		case labelsLock:
			return true
		}
		return false
	})
}

func incidentIDs(g *graph.Graph, node uint64) []uint64 {
	var ids []uint64
	for _, relationship := range g.Neighbors(node, graph.Either, "") {
		ids = append(ids, relationship.ID)
	}
	slices.Sort(ids)
	return ids
}

// queryWrite runs a write query until it can commit.
func (d *DB) queryWrite(q *cypher.Query, params cypher.Params, execute func(*graph.Graph) (*cypher.Result, error)) (*cypher.Result, error) {
	merge := cypher.HasMerge(q)
	w := writer{
		owner: newWriteLockOwner(), transactionID: d.transactionID(params),
		rules: lockRules{merge: merge, labels: merge}, wait: d.waitWithAccess(params),
		origin: originOfTransaction(params, time.Now()),
	}
	defer d.writeLocks.release(w.owner)
	progress, _ := params[cypher.QueryProgressParam].(*cypher.QueryProgress)
	memory, _ := params[cypher.TransactionMemoryParam].(*cypher.TransactionMemory)
	for pause := time.Millisecond; ; pause = min(2*pause, 100*time.Millisecond) {
		// Count only the attempt that commits.
		memory.ForgetChanges()
		attempt := progress.Attempt()
		if progress != nil {
			params[cypher.QueryProgressParam] = attempt
		}
		lsn, before := d.committed()
		next := graph.Clone(before)
		next.AllowLateDeletes()
		result, err := execute(next)
		if err != nil {
			return result, err
		}
		err = d.publish(&w, lsn, before, next)
		switch {
		case err == nil:
			progress.MergeCommittedData(attempt)
			return result, nil
		case errors.As(err, new(*DeadlockError)):
			// Nothing is committed, so the query can begin again.
			d.writeLocks.release(w.owner)
			time.Sleep(rand.N(pause))
		case !errors.Is(err, storage.ErrStale):
			return result, err
		}
	}
}

// CheckWorkingQuery returns the error of a query that cannot run in a
// transaction of the client.
func CheckWorkingQuery(query *cypher.Query) error {
	if cypher.HasTransactionalSubquery(query) {
		return &CommandError{"Neo.DatabaseError.Transaction.TransactionStartFailed",
			"A query with 'CALL { ... } IN TRANSACTIONS' can only be executed in an implicit transaction, but tried to execute in an explicit transaction.", gqlstatus.New("25N17")}
	}
	return nil
}

// RunWorking executes a parsed query in a transaction. The query sees what the
// transaction has changed and what others have committed until now. It adds to
// params what belongs to the transaction.
func (d *DB) RunWorking(txn *WorkingTxn, query *cypher.Query, src string, params cypher.Params) (*cypher.Result, error) {
	return d.collectStatistics(src, params, func() (*cypher.Result, error) { return d.runWorking(txn, query, src, params, nil) })
}

// runWorking is RunWorking for a query that can start with rows.
func (d *DB) runWorking(txn *WorkingTxn, query *cypher.Query, src string, params cypher.Params, rows []map[string]any) (*cypher.Result, error) {
	execute := func() (*cypher.Result, error) { return cypher.ExecParams(txn.Work, query, params) }
	if rows != nil {
		execute = func() (*cypher.Result, error) { return cypher.ExecParamsFromRows(txn.Work, query, params, rows) }
	}
	d.setServices(params)
	params[cypher.TransactionTimeParam] = txn.StartedAt
	txn.origin = originOfTransaction(params, txn.StartedAt)
	params[cypher.DatabaseTransactionIDParam] = txn.transactionID
	params[cypher.TransactionMemoryParam] = txn.memory
	write := !query.Explain && cypher.HasWrite(query)
	if !query.Explain && cypher.IsCommandPlaceholder(query) {
		version, _ := params[cypher.CypherVersionParam].(string)
		if err := cypher.ShowCommandError(src, version); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("this command is not supported in an explicit transaction")
	}
	if write {
		if err := txn.StartWrite(src); err != nil {
			return nil, err
		}
	}
	if names, changed := txn.WorkingIndexNames(); changed {
		params["__gql.indexNames"] = names
	}
	w := txn.writer(waitForLocks(params))
	w.rules.merge = cypher.HasMerge(query)
	progress, _ := params[cypher.QueryProgressParam].(*cypher.QueryProgress)
	repeatedIn := ^uint64(0) // the version in which the query repeated a unique value
	for {
		if err := d.refresh(txn); err != nil {
			return nil, err
		}
		attempt := progress.Attempt()
		if progress != nil {
			params[cypher.QueryProgressParam] = attempt
		}
		start := txn.Work.Checkpoint()
		result, err := execute()
		if err != nil {
			return result, err
		}
		stale := false
		if write {
			stale, err = d.lockStatement(txn, w, start)
			if err == nil && !stale {
				if repeated := d.repeatedValue(start, txn.Work); repeated != nil {
					// Another commit can have removed the other element. The
					// query sees that when it runs again. If the transaction
					// has to keep its version, only the commit can tell.
					now, _ := d.committed()
					switch {
					case now == txn.BaseLSN:
						err = repeated
					case txn.BaseLSN != repeatedIn:
						stale, repeatedIn = true, txn.BaseLSN
					}
				}
			}
		}
		if err != nil || stale {
			graph.ReplaceInto(txn.Work, start)
		}
		if err != nil {
			return nil, err
		}
		if !stale {
			progress.MergeCommittedData(attempt)
			return result, nil
		}
	}
}

// lockStatement locks what a query has changed in a transaction. It reports
// whether the query has to run again.
func (d *DB) lockStatement(txn *WorkingTxn, w writer, start *graph.Graph) (stale bool, err error) {
	d.known.add(storage.DiffGraphs(start, txn.Work))
	if err := d.ensureUnchanged(start, txn.Work); err != nil {
		return false, err
	}
	gained, err := d.lockChanges(w, start, txn.Work)
	if err != nil {
		return false, err
	}
	now, current := d.committed()
	if d.changedElsewhere(txn.BaseLSN) {
		return true, nil
	}
	if now == txn.BaseLSN || len(gained) == 0 {
		return false, nil
	}
	if changedSince(txn.Before, current, gained) {
		return true, nil
	}
	if !slices.ContainsFunc(gained, func(lock wantedLock) bool { return lock.kind == valueLock }) {
		return false, nil
	}
	rebased, err := storage.Rebase(current, txn.Before, txn.Work)
	if err != nil {
		return false, err
	}
	d.constraintsMu.RLock()
	defer d.constraintsMu.RUnlock()
	return validateWrite(current, rebased, d.constraints, d.graphType) != nil, nil
}

// refresh gives a transaction the current version with its own changes. They
// are locked, so that no other commit has changed the same data.
func (d *DB) refresh(txn *WorkingTxn) error {
	if txn.usedSchema {
		return nil // it has no writes, and its schema belongs to its version
	}
	now, current := d.committed()
	if now == txn.BaseLSN {
		return nil
	}
	if _, found := txn.Work.NodeWithRelationships(); found {
		return nil // the transaction still has to delete the relationships
	}
	if d.changedElsewhere(txn.BaseLSN) && len(storage.DiffGraphs(txn.Before, txn.Work)) != 0 {
		return ErrLeaderChanged
	}
	rebased, err := storage.Rebase(current, txn.Before, txn.Work)
	if err != nil {
		return err
	}
	graph.ReplaceInto(txn.Work, rebased)
	txn.Before, txn.BaseLSN = current, now
	return nil
}
