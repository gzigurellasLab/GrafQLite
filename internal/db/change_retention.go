package db

import (
	"encoding/json"
	"math"
	"sort"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// obsoleteChanges tells how many of the oldest captured changes the next
// checkpoint removes. The last transaction always stays.
func (d *DB) obsoleteChanges(batches []storage.ChangeBatch) int {
	keep := cypher.CurrentChangeRetention()
	first, size := len(batches), int64(0)
	for first > 0 && int64(len(batches)-first) < keep.Transactions && size < keep.Bytes {
		first--
		size += int64(len(batches[first].Data))
	}
	if keep.Age != math.MaxInt64 {
		oldest := time.Now().Add(-keep.Age)
		recent := sort.Search(len(batches), func(i int) bool {
			var change struct {
				CommitTime time.Time `json:"commitTime"`
			}
			return json.Unmarshal(batches[i].Data, &change) != nil || !change.CommitTime.Before(oldest)
		})
		first = max(first, recent)
	}
	return max(min(first, len(batches)-1), 0)
}

// obsoleteLog tells whether a file of the transaction log is obsolete, from what
// the log has after it.
func obsoleteLog(newer storage.LogAmount) bool {
	keep := cypher.CurrentChangeRetention()
	return newer.Transactions >= keep.Transactions || newer.Bytes >= keep.Bytes || newer.Age > keep.Age
}
