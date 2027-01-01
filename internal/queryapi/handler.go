// Package queryapi serves the Query API of Neo4j: Cypher statements over HTTP
// with JSON. Each request is a client of the Bolt server, so its login and its
// privileges are the same.
package queryapi

import (
	"cmp"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
)

const (
	invalidRequest   = "Neo.ClientError.Request.Invalid"
	databaseNotFound = "Neo.ClientError.Database.DatabaseNotFound"
	invalidFormat    = "Neo.ClientError.Request.InvalidFormat"
	unauthorized     = "Neo.ClientError.Security.Unauthorized"
	jsonType         = "application/json"
	typedType        = "application/vnd.neo4j.query"
)

// Connector opens a connection with the server for a client.
type Connector func(client, server net.Addr) *boltserver.Connection

// Config has what the API needs to know of its server.
type Config struct {
	Connect Connector
	// Idle and OlderIdle are the times after which a transaction of the Query
	// API, and of the API before it, ends without requests.
	Idle, OlderIdle time.Duration
	// BoltAddress is where drivers reach the server. Without a host, they use
	// the one that the client has used.
	BoltAddress string
	InCluster   bool
	Forwarding  Forwarding
	AllowOrigin string // the web site whose pages can use the answers, or * if empty
	// Without these two, only the addresses of the server are left.
	WithoutQueryAPI, WithoutOlderAPI bool
}

type api struct {
	Config
	mux             *http.ServeMux
	open, olderOpen transactions
}

// New returns the handler of the requests.
func New(config Config) http.Handler {
	a := &api{Config: config, mux: http.NewServeMux(), open: transactions{idle: config.Idle, byID: map[string]*transaction{}}, olderOpen: transactions{idle: config.OlderIdle, byID: map[string]*transaction{}}}
	a.mux.HandleFunc("/{$}", a.discover)
	if !config.WithoutQueryAPI {
		a.handle("/db/{database}/query/v2", operations{"POST": inForm(a.query)})
		a.handle("/db/{database}/query/v2/tx", operations{"POST": inForm(a.begin)})
		a.handle("/db/{database}/query/v2/tx/{id}", operations{"POST": inForm(a.continueTransaction), "DELETE": inForm(a.rollBack)})
		a.handle("/db/{database}/query/v2/tx/{id}/commit", operations{"POST": inForm(a.commit)})
	}
	if !config.WithoutOlderAPI {
		a.handle("/db/{database}/tx", operations{"POST": older(a.openOlder)})
		a.handle("/db/{database}/tx/commit", operations{"POST": older(a.commitOlder)})
		a.handle("/db/{database}/tx/{id}", operations{"POST": older(a.continueOlder), "DELETE": older(a.rollBackOlder)})
		a.handle("/db/{database}/tx/{id}/commit", operations{"POST": older(a.commitOpenOlder)})
	}
	return a
}

// request is a request of a client that is logged in.
type request struct {
	*http.Request
	session *session
	wanted  form // of the answer
}

// operations has what the methods of HTTP do for a path.
type operations map[string]func(http.ResponseWriter, request)

func (a *api) handle(path string, methods operations) {
	allowed := make([]string, 0, len(methods)+1)
	for method := range methods {
		allowed = append(allowed, method)
	}
	slices.Sort(allowed)
	allowed = append(allowed, "OPTIONS")
	answer := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "OPTIONS" {
			answerPreflight(w, r, allowed)
			return
		}
		session := a.login(w, r)
		if session == nil {
			return
		}
		defer func() {
			if !session.kept {
				session.close()
			}
		}()
		if do := methods[r.Method]; do != nil {
			do(w, request{Request: r, session: session})
		} else {
			refuse(w, http.StatusMethodNotAllowed)
		}
	}
	a.mux.HandleFunc(path, answer)
	a.mux.HandleFunc(path+"/{$}", answer)
}

// inForm finds the form that the client wants.
func inForm(do func(http.ResponseWriter, request)) func(http.ResponseWriter, request) {
	return func(w http.ResponseWriter, r request) {
		var ok bool
		if r.wanted, ok = wantedForm(r.Header.Values("Accept")); ok {
			do(w, r)
		} else {
			refuse(w, http.StatusNotAcceptable)
		}
	}
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", cmp.Or(a.AllowOrigin, "*"))
	if _, known := a.mux.Handler(r); known != "" {
		a.mux.ServeHTTP(w, r)
		return
	}
	if !a.WithoutQueryAPI || !a.WithoutOlderAPI {
		session := a.login(w, r)
		if session == nil {
			return
		}
		session.close()
	}
	refuse(w, http.StatusNotFound)
}

// answerPreflight tells a browser what the pages of other sites may do. They
// need the login of a user like everybody else.
func answerPreflight(w http.ResponseWriter, r *http.Request, allowed []string) {
	if method := r.Header.Get("Access-Control-Request-Method"); method != "" {
		w.Header().Set("Access-Control-Allow-Methods", method)
	}
	if headers := r.Header.Get("Access-Control-Request-Headers"); headers != "" {
		w.Header().Set("Access-Control-Allow-Headers", headers)
	}
	w.Header().Set("Allow", strings.Join(allowed, ","))
	w.Header().Set("Content-Type", "text/plain")
	_, _ = io.WriteString(w, strings.Join(allowed, ", "))
}

// login opens a session for a request, which ends with it. It returns nil after
// it has answered a request without a correct login.
func (a *api) login(w http.ResponseWriter, r *http.Request) *session {
	header := r.Header.Get("Authorization")
	login, ok := loginOf(header)
	if !ok {
		writeFailure(w, http.StatusBadRequest, forms[0], &failure{invalidFormat, "Invalid authentication header."})
		return nil
	}
	server, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	client, _ := netip.ParseAddrPort(r.RemoteAddr)
	conn := a.Connect(net.TCPAddrFromAddrPort(client), server)
	s, err := openSession(r.Context(), conn, login)
	if err == nil {
		return s
	}
	refused := &failure{unauthorized, "No authentication header supplied."}
	if header != "" && !errors.As(err, &refused) {
		writeError(w, forms[0], err)
		return nil
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="Neo4j", Bearer realm="Neo4j"`)
	writeFailure(w, http.StatusUnauthorized, forms[0], refused)
	return nil
}

// loginOf returns the login for a header in the form that Bolt needs.
func loginOf(header string) (login map[string]any, ok bool) {
	if header == "" {
		return map[string]any{"scheme": "none"}, true
	}
	scheme, credentials, _ := strings.Cut(header, " ")
	credentials = strings.TrimSpace(credentials)
	switch strings.ToLower(scheme) {
	case "basic":
		text, err := base64.StdEncoding.DecodeString(credentials)
		user, password, found := strings.Cut(string(text), ":")
		return map[string]any{"scheme": "basic", "principal": user, "credentials": password}, err == nil && found
	case "bearer":
		return map[string]any{"scheme": "bearer", "credentials": credentials}, credentials != ""
	}
	return nil, false
}

// body reads the body of a request with one of the functions for that.
func (r request) body(read func(io.Reader, readParameter) (work, error)) (work, error) {
	header := r.Header.Get("Content-Type")
	sent, ok := formOf(header)
	if !ok && (header != "" || r.ContentLength != 0) {
		return work{}, errUnsupportedType
	}
	return read(r.Body, sent.read)
}

// query runs one statement in a transaction of its own.
func (a *api) query(w http.ResponseWriter, r request) {
	work, err := r.body(readWork)
	if err == nil && work.text == "" {
		err = errNoStatement
	}
	if err != nil {
		writeError(w, r.wanted, err)
		return
	}
	work.options["db"] = r.PathValue("database")
	r.answer(w, r.session, work, func(summary map[string]any, err error) ([]byte, error) {
		return appendBookmark(nil, textOf(summary["bookmark"])), err
	})
}

// httpError is an error with a status of its own.
type httpError struct {
	status int
	failure
}

func (e *httpError) Unwrap() error { return &e.failure }

var errUnsupportedType = &httpError{http.StatusUnsupportedMediaType, failure{invalidRequest, http.StatusText(http.StatusUnsupportedMediaType)}}

// refuse answers with an error that HTTP has a name for.
func refuse(w http.ResponseWriter, status int) {
	writeFailure(w, status, forms[0], &failure{invalidRequest, http.StatusText(status)})
}

// writeError answers a statement that does not run.
func writeError(w http.ResponseWriter, form form, err error) {
	status := http.StatusBadRequest
	var refused *failure
	var special *httpError
	switch {
	case !errors.As(err, &refused):
		status = http.StatusInternalServerError
	case errors.As(err, &special):
		status = special.status
	case refused.code == databaseNotFound:
		status = http.StatusNotFound
	}
	writeFailure(w, status, form, err)
}

// Forbid answers a request that the server does not accept from anybody.
func Forbid(w http.ResponseWriter, status int, err error) {
	writeFailure(w, status, forms[0], &failure{"Neo.ClientError.Security.Forbidden", err.Error()})
}

func writeFailure(w http.ResponseWriter, status int, form form, err error) {
	w.Header().Set("Content-Type", form.contentType)
	w.WriteHeader(status)
	_, _ = w.Write(append(appendErrors([]byte(form.layout.refused), err), form.layout.refusedEnd...))
}
