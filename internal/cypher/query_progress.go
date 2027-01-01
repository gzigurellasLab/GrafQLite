package cypher

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// QueryProgress exposes atomic write counters while a Bolt query is running.
// Its snapshot intentionally contains the metrics Neo4j publishes through
// SHOW TRANSACTIONS currentQueryProgress.
type QueryProgress struct {
	nodesCreated           atomic.Int64
	nodesDeleted           atomic.Int64
	relationshipsCreated   atomic.Int64
	relationshipsDeleted   atomic.Int64
	propertiesSet          atomic.Int64
	labelsAdded            atomic.Int64
	labelsRemoved          atomic.Int64
	fileLinesRead          atomic.Int64
	transactionsStarted    atomic.Int64
	transactionsCommitted  atomic.Int64
	transactionsRolledBack atomic.Int64
	// Schema changes are reported in the query summary only.
	indexesAdded       atomic.Int64
	indexesRemoved     atomic.Int64
	constraintsAdded   atomic.Int64
	constraintsRemoved atomic.Int64

	columns atomic.Pointer[[]string] // set when the query begins to run
	query   *QueryProgress           // of which this is an attempt, or nil

	batchesLock sync.Mutex
	batches     batchStatisticsList // of CALL { ... } IN CONCURRENT TRANSACTIONS
}

func (p *QueryProgress) addBatches(statistics *batchStatistics) {
	if p != nil {
		p.batchesLock.Lock()
		defer p.batchesLock.Unlock()
		p.batches = append(p.batches, statistics)
	}
}

func (p *QueryProgress) batchStatistics() batchStatisticsList {
	p.batchesLock.Lock()
	defer p.batchesLock.Unlock()
	return p.batches[:len(p.batches):len(p.batches)]
}

// begin notes that the query is correct and runs now. A query inside it does
// not change the columns.
func (p *QueryProgress) begin(q *Query) {
	if p == nil || p.columns.Load() != nil {
		return
	}
	columns := slices.Clone(queryColumns(q))
	for i, column := range columns {
		columns[i] = writtenName(column)
	}
	p.columns.CompareAndSwap(nil, &columns)
	if p.query != nil {
		p.query.columns.CompareAndSwap(nil, &columns)
	}
}

// Attempt returns the progress of an attempt to run the query. Its counts are
// not those of the query until they are merged.
func (p *QueryProgress) Attempt() *QueryProgress { return &QueryProgress{query: p} }

// Columns returns those of a query that has begun to run.
func (p *QueryProgress) Columns() []string {
	if columns := p.columns.Load(); columns != nil {
		return *columns
	}
	return nil
}

const QueryProgressParam = "__gql.queryProgress"

func NewQueryProgress() *QueryProgress { return &QueryProgress{} }

func RecordQueryProgress(params Params, metric string, delta int64) {
	if delta == 0 {
		return
	}
	progress, _ := params[QueryProgressParam].(*QueryProgress)
	if progress == nil {
		return
	}
	var counter *atomic.Int64
	switch metric {
	case "nodesCreated":
		counter = &progress.nodesCreated
	case "nodesDeleted":
		counter = &progress.nodesDeleted
	case "relationshipsCreated":
		counter = &progress.relationshipsCreated
	case "relationshipsDeleted":
		counter = &progress.relationshipsDeleted
	case "propertiesSet":
		counter = &progress.propertiesSet
	case "labelsAdded":
		counter = &progress.labelsAdded
	case "labelsRemoved":
		counter = &progress.labelsRemoved
	case "fileLinesRead":
		counter = &progress.fileLinesRead
	case "transactionsStarted":
		counter = &progress.transactionsStarted
	case "transactionsCommitted":
		counter = &progress.transactionsCommitted
	case "transactionsRolledBack":
		counter = &progress.transactionsRolledBack
	case "indexesAdded":
		counter = &progress.indexesAdded
	case "indexesRemoved":
		counter = &progress.indexesRemoved
	case "constraintsAdded":
		counter = &progress.constraintsAdded
	case "constraintsRemoved":
		counter = &progress.constraintsRemoved
	default:
		return
	}
	counter.Add(delta)
}

func (p *QueryProgress) Snapshot() map[string]any {
	if p == nil {
		return nil
	}
	snapshot := map[string]any{
		"nodesCreated":           p.nodesCreated.Load(),
		"nodesDeleted":           p.nodesDeleted.Load(),
		"relationshipsCreated":   p.relationshipsCreated.Load(),
		"relationshipsDeleted":   p.relationshipsDeleted.Load(),
		"propertiesSet":          p.propertiesSet.Load(),
		"labelsAdded":            p.labelsAdded.Load(),
		"labelsRemoved":          p.labelsRemoved.Load(),
		"fileLinesRead":          p.fileLinesRead.Load(),
		"transactionsStarted":    p.transactionsStarted.Load(),
		"transactionsCommitted":  p.transactionsCommitted.Load(),
		"transactionsRolledBack": p.transactionsRolledBack.Load(),
	}
	maps.Copy(snapshot, p.batchStatistics().progress(time.Now()))
	return snapshot
}

// MergeCommittedData adds the graph-mutation counters from an inner transaction
// only after its caller has committed that transaction. Transaction lifecycle
// counters describe the outer query and are deliberately not included.
func (p *QueryProgress) MergeCommittedData(inner *QueryProgress) {
	if p == nil || inner == nil {
		return
	}
	p.nodesCreated.Add(inner.nodesCreated.Load())
	p.nodesDeleted.Add(inner.nodesDeleted.Load())
	p.relationshipsCreated.Add(inner.relationshipsCreated.Load())
	p.relationshipsDeleted.Add(inner.relationshipsDeleted.Load())
	p.propertiesSet.Add(inner.propertiesSet.Load())
	p.labelsAdded.Add(inner.labelsAdded.Load())
	p.labelsRemoved.Add(inner.labelsRemoved.Load())
	p.fileLinesRead.Add(inner.fileLinesRead.Load())
}

// UpdateCounts returns the changes made by the query under the names of the
// Bolt "stats" summary field, or nil when the query changed nothing.
func (p *QueryProgress) UpdateCounts() map[string]any {
	if p == nil {
		return nil
	}
	counts := map[string]any{}
	for name, counter := range map[string]*atomic.Int64{
		"nodes-created":         &p.nodesCreated,
		"nodes-deleted":         &p.nodesDeleted,
		"relationships-created": &p.relationshipsCreated,
		"relationships-deleted": &p.relationshipsDeleted,
		"properties-set":        &p.propertiesSet,
		"labels-added":          &p.labelsAdded,
		"labels-removed":        &p.labelsRemoved,
		"indexes-added":         &p.indexesAdded,
		"indexes-removed":       &p.indexesRemoved,
		"constraints-added":     &p.constraintsAdded,
		"constraints-removed":   &p.constraintsRemoved,
	} {
		if value := counter.Load(); value != 0 {
			counts[name] = value
		}
	}
	if len(counts) == 0 {
		return nil
	}
	counts["contains-updates"] = true
	return counts
}
