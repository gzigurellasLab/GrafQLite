package db

import (
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

func locks(shared bool, kind lockKind, ids ...uint64) []wantedLock {
	wanted := make([]wantedLock, len(ids))
	for i, id := range ids {
		wanted[i] = wantedLock{lockKey{kind, id}, shared}
	}
	return wanted
}

func TestLocksOfChanges(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, `CREATE (a:N {i: 0})-[:R {i: 0}]->(b:N {i: 1})-[:R {i: 1}]->(c:N {i: 2})`)
	for query, want := range map[string][]wantedLock{
		`MATCH (n) SET n.i = n.i`:             nil,
		`MATCH (n {i: 1}) SET n.x = 1`:        locks(false, nodeLock, 1),
		`MATCH ()-[r {i: 1}]->() SET r.x = 1`: locks(false, relationshipLock, 1),
		`CREATE (:N)`:                         locks(false, nodeLock, 3),
		`MATCH (a {i: 0}), (c {i: 2}) CREATE (a)-[:R]->(c), (c)-[:R]->(:N)`: slices.Concat(locks(false, nodeLock, 3),
			locks(false, relationshipLock, 2), locks(true, relationshipsLock, 0, 2), locks(false, relationshipLock, 3), locks(true, relationshipsLock, 2)),
		`MATCH (n {i: 0}) DETACH DELETE n`: slices.Concat(locks(false, nodeLock, 0), locks(false, relationshipsLock, 0),
			locks(false, relationshipLock, 0), locks(true, relationshipsLock, 0, 1)),
	} {
		transaction := d.BeginWorking()
		parsed, err := cypher.Parse(query)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cypher.ExecParams(transaction.Work, parsed, nil); err != nil {
			t.Fatal(err)
		}
		if got := locksOf(transaction.Before, transaction.Work); !slices.Equal(got, want) {
			t.Errorf("%s locks\n%v, want\n%v", query, got, want)
		}
	}
}

func TestWriteLocks(t *testing.T) {
	table := newWriteLocks()
	short := lockWait{timeout: time.Millisecond}
	take := func(owner uint64, wanted []wantedLock, free bool) {
		t.Helper()
		err := table.acquire(owner, "", wanted, short)
		if timeout := new(LockAcquisitionTimeoutError); free != (err == nil) || !free && !errors.As(err, &timeout) {
			t.Fatalf("transaction %d takes %v: %v, want free %v", owner, wanted, err, free)
		}
	}
	take(1, nil, true)
	take(1, locks(false, nodeLock, 7), true)
	take(1, locks(false, nodeLock, 7), true) // again
	take(2, locks(false, nodeLock, 7), false)
	take(2, locks(false, nodeLock, 8, 7), false)
	take(3, locks(false, nodeLock, 8), true) // 2 has not kept a part
	take(2, locks(false, relationshipLock, 7), true)
	// Several transactions share a lock.
	take(1, locks(true, relationshipsLock, 9), true)
	take(2, locks(true, relationshipsLock, 9), true)
	take(1, locks(false, relationshipsLock, 9), false)
	table.release(2)
	take(1, locks(false, relationshipsLock, 9), true)
	take(1, locks(true, relationshipsLock, 9), true)
	take(2, locks(true, relationshipsLock, 9), false) // still exclusive
	table.release(1)
	take(2, locks(false, nodeLock, 7), true)
	table.release(2)
	table.release(3)
	table.release(4) // holds nothing
	if len(table.holders)+len(table.held)+len(table.waiting)+len(table.transactionIDs) != 0 {
		t.Fatalf("left after the release: %+v", table)
	}
}

func TestLockWaitEnds(t *testing.T) {
	table := newWriteLocks()
	_ = table.acquire(1, "", locks(false, nodeLock, 1), lockWait{})
	stopped := errors.New("stopped")
	if err := table.acquire(2, "", locks(false, nodeLock, 1), lockWait{stop: func() error { return stopped }}); err != stopped {
		t.Fatalf("stopped wait = %v", err)
	}
	done := make(chan error)
	go func() { done <- table.acquire(2, "", locks(false, nodeLock, 1), lockWait{}) }()
	time.Sleep(20 * time.Millisecond)
	table.release(1)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A transaction that would wait for itself gets an error at once. The others
// go on.
func TestDeadlockIsFound(t *testing.T) {
	table := newWriteLocks()
	for owner := uint64(1); owner <= 3; owner++ {
		_ = table.acquire(owner, "", locks(false, nodeLock, owner), lockWait{})
	}
	done := make(chan error, 2)
	go func() { done <- table.acquire(1, "", locks(false, nodeLock, 2), lockWait{}) }()
	go func() { done <- table.acquire(2, "", locks(false, nodeLock, 3), lockWait{}) }()
	for waiting := 0; waiting != 2; time.Sleep(time.Millisecond) {
		table.mu.Lock()
		waiting = len(table.waiting)
		table.mu.Unlock()
	}
	err := table.acquire(3, "", locks(false, nodeLock, 1), lockWait{})
	if deadlock := new(DeadlockError); !errors.As(err, &deadlock) || !deadlock.IsRetriableTransient() || deadlock.GQLStatus().Code != "50N05" ||
		err.Error() != "The transaction can't acquire EXCLUSIVE NODE(1) because holders of that lock are waiting for the transaction." {
		t.Fatalf("third transaction: %v", err)
	}
	table.release(3)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	table.release(2)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyEndsWaitForLock(t *testing.T) {
	d := openTestDB(t)
	mustQuery(t, d, `CREATE (:N)`)
	holder := d.BeginWorking()
	if _, err := holder.Work.AddNode(nil, nil); err != nil {
		t.Fatal(err)
	}
	_ = holder.Work.SetNodeProp(0, "x", int64(1))
	if err := d.LockWorkingTxnWrites(holder, nil); err != nil {
		t.Fatal(err)
	}
	done := make(chan error)
	go func() {
		_, err := d.Query(`UNWIND [1] AS x CALL (x) { MATCH (n:N) SET n.x = x } IN TRANSACTIONS`)
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := d.SetReadOnly(true); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("waiting query: %v", err)
	}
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
	if err := database.LockWorkingTxnWrites(nil, nil); err != nil {
		t.Fatalf("nil working transaction lock request: %v", err)
	}
	if err := database.LockWorkingTxnWrites(&WorkingTxn{}, nil); err != nil {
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
	if err := database.LockWorkingTxnWrites(holder, nil); err != nil {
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
	if err := database.LockWorkingTxnWrites(holder, nil); err != nil {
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
	if err := database.LockWorkingTxnWrites(holder, nil); err != nil {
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
	if err := database.LockWorkingTxnWrites(holder, nil); err != nil {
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
