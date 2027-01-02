package boltserver

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// LogRequests writes an entry for each request that a handler has answered, if
// the logs are open and the settings ask for it.
func (s *Server) LogRequests(next http.Handler) http.Handler {
	log := s.httpLog
	if log == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		begin := time.Now()
		answer := &countedAnswer{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			client, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				client = r.RemoteAddr
			}
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			// Neo4j also writes 0 in place of the user.
			log.write("INFO ", fmt.Sprintf(`%s - 0 [%s] "%s://%s%s" %d %d "%s" "%s" %d`, client,
				begin.UTC().Format("Mon Jan 02 15:04:05 UTC 2006"), scheme, unquoted(r.Host), unquoted(r.URL.RequestURI()), answer.status, answer.size,
				unquoted(r.Referer()), unquoted(r.UserAgent()), time.Since(begin).Milliseconds()))
		}()
		next.ServeHTTP(answer, r)
	})
}

// unquoted keeps a client from adding fields of its own.
func unquoted(text string) string { return strings.ReplaceAll(text, `"`, `\"`) }

// countedAnswer knows the status and the size of an answer.
type countedAnswer struct {
	http.ResponseWriter
	status  int
	size    int64
	started bool
}

func (a *countedAnswer) WriteHeader(status int) {
	if !a.started && status >= 200 {
		a.status, a.started = status, true
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *countedAnswer) Write(data []byte) (int, error) {
	a.started = true
	n, err := a.ResponseWriter.Write(data)
	a.size += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the connection.
func (a *countedAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }
