package queryapi

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/bolt"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// The HTTP API before the Query API: a request has a list of statements, and
// errors have the status 200. Neo4j still has it, but it is deprecated.

// olderRequest is a request with the form that its client wants.
type olderRequest struct {
	*http.Request
	session *session
	form    olderForm
	body    []byte
}

// older checks a request and reads it.
func older(do func(http.ResponseWriter, olderRequest)) func(http.ResponseWriter, request) {
	return func(w http.ResponseWriter, r request) {
		form, ok := olderFormOf(r.Header.Values("Accept"))
		if !ok {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotAcceptable)
			_, _ = io.WriteString(w, "Unsupported media type - Supported types are application/json and application/vnd.neo4j.jolt")
			return
		}
		if sent, ok := formOf(r.Header.Get("Content-Type")); (!ok || sent.contentType != jsonType) && (r.Header.Get("Content-Type") != "" || r.ContentLength != 0) {
			refuse(w, http.StatusUnsupportedMediaType)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return // the client is gone
		}
		do(w, olderRequest{r.Request, r.session, form, body})
	}
}

// olderForm is a way to write an answer.
type olderForm struct {
	contentType string
	layout      olderLayout
}

// olderFormOf returns the form that the Accept headers prefer.
func olderFormOf(headers []string) (olderForm, bool) {
	if strings.TrimSpace(strings.Join(headers, "")) == "" {
		return olderForm{jsonType, olderObject{}}, true
	}
	for _, choice := range choicesOf(headers) {
		switch choice.name {
		case "*/*", "application/*":
			return olderForm{jsonType, olderObject{}}, true
		case jsonType:
			return olderForm{choice.contentType(), olderObject{}}, true
		}
		if layout, known := joltOf(choice); known {
			return olderForm{choice.contentType(), layout}, true
		}
	}
	return olderForm{}, false
}

// contentType returns the type with its parameters.
func (c choice) contentType() string {
	text := c.name
	for _, name := range []string{"strict", "charset"} {
		if value := c.parameters[name]; value != "" {
			text += ";" + name + "=" + strings.ToLower(value)
		}
	}
	return text
}

// commitOlder runs statements in a transaction of their own.
func (a *api) commitOlder(w http.ResponseWriter, r olderRequest) {
	options, wrong := olderOptions(r.Request)
	err := beginOlder(r.session, options)
	out := startOlderAnswer(w, olderStatus(err, http.StatusOK), r.form)
	if err == nil {
		err = wrong
	}
	open, changed := true, false // the transaction, and by a statement
	var bookmark string
	if err == nil {
		err = out.runAll(r.body, func(statement olderStatement) error {
			if changed || !hasTransactions(statement.text) {
				if !open {
					if err := beginOlder(r.session, options); err != nil {
						return err
					}
				}
				open, changed = true, true
				_, err := out.run(r.session, statement, map[string]any{})
				return err
			}
			if open {
				if err := r.session.ask(bolt.MessageRollback); err != nil {
					return err
				}
				open = false
			}
			summary, err := out.run(r.session, statement, options)
			bookmark = textOf(summary["bookmark"])
			return err
		})
	}
	if err == nil && open {
		bookmark, err = r.session.commit()
	}
	if err != nil {
		bookmark = ""
	}
	out.finish(err, lastBookmark(nil, bookmark))
}

func beginOlder(s *session, options map[string]any) error {
	err := s.ask(bolt.MessageBegin, options)
	if refused := new(failure); errors.As(err, &refused) && refused.code == databaseNotFound {
		return &failure{databaseNotFound, "The database requested does not exists. Requested database name: '" + textOf(options["db"]) + "'."}
	}
	return err
}

// olderStatus returns the status for an error at the start of a transaction.
func olderStatus(err error, otherwise int) int {
	if refused := new(failure); errors.As(err, &refused) && refused.code == databaseNotFound {
		return http.StatusNotFound
	}
	return otherwise
}

func lastBookmark(text []byte, bookmark string) []byte {
	if bookmark == "" {
		return text
	}
	return append(appendText(append(text, `,"lastBookmarks":[`...), bookmark), ']')
}

// hasTransactions reports whether a statement has transactions of its own.
func hasTransactions(text string) bool {
	if !strings.Contains(strings.ToUpper(text), "TRANSACTIONS") {
		return false
	}
	for _, language := range []string{"", "CYPHER 25 "} {
		if query, err := cypher.Parse(language + text); err == nil {
			return cypher.HasTransactionalSubquery(query)
		}
	}
	return false
}
