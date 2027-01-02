package cypher

import (
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// TransactionMemoryParam has the *TransactionMemory of a query, if there is a
// limit for the memory of transactions.
const TransactionMemoryParam = "__gql.transactionMemory"

// MemoryPool is about how many bytes the transactions of a database take.
type MemoryPool struct{ used atomic.Int64 }

var allTransactions MemoryPool

// MemoryOfTransactions returns about how many bytes the running transactions
// take. It counts only while there is a limit.
func MemoryOfTransactions() int64 { return allTransactions.used.Load() }

// TransactionMemory is about how many bytes a transaction takes: the rows
// between the clauses of its queries, and its changes. All methods work with
// nil, which counts nothing.
type TransactionMemory struct {
	database *MemoryPool
	// limits has those of the settings when the transaction began.
	limits        [3]memoryLimit
	rows, changes atomic.Int64
	// tooMuch has the error since a limit was exceeded.
	tooMuch atomic.Pointer[error]
}

type memoryLimit struct {
	setting string
	bytes   int64 // or zero for no limit
}

// NewTransactionMemory returns nil if no setting limits the memory.
func NewTransactionMemory(database *MemoryPool) *TransactionMemory {
	memory := TransactionMemory{database: database}
	limited := false
	for i, setting := range []string{transactionMemorySetting, databaseMemorySetting, allMemorySetting} {
		size, _ := parseConfigByteSize(settingNamed(setting).current())
		memory.limits[i] = memoryLimit{setting, int64(min(size, 1<<62))}
		limited = limited || size != 0
	}
	if !limited {
		return nil
	}
	return &memory
}

func (m *TransactionMemory) add(counter *atomic.Int64, size int64) {
	own := counter.Add(size)
	if counter == &m.rows {
		own += m.changes.Load()
	} else {
		own += m.rows.Load()
	}
	database, all := m.database.used.Add(size), allTransactions.used.Add(size)
	if size <= 0 || m.tooMuch.Load() != nil {
		return
	}
	for i, used := range []int64{own, database, all} {
		if limit := m.limits[i]; limit.bytes != 0 && used > limit.bytes {
			err := memlimit.OverLimit(limit.setting, uint64(size), uint64(limit.bytes), uint64(used-size))
			m.tooMuch.Store(&err)
			return
		}
	}
}

// change counts a change that the transaction keeps until its end.
func (m *TransactionMemory) change(elements int64, properties map[string]any) {
	if m == nil {
		return
	}
	size := elements * 128
	for name, value := range properties {
		size += int64(len(name)) + sizeOf(value)
	}
	m.add(&m.changes, size)
}

// keep counts a value that a clause collects.
func (m *TransactionMemory) keep(value any) {
	if m != nil {
		m.add(&m.rows, sizeOf(value))
	}
}

// keepRow counts a row that a clause collects.
func (m *TransactionMemory) keepRow(r row) error {
	if m == nil {
		return nil
	}
	m.add(&m.rows, sizeOfRow(r))
	return m.err()
}

// keepRows counts rows that a clause collects.
func (m *TransactionMemory) keepRows(rows []row) {
	if m != nil && len(rows) != 0 {
		m.add(&m.rows, sizeOfMany(len(rows), func(i int) int64 { return sizeOfRow(rows[i]) }))
	}
}

func (m *TransactionMemory) err() error {
	if m != nil {
		if err := m.tooMuch.Load(); err != nil {
			return *err
		}
	}
	return nil
}

// since replaces what clauses have counted since the counter was at before with
// what they have in the end.
func (m *TransactionMemory) since(before int64, rows []row, result *Result) int64 {
	if m == nil {
		return 0
	}
	var size int64
	if len(rows) != 0 {
		size = sizeOfMany(len(rows), func(i int) int64 { return sizeOfRow(rows[i]) })
	}
	if result != nil && len(result.Rows) != 0 {
		size += sizeOfMany(len(result.Rows), func(i int) int64 { return sizeOf(result.Rows[i]) })
	}
	m.add(&m.rows, before+size-m.rows.Load())
	return size
}

func (m *TransactionMemory) rowsNow() int64 {
	if m == nil {
		return 0
	}
	return m.rows.Load()
}

// ForgetChanges is for changes that are committed, or that a new attempt
// repeats.
func (m *TransactionMemory) ForgetChanges() {
	if m != nil {
		m.add(&m.changes, -m.changes.Load())
	}
}

// Release is for the end of the transaction.
func (m *TransactionMemory) Release() {
	if m != nil {
		m.ForgetChanges()
		m.add(&m.rows, -m.rows.Load())
	}
}

// sizeOfMany estimates the size of many values from some of them.
func sizeOfMany(count int, size func(int) int64) int64 {
	const sample = 32
	step := max(count/sample, 1)
	var sum, seen int64
	for i := 0; i < count; i += step {
		sum += size(i)
		seen++
	}
	return int64(float64(sum) / float64(seen) * float64(count))
}

func sizeOfRow(r row) int64 {
	size := int64(48)
	for _, value := range r {
		size += 24 + sizeOf(value)
	}
	return size
}

// sizeOf returns about how many bytes a value takes. Nodes and relationships
// belong to the graph.
func sizeOf(value any) int64 {
	const reference = 16
	switch value := value.(type) {
	case nil, bool:
		return reference
	case int64, float64, *graph.Node, *graph.Relationship:
		return reference + 8
	case string:
		return reference + 16 + int64(len(value))
	case []any:
		if len(value) == 0 {
			return reference + 24
		}
		return reference + 24 + sizeOfMany(len(value), func(i int) int64 { return sizeOf(value[i]) })
	case PathValue:
		return sizeOf([]any(value))
	case map[string]any:
		size := int64(reference + 48)
		for name, item := range value {
			size += 16 + int64(len(name)) + sizeOf(item)
		}
		return size
	case graph.ByteArray:
		return reference + 24 + int64(len(value))
	}
	return 64
}
