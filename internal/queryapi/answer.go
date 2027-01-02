package queryapi

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"
)

// layout has the texts between the parts of an answer.
type layout struct {
	fields, fieldsEnd    string // around the names of the columns
	row, rowEnd, between string
	failed               string // before the errors after the rows
	summary, summaryEnd  string
	refused, refusedEnd  string // around the errors instead of rows
	empty                string // before the summary if there is no statement
}

// oneObject is an answer that is one object.
var oneObject = layout{
	fields: `{"data":{"fields":`, fieldsEnd: `,"values":[`, between: ",",
	failed: `]},"errors":`, summary: `]},`, summaryEnd: "}",
	refused: `{"errors":`, refusedEnd: "}", empty: "{",
}

// eventLines is an answer with an object in each line.
var eventLines = layout{
	fields: `{"$event":"Header","_body":{"fields":`, fieldsEnd: "}}\n",
	row: `{"$event":"Record","_body":`, rowEnd: "}\n",
	failed: `{"$event":"Error","_body":`, summary: `{"$event":"Summary","_body":{`, summaryEnd: "}}\n",
	refused: `{"$event":"Error","_body":`, refusedEnd: "}\n",
	empty: `{"$event":"Header","_body":{}}` + "\n" + `{"$event":"Summary","_body":{`,
}

// stream sends what it gets in large parts, but not later than a short time
// after it has got them.
type stream struct {
	mu      sync.Mutex
	out     *bufio.Writer
	control *http.ResponseController
	timer   *time.Timer // for the next part
}

const longestDelay = 20 * time.Millisecond

func (s *stream) Write(text []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer == nil {
		s.timer = time.AfterFunc(longestDelay, s.flush)
	}
	return s.out.Write(text)
}

func (s *stream) flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer == nil {
		return // closed
	}
	s.timer = nil
	_ = s.out.Flush()
	_ = s.control.Flush()
}

func (s *stream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	_ = s.out.Flush()
}

// ending is called with the summary of a statement or its error, before the
// client gets the end of the answer. It returns the last fields of the answer.
type ending func(summary map[string]any, err error) ([]byte, error)

// answer runs a statement.
func (r request) answer(w http.ResponseWriter, s *session, work work, end ending) {
	fields, err := s.run(work.text, work.parameters, work.options)
	if err != nil {
		_, _ = end(nil, err)
		writeError(w, r.wanted, err)
		return
	}
	w.Header().Set("Content-Type", r.wanted.contentType)
	w.WriteHeader(http.StatusAccepted)
	out := &stream{out: bufio.NewWriterSize(w, 32*1024), control: http.NewResponseController(w)}
	defer out.close()
	writeResult(out, s, fields, work, r.wanted, end)
}

// writeResult writes the rows as they come and then what the server says about
// them. An error can come after some rows.
func writeResult(out io.Writer, s *session, fields []any, work work, form form, end ending) {
	layout := form.layout
	text, _ := appendList([]byte(layout.fields), fields, plain)
	text = append(text, layout.fieldsEnd...)
	for first := true; ; first = false {
		row, summary, err := s.next()
		if err == nil && summary == nil {
			if !first {
				text = append(text, layout.between...)
			}
			text, err = appendRow(append(text, layout.row...), row, form.value)
			text = append(text, layout.rowEnd...)
		}
		if err != nil || summary != nil {
			last, err := end(summary, err)
			var said []byte
			if err == nil {
				said, err = appendSummary(nil, summary, work, form.value)
			}
			if err != nil {
				text = append(appendErrors(append(text, layout.failed...), err), layout.refusedEnd...)
			} else {
				said = bytes.TrimPrefix(append(said, last...), []byte{','})
				text = append(append(append(text, layout.summary...), said...), layout.summaryEnd...)
			}
			_, _ = out.Write(text)
			return
		}
		if _, err := out.Write(text); err != nil {
			_, _ = end(nil, err) // the client is gone
			return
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

func appendBookmark(text []byte, bookmark string) []byte {
	if bookmark == "" {
		return text
	}
	text = append(text, `,"bookmarks":[`...)
	return append(appendText(text, bookmark), ']')
}

func appendErrors(text []byte, err error) []byte {
	described := &failure{"Neo.DatabaseError.General.UnknownError", "The server cannot answer this request."}
	errors.As(err, &described)
	text = append(text, `[{"code":`...)
	text = appendText(text, described.code)
	text = append(text, `,"message":`...)
	return append(appendText(text, described.message), `}]`...)
}
