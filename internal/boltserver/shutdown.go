package boltserver

import (
	"sync"
	"time"
)

// rest tells whether a connection waits for its client and has no transaction,
// so that the server can close it at any time.
type rest struct {
	mu            sync.Mutex
	resting, over bool
}

// begin notes that the connection waits for the next message. It returns false
// if the connection has to end.
func (r *rest) begin(s *Server, idle bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if idle && s.stopping.Load() {
		return false
	}
	r.resting = idle
	return true
}

// end notes that a message is there. It returns false if the connection was
// closed before.
func (r *rest) end() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resting = false
	return !r.over
}

// Shutdown ends all connections. A connection with a transaction can first end
// that transaction, but not after the limit. The caller closes the listeners.
func (s *Server) Shutdown(limit time.Duration) {
	s.stopping.Store(true)
	deadline := time.Now().Add(limit)
	for s.closeConnections(func(cs *connState) bool { return cs.rest.resting }) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// Queries notice that they are terminated, and then their connections end.
	for deadline = time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if s.closeConnections(func(*connState) bool { return true }) == 0 {
			return
		}
	}
}

// closeConnections closes some connections, and returns how many there were
// before, with the others.
func (s *Server) closeConnections(which func(*connState) bool) int {
	s.connectionsMu.RLock()
	all := make([]*connState, 0, len(s.connectionStates))
	for _, cs := range s.connectionStates {
		all = append(all, cs)
	}
	s.connectionsMu.RUnlock()
	for _, cs := range all {
		cs.rest.mu.Lock()
		if which(cs) && !cs.rest.over {
			cs.rest.over = true
			cs.terminate()
		}
		cs.rest.mu.Unlock()
	}
	return len(all)
}

// terminate stops the query of a connection, and closes it.
func (cs *connState) terminate() {
	cs.terminated.Store(true)
	if cancel := cs.queryCancel.Load(); cancel != nil {
		cancel.Store(true)
	}
	if remoteTransaction := cs.remoteTxCancel.Load(); remoteTransaction != nil {
		remoteTransaction.transaction.CancelQuery()
	}
	if cs.netConn != nil {
		_ = cs.netConn.Close()
	}
}
