package db

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func TestObsoleteLog(t *testing.T) {
	t.Cleanup(func() { must(t, cypher.SetAtStartup("db.tx_log.rotation.retention_policy=2 days 2G")) })
	for _, test := range []struct {
		policy string
		newer  storage.LogAmount
		want   bool
	}{
		{"2 days 2G", storage.LogAmount{Transactions: 5, Bytes: 2 << 30, Age: time.Hour}, true},
		{"2 days 2G", storage.LogAmount{Transactions: 5, Bytes: 2<<30 - 1, Age: 47 * time.Hour}, false},
		{"2 days 2G", storage.LogAmount{Transactions: 5, Bytes: 1, Age: 49 * time.Hour}, true},
		{"keep_all", storage.LogAmount{Transactions: 5, Bytes: 1 << 50, Age: 1e6 * time.Hour}, false},
		{"keep_none", storage.LogAmount{Transactions: 1}, true},
		{"10 txs", storage.LogAmount{Transactions: 9}, false},
	} {
		must(t, cypher.SetAtStartup("db.tx_log.rotation.retention_policy="+test.policy))
		if got := obsoleteLog(test.newer); got != test.want {
			t.Errorf("%s: %+v is obsolete: %t", test.policy, test.newer, got)
		}
	}
}

func TestDroppedDatabaseHasNoLog(t *testing.T) {
	root := t.TempDir()
	m := openManager(t, root)
	for _, action := range []string{"DESTROY", "DUMP"} {
		must(t, m.Create("films"))
		d, err := m.Get("films")
		must(t, err)
		must(t, d.ds.(*storage.SingleFileStore).KeepLog())
		log := filepath.Join(root, ".databases", "films.gqlite.log")
		if _, err := os.Stat(log); err != nil {
			t.Fatal(err)
		}
		must(t, m.DropWithOptions("films", false, action))
		if _, err := os.Stat(log); !os.IsNotExist(err) {
			t.Errorf("%s: the log is there: %v", action, err)
		}
	}
}
