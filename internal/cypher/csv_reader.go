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

// csvReader reads the records of LOAD CSV. The package encoding/csv does not
// fit: Neo4j takes a quote inside an unquoted field as text, ends lines also at
// a lone carriage return, keeps the line ends inside quotes and tells an empty
// quoted field from a missing one.
type csvReader struct {
	source    runeSource
	file      string // for errors
	delimiter rune
	// backslashEscapes says that \" and \\ inside quotes stand for " and \.
	backslashEscapes bool
	position         int64 // of the next character
	records          int64
	// afterReturn says that the last record ended at a carriage return, whose
	// line feed is still to be read.
	afterReturn bool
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

func newCSVReader(source io.Reader, file string, delimiter rune) *csvReader {
	return &csvReader{
		source:           decodeText(source),
		file:             file,
		delimiter:        delimiter,
		backslashEscapes: legacyCSVQuoteEscapingEnabled(),
	}
}

// read returns the fields of the next line that is not empty, nil for a missing
// value, or io.EOF.
func (r *csvReader) read() ([]any, error) {
	for {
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

func (r *csvReader) readLine() ([]any, error) {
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
		if c == '"' && c != r.delimiter && err == nil {
			field, c, err = r.readQuoted()
		} else if !r.endsField(c, err) {
			field, c, err = r.readUnquoted(c)
		}
		if err != nil && err != io.EOF {
			return nil, err
		}
		if c == r.delimiter && err == nil {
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

func (r *csvReader) next() (rune, error) {
	c, _, err := r.source.ReadRune()
	r.position++
	return c, err
}

func (r *csvReader) endsField(c rune, err error) bool {
	return err != nil || c == r.delimiter || c == '\n' || c == '\r'
}

// readUnquoted returns the field that starts with c and what follows it.
func (r *csvReader) readUnquoted(c rune) (string, rune, error) {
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
func (r *csvReader) readQuoted() (string, rune, error) {
	var text strings.Builder
	c, err := r.next()
	for {
		if err == io.EOF {
			return "", 0, malformedCSV("22NAD", fmt.Sprintf("Missing end quote at position %d in '%s'.", r.position, r.file))
		}
		if err != nil {
			return "", 0, err
		}
		following, followingErr := rune(0), error(nil)
		switch {
		case c == '"':
			if following, followingErr = r.next(); following != '"' || followingErr != nil {
				if r.endsField(following, followingErr) {
					return text.String(), following, followingErr
				}
				return "", 0, malformedCSV("22NAC", fmt.Sprintf("Characters after an ending quote in a CSV field are not supported. See '%s' at position %d. This is read as `%s\"%c`.",
					r.file, r.position, text.String(), following))
			}
			following, followingErr = r.next()
		case c == '\\' && r.backslashEscapes:
			if following, followingErr = r.next(); followingErr == nil && (following == '"' || following == '\\') {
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
