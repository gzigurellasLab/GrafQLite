package cypher

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"encoding/csv"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	loadCSVFileRowKey = "\x00gql.loadCsvFile"
	loadCSVLineRowKey = "\x00gql.loadCsvLine"
)

type legacyCSVQuoteEscapingReader struct {
	reader       *bufio.Reader
	delimiter    rune
	inQuotedCell bool
	fieldStart   bool
	pending      []byte
}

func newLegacyCSVQuoteEscapingReader(source io.Reader, delimiter rune) *legacyCSVQuoteEscapingReader {
	return &legacyCSVQuoteEscapingReader{
		reader:     bufio.NewReader(source),
		delimiter:  delimiter,
		fieldStart: true,
	}
}

func (r *legacyCSVQuoteEscapingReader) Read(destination []byte) (int, error) {
	if len(destination) == 0 {
		return 0, nil
	}
	written := 0
	for written < len(destination) {
		if len(r.pending) > 0 {
			count := copy(destination[written:], r.pending)
			r.pending = r.pending[count:]
			written += count
			continue
		}
		unit, err := r.nextUnit()
		if err != nil {
			if written > 0 {
				return written, nil
			}
			return 0, err
		}
		r.pending = unit
	}
	return written, nil
}

func (r *legacyCSVQuoteEscapingReader) nextUnit() ([]byte, error) {
	current, _, err := r.reader.ReadRune()
	if err != nil {
		return nil, err
	}
	if r.inQuotedCell && current == '\\' {
		next, _, nextErr := r.reader.ReadRune()
		if nextErr == nil {
			if next == '"' {
				// encoding/csv recognizes doubled quotes inside a quoted field.
				return []byte{'"', '"'}, nil
			}
			// UnreadRune is guaranteed immediately after a successful ReadRune.
			_ = r.reader.UnreadRune()
		}
		if nextErr != nil && nextErr != io.EOF {
			return nil, nextErr
		}
		return []byte{'\\'}, nil
	}
	if current == '"' {
		if r.inQuotedCell {
			next, _, nextErr := r.reader.ReadRune()
			if nextErr == nil && next == '"' {
				return []byte{'"', '"'}, nil
			}
			if nextErr == nil {
				// UnreadRune is guaranteed immediately after a successful ReadRune.
				_ = r.reader.UnreadRune()
			} else if nextErr != io.EOF {
				return nil, nextErr
			}
			r.inQuotedCell = false
		} else if r.fieldStart {
			r.inQuotedCell = true
			r.fieldStart = false
		}
		return []byte{'"'}, nil
	}
	if !r.inQuotedCell {
		if current == r.delimiter || current == '\n' || current == '\r' {
			r.fieldStart = true
		} else {
			r.fieldStart = false
		}
	}
	return []byte(string(current)), nil
}

func legacyCSVQuoteEscapingEnabled() bool {
	for index := range dbmsConfigEntries {
		entry := &dbmsConfigEntries[index]
		if strings.EqualFold(entry.name, "db.import.csv.legacy_quote_escaping") {
			return strings.EqualFold(dbmsConfigValue(entry), "true")
		}
	}
	return true
}

func configureCSVQuoteEscapingReader(reader io.Reader, delimiter rune) io.Reader {
	if legacyCSVQuoteEscapingEnabled() {
		return newLegacyCSVQuoteEscapingReader(reader, delimiter)
	}
	return reader
}

func execLet(ctx *EvalCtx, rows []row, c LetClause) ([]row, error) {
	out := make([]row, 0, len(rows))
	for _, in := range rows {
		values := make([]any, len(c.Items))
		for index, item := range c.Items {
			value, err := evalExpr(in, ctx, item.Expr)
			if err != nil {
				return nil, err
			}
			values[index] = value
		}
		next := cloneRow(in)
		for index, item := range c.Items {
			next[item.Alias] = values[index]
		}
		out = append(out, next)
	}
	return out, nil
}

func execLoadCSV(ctx *EvalCtx, rows []row, c LoadCSVClause) ([]row, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	var out []row
	for _, outer := range rows {
		value, err := evalExpr(outer, ctx, c.URL)
		if err != nil {
			return nil, err
		}
		name, ok := value.(string)
		if !ok || name == "" {
			return nil, fmt.Errorf("cypher: LOAD CSV URL must evaluate to a non-empty string")
		}
		access := LoadCSVAccess{}
		if authorize, ok := ctx.params[LoadCSVAuthorizerParam].(LoadCSVAuthorizer); ok {
			access, err = authorize(name)
			if err != nil {
				return nil, err
			}
		}
		var reader io.Reader
		var closeFn func()
		cache, _ := ctx.params[LoadCSVSourceCacheParam].(*LoadCSVSourceCache)
		if cache != nil {
			reader, closeFn, err = cache.open(name, access, func() (io.Reader, func(), error) {
				return openCSVSource(name, access)
			})
		} else {
			reader, closeFn, err = openCSVSource(name, access)
		}
		if err != nil {
			return nil, err
		}
		fileName := loadCSVSourceName(name)
		if isRemoteCSVSource(name) {
			if cachedPath := cache.path(name, access); cachedPath != "" {
				fileName = cachedPath
			} else {
				var removeSpool func()
				reader, fileName, closeFn, removeSpool, err = spoolRemoteCSVSource(reader, closeFn)
				if err != nil {
					return nil, err
				}
				if cleanup, _ := ctx.params[queryResourceCleanupParam].(*queryResourceCleanup); cleanup != nil {
					cleanup.add(removeSpool)
				} else {
					closeSource := closeFn
					closeFn = func() {
						closeSource()
						removeSpool()
					}
				}
			}
		}
		comma := ','
		if c.FieldTerminator != nil {
			sep, err := evalExpr(outer, ctx, c.FieldTerminator)
			if err != nil {
				closeFn()
				return nil, err
			}
			s, ok := sep.(string)
			if !ok || len([]rune(s)) != 1 {
				closeFn()
				return nil, fmt.Errorf("cypher: FIELDTERMINATOR must be a single character")
			}
			comma = []rune(s)[0]
		}
		reader = configureCSVQuoteEscapingReader(reader, comma)
		csvr := csv.NewReader(reader)
		csvr.FieldsPerRecord = -1
		csvr.Comma = comma
		var headers []string
		if c.WithHeaders {
			headers, err = csvr.Read()
			if err == io.EOF {
				closeFn()
				continue
			}
			if err != nil {
				closeFn()
				return nil, fmt.Errorf("cypher: LOAD CSV: %w", err)
			}
			RecordQueryProgress(ctx.params, "fileLinesRead", 1)
		}
		for {
			record, readErr := csvr.Read()
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				closeFn()
				return nil, fmt.Errorf("cypher: LOAD CSV: %w", readErr)
			}
			lineNumber, _ := csvr.FieldPos(0)
			var value any = stringsToAny(record)
			if c.WithHeaders {
				m := make(map[string]any, len(headers))
				for i, header := range headers {
					if i < len(record) {
						m[header] = csvFieldValue(record[i])
					} else {
						m[header] = nil
					}
				}
				value = m
			}
			next := cloneRow(outer)
			RecordQueryProgress(ctx.params, "fileLinesRead", 1)
			next[c.As] = value
			next[loadCSVFileRowKey] = fileName
			next[loadCSVLineRowKey] = int64(lineNumber)
			out = append(out, next)
		}
		closeFn()
	}
	return out, nil
}

func loadCSVSourceName(source string) string {
	parsed, err := url.Parse(source)
	if err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") {
		return source
	}
	path := source
	if err == nil && parsed.Scheme == "file" {
		path = parsed.Path
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(absolute)
}

func isRemoteCSVSource(source string) bool {
	parsed, err := url.Parse(source)
	return err == nil && (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https"))
}

func spoolRemoteCSVSource(reader io.Reader, closeSource func()) (io.Reader, string, func(), func(), error) {
	return spoolRemoteCSVSourceWith(reader, closeSource,
		func() (*os.File, error) { return os.CreateTemp("", "grafqlite-loadcsv-remote-*.csv") },
		filepath.Abs,
	)
}

func spoolRemoteCSVSourceWith(reader io.Reader, closeSource func(), createTemp func() (*os.File, error), resolvePath func(string) (string, error)) (io.Reader, string, func(), func(), error) {
	file, err := createTemp()
	if err != nil {
		closeSource()
		return nil, "", func() {}, func() {}, fmt.Errorf("cypher: LOAD CSV: stage remote source: %w", err)
	}
	path, err := resolvePath(file.Name())
	if err != nil {
		closeSource()
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, "", func() {}, func() {}, fmt.Errorf("cypher: LOAD CSV: resolve staged source path: %w", err)
	}
	closeFn := func() {
		closeSource()
		_ = file.Close()
	}
	removeFn := func() {
		_ = os.Remove(file.Name())
	}
	return io.TeeReader(reader, file), path, closeFn, removeFn, nil
}

func stringsToAny(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = csvFieldValue(value)
	}
	return out
}

func csvFieldValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func openCSVSource(source string, access LoadCSVAccess) (io.Reader, func(), error) {
	if parsed, err := url.Parse(source); err == nil && strings.EqualFold(parsed.Scheme, "ftp") {
		if strings.EqualFold(filepath.Ext(parsed.Path), ".zip") {
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV cannot load ZIP archives from remote URLs")
		}
		body, err := openFTPCSVSource(parsed, access)
		if err != nil {
			return nil, func() {}, err
		}
		reader, closeFn, err := openRemoteCSVBody(source, &http.Response{Body: body, Header: make(http.Header)})
		if err != nil {
			_ = body.Close()
			return nil, func() {}, err
		}
		return reader, closeFn, nil
	}
	if parsed, err := url.Parse(source); err == nil && (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")) {
		client := http.DefaultClient
		var transport *http.Transport
		if access.ResolvedIP != "" {
			hostname := parsed.Hostname()
			port := parsed.Port()
			if port == "" {
				if parsed.Scheme == "https" {
					port = "443"
				} else {
					port = "80"
				}
			}
			transport = &http.Transport{
				TLSClientConfig: &tls.Config{ServerName: hostname},
				DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(access.ResolvedIP, port))
				},
			}
			client = &http.Client{
				Transport: transport,
				CheckRedirect: func(request *http.Request, via []*http.Request) error {
					if len(via) > 0 && !strings.EqualFold(request.URL.Hostname(), via[0].URL.Hostname()) {
						return fmt.Errorf("cypher: LOAD CSV CIDR authorization does not allow cross-host redirects")
					}
					return nil
				},
			}
		}
		request, err := http.NewRequest(http.MethodGet, source, nil)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: invalid LOAD CSV URL: %w", err)
		}
		request.Header.Set("Accept-Encoding", "gzip, deflate")
		resp, err := client.Do(request)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: %w", err)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			resp.Body.Close()
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: HTTP status %s", resp.Status)
		}
		reader, closeReader, err := openRemoteCSVBody(source, resp)
		if err != nil {
			_ = resp.Body.Close()
			if transport != nil {
				transport.CloseIdleConnections()
			}
			return nil, func() {}, err
		}
		return reader, func() {
			closeReader()
			if transport != nil {
				transport.CloseIdleConnections()
			}
		}, nil
	}
	path := source
	if strings.HasPrefix(path, "file://") {
		parsed, err := url.Parse(path)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: invalid LOAD CSV URL: %w", err)
		}
		if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV file URL must not specify a remote host")
		}
		path = parsed.Path
	}
	return openLocalCSVSource(path)
}

func openRemoteCSVBody(source string, response *http.Response) (io.Reader, func(), error) {
	parsed, err := url.Parse(source)
	if err != nil {
		return nil, func() {}, fmt.Errorf("cypher: invalid LOAD CSV URL: %w", err)
	}
	if strings.EqualFold(filepath.Ext(parsed.Path), ".zip") {
		return nil, func() {}, fmt.Errorf("cypher: LOAD CSV cannot load ZIP archives from remote URLs")
	}
	encoding := strings.ToLower(strings.TrimSpace(response.Header.Get("Content-Encoding")))
	if response.Uncompressed {
		// net/http already decoded a gzip Content-Encoding added implicitly by
		// the default transport; do not decode a second time based on the URL.
		encoding = ""
	} else if encoding == "" {
		switch strings.ToLower(filepath.Ext(parsed.Path)) {
		case ".gz":
			encoding = "gzip"
		case ".deflate":
			encoding = "deflate"
		}
	}
	switch encoding {
	case "", "identity":
		return response.Body, func() { _ = response.Body.Close() }, nil
	case "gzip":
		reader, err := gzip.NewReader(response.Body)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: open remote gzip source: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = response.Body.Close()
		}, nil
	case "deflate":
		reader, err := zlib.NewReader(response.Body)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: open remote deflate source: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = response.Body.Close()
		}, nil
	default:
		return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: unsupported remote content encoding %q", encoding)
	}
}

type ftpCSVDataSource struct {
	data       net.Conn
	control    *textproto.Conn
	controlNet net.Conn
	closeOnce  sync.Once
}

func (s *ftpCSVDataSource) Read(buffer []byte) (int, error) {
	return s.data.Read(buffer)
}

func (s *ftpCSVDataSource) Close() error {
	var closeErr error
	s.closeOnce.Do(func() {
		closeErr = s.data.Close()
		_ = s.controlNet.SetDeadline(time.Now().Add(5 * time.Second))
		if code, _, err := s.control.ReadResponse(-1); err == nil && (code == 226 || code == 250) {
			_, _, _ = ftpCommand(s.control, "QUIT")
		}
		_ = s.control.Close()
		_ = s.controlNet.Close()
	})
	return closeErr
}

func openFTPCSVSource(parsed *url.URL, access LoadCSVAccess) (io.ReadCloser, error) {
	host := parsed.Hostname()
	if host == "" {
		return nil, fmt.Errorf("cypher: invalid LOAD CSV FTP URL: missing host")
	}
	port := parsed.Port()
	if port == "" {
		port = "21"
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return nil, fmt.Errorf("cypher: invalid LOAD CSV FTP port %q", port)
	}

	connectIP := access.ResolvedIP
	if connectIP == "" {
		resolveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		addresses, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("cypher: resolve LOAD CSV FTP host: %w", err)
		}
		if len(addresses) == 0 {
			return nil, fmt.Errorf("cypher: resolve LOAD CSV FTP host: no addresses")
		}
		connectIP = addresses[0].IP.String()
	}

	dialer := net.Dialer{Timeout: 10 * time.Second}
	controlNet, err := dialer.Dial("tcp", net.JoinHostPort(connectIP, port))
	if err != nil {
		return nil, fmt.Errorf("cypher: connect to LOAD CSV FTP server: %w", err)
	}
	control := textproto.NewConn(controlNet)
	closeControl := func() {
		_ = control.Close()
		_ = controlNet.Close()
	}
	if code, message, err := control.ReadResponse(-1); err != nil || code != 220 {
		closeControl()
		return nil, fmt.Errorf("cypher: LOAD CSV FTP greeting failed: code %d: %s (%v)", code, message, err)
	}

	user, password := "anonymous", "anonymous@"
	if parsed.User != nil {
		user = parsed.User.Username()
		if supplied, ok := parsed.User.Password(); ok {
			password = supplied
		} else {
			password = ""
		}
	}
	if !safeFTPCommandArgument(user) || !safeFTPCommandArgument(password) {
		closeControl()
		return nil, fmt.Errorf("cypher: invalid CR/LF or NUL in LOAD CSV FTP credentials")
	}
	code, message, err := ftpCommand(control, "USER %s", user)
	if err != nil {
		closeControl()
		return nil, fmt.Errorf("cypher: LOAD CSV FTP USER failed: %w", err)
	}
	if code == 331 {
		code, message, err = ftpCommand(control, "PASS %s", password)
		if err != nil {
			closeControl()
			return nil, fmt.Errorf("cypher: LOAD CSV FTP PASS failed: %w", err)
		}
	}
	if code != 230 && code != 202 {
		closeControl()
		return nil, fmt.Errorf("cypher: LOAD CSV FTP login rejected: code %d: %s", code, message)
	}
	if code, message, err = ftpCommand(control, "TYPE I"); err != nil || code != 200 {
		closeControl()
		return nil, fmt.Errorf("cypher: LOAD CSV FTP binary mode failed: code %d: %s (%v)", code, message, err)
	}

	dataPort, err := ftpPassivePort(control)
	if err != nil {
		closeControl()
		return nil, err
	}
	dataConn, err := dialer.Dial("tcp", net.JoinHostPort(connectIP, strconv.Itoa(dataPort)))
	if err != nil {
		closeControl()
		return nil, fmt.Errorf("cypher: connect to LOAD CSV FTP data port: %w", err)
	}
	remotePath := parsed.Path
	if remotePath == "" {
		remotePath = "/"
	}
	if !safeFTPCommandArgument(remotePath) {
		_ = dataConn.Close()
		closeControl()
		return nil, fmt.Errorf("cypher: invalid CR/LF or NUL in LOAD CSV FTP path")
	}
	code, message, err = ftpCommand(control, "RETR %s", remotePath)
	if err != nil || code != 125 && code != 150 {
		_ = dataConn.Close()
		closeControl()
		return nil, fmt.Errorf("cypher: LOAD CSV FTP RETR failed: code %d: %s (%v)", code, message, err)
	}
	return &ftpCSVDataSource{data: dataConn, control: control, controlNet: controlNet}, nil
}

func ftpCommand(control *textproto.Conn, format string, args ...any) (int, string, error) {
	id, err := control.Cmd(format, args...)
	if err != nil {
		return 0, "", err
	}
	control.StartResponse(id)
	defer control.EndResponse(id)
	return control.ReadResponse(-1)
}

func ftpPassivePort(control *textproto.Conn) (int, error) {
	code, message, err := ftpCommand(control, "EPSV")
	if err == nil && code == 229 {
		start, end := strings.LastIndex(message, "("), strings.LastIndex(message, ")")
		if start >= 0 && end > start+1 {
			payload := message[start+1 : end]
			delimiter := payload[0]
			parts := strings.Split(payload, string(delimiter))
			if len(parts) >= 5 {
				if port, parseErr := strconv.Atoi(parts[len(parts)-2]); parseErr == nil && port > 0 && port <= 65535 {
					return port, nil
				}
			}
		}
		return 0, fmt.Errorf("cypher: invalid LOAD CSV FTP EPSV response %q", message)
	}
	code, message, err = ftpCommand(control, "PASV")
	if err != nil || code != 227 {
		return 0, fmt.Errorf("cypher: LOAD CSV FTP passive mode failed: code %d: %s (%v)", code, message, err)
	}
	start, end := strings.LastIndex(message, "("), strings.LastIndex(message, ")")
	if start < 0 || end <= start {
		return 0, fmt.Errorf("cypher: invalid LOAD CSV FTP PASV response %q", message)
	}
	parts := strings.Split(message[start+1:end], ",")
	if len(parts) != 6 {
		return 0, fmt.Errorf("cypher: invalid LOAD CSV FTP PASV response %q", message)
	}
	hi, hiErr := strconv.Atoi(strings.TrimSpace(parts[4]))
	lo, loErr := strconv.Atoi(strings.TrimSpace(parts[5]))
	if hiErr != nil || loErr != nil || hi < 0 || hi > 255 || lo < 0 || lo > 255 {
		return 0, fmt.Errorf("cypher: invalid LOAD CSV FTP PASV port in %q", message)
	}
	port := hi*256 + lo
	if port == 0 {
		return 0, fmt.Errorf("cypher: invalid LOAD CSV FTP PASV port in %q", message)
	}
	return port, nil
}

func safeFTPCommandArgument(value string) bool {
	return !strings.ContainsAny(value, "\r\n\x00")
}

func openLocalCSVSource(path string) (io.Reader, func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: %w", err)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".gz":
		reader, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: open gzip source: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = f.Close()
		}, nil
	case ".zip":
		_ = f.Close()
		archive, err := zip.OpenReader(path)
		if err != nil {
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: open ZIP source: %w", err)
		}
		var csvFile *zip.File
		for _, entry := range archive.File {
			if entry.FileInfo().IsDir() {
				continue
			}
			if csvFile != nil {
				_ = archive.Close()
				return nil, func() {}, fmt.Errorf("cypher: LOAD CSV ZIP source must contain exactly one file")
			}
			csvFile = entry
		}
		if csvFile == nil {
			_ = archive.Close()
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV ZIP source must contain exactly one file")
		}
		reader, err := csvFile.Open()
		if err != nil {
			_ = archive.Close()
			return nil, func() {}, fmt.Errorf("cypher: LOAD CSV: open ZIP entry: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = archive.Close()
		}, nil
	}
	return f, func() { _ = f.Close() }, nil
}
