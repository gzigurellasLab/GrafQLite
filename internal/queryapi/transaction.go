package queryapi

import (
	"bytes"
	"crypto/rand"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
)

var errBusy = &failure{"Neo.ClientError.Transaction.TransactionAccessedConcurrently", "Another request is currently accessing this transaction."}

// transactions has the open transactions of all clients.
type transactions struct {
	idle time.Duration
	mu   sync.Mutex
	byID map[string]*transaction
}

// transaction keeps a session between the requests that use it.
type transaction struct {
	id, database string
	session      *session
	busy         bool // a request uses it
	terminated   bool // by another request
	expires      time.Time
	expiry       *time.Timer
}

// add begins to keep the session of a request, which still uses it.
func (t *transactions) add(id, database string, s *session) *transaction {
	s.kept = true
	added := &transaction{id: id, database: database, session: s, busy: true}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.byID[added.id] = added
	return added
}

// take returns the transaction that a request names, for this request alone. It
// returns nil if the user of the request has none with this name, and errBusy if
// another request uses it.
func (t *transactions) take(r *http.Request, user string) (*transaction, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	found := t.byID[r.PathValue("id")]
	if found == nil || found.session.user != user {
		return nil, nil
	}
	if found.busy {
		return found, errBusy
	}
	found.busy = true
	found.expiry.Stop()
	found.session.follow(r.Context())
	return found, nil
}

// terminate ends a transaction that another request uses.
func (t *transactions) terminate(used *transaction) {
	t.mu.Lock()
	defer t.mu.Unlock()
	used.terminated = true
	t.removeLocked(used)
}

func (t *transactions) wasTerminated(used *transaction) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return used.terminated
}

// release lets other requests use the transaction. It returns when it ends
// without them.
func (t *transactions) release(used *transaction) (expires time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	expires = time.Now().Add(t.idle).UTC()
	if !used.session.unfollow() {
		t.removeLocked(used) // the client is gone
		return expires
	}
	used.busy, used.expires = false, expires
	used.expiry = time.AfterFunc(t.idle, func() { t.expire(used) })
	return expires
}

// expire ends a transaction unless a request has used it meanwhile.
func (t *transactions) expire(idle *transaction) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !idle.busy && !time.Now().Before(idle.expires) {
		t.removeLocked(idle)
	}
}

// remove ends a transaction. The server rolls back what is not committed.
func (t *transactions) remove(ended *transaction) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.removeLocked(ended)
}

func (t *transactions) removeLocked(ended *transaction) {
	delete(t.byID, ended.id)
	ended.session.close()
}

// take returns the transaction of a request.
func (a *api) take(r request) (*transaction, error) {
	id := r.PathValue("id")
	used, err := a.open.take(r.Request, r.session.user)
	if used == nil || !strings.EqualFold(used.database, r.PathValue("database")) {
		if used != nil && err == nil {
			a.open.release(used)
		}
		return nil, &httpError{http.StatusNotFound, failure{invalidRequest, `Transaction with Id: "` + id + `" was not found. ` +
			"It may have timed out and therefore rolled back or the routing header 'neo4j-cluster-affinity' was not provided."}}
	}
	return used, err
}

// release ends the use of a transaction. It returns what a client must know of
// it, as a field.
func (a *api) release(used *transaction) []byte {
	expires := a.open.release(used)
	text := appendText([]byte(`"transaction":{"id":`), used.id)
	text = appendText(append(text, `,"expires":`...), expires.Format(time.RFC3339))
	return append(text, '}')
}

// begin opens a transaction and can run its first statement.
func (a *api) begin(w http.ResponseWriter, r request) {
	work, err := r.body(readWork)
	if err == nil {
		work.options["db"] = r.PathValue("database")
		err = r.session.ask(bolt.MessageBegin, work.options)
	}
	if err != nil {
		writeError(w, r.wanted, err)
		return
	}
	work.options = map[string]any{}
	a.runIn(w, r, a.open.add(rand.Text()[:16], r.PathValue("database"), r.session), work)
}

// continueTransaction runs a statement in an open transaction. Without one it
// only keeps the transaction open.
func (a *api) continueTransaction(w http.ResponseWriter, r request) {
	if used, work, ok := a.takeWithWork(w, r); ok {
		a.runIn(w, r, used, work)
	}
}

func (a *api) takeWithWork(w http.ResponseWriter, r request) (used *transaction, work work, ok bool) {
	used, err := a.take(r)
	if err == nil {
		if work, err = r.body(readStatement); err != nil {
			a.open.release(used)
		}
	}
	if err != nil {
		writeError(w, r.wanted, err)
		return nil, work, false
	}
	work.options = map[string]any{}
	return used, work, true
}

func (a *api) runIn(w http.ResponseWriter, r request, used *transaction, work work) {
	if work.text == "" {
		writeObject(w, http.StatusAccepted, r.wanted, a.release(used))
		return
	}
	r.answer(w, used.session, work, func(_ map[string]any, err error) ([]byte, error) {
		if err != nil {
			a.open.remove(used)
			return nil, err
		}
		return append([]byte{','}, a.release(used)...), nil
	})
}

// commit can run a last statement before.
func (a *api) commit(w http.ResponseWriter, r request) {
	used, work, ok := a.takeWithWork(w, r)
	if !ok {
		return
	}
	commit := func(_ map[string]any, err error) ([]byte, error) {
		var bookmark string
		if err == nil {
			bookmark, err = used.session.commit()
		}
		a.open.remove(used)
		return appendBookmark(nil, bookmark), err
	}
	if work.text != "" {
		r.answer(w, used.session, work, commit)
		return
	}
	bookmark, err := commit(nil, nil)
	if err != nil {
		writeError(w, r.wanted, err)
		return
	}
	writeObject(w, http.StatusAccepted, r.wanted, bytes.TrimPrefix(bookmark, []byte{','}))
}

func (a *api) rollBack(w http.ResponseWriter, r request) {
	used, err := a.take(r)
	if err != nil {
		writeError(w, r.wanted, err)
		return
	}
	_ = used.session.ask(bolt.MessageRollback)
	a.open.remove(used)
	writeObject(w, http.StatusOK, r.wanted, nil)
}

// writeObject answers with the fields of an object.
func writeObject(w http.ResponseWriter, status int, form form, fields []byte) {
	w.Header().Set("Content-Type", form.contentType)
	w.WriteHeader(status)
	_, _ = w.Write(append(append([]byte(form.layout.empty), fields...), form.layout.summaryEnd...))
}
