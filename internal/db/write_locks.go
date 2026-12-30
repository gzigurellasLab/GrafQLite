package db

import (
	"fmt"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

var writeLockOwnerSequence atomic.Uint64

func newWriteLockOwner() uint64 { return writeLockOwnerSequence.Add(1) }

// NextTransactionNumber returns a number that no other transaction of this
// process has.
func NextTransactionNumber() uint64 { return newWriteLockOwner() }

// TransactionID returns the ID of a transaction for administrators. Without a
// transaction number, the connection identifies it.
func TransactionID(database, connectionID string, number uint64) string {
	if number != 0 {
		connectionID = strconv.FormatUint(number, 10)
	}
	return database + "-transaction-" + connectionID
}

type entityWriteLocks struct {
	mu             sync.Mutex
	owners         map[string]uint64
	keys           map[uint64]map[string]struct{}
	transactionIDs map[uint64]string
	changed        chan struct{}
}

type writeLockSnapshot struct {
	key           string
	transactionID string
}

func newEntityWriteLocks() *entityWriteLocks {
	return &entityWriteLocks{
		owners:         make(map[string]uint64),
		keys:           make(map[uint64]map[string]struct{}),
		transactionIDs: make(map[uint64]string),
		changed:        make(chan struct{}),
	}
}

// acquire claims a sorted lock set atomically. If the caller had to wait,
// waited is true so the caller can discard its old snapshot and execute again.
func (locks *entityWriteLocks) acquire(owner uint64, keys []string, timeout time.Duration) (waited bool, err error) {
	return locks.acquireForTransaction(owner, keys, timeout, "")
}

func (locks *entityWriteLocks) acquireForTransaction(owner uint64, keys []string, timeout time.Duration, transactionID string) (waited bool, err error) {
	if len(keys) == 0 {
		return false, nil
	}
	keys = append([]string(nil), keys...)
	sort.Strings(keys)
	deadline := time.Now().Add(timeout)
	for {
		locks.mu.Lock()
		blocked := false
		for _, key := range keys {
			if heldBy, exists := locks.owners[key]; exists && heldBy != owner {
				blocked = true
				break
			}
		}
		if !blocked {
			if waited {
				locks.mu.Unlock()
				return true, nil
			}
			held := locks.keys[owner]
			if held == nil {
				held = make(map[string]struct{}, len(keys))
				locks.keys[owner] = held
			}
			for _, key := range keys {
				locks.owners[key] = owner
				held[key] = struct{}{}
			}
			if transactionID != "" {
				locks.transactionIDs[owner] = transactionID
			}
			locks.mu.Unlock()
			return false, nil
		}
		changed := locks.changed
		locks.mu.Unlock()
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, &LockAcquisitionTimeoutError{Timeout: timeout}
		}
		waited = true
		timer := time.NewTimer(remaining)
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
			return false, &LockAcquisitionTimeoutError{Timeout: timeout}
		}
	}
}

func (locks *entityWriteLocks) release(owner uint64) {
	locks.mu.Lock()
	defer locks.mu.Unlock()
	held := locks.keys[owner]
	if len(held) == 0 {
		delete(locks.transactionIDs, owner)
		return
	}
	for key := range held {
		if locks.owners[key] == owner {
			delete(locks.owners, key)
		}
	}
	delete(locks.keys, owner)
	delete(locks.transactionIDs, owner)
	close(locks.changed)
	locks.changed = make(chan struct{})
}

func (locks *entityWriteLocks) snapshot() []writeLockSnapshot {
	locks.mu.Lock()
	defer locks.mu.Unlock()
	rows := make([]writeLockSnapshot, 0, len(locks.owners))
	for key, owner := range locks.owners {
		rows = append(rows, writeLockSnapshot{key: key, transactionID: locks.transactionIDs[owner]})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].key < rows[j].key })
	return rows
}

// LockAcquisitionTimeoutError is a transient failure so CALL ... IN
// TRANSACTIONS ON ERROR RETRY can retry a batch after the conflicting
// transaction releases its lock.
type LockAcquisitionTimeoutError struct{ Timeout time.Duration }

func (e *LockAcquisitionTimeoutError) Error() string {
	return fmt.Sprintf("The transaction has not acquired all locks within the configured timeout of %s.", e.Timeout)
}

func (*LockAcquisitionTimeoutError) IsRetriableTransient() bool { return true }

// lockSnapshotChangedError asks a transactional subquery to rerun against a
// fresh snapshot when a lock became available after the candidate was read.
type lockSnapshotChangedError struct{}

func (*lockSnapshotChangedError) Error() string {
	return "transaction snapshot changed while waiting for a write lock"
}

func (*lockSnapshotChangedError) IsRetriableTransient() bool { return true }
