package boltserver

import (
	"strings"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// openTransactions counts the open transactions of each database. The zero
// value is ready.
type openTransactions struct {
	mu    sync.Mutex
	count map[string]int
}

// add counts a transaction until the returned function is called, or refuses
// it, see cypher.MaximumTransactions.
func (o *openTransactions) add(database string) (ended func(), err error) {
	database = strings.ToLower(database)
	maximum := cypher.MaximumTransactions()
	o.mu.Lock()
	defer o.mu.Unlock()
	if maximum > 0 && o.count[database] >= maximum {
		return nil, db.NewCommandError("Neo.TransientError.Transaction.MaximumTransactionLimitReached",
			"Unable to start new transaction since limit of concurrently executed transactions is reached. See setting db.transaction.concurrent.maximum",
			gqlstatus.New("51N74", "db.transaction.concurrent.maximum"))
	}
	if o.count == nil {
		o.count = map[string]int{}
	}
	o.count[database]++
	return sync.OnceFunc(func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.count[database]--; o.count[database] == 0 {
			delete(o.count, database)
		}
	}), nil
}
