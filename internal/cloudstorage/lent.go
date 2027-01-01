package cloudstorage

import (
	"sync"
	"time"
)

// lent keeps credentials that a service gave for some time.
type lent[T comparable] struct {
	sync.Mutex
	value   T
	expires time.Time
}

// get returns the credentials and asks for new ones a minute before they end.
// If there are none, it does not ask again for a minute.
func (l *lent[T]) get(ask func() (T, time.Time, error)) (T, error) {
	l.Lock()
	defer l.Unlock()
	now := time.Now()
	if now.Before(l.expires) {
		return l.value, nil
	}
	var none T
	value, expires, err := ask()
	if err != nil {
		return none, err
	}
	l.value, l.expires = value, expires.Add(-time.Minute)
	if value == none {
		l.expires = now.Add(time.Minute)
	}
	return value, nil
}

func (l *lent[T]) forget() {
	l.Lock()
	defer l.Unlock()
	l.expires = time.Time{}
}
