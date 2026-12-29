package db

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestEntityWriteLocksTimeoutAndWakeup(t *testing.T) {
	locks := newEntityWriteLocks()
	if waited, err := locks.acquire(99, nil, time.Millisecond); err != nil || waited {
		t.Fatalf("empty lock acquisition = waited %v, err %v", waited, err)
	}
	if waited, err := locks.acquire(1, []string{"node:7"}, time.Second); err != nil || waited {
		t.Fatalf("initial lock acquisition = waited %v, err %v", waited, err)
	}
	if waited, err := locks.acquire(1, []string{"node:7"}, time.Second); err != nil || waited {
		t.Fatalf("reentrant lock acquisition = waited %v, err %v", waited, err)
	}
	if _, err := locks.acquire(3, []string{"node:7"}, 0); err == nil {
		t.Fatal("zero-timeout lock acquisition unexpectedly succeeded")
	}
	if _, err := locks.acquire(2, []string{"node:7"}, 5*time.Millisecond); err == nil {
		t.Fatal("contended lock acquisition unexpectedly succeeded")
	} else {
		var timeout *LockAcquisitionTimeoutError
		if !errors.As(err, &timeout) {
			t.Fatalf("contended lock error = %T %v, want LockAcquisitionTimeoutError", err, err)
		}
	}
	locks.release(1)
	if waited, err := locks.acquire(2, []string{"node:7"}, time.Second); err != nil || waited {
		t.Fatalf("lock after release = waited %v, err %v", waited, err)
	}
	locks.release(2)
	locks.release(3) // Releasing an owner with no lock set is a no-op.
}

func TestEntityWriteLocksWakeWaiterForFreshSnapshot(t *testing.T) {
	locks := newEntityWriteLocks()
	if _, err := locks.acquire(1, []string{"node:9"}, time.Second); err != nil {
		t.Fatal(err)
	}
	result := make(chan struct {
		waited bool
		err    error
	}, 1)
	go func() {
		waited, err := locks.acquire(2, []string{"node:9"}, time.Second)
		result <- struct {
			waited bool
			err    error
		}{waited, err}
	}()
	time.Sleep(10 * time.Millisecond)
	locks.release(1)
	select {
	case outcome := <-result:
		if outcome.err != nil || !outcome.waited {
			t.Fatalf("waiter result = waited %v, err %v; want snapshot refresh", outcome.waited, outcome.err)
		}
	case <-time.After(time.Second):
		t.Fatal("write-lock waiter did not wake after release")
	}
	locks.release(2)
}

func TestWriteLockErrorsAreRetryableTransient(t *testing.T) {
	timeout := &LockAcquisitionTimeoutError{Timeout: 25 * time.Millisecond}
	if got := timeout.Error(); got != "The transaction has not acquired all locks within the configured timeout of 25ms." {
		t.Fatalf("timeout message = %q", got)
	}
	if !timeout.IsRetriableTransient() {
		t.Fatal("lock timeout is not classified transient")
	}
	snapshotChanged := &lockSnapshotChangedError{}
	if snapshotChanged.Error() == "" || !snapshotChanged.IsRetriableTransient() {
		t.Fatal("snapshot-changed error is not a retryable transient")
	}
}

func TestTransactionalBatchRetriesAgainstSnapshotAfterLockWait(t *testing.T) {
	setting := "db.lock.acquisition.timeout"
	configGraph := graph.New()
	setSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '100ms')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(configGraph, setSetting, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		resetSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '')`)
		if err != nil {
			t.Errorf("parse lock timeout reset: %v", err)
		} else if _, err := cypher.ExecParams(configGraph, resetSetting, nil); err != nil {
			t.Errorf("reset lock acquisition timeout: %v", err)
		}
	})
	database, err := Open(filepath.Join(t.TempDir(), "lock-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.LockWorkingTxnWrites(nil); err != nil {
		t.Fatalf("nil working transaction lock request: %v", err)
	}
	if err := database.LockWorkingTxnWrites(&WorkingTxn{}); err != nil {
		t.Fatalf("unowned working transaction lock request: %v", err)
	}
	if _, err := database.Query(`CREATE (:LockRetry {value: 0})`); err != nil {
		t.Fatal(err)
	}

	holder := database.BeginWorking()
	query, err := cypher.Parse(`MATCH (n:LockRetry) SET n.value = 10`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(holder.Work, query, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.LockWorkingTxnWrites(holder); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := database.Query(`UNWIND [1] AS x CALL (x) { MATCH (n:LockRetry) SET n.value = n.value + x } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 2 SECONDS RETURN x`)
		done <- err
	}()
	// Let the batch reach the conflicting write lock before publishing the
	// holder's value. Its retry must see 10 and write 11, not replay a stale 0.
	time.Sleep(350 * time.Millisecond)
	if err := database.CommitWorking(holder); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("transactional subquery failed after lock release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("transactional subquery did not finish after lock release")
	}

	result, err := database.Query(`MATCH (n:LockRetry) RETURN n.value`)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0][0]; got != int64(11) {
		t.Fatalf("lock retry wrote stale value: got %v, want 11 (setting %s)", got, setting)
	}
}

func TestSingleFileTransactionalBatchRetryPersistsAfterReopen(t *testing.T) {
	configGraph := graph.New()
	setSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '100ms')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(configGraph, setSetting, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		resetSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '')`)
		if err != nil {
			t.Errorf("parse lock timeout reset: %v", err)
		} else if _, err := cypher.ExecParams(configGraph, resetSetting, nil); err != nil {
			t.Errorf("reset lock acquisition timeout: %v", err)
		}
	})

	path := filepath.Join(t.TempDir(), "single-file-lock-retry.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if database != nil {
			_ = database.Close()
		}
	}()
	if _, err := database.Query(`CREATE (:SingleFileLockRetry {value: 0})`); err != nil {
		t.Fatal(err)
	}
	holder := database.BeginWorking()
	query, err := cypher.Parse(`MATCH (n:SingleFileLockRetry) SET n.value = 10`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(holder.Work, query, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.LockWorkingTxnWrites(holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := database.Query(`UNWIND [1] AS x CALL (x) { MATCH (n:SingleFileLockRetry) SET n.value = n.value + x } IN TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 2 SECONDS RETURN x`)
		done <- err
	}()
	// Ensure the first commit attempt encounters the held entity lock so the
	// retry must refresh its snapshot after the holder's value becomes durable.
	time.Sleep(350 * time.Millisecond)
	if err := database.CommitWorking(holder); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("single-file retry failed after lock release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("single-file retry did not finish after lock release")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database = nil

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after retried batch: %v", err)
	}
	result, err := database.Query(`MATCH (n:SingleFileLockRetry) RETURN n.value`)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != int64(11) {
		t.Fatalf("single-file retried batch value after reopen = %#v, err=%v; want 11", result.Rows, err)
	}
}

func TestSingleFileConcurrentTransactionalBatchesRetryAfterLockWait(t *testing.T) {
	configGraph := graph.New()
	setSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '100ms')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(configGraph, setSetting, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		resetSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '')`)
		if err != nil {
			t.Errorf("parse lock timeout reset: %v", err)
		} else if _, err := cypher.ExecParams(configGraph, resetSetting, nil); err != nil {
			t.Errorf("reset lock acquisition timeout: %v", err)
		}
	})

	path := filepath.Join(t.TempDir(), "single-file-concurrent-lock-retry.gqlite")
	database, err := OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if database != nil {
			_ = database.Close()
		}
	}()
	if _, err := database.Query(`CREATE (:SingleFileConcurrentLockRetry {value: 0})`); err != nil {
		t.Fatal(err)
	}
	holder := database.BeginWorking()
	query, err := cypher.Parse(`MATCH (n:SingleFileConcurrentLockRetry) SET n.value = 10`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(holder.Work, query, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.LockWorkingTxnWrites(holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := database.Query(`UNWIND [1, 2] AS x CALL (x) { MATCH (n:SingleFileConcurrentLockRetry) SET n.value = n.value + x } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 2 SECONDS RETURN x`)
		done <- err
	}()
	time.Sleep(350 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("concurrent single-file batches completed before lock release: %v", err)
	default:
	}
	if err := database.CommitWorking(holder); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("concurrent single-file batches failed after lock release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent single-file batches did not finish after lock release")
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database = nil

	database, err = OpenSingleFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after concurrent retry: %v", err)
	}
	result, err := database.Query(`MATCH (n:SingleFileConcurrentLockRetry) RETURN n.value`)
	if err != nil || len(result.Rows) != 1 || result.Rows[0][0] != int64(13) {
		t.Fatalf("single-file value after concurrent retries = %#v, err=%v; want 13", result.Rows, err)
	}
}

func TestConcurrentTransactionalBatchRetriesAgainstSnapshotAfterLockWait(t *testing.T) {
	configGraph := graph.New()
	setSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '100ms')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(configGraph, setSetting, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		resetSetting, err := cypher.Parse(`CALL dbms.setConfigValue('db.lock.acquisition.timeout', '')`)
		if err != nil {
			t.Errorf("parse lock timeout reset: %v", err)
		} else if _, err := cypher.ExecParams(configGraph, resetSetting, nil); err != nil {
			t.Errorf("reset lock acquisition timeout: %v", err)
		}
	})
	database, err := Open(filepath.Join(t.TempDir(), "concurrent-lock-retry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:ConcurrentLockRetry {value: 0})`); err != nil {
		t.Fatal(err)
	}
	holder := database.BeginWorking()
	query, err := cypher.Parse(`MATCH (n:ConcurrentLockRetry) SET n.value = 10`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cypher.ExecParams(holder.Work, query, nil); err != nil {
		t.Fatal(err)
	}
	if err := database.LockWorkingTxnWrites(holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := database.Query(`UNWIND [1, 2] AS x CALL (x) { MATCH (n:ConcurrentLockRetry) SET n.value = n.value + x } IN 2 CONCURRENT TRANSACTIONS OF 1 ROW ON ERROR RETRY FOR 2 SECONDS RETURN x`)
		done <- err
	}()
	time.Sleep(350 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("concurrent subquery completed while the lock holder was uncommitted: %v", err)
	default:
	}
	if err := database.CommitWorking(holder); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("concurrent transactional subquery failed after lock release: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent transactional subquery did not finish after lock release")
	}
	result, err := database.Query(`MATCH (n:ConcurrentLockRetry) RETURN n.value`)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Rows[0][0]; got != int64(13) {
		t.Fatalf("concurrent lock retries lost an increment: got %v, want 13", got)
	}
}
