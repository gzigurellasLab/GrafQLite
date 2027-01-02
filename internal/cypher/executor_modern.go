package cypher

import (
	"archive/zip"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"errors"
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

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage"
)

func execLet(ctx *EvalCtx, rows []row, c LetClause) ([]row, error) {
	out := make([]row, 0, len(rows))
	for _, in := range rows {
		values := make([]any, len(c.Items))
		for index, item := range c.Items {
			value, err := evalStored(in, ctx, item.Expr)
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

func loadCSVSourceName(source string) string {
	parsed, err := url.Parse(source)
	if err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") || cloudstorage.IsURI(source) {
		return source
	}
	path := source
	if err == nil && parsed.Scheme == "file" {
		path = parsed.Path
	}
	absolute, err := filepath.Abs(importPath(path))
	if err != nil {
		return filepath.Clean(path)
	}
	return filepath.Clean(absolute)
}

func isRemoteCSVSource(source string) bool {
	parsed, err := url.Parse(source)
	return cloudstorage.IsURI(source) || err == nil && (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https"))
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

func openCSVSource(source string, access LoadCSVAccess) (io.Reader, func(), error) {
	if parsed, err := url.Parse(source); err == nil && strings.EqualFold(parsed.Scheme, "ftp") {
		if strings.EqualFold(filepath.Ext(parsed.Path), ".zip") {
			return nil, func() {}, fmt.Errorf("cannot load ZIP archives from remote URLs")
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
	if cloudstorage.IsURI(source) {
		address, err := CloudAddress(source)
		if err != nil {
			return nil, func() {}, err
		}
		client, closeClient := csvClient(address, access)
		return openCSVResponse(source, closeClient, func() (*http.Response, error) {
			options := cloudOptions()
			options.Client = client
			// The privileges allow one address, and another region has another.
			options.OtherRegions = options.OtherRegions && access.ResolvedIP == ""
			return cloudstorage.Get(context.Background(), source, options)
		})
	}
	if parsed, err := url.Parse(source); err == nil && (strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https")) {
		client, closeClient := csvClient(parsed, access)
		return openCSVResponse(source, closeClient, func() (*http.Response, error) {
			request, err := http.NewRequest(http.MethodGet, source, nil)
			if err != nil {
				return nil, fmt.Errorf("invalid URL: %w", err)
			}
			request.Header.Set("Accept-Encoding", "gzip, deflate")
			response, err := client.Do(request)
			if err != nil {
				return nil, err
			}
			if response.StatusCode < 200 || response.StatusCode >= 300 {
				_ = response.Body.Close()
				return nil, fmt.Errorf("HTTP status %s", response.Status)
			}
			return response, nil
		})
	}
	if settingNamed(fileURLSetting).current() != "true" {
		return nil, func() {}, &CSVSourceError{source, fmt.Sprintf("Cannot load from URL '%s': configuration property '%s' is false", source, fileURLSetting), nil}
	}
	path := source
	if parsed, err := url.Parse(path); err == nil && parsed.Scheme == "file" && parsed.Opaque == "" {
		if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			return nil, func() {}, errors.New("the URL has a remote host")
		}
		path = parsed.Path
	}
	return openLocalCSVSource(importPath(path))
}

// cloudOptions returns what the settings say about cloud storage.
func cloudOptions() cloudstorage.Options {
	return cloudstorage.Options{
		OtherRegions:   settingNamed(otherRegionsSetting).current() == "true",
		AzureSuffix:    settingNamed(azureSuffixSetting).current(),
		AzureAuthority: settingNamed(azureAuthoritySetting).current(),
	}
}

// CloudAddress returns the web address of an object of cloud storage that LOAD
// CSV names, such as s3://bucket/name.
func CloudAddress(source string) (*url.URL, error) {
	return cloudstorage.Address(source, cloudOptions())
}

// csvClient returns the client that asks for a web address. If the privileges
// of the user allow only an IP address, it connects to no other.
func csvClient(address *url.URL, access LoadCSVAccess) (*http.Client, func()) {
	if access.ResolvedIP == "" {
		return http.DefaultClient, func() {}
	}
	port := address.Port()
	if port == "" {
		port = "80"
		if strings.EqualFold(address.Scheme, "https") {
			port = "443"
		}
	}
	transport := &http.Transport{
		TLSClientConfig: &tls.Config{ServerName: address.Hostname()},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(access.ResolvedIP, port))
		},
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if len(via) > 0 && !strings.EqualFold(request.URL.Hostname(), via[0].URL.Hostname()) {
				return fmt.Errorf("CIDR authorization does not allow cross-host redirects")
			}
			return nil
		},
	}, transport.CloseIdleConnections
}

// openCSVResponse asks for a source and returns its contents, decompressed.
func openCSVResponse(source string, closeClient func(), ask func() (*http.Response, error)) (io.Reader, func(), error) {
	response, err := ask()
	if err != nil {
		closeClient()
		return nil, func() {}, err
	}
	reader, closeReader, err := openRemoteCSVBody(source, response)
	if err != nil {
		_ = response.Body.Close()
		closeClient()
		return nil, func() {}, err
	}
	return reader, func() {
		closeReader()
		closeClient()
	}, nil
}

func openRemoteCSVBody(source string, response *http.Response) (io.Reader, func(), error) {
	parsed, err := url.Parse(source)
	if err != nil {
		return nil, func() {}, fmt.Errorf("invalid URL: %w", err)
	}
	if strings.EqualFold(filepath.Ext(parsed.Path), ".zip") {
		return nil, func() {}, fmt.Errorf("cannot load ZIP archives from remote URLs")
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
			return nil, func() {}, fmt.Errorf("open remote gzip source: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = response.Body.Close()
		}, nil
	case "deflate":
		reader, err := zlib.NewReader(response.Body)
		if err != nil {
			return nil, func() {}, fmt.Errorf("open remote deflate source: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = response.Body.Close()
		}, nil
	default:
		return nil, func() {}, fmt.Errorf("unsupported remote content encoding %q", encoding)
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
		return nil, fmt.Errorf("invalid FTP URL: missing host")
	}
	port := parsed.Port()
	if port == "" {
		port = "21"
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return nil, fmt.Errorf("invalid FTP port %q", port)
	}

	connectIP := access.ResolvedIP
	if connectIP == "" {
		resolveCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		addresses, err := net.DefaultResolver.LookupIPAddr(resolveCtx, host)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("resolve FTP host: %w", err)
		}
		if len(addresses) == 0 {
			return nil, fmt.Errorf("resolve FTP host: no addresses")
		}
		connectIP = addresses[0].IP.String()
	}

	dialer := net.Dialer{Timeout: 10 * time.Second}
	controlNet, err := dialer.Dial("tcp", net.JoinHostPort(connectIP, port))
	if err != nil {
		return nil, fmt.Errorf("connect to FTP server: %w", err)
	}
	control := textproto.NewConn(controlNet)
	closeControl := func() {
		_ = control.Close()
		_ = controlNet.Close()
	}
	if code, message, err := control.ReadResponse(-1); err != nil || code != 220 {
		closeControl()
		return nil, fmt.Errorf("FTP greeting failed: code %d: %s (%v)", code, message, err)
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
		return nil, fmt.Errorf("invalid CR/LF or NUL in FTP credentials")
	}
	code, message, err := ftpCommand(control, "USER %s", user)
	if err != nil {
		closeControl()
		return nil, fmt.Errorf("FTP USER failed: %w", err)
	}
	if code == 331 {
		code, message, err = ftpCommand(control, "PASS %s", password)
		if err != nil {
			closeControl()
			return nil, fmt.Errorf("FTP PASS failed: %w", err)
		}
	}
	if code != 230 && code != 202 {
		closeControl()
		return nil, fmt.Errorf("FTP login rejected: code %d: %s", code, message)
	}
	if code, message, err = ftpCommand(control, "TYPE I"); err != nil || code != 200 {
		closeControl()
		return nil, fmt.Errorf("FTP binary mode failed: code %d: %s (%v)", code, message, err)
	}

	dataPort, err := ftpPassivePort(control)
	if err != nil {
		closeControl()
		return nil, err
	}
	dataConn, err := dialer.Dial("tcp", net.JoinHostPort(connectIP, strconv.Itoa(dataPort)))
	if err != nil {
		closeControl()
		return nil, fmt.Errorf("connect to FTP data port: %w", err)
	}
	remotePath := parsed.Path
	if remotePath == "" {
		remotePath = "/"
	}
	if !safeFTPCommandArgument(remotePath) {
		_ = dataConn.Close()
		closeControl()
		return nil, fmt.Errorf("invalid CR/LF or NUL in FTP path")
	}
	code, message, err = ftpCommand(control, "RETR %s", remotePath)
	if err != nil || code != 125 && code != 150 {
		_ = dataConn.Close()
		closeControl()
		return nil, fmt.Errorf("FTP RETR failed: code %d: %s (%v)", code, message, err)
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
		return 0, fmt.Errorf("invalid FTP EPSV response %q", message)
	}
	code, message, err = ftpCommand(control, "PASV")
	if err != nil || code != 227 {
		return 0, fmt.Errorf("FTP passive mode failed: code %d: %s (%v)", code, message, err)
	}
	start, end := strings.LastIndex(message, "("), strings.LastIndex(message, ")")
	if start < 0 || end <= start {
		return 0, fmt.Errorf("invalid FTP PASV response %q", message)
	}
	parts := strings.Split(message[start+1:end], ",")
	if len(parts) != 6 {
		return 0, fmt.Errorf("invalid FTP PASV response %q", message)
	}
	hi, hiErr := strconv.Atoi(strings.TrimSpace(parts[4]))
	lo, loErr := strconv.Atoi(strings.TrimSpace(parts[5]))
	if hiErr != nil || loErr != nil || hi < 0 || hi > 255 || lo < 0 || lo > 255 {
		return 0, fmt.Errorf("invalid FTP PASV port in %q", message)
	}
	port := hi*256 + lo
	if port == 0 {
		return 0, fmt.Errorf("invalid FTP PASV port in %q", message)
	}
	return port, nil
}

func safeFTPCommandArgument(value string) bool {
	return !strings.ContainsAny(value, "\r\n\x00")
}

func openLocalCSVSource(path string) (io.Reader, func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, func() {}, err
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".gz":
		reader, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return nil, func() {}, fmt.Errorf("open gzip source: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = f.Close()
		}, nil
	case ".zip":
		_ = f.Close()
		archive, err := zip.OpenReader(path)
		if err != nil {
			return nil, func() {}, fmt.Errorf("open ZIP source: %w", err)
		}
		var csvFile *zip.File
		for _, entry := range archive.File {
			if entry.FileInfo().IsDir() {
				continue
			}
			if csvFile != nil {
				_ = archive.Close()
				return nil, func() {}, fmt.Errorf("ZIP source must contain exactly one file")
			}
			csvFile = entry
		}
		if csvFile == nil {
			_ = archive.Close()
			return nil, func() {}, fmt.Errorf("ZIP source must contain exactly one file")
		}
		reader, err := csvFile.Open()
		if err != nil {
			_ = archive.Close()
			return nil, func() {}, fmt.Errorf("open ZIP entry: %w", err)
		}
		return reader, func() {
			_ = reader.Close()
			_ = archive.Close()
		}, nil
	}
	return f, func() { _ = f.Close() }, nil
}
