package boltserver

import (
	"errors"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

var (
	errWrongCredentials = errors.New("The client is unauthorized due to authentication failure.")
	errTooManyLogins    = errors.New("The client has provided incorrect authentication details too many times in a row.")
)

// loginLimit refuses the logins of a user for a time after too many wrong
// passwords in a row, see cypher.LoginLimit. After that time, one more wrong
// password is enough. The zero value is ready.
type loginLimit struct {
	mu     sync.Mutex
	failed map[string]failedLogins
	now    func() time.Time // nil for time.Now
}

type failedLogins struct {
	count int
	last  time.Time
}

// check runs verify, which can be slow, unless the user is locked.
func (l *loginLimit) check(user string, verify func() bool) error {
	if l.locked(user) {
		return errTooManyLogins
	}
	correct := verify()
	l.mu.Lock()
	defer l.mu.Unlock()
	// Others can have failed meanwhile: many guesses at once must not pass.
	if l.lockedLocked(user) {
		return errTooManyLogins
	}
	if correct {
		delete(l.failed, user)
		return nil
	}
	if l.failed == nil {
		l.failed = map[string]failedLogins{}
	}
	l.failed[user] = failedLogins{l.failed[user].count + 1, l.time()}
	return errWrongCredentials
}

func (l *loginLimit) locked(user string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lockedLocked(user)
}

func (l *loginLimit) lockedLocked(user string) bool {
	failures, lock := cypher.LoginLimit()
	failed := l.failed[user]
	return failures > 0 && failed.count >= failures && l.time().Before(failed.last.Add(lock))
}

func (l *loginLimit) time() time.Time {
	if l.now != nil {
		return l.now()
	}
	return time.Now()
}
