package db

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func keep(t *testing.T, d *DB, policy string) {
	t.Helper()
	set := `CALL dbms.setConfigValue('db.tx_log.rotation.retention_policy', '%s')`
	mustQuery(t, d, fmt.Sprintf(set, policy))
	t.Cleanup(func() { _, _ = d.Query(fmt.Sprintf(set, "")) })
}

func isScanFailure(t *testing.T, err error) {
	t.Helper()
	var failure *CommandError
	if !errors.As(err, &failure) || failure.Code != "Neo.DatabaseError.ChangeDataCapture.ScanFailure" || failure.GQLStatus().Code != "52N38" {
		t.Errorf("error %v, want a scan failure", err)
	}
}

func TestCheckpointRemovesOldChanges(t *testing.T) {
	d := capturing(t, "FULL")
	keep(t, d, "2 txs")
	first, err := d.CDCEarliestID()
	must(t, err)
	mustQuery(t, d, `CREATE (:Person), (:Person)`)
	inside, err := d.CDCQuery(first, nil)
	must(t, err)
	mustQuery(t, d, `CREATE (:Person)`)
	mustQuery(t, d, `CREATE (:Person)`)
	if rows, err := d.CDCQuery(first, nil); err != nil || len(rows) != 4 {
		t.Fatalf("%d changes before the checkpoint, %v", len(rows), err)
	}
	must(t, d.Checkpoint())

	check := func(d *DB) {
		t.Helper()
		_, err := d.CDCQuery(first, nil)
		isScanFailure(t, err)
		_, err = d.CDCQuery(inside[0][0].(string), nil) // the rest of its transaction is gone
		isScanFailure(t, err)
		earliest, err := d.CDCEarliestID()
		must(t, err)
		if rows, err := d.CDCQuery(earliest, nil); err != nil || len(rows) != 2 {
			t.Errorf("%d changes, %v, want 2", len(rows), err)
		}
	}
	check(d)
	path := d.Path()
	must(t, d.Close())
	reopened, err := OpenSingleFile(path)
	must(t, err)
	defer reopened.Close()
	check(reopened)
}

func TestRetentionPolicies(t *testing.T) {
	now := time.Now()
	batch := func(age time.Duration, size int) storage.ChangeBatch {
		data := fmt.Sprintf(`{"commitTime":%q,"before":"`, now.Add(-age).UTC().Format(time.RFC3339Nano))
		return storage.ChangeBatch{Data: fmt.Appendf(nil, "%s%0*d\"}", data, size-len(data)-2, 0)}
	}
	batches := []storage.ChangeBatch{batch(100*time.Hour, 600), batch(30*time.Hour, 600), batch(5*time.Hour, 600), batch(time.Hour, 600)}
	d := capturing(t, "FULL")
	for policy, want := range map[string]int{
		"": 1, "keep_all": 0, "true": 0, "keep_none": 3, "false": 3, "KEEP_ALL": 0,
		"2 txs": 2, "3 entries": 1, "1k txs": 0, "0 txs": 3,
		"1K size": 2, "1M size": 0, "1 size": 3,
		"10 hours": 2, "4 days": 1, "0 days": 3, "10 days": 0, "4 days 1k": 2, "4 hours 1G": 3,
		"1 files": 0, "9223372036854775807G days": 0, "99999999999999999999 txs": 0, "backup": 0, "backup 2G": 0,
	} {
		keep(t, d, policy)
		if got := d.obsoleteChanges(batches); got != want {
			t.Errorf("%q removes %d changes, want %d", policy, got, want)
		}
	}
	for _, wrong := range []string{"2 years", "2", "days", "2 years 100G", "2 txs 1G", "-1 days", "keep"} {
		if _, err := d.Query(`CALL dbms.setConfigValue('db.tx_log.rotation.retention_policy', '` + wrong + `')`); err == nil {
			t.Errorf("%q accepted", wrong)
		}
	}
}
