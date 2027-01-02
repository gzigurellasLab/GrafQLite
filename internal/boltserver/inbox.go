package boltserver

import (
	"bufio"
	"sync"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
)

const (
	maxWaitingBytes    = 16 << 20
	maxWaitingMessages = 512
)

// inbox has the messages of a client that wait for the one before them. The
// server reads them while a query runs, because a RESET, a GOODBYE or the end
// of the connection must stop it.
type inbox struct {
	mu      sync.Mutex
	changed *sync.Cond
	waiting [][]byte
	bytes   int
	closed  bool
	idle    bool // the server waits for a message
	large   bool // the client may send large messages
	// interrupts counts the waiting messages that stop those before them, and
	// the end of the connection.
	interrupts atomic.Int32
	received   *atomic.Int64 // counts the messages, or nil
}

func newInbox() *inbox {
	box := &inbox{}
	box.changed = sync.NewCond(&box.mu)
	return box
}

// interrupted tells whether the server must no longer work on the messages
// before a RESET.
func (b *inbox) interrupted() bool { return b != nil && b.interrupts.Load() != 0 }

// read adds the messages of the client until it leaves or the inbox is closed.
func (b *inbox) read(r *bufio.Reader) {
	defer b.close()
	for {
		message, err := bolt.ReadMessageFrom(r, b.takesLarge)
		if err != nil || isMessage(message, msgGoodbye) {
			b.interrupts.Add(1)
			return
		}
		if len(message) == 0 {
			continue // keeps the connection open
		}
		if b.received != nil {
			b.received.Add(1)
		}
		if isMessage(message, msgReset) {
			b.interrupts.Add(1)
		}
		if !b.add(message) {
			return
		}
	}
}

func isMessage(message []byte, tag byte) bool {
	return len(message) >= 2 && message[0]>>4 == 0xB && message[1] == tag
}

// add waits for room, and returns false if the inbox is closed.
func (b *inbox) add(message []byte) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.closed && (b.bytes > maxWaitingBytes || len(b.waiting) >= maxWaitingMessages) {
		b.changed.Wait()
	}
	if b.closed {
		return false
	}
	b.waiting = append(b.waiting, message)
	b.bytes += len(message)
	b.changed.Broadcast()
	return true
}

// next waits for the next message, and returns nil at the end.
func (b *inbox) next() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.closed && len(b.waiting) == 0 {
		b.idle = true
		b.changed.Broadcast()
		b.changed.Wait()
	}
	b.idle = false
	if len(b.waiting) == 0 {
		return nil
	}
	message := b.waiting[0]
	b.waiting[0] = nil
	b.waiting = b.waiting[1:]
	b.bytes -= len(message)
	b.changed.Broadcast()
	return message
}

// allowLarge tells whether the client may send large messages, which those do
// that are logged in.
func (b *inbox) allowLarge(allowed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.large = allowed
}

// takesLarge tells whether the client may send a large message after those that
// wait. One of them can be its login.
func (b *inbox) takesLarge() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for !b.large && !b.closed && (len(b.waiting) != 0 || !b.idle) {
		b.changed.Wait()
	}
	return b.large
}

func (b *inbox) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	b.changed.Broadcast()
}
