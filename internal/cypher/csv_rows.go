package cypher

import (
	"errors"
	"io"
	"math"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

func execLoadCSV(ctx *EvalCtx, rows []row, c LoadCSVClause) ([]row, error) {
	source := &csvRows{ctx: ctx, clause: c, input: onlyOnce(rows)}
	defer source.close()
	return source.next(math.MaxInt)
}

// csvRows makes the rows of LOAD CSV, one file for each input row.
type csvRows struct {
	ctx    *EvalCtx
	clause LoadCSVClause
	// input returns the next input rows, and none at the end.
	input   func() ([]row, error)
	waiting []row // the first is that of the open file

	reader    *csvReader // nil if no file is open
	closeFile func()
	source    string // as the query names it
	file      *csvFile
	headers   []any
}

// next returns the next rows: fewer than count only at the end.
func (s *csvRows) next(count int) ([]row, error) {
	var rows []row
	if len(s.waiting) != 0 {
		s.ctx.startRow(s.waiting[0])
	}
	for len(rows) < count {
		if len(s.waiting) == 0 {
			var err error
			if s.waiting, err = s.input(); err != nil || len(s.waiting) == 0 {
				return rows, err
			}
			s.ctx.startRow(s.waiting[0])
		}
		if s.reader == nil {
			if err := s.open(); err != nil {
				return nil, err
			}
		}
		if len(rows)%1000 == 999 {
			if err := s.ctx.checkCancelled(); err != nil {
				return nil, err
			}
		}
		record, err := s.read()
		if err == io.EOF {
			s.file.lastLine.Store(s.reader.records)
			s.close()
			if s.waiting = s.waiting[1:]; len(s.waiting) != 0 {
				s.ctx.startRow(s.waiting[0])
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		var value any = record
		if s.clause.WithHeaders {
			if s.headers == nil {
				s.headers = record
				continue
			}
			value = mapOfRecord(s.headers, record)
		}
		next := cloneRow(s.waiting[0])
		next[s.clause.As] = value
		next[csvPlaceKey] = csvPlace{s.file, s.reader.records}
		rows = append(rows, next)
	}
	return rows, nil
}

func (s *csvRows) read() ([]any, error) {
	record, err := s.reader.read()
	if err == io.EOF {
		return nil, err
	}
	if err != nil {
		return nil, csvSourceError(s.source, err)
	}
	RecordQueryProgress(s.ctx.params, "fileLinesRead", 1)
	return record, nil
}

func (s *csvRows) close() {
	if s.closeFile != nil {
		s.closeFile()
	}
	s.reader, s.closeFile, s.headers = nil, nil, nil
}

func (s *csvRows) open() error {
	value, err := evalExpr(s.waiting[0], s.ctx, s.clause.URL)
	if err != nil {
		return err
	}
	name, ok := value.(string)
	if !ok {
		return wrongValueType(value, "STRING", "Expected the URL of LOAD CSV to be a String, but got: %s", ValueText(value))
	}
	delimiter, err := s.delimiter()
	if err != nil {
		return err
	}
	access := LoadCSVAccess{}
	if authorize, ok := s.ctx.params[LoadCSVAuthorizerParam].(LoadCSVAuthorizer); ok {
		if access, err = authorize(name); err != nil {
			return err
		}
	}
	open := func() (io.Reader, func(), error) { return openCSVSource(name, access) }
	cache, _ := s.ctx.params[LoadCSVSourceCacheParam].(*LoadCSVSourceCache)
	var reader io.Reader
	if cache != nil {
		reader, s.closeFile, err = cache.open(name, access, open)
	} else {
		reader, s.closeFile, err = open()
	}
	if err != nil {
		return csvSourceError(name, err)
	}
	s.source, s.file = name, &csvFile{path: loadCSVSourceName(name), name: csvNameInErrors(name)}
	if isRemoteCSVSource(name) {
		if cached := cache.path(name, access); cached != "" {
			s.file.path = cached
		} else if reader, err = s.spool(reader); err != nil {
			return err
		}
	}
	s.reader = newCSVReader(reader, loadCSVSourceName(name), delimiter)
	return nil
}

// spool also writes what is read from a remote source to a file, so that
// file() can name it.
func (s *csvRows) spool(source io.Reader) (io.Reader, error) {
	reader, path, closeFile, remove, err := spoolRemoteCSVSource(source, s.closeFile)
	s.closeFile = closeFile
	if err != nil {
		return nil, err
	}
	s.file.path = path
	if cleanup, _ := s.ctx.params[queryResourceCleanupParam].(*queryResourceCleanup); cleanup != nil {
		cleanup.add(remove)
	} else {
		s.closeFile = func() {
			closeFile()
			remove()
		}
	}
	return reader, nil
}

func (s *csvRows) delimiter() (rune, error) {
	if s.clause.FieldTerminator == nil {
		return ',', nil
	}
	value, err := evalExpr(s.waiting[0], s.ctx, s.clause.FieldTerminator)
	if err != nil {
		return 0, err
	}
	text, _ := value.(string)
	if characters := []rune(text); len(characters) == 1 {
		return characters[0], nil
	}
	return 0, syntaxError(&describedError{errors.New("cypher: " + wideFieldTerminator), gqlstatus.New("42001").Because("42I05")})
}

func mapOfRecord(headers, record []any) map[string]any {
	values := make(map[string]any, len(headers))
	for i, header := range headers {
		name, _ := header.(string)
		values[name] = nil
		if i < len(record) {
			values[name] = record[i]
		}
	}
	return values
}
