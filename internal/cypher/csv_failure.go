package cypher

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync/atomic"
)

// csvPlaceKey is the name in a row of the csvPlace that the row comes from.
const csvPlaceKey = unnamedPrefix + "csvPlace"

// currentRowParam has the *currentRow of the running clauses. It is there only
// if they have rows of LOAD CSV.
const currentRowParam = "__gql.currentRow"

// csvPlace is a line of a file that LOAD CSV reads.
type csvPlace struct {
	file *csvFile
	line int64
}

type csvFile struct {
	path     string       // for file()
	name     string       // for errors
	lastLine atomic.Int64 // 0 while the end is not reached
}

// copyCSVPlace keeps the line of LOAD CSV that a row comes from.
func copyCSVPlace(to, from row) {
	if place, ok := from[csvPlaceKey]; ok {
		to[csvPlaceKey] = place
	}
}

// csvNameInErrors returns the name that Neo4j gives a source in errors.
func csvNameInErrors(source string) string {
	parsed, err := url.Parse(source)
	if err != nil {
		return source
	}
	if isRemoteCSVSource(source) {
		return path.Base(parsed.Path)
	}
	if name, ok := strings.CutPrefix(source, "file:"); ok {
		if decoded, err := url.PathUnescape(name); err == nil {
			return decoded
		}
		return name
	}
	return source
}

// currentRow is the row that the running clauses work on, for errors.
type currentRow struct{ row row }

func (c *EvalCtx) startRow(r row) {
	if c != nil && c.current != nil {
		c.current.row = r
	}
}

// paramsForCSVErrors adds a currentRow if the clauses have rows of LOAD CSV.
func paramsForCSVErrors(params Params, clauses []Clause, rows []row) Params {
	loads := slices.ContainsFunc(clauses, func(clause Clause) bool {
		_, load := clause.(LoadCSVClause)
		return load
	})
	if !loads && len(rows) != 0 {
		_, loads = rows[0][csvPlaceKey]
	}
	if loads {
		return withParam(params, currentRowParam, &currentRow{})
	}
	if _, ok := params[currentRowParam]; ok {
		return withParam(params, currentRowParam, nil)
	}
	return params
}

// csvFailure is an error with the line of a CSV file that caused it.
type csvFailure struct {
	err   error
	place string
}

func (e *csvFailure) Error() string { return e.err.Error() + " (" + e.place + ")" }
func (e *csvFailure) Unwrap() error { return e.err }

// withCSVPlace adds the line that the current row comes from to an error.
func (c *currentRow) withCSVPlace(err error) error {
	if c == nil || err == nil || errors.As(err, new(*csvFailure)) {
		return err
	}
	place, ok := c.row[csvPlaceKey].(csvPlace)
	if !ok {
		return err
	}
	text := fmt.Sprintf("Failure when processing file '%s' on line %d", place.file.name, place.line)
	if place.file.lastLine.Load() == place.line {
		text += " (which is the last row in the file)"
	}
	return &csvFailure{err, text + "."}
}
