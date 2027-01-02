package queryapi

import (
	"crypto/rand"
	"errors"
	"math/big"
	"net/http"
	"strconv"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
)

var (
	errNoTransaction = &failure{"Neo.ClientError.Transaction.TransactionNotFound", "Unrecognized transaction id. Transaction may have timed out and been rolled back."}
	errOlderBusy     = &failure{errBusy.code, "The requested transaction is being used concurrently by another request."}
	errTerminated    = &failure{"Neo.ClientError.Transaction.Terminated", "The transaction has been terminated. " +
		"Retry your operation in a new transaction, and you should see a successful result. Explicitly terminated by the user. "}
)

// openOlder opens a transaction and runs its first statements.
func (a *api) openOlder(w http.ResponseWriter, r olderRequest) {
	options, wrong := olderOptions(r.Request)
	err := beginOlder(r.session, options)
	if err == nil {
		err = wrong
	}
	if err != nil {
		startOlderAnswer(w, olderStatus(err, http.StatusOK), r.contentType).finish(err, nil)
		return
	}
	id, _ := rand.Int(rand.Reader, big.NewInt(1<<53)) // every client can read such a number
	used := a.olderOpen.add(id.String(), r.PathValue("database"), r.session)
	w.Header().Set("Location", a.olderAddress(r, used.id))
	a.runInOlder(startOlderAnswer(w, http.StatusCreated, r.contentType), r, used)
}

// olderAddress returns where a transaction is.
func (a *api) olderAddress(r olderRequest, id string) string {
	scheme, host := a.Forwarding.address(r.Request)
	return scheme + "://" + host + "/db/" + r.PathValue("database") + "/tx/" + id
}

// continueOlder runs statements in an open transaction.
func (a *api) continueOlder(w http.ResponseWriter, r olderRequest) {
	if used := a.takeOlder(w, r); used != nil {
		a.runInOlder(startOlderAnswer(w, http.StatusOK, r.contentType), r, used)
	}
}

// takeOlder returns the transaction of a request. It returns nil after it has
// answered a request without one.
func (a *api) takeOlder(w http.ResponseWriter, r olderRequest) *transaction {
	if _, err := strconv.ParseInt(r.PathValue("id"), 10, 64); err != nil {
		refuse(w, http.StatusNotFound)
		return nil
	}
	used, err := a.olderOpen.take(r.Request, r.session.user)
	if r.Method == "DELETE" && err != nil {
		a.olderOpen.terminate(used)
		startOlderAnswer(w, http.StatusOK, r.contentType).finish(nil, nil)
		return nil
	}
	if used == nil {
		err = errNoTransaction
	} else if err != nil {
		err = errOlderBusy
	}
	if err != nil {
		startOlderAnswer(w, http.StatusNotFound, r.contentType).finish(err, nil)
		return nil
	}
	return used
}

func (a *api) runInOlder(out *olderAnswer, r olderRequest, used *transaction) {
	last := appendText([]byte(`,"commit":`), a.olderAddress(r, used.id)+"/commit")
	err := a.runOlder(out, r, used)
	if err != nil {
		a.olderOpen.remove(used)
	} else {
		expires := a.olderOpen.release(used)
		last = appendText(append(last, `,"transaction":{"expires":`...), expires.Format("Mon, 2 Jan 2006 15:04:05 GMT"))
		last = append(last, '}')
	}
	out.finish(err, last)
}

func (a *api) runOlder(out *olderAnswer, r olderRequest, used *transaction) error {
	err := out.runAll(r.body, func(statement olderStatement) error {
		_, err := out.run(used.session, statement, map[string]any{})
		return err
	})
	if err != nil && a.olderOpen.wasTerminated(used) {
		return errTerminated
	}
	return err
}

// commitOpenOlder runs the last statements of a transaction.
func (a *api) commitOpenOlder(w http.ResponseWriter, r olderRequest) {
	used := a.takeOlder(w, r)
	if used == nil {
		return
	}
	out := startOlderAnswer(w, http.StatusOK, r.contentType)
	err := a.runOlder(out, r, used)
	var bookmark string
	if err == nil {
		bookmark, err = used.session.commit()
	}
	a.olderOpen.remove(used)
	last := appendText([]byte(`,"commit":`), a.olderAddress(r, used.id)+"/commit")
	out.finish(err, lastBookmark(last, bookmark))
}

func (a *api) rollBackOlder(w http.ResponseWriter, r olderRequest) {
	used := a.takeOlder(w, r)
	if used == nil {
		return
	}
	err := used.session.ask(bolt.MessageRollback)
	a.olderOpen.remove(used)
	if refused := new(failure); !errors.As(err, &refused) {
		err = nil // the session has ended, and the transaction with it
	}
	startOlderAnswer(w, http.StatusOK, r.contentType).finish(err, nil)
}
