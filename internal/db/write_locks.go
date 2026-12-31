package db

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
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

// lockKey names something that a transaction locks until its end.
type lockKey struct {
	kind lockKind
	id   uint64
}

type lockKind uint8

const (
	nodeLock          lockKind = iota // the labels, the properties and the vector of a node
	relationshipLock                  // the properties of a relationship
	relationshipsLock                 // the relationships at a node: shared to add one, exclusive to delete the node
	valueLock                         // values that a constraint allows only once, by their hash
	labelsLock                        // the nodes with the labels of a node that MERGE creates, by their hash
)

func (k lockKey) String() string {
	return [...]string{"NODE", "RELATIONSHIP", "NODE_RELATIONSHIPS", "UNIQUE_VALUES", "LABELS"}[k.kind] + "(" + strconv.FormatUint(k.id, 10) + ")"
}

type wantedLock struct {
	lockKey
	shared bool
}

// writeLocks has the locks of all transactions of a database. The holder of an
// exclusive lock maps to true.
type writeLocks struct {
	mu             sync.Mutex
	holders        map[lockKey]map[uint64]bool
	held           map[uint64][]lockKey
	waiting        map[uint64][]wantedLock // of the transactions that wait
	transactionIDs map[uint64]string
	changed        chan struct{} // closed when a transaction releases its locks
}

func newWriteLocks() *writeLocks {
	return &writeLocks{
		holders:        make(map[lockKey]map[uint64]bool),
		held:           make(map[uint64][]lockKey),
		waiting:        make(map[uint64][]wantedLock),
		transactionIDs: make(map[uint64]string),
		changed:        make(chan struct{}),
	}
}

// blockers returns the transactions that keep owner from a lock.
func (l *writeLocks) blockers(owner uint64, want wantedLock) (blockers []uint64) {
	for holder, exclusive := range l.holders[want.lockKey] {
		if holder != owner && (exclusive || !want.shared) {
			blockers = append(blockers, holder)
		}
	}
	return blockers
}

// waitsFor tells whether one of the transactions waits, directly or not, for
// owner.
func (l *writeLocks) waitsFor(transactions []uint64, owner uint64) bool {
	seen := map[uint64]bool{}
	for len(transactions) != 0 {
		next := transactions[0]
		transactions = transactions[1:]
		if next == owner {
			return true
		}
		if seen[next] {
			continue
		}
		seen[next] = true
		for _, want := range l.waiting[next] {
			transactions = append(transactions, l.blockers(next, want)...)
		}
	}
	return false
}

// lockWait limits how long a transaction waits for locks.
type lockWait struct {
	timeout time.Duration // 0 for no limit
	stop    func() error  // returns an error to end the wait
}

// acquire takes all of the locks together, when no other transaction holds one
// of them. It returns those that the transaction did not have before, and a
// DeadlockError if a holder waits for this transaction.
func (l *writeLocks) acquire(owner uint64, transactionID string, wanted []wantedLock, wait lockWait) (gained []wantedLock, err error) {
	if len(wanted) == 0 {
		return nil, nil
	}
	defer func() {
		l.mu.Lock()
		delete(l.waiting, owner)
		l.mu.Unlock()
	}()
	start := time.Now()
	for {
		gained, changed, err := l.tryAcquire(owner, transactionID, wanted)
		if changed == nil {
			return gained, err
		}
		pause := 10 * time.Millisecond // between two calls of stop
		if wait.timeout > 0 {
			left := wait.timeout - time.Since(start)
			if left <= 0 {
				return nil, &LockAcquisitionTimeoutError{Timeout: wait.timeout}
			}
			pause = min(pause, left)
		}
		if wait.stop != nil {
			if err := wait.stop(); err != nil {
				return nil, err
			}
		}
		timer := time.NewTimer(pause)
		select {
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// tryAcquire returns a channel if the transaction has to wait.
func (l *writeLocks) tryAcquire(owner uint64, transactionID string, wanted []wantedLock) (gained []wantedLock, changed chan struct{}, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, want := range wanted {
		if blockers := l.blockers(owner, want); len(blockers) != 0 {
			l.waiting[owner] = wanted
			if l.waitsFor(blockers, owner) {
				return nil, nil, &DeadlockError{want}
			}
			return nil, l.changed, nil
		}
	}
	if _, known := l.transactionIDs[owner]; !known {
		l.transactionIDs[owner] = transactionID
	}
	for _, want := range wanted {
		holders := l.holders[want.lockKey]
		if holders == nil {
			holders = make(map[uint64]bool, 1)
			l.holders[want.lockKey] = holders
		}
		exclusive, holds := holders[owner]
		if !holds {
			l.held[owner] = append(l.held[owner], want.lockKey)
		}
		if !holds || !exclusive && !want.shared {
			gained = append(gained, want)
		}
		holders[owner] = exclusive || !want.shared
	}
	return gained, nil, nil
}

// idle tells whether no transaction has a lock.
func (l *writeLocks) idle() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.holders) == 0
}

// release gives back all locks of a transaction.
func (l *writeLocks) release(owner uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.transactionIDs, owner)
	if len(l.held[owner]) == 0 {
		return
	}
	for _, key := range l.held[owner] {
		if delete(l.holders[key], owner); len(l.holders[key]) == 0 {
			delete(l.holders, key)
		}
	}
	delete(l.held, owner)
	close(l.changed)
	l.changed = make(chan struct{})
}

// list returns the locks on nodes and relationships in the columns of
// db.listLocks(): of one transaction, or of all without an ID.
func (l *writeLocks) list(transactionID string) [][]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var keys []lockKey
	for key := range l.holders {
		if key.kind == nodeLock || key.kind == relationshipLock {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b lockKey) int { return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.id, b.id)) })
	rows := [][]any{}
	for _, key := range keys {
		for holder := range l.holders[key] { // one, as these locks are exclusive
			if id := l.transactionIDs[holder]; transactionID == "" || id == transactionID {
				name, _, _ := strings.Cut(key.String(), "(")
				rows = append(rows, []any{"EXCLUSIVE", name, int64(key.id), id})
			}
		}
	}
	return rows
}

// lockRules tells what a write locks besides the elements that it changes.
type lockRules struct {
	unique []uniqueRule
	merge  bool // the query contains MERGE
	// labels lets only one query at a time create nodes with the same labels
	// in a MERGE, although Neo4j needs a constraint for that.
	labels bool
}

// uniqueRule names properties whose values only one element of a label or type
// can have.
type uniqueRule struct {
	relationships bool
	token         string
	properties    []string
	hash          uint64 // of the other fields
}

var lockHash = maphash.MakeSeed()

func newUniqueRule(relationships bool, token string, properties []string) uniqueRule {
	return uniqueRule{relationships, token, properties, maphash.String(lockHash, fmt.Sprintf("%t%q%q", relationships, token, properties))}
}

// uniqueRules returns the rules of the constraints and the graph type. The
// caller holds constraintsMu.
func (d *DB) uniqueRules() (rules []uniqueRule) {
	for _, c := range d.constraints {
		if kind := c.commandKind(); kind == "UNIQUE" || kind == "KEY" {
			rules = append(rules, newUniqueRule(c.onRelationships(), c.Label, constraintProperties(c)))
		}
	}
	for i, elements := range [][]graphTypeElement{d.graphType.Nodes, d.graphType.Relationships} {
		for _, element := range elements {
			for _, property := range element.Properties {
				if property.Unique || property.Key {
					rules = append(rules, newUniqueRule(i == 1, element.Name, []string{property.Name}))
				}
			}
		}
	}
	for _, c := range d.graphType.Constraints {
		if c.Unique || c.Key {
			rules = append(rules, newUniqueRule(c.EntityType == "RELATIONSHIP", c.Element, c.Properties))
		}
	}
	return rules
}

// lock returns the lock on the values of an element.
func (r uniqueRule) lock(relationship bool, tokens []string, properties graph.Properties) (lockKey, bool) {
	if relationship != r.relationships || !slices.Contains(tokens, r.token) {
		return lockKey{}, false
	}
	key, complete := uniqueKey(properties, r.properties, true)
	return lockKey{valueLock, r.hash ^ maphash.String(lockHash, key)}, complete
}

// locksOf returns the locks that a transaction needs for the writes between two
// versions of the graph. A write that keeps the old value locks as well: it is a
// way to lock an element before reading it.
func locksOf(before, after *graph.Graph, rules lockRules) []wantedLock {
	var wanted []wantedLock
	want := func(kind lockKind, id uint64, shared bool) {
		wanted = append(wanted, wantedLock{lockKey{kind, id}, shared})
	}
	// A write needs both the values that it gives up and those that it takes.
	values := func(relationship bool, oldTokens []string, old graph.Properties, newTokens []string, new graph.Properties) {
		for _, rule := range rules.unique {
			was, had := rule.lock(relationship, oldTokens, old)
			is, has := rule.lock(relationship, newTokens, new)
			if had == has && was == is {
				continue
			}
			if had {
				want(valueLock, was.id, false)
			}
			if has {
				want(valueLock, is.id, false)
			}
		}
	}
	nodes, relationships, vectors, known := graph.ChangedElements(before, after)
	if !known {
		nodes = append(before.AllNodeIDs(), after.AllNodeIDs()...)
		relationships = append(before.AllRelIDs(), after.AllRelIDs()...)
	}
	for _, id := range vectors {
		want(nodeLock, id, false)
	}
	none := &graph.Node{}
	for _, id := range nodes {
		old, new := before.Node(id), after.Node(id)
		if old == nil && new == nil || !known && sameElement(old, new) {
			continue
		}
		want(nodeLock, id, false)
		if new == nil {
			want(relationshipsLock, id, false)
		}
		if old == nil && rules.labels {
			labels := slices.Sorted(slices.Values(new.Labels))
			want(labelsLock, maphash.String(lockHash, fmt.Sprintf("%q", labels)), false)
		}
		was, is := cmp.Or(old, none), cmp.Or(new, none)
		values(false, was.Labels, was.Props, is.Labels, is.Props)
	}
	for _, id := range relationships {
		old, new := before.Rel(id), after.Rel(id)
		if old == nil && new == nil || !known && sameElement(old, new) {
			continue
		}
		want(relationshipLock, id, false)
		if old == nil || new == nil {
			ends := cmp.Or(old, new)
			for _, end := range []uint64{ends.Start, ends.End} {
				if before.Node(end) != nil {
					want(relationshipsLock, end, !rules.merge || old != nil)
				}
			}
		}
		if len(rules.unique) != 0 {
			var was, is graph.Relationship
			if old != nil {
				was = *old
			}
			if new != nil {
				is = *new
			}
			values(true, []string{was.Type}, was.Props, []string{is.Type}, is.Props)
		}
	}
	return wanted
}

func sameElement[T any](a, b *T) bool {
	return a == b || a != nil && b != nil && reflect.DeepEqual(a, b)
}

// waitForLocks returns the limits of a query that waits for locks: the setting
// db.lock.acquisition.timeout, and the end of the query.
func waitForLocks(params cypher.Params) lockWait {
	cancellation, _ := params["__gql.cancel"].(cypher.Cancellation)
	return lockWait{timeout: cypher.LockAcquisitionTimeout(), stop: func() error {
		if cancellation != nil && cancellation.IsCancelled() {
			return cypher.ErrQueryTerminated
		}
		return nil
	}}
}

// waitWithAccess is waitForLocks for a query that holds accessMu. The wait
// ends when a command such as SetReadOnly needs accessMu for itself: the holder
// of the lock could not commit any more, and all three would wait forever.
func (d *DB) waitWithAccess(params cypher.Params) lockWait {
	wait := waitForLocks(params)
	stop := wait.stop
	wait.stop = func() error {
		if !d.accessMu.TryRLock() {
			return fmt.Errorf("a command changes the access to the database: %w", storage.ErrConflict)
		}
		d.accessMu.RUnlock()
		return stop()
	}
	return wait
}

// DeadlockError ends a transaction that would wait for a lock forever, because
// its holder waits for this transaction.
type DeadlockError struct{ wanted wantedLock }

func (e *DeadlockError) Error() string {
	mode := "EXCLUSIVE"
	if e.wanted.shared {
		mode = "SHARED"
	}
	return fmt.Sprintf("The transaction can't acquire %s %s because holders of that lock are waiting for the transaction.", mode, e.wanted.lockKey)
}

func (*DeadlockError) GQLStatus() *gqlstatus.Status { return gqlstatus.New("50N05") }

func (*DeadlockError) IsRetriableTransient() bool { return true }

// LockAcquisitionTimeoutError is a transient failure so CALL ... IN
// TRANSACTIONS ON ERROR RETRY can retry a batch after the conflicting
// transaction releases its lock.
type LockAcquisitionTimeoutError struct{ Timeout time.Duration }

func (e *LockAcquisitionTimeoutError) Error() string {
	return fmt.Sprintf("The transaction has not acquired all locks within the configured timeout of %s.", e.Timeout)
}

func (*LockAcquisitionTimeoutError) IsRetriableTransient() bool { return true }
