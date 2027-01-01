package queryapi

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"strings"
)

// olderAnswer writes an object with the results of some statements. It sends
// the rows as they come, so an error can come after some of them.
type olderAnswer struct {
	out     *stream
	text    []byte // not yet in out
	results int
	rows    int // of the last result
}

func startOlderAnswer(w http.ResponseWriter, status int, contentType string) *olderAnswer {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	out := &stream{out: bufio.NewWriterSize(w, 32*1024), control: http.NewResponseController(w)}
	return &olderAnswer{out: out, text: []byte(`{"results":[`)}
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
	o.startResult(fields)
	for {
		row, summary, err := s.next()
		if err == nil && summary == nil {
			err = o.row(row)
		}
		if err != nil || summary != nil {
			o.text = append(o.text, "]}"...)
			return summary, err
		}
		if err := o.flush(); err != nil {
			return nil, err // the client is gone
		}
	}
}

func (o *olderAnswer) startResult(fields []any) {
	if o.results > 0 {
		o.text = append(o.text, ',')
	}
	o.results, o.rows = o.results+1, 0
	o.text, _ = appendList(append(o.text, `{"columns":`...), fields, plain)
	o.text = append(o.text, `,"data":[`...)
}

func (o *olderAnswer) row(row []any) error {
	before := len(o.text)
	if o.rows > 0 {
		o.text = append(o.text, ',')
	}
	o.rows++
	text, err := appendList(append(o.text, `{"row":`...), row, olderValue)
	if err != nil {
		o.text = o.text[:before]
		return err
	}
	text = append(append(text, `,"meta":[`...), strings.Join(metaOf(row), ",")...)
	o.text = append(text, "]}"...)
	return nil
}

// deprecation is what each answer of Neo4j says about this API.
const deprecation = `{"code":"Neo.ClientNotification.Request.FeatureDeprecationWarning","severity":"WARNING",` +
	`"title":"This feature is deprecated and will be removed in future versions.","description":"HTTP API is deprecated. It is replaced by Query API."}`

// finish ends the answer with an error, which can be nil, and with other fields.
func (o *olderAnswer) finish(err error, last []byte) {
	o.text = append(o.text, `],"notifications":[`+deprecation+`],"errors":`...)
	if err != nil {
		o.text = appendErrors(o.text, err)
	} else {
		o.text = append(o.text, "[]"...)
	}
	o.text = append(append(o.text, last...), '}')
	_ = o.flush()
	o.out.close()
}
