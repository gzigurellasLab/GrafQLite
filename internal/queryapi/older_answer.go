package queryapi

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"slices"
)

// olderAnswer writes the results of some statements. It sends the rows as they
// come, so an error can come after some of them.
type olderAnswer struct {
	layout        olderLayout
	out           *stream
	text          []byte // not yet in out
	results       int
	rows          int    // of the last result
	notifications []byte // each with a comma after it
}

func startOlderAnswer(w http.ResponseWriter, status int, form olderForm) *olderAnswer {
	w.Header().Set("Content-Type", form.contentType)
	w.WriteHeader(status)
	out := &stream{out: bufio.NewWriterSize(w, 32*1024), control: http.NewResponseController(w)}
	return &olderAnswer{layout: form.layout, out: out, text: form.layout.start(nil)}
}

func (o *olderAnswer) flush() error {
	_, err := o.out.Write(o.text)
	o.text = o.text[:0]
	return err
}

// runAll calls a function for each statement of a body until an error.
func (o *olderAnswer) runAll(body []byte, run func(olderStatement) error) error {
	for statements := newOlderStatements(body); ; {
		statement, err := statements.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err == nil {
			err = run(statement)
		}
		if err != nil {
			return err
		}
	}
}

// run adds the result of a statement. It returns the summary.
func (o *olderAnswer) run(s *session, statement olderStatement, options map[string]any) (map[string]any, error) {
	fields, err := s.run(statement.text, statement.parameters, options)
	if err != nil {
		return nil, err
	}
	o.text = o.layout.header(o.text, o.results == 0, fields)
	o.results, o.rows = o.results+1, 0
	summary, err := o.copyRows(s, statement, options)
	if err != nil {
		o.text = o.layout.failed(o.text)
		return nil, err
	}
	o.notifications = appendOlderNotifications(o.notifications, summary["statuses"])
	o.text, err = o.layout.summary(o.text, summary, statement.counted)
	return summary, err
}

// copyRows writes the rows of a statement. Graphs must wait for the last row,
// because the server can only then look for the nodes that are not in a row.
func (o *olderAnswer) copyRows(s *session, statement olderStatement, options map[string]any) (map[string]any, error) {
	graphs := slices.Contains(statement.contents, "graph")
	var waiting [][]any
	for {
		row, summary, err := s.next()
		switch {
		case err != nil:
			return nil, errors.Join(err, o.addRows(waiting, statement.contents, nil))
		case summary != nil:
			nodes, err := nodesAround(s, waiting, options)
			return summary, errors.Join(err, o.addRows(waiting, statement.contents, nodes))
		case graphs:
			waiting = append(waiting, row)
			continue
		}
		if err := o.addRows([][]any{row}, statement.contents, nil); err != nil {
			return nil, err
		}
	}
}

// nodesAround returns the nodes at the ends of relationships that are not in the
// same row.
func nodesAround(s *session, rows [][]any, options map[string]any) (map[string]node, error) {
	var missing []string
	for _, row := range rows {
		missing = append(missing, graphOf(row).missing()...)
	}
	if len(missing) == 0 {
		return nil, nil
	}
	slices.Sort(missing)
	return s.nodesWith(slices.Compact(missing), options)
}

func (o *olderAnswer) addRows(rows [][]any, contents []string, nodes map[string]node) error {
	for _, row := range rows {
		before := len(o.text)
		text, err := o.layout.row(o.text, o.rows == 0, row, contents, nodes)
		if err != nil {
			o.text = o.text[:before]
			return err
		}
		o.text = text
		o.rows++
		if err := o.flush(); err != nil {
			return err // the client is gone
		}
	}
	return nil
}

// deprecation is what each answer of Neo4j says about this API.
const deprecation = `{"code":"Neo.ClientNotification.Request.FeatureDeprecationWarning","severity":"WARNING",` +
	`"title":"This feature is deprecated and will be removed in future versions.","description":"HTTP API is deprecated. It is replaced by Query API."}`

// finish ends the answer with an error, which can be nil, and with other fields.
func (o *olderAnswer) finish(err error, last []byte) {
	o.text = o.layout.finish(o.text, o.notifications, err, last)
	_ = o.flush()
	o.out.close()
}
