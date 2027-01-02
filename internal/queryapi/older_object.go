package queryapi

import "strings"

// olderLayout writes the parts of an answer.
type olderLayout interface {
	start(text []byte) []byte
	// header begins the result of a statement. The first one has nothing before
	// it, and the same is true of rows.
	header(text []byte, first bool, fields []any) []byte
	row(text []byte, first bool, row []any, contents []string, nodes map[string]node) ([]byte, error)
	// summary ends the result, or else failed does.
	summary(text []byte, summary map[string]any, counted bool) ([]byte, error)
	failed(text []byte) []byte
	// finish gets notifications with a comma after each, an error or nil, and
	// more fields, each with a comma before it.
	finish(text, notifications []byte, err error, last []byte) []byte
}

// olderObject writes one object of JSON.
type olderObject struct{}

func (olderObject) start(text []byte) []byte { return append(text, `{"results":[`...) }

func (olderObject) header(text []byte, first bool, fields []any) []byte {
	if !first {
		text = append(text, ',')
	}
	text, _ = appendList(append(text, `{"columns":`...), fields, plain)
	return append(text, `,"data":[`...)
}

// row adds the contents of a row that the client wants.
func (olderObject) row(text []byte, first bool, row []any, contents []string, nodes map[string]node) ([]byte, error) {
	if !first {
		text = append(text, ',')
	}
	var err error
	separator := byte('{')
	for _, content := range contents {
		text = append(text, separator)
		separator = ','
		if content == "graph" {
			graph := graphOf(row)
			for _, id := range graph.missing() {
				if n, found := nodes[id]; found {
					graph.add(n)
				}
			}
			text, err = graph.append(append(text, `"graph":`...), olderValue)
		} else {
			text, err = appendList(append(text, `"row":`...), row, olderValue)
			text = append(append(append(text, `,"meta":[`...), strings.Join(metaOf(row), ",")...), ']')
		}
		if err != nil {
			return text, err
		}
	}
	return append(text, '}'), nil
}

func (olderObject) summary(text []byte, summary map[string]any, counted bool) ([]byte, error) {
	text, err := appendOlderSummary(append(text, ']'), summary, counted, olderValue)
	return append(text, '}'), err
}

func (olderObject) failed(text []byte) []byte { return append(text, "]}"...) }

func (olderObject) finish(text, notifications []byte, err error, last []byte) []byte {
	text = append(append(text, `],"notifications":[`...), notifications...)
	text = append(text, deprecation+`],"errors":`...)
	if err != nil {
		text = appendErrors(text, err)
	} else {
		text = append(text, "[]"...)
	}
	return append(append(text, last...), '}')
}
