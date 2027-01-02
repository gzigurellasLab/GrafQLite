package cypher

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
)

// CSVForm says how a CSV file is written.
type CSVForm struct {
	Delimiter, Quote rune
	// BackslashEscapes says that \" and \\ inside quotes stand for " and \.
	BackslashEscapes bool
	// OneLine says that a line end inside quotes is an error.
	OneLine bool
}

// CSVReader reads the records of LOAD CSV and of imports. The package
// encoding/csv does not fit: Neo4j takes a quote inside an unquoted field as text, ends lines also at
// a lone carriage return, keeps the line ends inside quotes and tells an empty
// quoted field from a missing one.
type CSVReader struct {
	CSVForm
	source   runeSource
	file     string // for errors
	position int64  // of the next character
	records  int64
	lines    int64 // that have ended
	line     int64 // of the last record
	// afterReturn says that the last record ended at a carriage return, whose
	// line feed is still to be read.
	afterReturn bool
	returned    bool // the last character was a carriage return
}

// CSVError is the error for a CSV file whose quotes are wrong.
type CSVError struct {
	message string
	status  *gqlstatus.Status
}

func (e *CSVError) Error() string                { return "cypher: " + e.message }
func (e *CSVError) GQLStatus() *gqlstatus.Status { return e.status }

func malformedCSV(code, message string) error {
	return &CSVError{message, gqlstatus.New(code, message)}
}

type runeSource interface{ ReadRune() (rune, int, error) }

func newCSVReader(source io.Reader, file string, delimiter rune) *CSVReader {
	return NewCSVReader(source, file, CSVForm{Delimiter: delimiter, Quote: '"', BackslashEscapes: legacyCSVQuoteEscapingEnabled()})
}

// NewCSVReader reads a file, which has this name in errors.
func NewCSVReader(source io.Reader, file string, form CSVForm) *CSVReader {
	return &CSVReader{CSVForm: form, source: decodeText(source), file: file}
}

// Line returns the line where the last record begins, from 1.
func (r *CSVReader) Line() int64 { return r.line }

// Read returns the fields of the next line that is not empty, nil for a missing
// value, or io.EOF.
func (r *CSVReader) Read() ([]any, error) {
	for {
		r.line = r.lines + 1
		fields, err := r.readLine()
		if err != nil {
			return nil, err
		}
		if fields != nil {
			r.records++
			return fields, nil
		}
	}
}

func (r *CSVReader) readLine() ([]any, error) {
	var fields []any
	for {
		c, err := r.next()
		switch {
		case err == io.EOF && fields == nil:
			return nil, io.EOF
		case err != nil && err != io.EOF:
			return nil, err
		case r.afterReturn && c == '\n':
			r.afterReturn = false
			continue
		}
		r.afterReturn = false
		var field any
		if c == r.Quote && c != r.Delimiter && err == nil {
			field, c, err = r.readQuoted()
		} else if !r.endsField(c, err) {
			field, c, err = r.readUnquoted(c)
		}
		if err != nil && err != io.EOF {
			return nil, err
		}
		if c == r.Delimiter && err == nil {
			fields = append(fields, field)
			continue
		}
		r.afterReturn = c == '\r'
		if fields == nil && field == nil {
			return nil, nil
		}
		return append(fields, field), nil
	}
}

func (r *CSVReader) next() (rune, error) {
	c, _, err := r.source.ReadRune()
	r.position++
	if c == '\n' && !r.returned || c == '\r' {
		r.lines++
	}
	r.returned = c == '\r'
	return c, err
}

func (r *CSVReader) endsField(c rune, err error) bool {
	return err != nil || c == r.Delimiter || c == '\n' || c == '\r'
}

// readUnquoted returns the field that starts with c and what follows it.
func (r *CSVReader) readUnquoted(c rune) (string, rune, error) {
	var text strings.Builder
	var err error
	for !r.endsField(c, err) {
		if err := addCharacter(&text, c); err != nil {
			return "", 0, err
		}
		c, err = r.next()
	}
	return text.String(), c, err
}

// readQuoted returns the field after an opening quote and what follows it.
func (r *CSVReader) readQuoted() (string, rune, error) {
	var text strings.Builder
	c, err := r.next()
	for {
		if err == io.EOF {
			return "", 0, malformedCSV("22NAD", fmt.Sprintf("Missing end quote at position %d in '%s'.", r.position, r.file))
		}
		if err != nil {
			return "", 0, err
		}
		if r.OneLine && (c == '\n' || c == '\r') {
			return "", 0, malformedCSV("22NAD", fmt.Sprintf("A field in quotes has more than one line at position %d in '%s'.", r.position, r.file))
		}
		following, followingErr := rune(0), error(nil)
		switch {
		case c == r.Quote:
			if following, followingErr = r.next(); following != r.Quote || followingErr != nil {
				if r.endsField(following, followingErr) {
					return text.String(), following, followingErr
				}
				return "", 0, malformedCSV("22NAC", fmt.Sprintf("Characters after an ending quote in a CSV field are not supported. See '%s' at position %d. This is read as `%s%c%c`.",
					r.file, r.position, text.String(), r.Quote, following))
			}
			following, followingErr = r.next()
		case c == '\\' && r.BackslashEscapes:
			if following, followingErr = r.next(); followingErr == nil && (following == r.Quote || following == '\\') {
				c = following
				following, followingErr = r.next()
			} else if followingErr == io.EOF {
				// Neo4j does not miss the end quote here.
				return text.String() + `\`, 0, io.EOF
			}
		default:
			following, followingErr = r.next()
		}
		if err := addCharacter(&text, c); err != nil {
			return "", 0, err
		}
		c, err = following, followingErr
	}
}

// addCharacter also stops a field that would fill the memory, such as the rest
// of a large file after a quote that does not end.
func addCharacter(text *strings.Builder, c rune) error {
	if text.Len()+utf8.UTFMax > text.Cap() {
		size := uint64(text.Cap())*2 + 16
		if err := memlimit.Reserve(size); err != nil {
			return err
		}
		text.Grow(int(size) - text.Len())
	}
	text.WriteRune(c)
	return nil
}

// decodeText returns the characters of a text in UTF-8, or in the encoding that
// its byte order mark tells.
func decodeText(source io.Reader) runeSource {
	reader := bufio.NewReader(source)
	start, _ := reader.Peek(4)
	for _, encoding := range []struct {
		mark  string
		width int
		order binary.ByteOrder
	}{
		{"\x00\x00\xfe\xff", 4, binary.BigEndian},
		{"\xff\xfe\x00\x00", 4, binary.LittleEndian},
		{"\xfe\xff", 2, binary.BigEndian},
		{"\xff\xfe", 2, binary.LittleEndian},
		{"\xef\xbb\xbf", 1, nil},
	} {
		if strings.HasPrefix(string(start), encoding.mark) {
			_, _ = reader.Discard(len(encoding.mark))
			if encoding.width == 1 {
				break
			}
			return &wideRunes{source: reader, width: encoding.width, order: encoding.order}
		}
	}
	return reader
}

// wideRunes reads UTF-16 and UTF-32.
type wideRunes struct {
	source  io.Reader
	width   int
	order   binary.ByteOrder
	pending *rune // a unit read after a surrogate that it does not complete
}

func (r *wideRunes) ReadRune() (rune, int, error) {
	unit, err := r.unit()
	if err != nil || r.width == 4 || !utf16.IsSurrogate(unit) {
		if !utf8.ValidRune(unit) {
			unit = utf8.RuneError
		}
		return unit, r.width, err
	}
	second, err := r.unit()
	if err == io.EOF {
		return utf8.RuneError, r.width, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if c := utf16.DecodeRune(unit, second); c != utf8.RuneError {
		return c, 2 * r.width, nil
	}
	r.pending = &second
	return utf8.RuneError, r.width, nil
}

func (r *wideRunes) unit() (rune, error) {
	if r.pending != nil {
		unit := *r.pending
		r.pending = nil
		return unit, nil
	}
	buffer := make([]byte, r.width)
	switch _, err := io.ReadFull(r.source, buffer); {
	case err == io.ErrUnexpectedEOF:
		return utf8.RuneError, nil
	case err != nil:
		return 0, err
	case r.width == 4:
		return rune(r.order.Uint32(buffer)), nil
	}
	return rune(r.order.Uint16(buffer)), nil
}
