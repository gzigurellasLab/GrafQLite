// Package queryapi serves the Query API of Neo4j: Cypher statements over HTTP
// with JSON. Each request is a client of the Bolt server, so its login and its
// privileges are the same.
package queryapi

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const (
	invalidRequest = "Neo.ClientError.Request.Invalid"
	invalidFormat  = "Neo.ClientError.Request.InvalidFormat"
	unauthorized   = "Neo.ClientError.Security.Unauthorized"
	jsonType       = "application/json"
	typedType      = "application/vnd.neo4j.query"
)

// Connector opens a connection with the server for a client.
type Connector func(client, server net.Addr) net.Conn

type api struct {
	connect Connector
	mux     *http.ServeMux
}

// New returns the handler of the requests.
func New(connect Connector) http.Handler {
	a := &api{connect, http.NewServeMux()}
	a.handle("/db/{database}/query/v2", operations{"POST": a.query})
	return a
}

// request is a request of a client that is logged in.
type request struct {
	*http.Request
	session *session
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
		defer session.close()
		if do := methods[r.Method]; do != nil {
			do(w, request{r, session})
		} else {
			refuse(w, http.StatusMethodNotAllowed)
		}
	}
	a.mux.HandleFunc(path, answer)
	a.mux.HandleFunc(path+"/{$}", answer)
}

func (a *api) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if _, known := a.mux.Handler(r); known != "" {
		a.mux.ServeHTTP(w, r)
		return
	}
	if session := a.login(w, r); session != nil {
		session.close()
		refuse(w, http.StatusNotFound)
	}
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
		writeFailure(w, http.StatusBadRequest, jsonType, &failure{invalidFormat, "Invalid authentication header."})
		return nil
	}
	server, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	client, _ := netip.ParseAddrPort(r.RemoteAddr)
	conn := a.connect(net.TCPAddrFromAddrPort(client), server)
	context.AfterFunc(r.Context(), func() { _ = conn.Close() }) // ends the query too
	s, err := openSession(conn, login)
	if err == nil {
		return s
	}
	refused := &failure{unauthorized, "No authentication header supplied."}
	if header != "" && !errors.As(err, &refused) {
		writeError(w, jsonType, err)
		return nil
	}
	w.Header().Set("WWW-Authenticate", `Basic realm="Neo4j", Bearer realm="Neo4j"`)
	writeFailure(w, http.StatusUnauthorized, jsonType, refused)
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

// query runs one statement in a transaction of its own.
func (a *api) query(w http.ResponseWriter, r request) {
	form, ok := wantedForm(r.Header.Values("Accept"))
	if !ok {
		refuse(w, http.StatusNotAcceptable)
		return
	}
	sent, ok := formOf(r.Header.Get("Content-Type"))
	if !ok {
		refuse(w, http.StatusUnsupportedMediaType)
		return
	}
	work, err := readStatement(r.Body, sent.read)
	if err != nil {
		writeError(w, form.contentType, err)
		return
	}
	work.options["db"] = r.PathValue("database")
	fields, err := r.session.run(work.text, work.parameters, work.options)
	if err != nil {
		writeError(w, form.contentType, err)
		return
	}
	w.Header().Set("Content-Type", form.contentType)
	w.WriteHeader(http.StatusAccepted)
	out := bufio.NewWriterSize(w, 32*1024)
	writeResult(out, r.session, fields, form.value)
	_ = out.Flush()
}

// writeResult writes the rows as they come and then what the server says about
// them. An error can come after some rows.
func writeResult(out *bufio.Writer, s *session, fields []any, value appendValue) {
	text, _ := appendList([]byte(`{"data":{"fields":`), fields, plain)
	text = append(text, `,"values":[`...)
	for first := true; ; first = false {
		row, summary, err := s.next()
		if err == nil && summary == nil {
			if !first {
				text = append(text, ',')
			}
			text, err = appendRow(text, row, value)
		}
		switch {
		case err != nil:
			text = append(text, `]},"errors":`...)
			text = appendErrors(text, err)
		case summary != nil:
			text = append(text, `]}`...)
			text = appendSummary(text, summary)
		}
		if err != nil || summary != nil {
			_, _ = out.Write(append(text, '}'))
			return
		}
		if _, err := out.Write(text); err != nil {
			return // the client is gone
		}
		text = text[:0]
	}
}

// appendRow adds the values before the first one that has no form.
func appendRow(text []byte, row []any, value appendValue) ([]byte, error) {
	text = append(text, '[')
	for i, column := range row {
		end := len(text)
		if i > 0 {
			text = append(text, ',')
		}
		var err error
		if text, err = value(text, column); err != nil {
			return append(text[:end], ']'), err
		}
	}
	return append(text, ']'), nil
}

func appendSummary(text []byte, summary map[string]any) []byte {
	if kind := textOf(summary["type"]); kind != "" {
		text = append(text, `,"queryType":`...)
		text = appendText(text, kind)
	}
	for _, time := range []struct{ name, key string }{{"resultAvailableAfter", "t_first"}, {"resultConsumedAfter", "t_last"}} {
		milliseconds, _ := summary[time.key].(int64)
		text = append(text, `,"`+time.name+`":`...)
		text = strconv.AppendInt(text, milliseconds, 10)
	}
	if bookmark := textOf(summary["bookmark"]); bookmark != "" {
		text = append(text, `,"bookmarks":[`...)
		text = append(appendText(text, bookmark), ']')
	}
	return text
}

func appendErrors(text []byte, err error) []byte {
	described := &failure{"Neo.DatabaseError.General.UnknownError", "The server cannot answer this request."}
	errors.As(err, &described)
	text = append(text, `[{"code":`...)
	text = appendText(text, described.code)
	text = append(text, `,"message":`...)
	return append(appendText(text, described.message), `}]`...)
}

// refuse answers with an error that HTTP has a name for.
func refuse(w http.ResponseWriter, status int) {
	writeFailure(w, status, jsonType, &failure{invalidRequest, http.StatusText(status)})
}

// writeError answers a statement that does not run.
func writeError(w http.ResponseWriter, contentType string, err error) {
	status := http.StatusBadRequest
	var refused *failure
	switch {
	case !errors.As(err, &refused):
		status = http.StatusInternalServerError
	case refused.code == "Neo.ClientError.Database.DatabaseNotFound":
		status = http.StatusNotFound
	}
	writeFailure(w, status, contentType, err)
}

func writeFailure(w http.ResponseWriter, status int, contentType string, err error) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(append(appendErrors([]byte(`{"errors":`), err), '}'))
}
