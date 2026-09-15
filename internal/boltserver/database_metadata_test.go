package boltserver

import (
	"testing"

	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
)

func TestDatabaseMetadataSelection(t *testing.T) {
	cs := &connState{database: "gql"}
	if err := selectDatabase(cs, map[string]any{"db": "gql"}); err != nil {
		t.Fatalf("gql database rejected: %v", err)
	}
	if err := selectDatabase(cs, map[string]any{"db": "missing"}); err == nil {
		t.Fatal("unknown database accepted")
	} else if got := boltErrorCode(err); got != "Neo.ClientError.Database.DatabaseNotFound" {
		t.Fatalf("unknown database code = %q", got)
	}
	if err := selectDatabase(cs, map[string]any{}); err != nil {
		t.Fatalf("metadata without database rejected: %v", err)
	}
}

func TestConnectionSnapshotTracksSelectedDatabase(t *testing.T) {
	m, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s := NewServerWithManager(m, "test")
	if _, handled, err := s.executeAdminQuery("CREATE DATABASE analytics"); err != nil || !handled {
		t.Fatalf("CREATE DATABASE handled=%v err=%v", handled, err)
	}
	cs := &connState{database: "gql", connectionID: "bolt-test"}
	s.registerConnection(cs)
	if err := s.selectDatabase(cs, map[string]any{"db": "analytics"}); err != nil {
		t.Fatal(err)
	}
	rows := s.connectionSnapshot()
	if len(rows) != 1 || rows[0]["database"] != "analytics" {
		t.Fatalf("connection snapshot = %#v, want analytics", rows)
	}
}

func TestTerminateTransactionsMarksExplicitBoltTransaction(t *testing.T) {
	d, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewServer(d, "test")
	peer := &connState{
		database:     "gql",
		connectionID: "bolt-peer",
		principal:    "alice",
		txn:          d.BeginWorking(),
	}
	peer.txOpen.Store(true)
	s.registerConnection(peer)

	res, handled, err := s.executeAdminQueryFor(nil, "TERMINATE TRANSACTION 'gql-transaction-bolt-peer'")
	if err != nil || !handled {
		t.Fatalf("TERMINATE TRANSACTION handled=%v err=%v", handled, err)
	}
	if res.RowCount() != 1 || res.Columns[0] != "transactionId" || res.Rows[0][2] != "Transaction terminated." {
		t.Fatalf("termination result = %#v", res)
	}
	if !peer.terminated.Load() {
		t.Fatal("termination did not mark the peer transaction")
	}
	if _, _, err := s.executeAdminQueryFor(nil, "TERMINATE TRANSACTION 'gql-transaction-missing'"); err != nil {
		t.Fatalf("missing transaction should return a result row: %v", err)
	}
	peer.terminated.Store(false)
	peer.txOpen.Store(true)
	res, handled, err = s.executeAdminQueryWithParams(nil, "TERMINATE TRANSACTIONS $ids", cypher.Params{
		"ids": []any{"gql-transaction-bolt-peer"},
	})
	if err != nil || !handled || res.Rows[0][2] != "Transaction terminated." {
		t.Fatalf("parameterized termination handled=%v result=%#v err=%v", handled, res, err)
	}
}
