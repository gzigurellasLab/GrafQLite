package boltserver

import (
	"strings"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// openTransactions counts the transactions of each database. The zero value is
// ready.
type openTransactions struct {
	mu         sync.Mutex
	activities map[string]*databaseActivity
}

// of returns the activity in a database.
func (o *openTransactions) of(database string) *databaseActivity {
	database = strings.ToLower(database)
	o.mu.Lock()
	defer o.mu.Unlock()
	activity := o.activities[database]
	if activity == nil {
		if o.activities == nil {
			o.activities = map[string]*databaseActivity{}
		}
		activity = &databaseActivity{}
		o.activities[database] = activity
	}
	return activity
}

// add counts a transaction until its end, or refuses it, see
// cypher.MaximumTransactions.
func (o *openTransactions) add(database string) (*countedTransaction, error) {
	activity := o.of(database)
	maximum := cypher.MaximumTransactions()
	activity.mu.Lock()
	defer activity.mu.Unlock()
	if maximum > 0 && activity.active >= maximum {
		return nil, db.NewCommandError("Neo.TransientError.Transaction.MaximumTransactionLimitReached",
			"Unable to start new transaction since limit of concurrently executed transactions is reached. See setting db.transaction.concurrent.maximum",
			gqlstatus.New("51N74", "db.transaction.concurrent.maximum"))
	}
	return activity.begin(), nil
}
