// Command gql is the GrafQLite CLI for the single-file property-graph database.
//
// Subcommands:
//
//	gql init  <file.db|file.gqlite>   create an empty database
//	gql query <file.db|file.gqlite> "<cypher>" run any query, print JSON
//	gql stats <file.db|file.gqlite>  print node/rel counts, labels, types
//	gql check <file.db|file.gqlite>  validate storage and schema catalogs
//	gql backup <source.db|source.gqlite> <dest.db|dest.gqlite|dest.gqlb> create a checkpointed backup copy
//	gql restore <backup.gqlb|backup.gqlite> <file.db|file.gqlite> restore and validate a backup
//	gql convert <source.db|source.gqlite> <destination.db|destination.gqlite> convert storage format
//	gql mcp   <file.db>              serve the MCP protocol over stdio
//	gql serve-root <directory>       serve a named-database catalog over Bolt
package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/mcpserver"
	"github.com/gzigurellasLab/GrafQLite/internal/memlimit"
	"github.com/gzigurellasLab/GrafQLite/internal/webserver"
)

// buildVersion can be overridden at build time with -ldflags. Development
// builds intentionally report "dev" rather than pretending to be a release.
var buildVersion = "dev"

type reloadableTLSCertificate struct {
	certificateFile string
	privateKeyFile  string
	current         atomic.Pointer[tls.Certificate]
}

func newReloadableTLSConfig(certificateFile, privateKeyFile string) (*tls.Config, func() error, error) {
	store := &reloadableTLSCertificate{certificateFile: certificateFile, privateKeyFile: privateKeyFile}
	if err := store.reload(); err != nil {
		return nil, nil, err
	}
	config := &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: store.getCertificate,
	}
	return config, store.reload, nil
}

func (r *reloadableTLSCertificate) getCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	certificate := r.current.Load()
	if certificate == nil {
		return nil, fmt.Errorf("TLS certificate is not loaded")
	}
	return certificate, nil
}

func (r *reloadableTLSCertificate) reload() error {
	certificate, err := tls.LoadX509KeyPair(r.certificateFile, r.privateKeyFile)
	if err != nil {
		return fmt.Errorf("load TLS certificate: %w", err)
	}
	r.current.Store(&certificate)
	return nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	if len(os.Args) >= 3 && (os.Args[2] == "-h" || os.Args[2] == "--help") {
		printUsage(os.Stdout)
		return
	}
	switch os.Args[1] {
	case "init":
		cmdInit(os.Args[2:])
	case "query":
		cmdQuery(os.Args[2:])
	case "stats":
		cmdStats(os.Args[2:])
	case "check":
		cmdCheck(os.Args[2:])
	case "backup":
		cmdBackup(os.Args[2:])
	case "restore":
		cmdRestore(os.Args[2:])
	case "convert":
		cmdConvert(os.Args[2:])
	case "mcp":
		cmdMCP(os.Args[2:])
	case "memory-mcp":
		cmdMemoryMCP(os.Args[2:])
	case "serve":
		cmdServe(os.Args[2:])
	case "serve-root":
		cmdServeRoot(os.Args[2:])
	case "help", "-h", "--help":
		printUsage(os.Stdout)
	case "version", "-v", "--version":
		fmt.Printf("GrafQLite %s\n", buildVersion)
	default:
		fmt.Fprintf(os.Stderr, "gql: unknown command %q\n", os.Args[1])
		usage()
	}
}

func usage() {
	printUsage(os.Stderr)
	os.Exit(2)
}

func printUsage(w *os.File) {
	fmt.Fprint(w, `usage:
	gql init  <file.db|file.gqlite>
	gql query <file.db|file.gqlite> "<cypher>" [--params JSON | --params-file FILE]
	gql stats <file.db|file.gqlite>
	gql check <file.db|file.gqlite>
	gql backup <source.db|source.gqlite> <dest.db|dest.gqlite|dest.gqlb>
	gql restore <backup.gqlb|backup.gqlite> <file.db|file.gqlite>
	gql convert <source.db|source.gqlite> <destination.db|destination.gqlite>
	gql mcp   <file.db>
	gql memory-mcp             serve curated GrafQLite memory tools over Bolt (env-configured)
	gql serve <file.db> [--listen ADDR] [--port N] [--user USER --password PASS]
	                    [--reader-user USER --reader-password PASS]
	                    [--writer-user USER --writer-password PASS]
	                    [--tls-cert FILE --tls-key FILE] [--web]
	                    [--web-listen ADDR --web-port N]
	gql serve-root <directory> [--listen ADDR] [--port N] [--user USER --password PASS]
	                         [--reader-user USER --reader-password PASS]
	                         [--writer-user USER --writer-password PASS]
	                         [--tls-cert FILE --tls-key FILE]
	gql version
`)
}

func openCLI(path string) (*db.DB, error) {
	if strings.HasSuffix(path, ".gqlite") {
		return db.OpenSingleFile(path)
	}
	return db.Open(path)
}

func needExactArgs(args []string, n int) {
	if len(args) != n {
		fatal(fmt.Errorf("expected %d argument(s), got %d", n, len(args)))
	}
}

func needAtLeastArgs(args []string, n int) {
	if len(args) < n {
		fatal(fmt.Errorf("expected at least %d argument(s), got %d", n, len(args)))
	}
}

func cmdInit(args []string) {
	needExactArgs(args, 1)
	d, err := openCLI(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	fmt.Printf("initialized %s\n", d.Path())
}

// splitQueryArgs separates the cypher text from --params / --params-file flags.
func splitQueryArgs(args []string) (query string, paramsJSON string, err error) {
	if len(args) < 2 {
		return "", "", fmt.Errorf("expected database path and cypher argument")
	}
	querySeen := false
	for i := 1; i < len(args); i++ {
		switch args[i] {
		case "--params":
			if i+1 >= len(args) {
				return "", "", fmt.Errorf("missing value for --params")
			}
			paramsJSON = args[i+1]
			i++
		case "--params-file":
			if i+1 >= len(args) {
				return "", "", fmt.Errorf("missing value for --params-file")
			}
			data, rerr := os.ReadFile(args[i+1])
			if rerr != nil {
				return "", "", rerr
			}
			paramsJSON = string(data)
			i++
		default:
			if strings.HasPrefix(args[i], "--") {
				return "", "", fmt.Errorf("unknown flag %q", args[i])
			}
			if querySeen {
				return "", "", fmt.Errorf("multiple cypher arguments; quote the statement as one argument")
			}
			query = args[i]
			querySeen = true
		}
	}
	if query == "" {
		return "", "", fmt.Errorf("missing cypher argument")
	}
	return query, paramsJSON, nil
}

func cmdQuery(args []string) {
	needAtLeastArgs(args, 2)
	query, paramsJSON, err := splitQueryArgs(args)
	if err != nil {
		fatal(err)
	}
	d, err := openCLI(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	var params cypher.Params
	if strings.TrimSpace(paramsJSON) != "" {
		if err := json.Unmarshal([]byte(paramsJSON), &params); err != nil {
			fatal(fmt.Errorf("invalid --params JSON: %w", err))
		}
	}
	res, err := d.QueryParams(query, params)
	if err != nil {
		fatal(err)
	}
	printResult(res)
}

func cmdStats(args []string) {
	needExactArgs(args, 1)
	d, err := openCLI(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	stats := d.Stats()
	out, _ := json.MarshalIndent(stats, "", "  ")
	fmt.Println(string(out))
}

func cmdCheck(args []string) {
	needExactArgs(args, 1)
	d, err := openCLI(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	if err := d.CheckIntegrity(); err != nil {
		fatal(err)
	}
	fmt.Printf("integrity OK: %s\n", d.Path())
}

func cmdBackup(args []string) {
	needExactArgs(args, 2)
	if !strings.HasSuffix(args[1], ".gqlb") && strings.HasSuffix(args[0], ".gqlite") != strings.HasSuffix(args[1], ".gqlite") {
		fatal(fmt.Errorf("backup cannot change storage format; use a matching destination suffix or a .gqlb archive"))
	}
	d, err := openCLI(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	var backupErr error
	if strings.HasSuffix(args[1], ".gqlb") {
		backupErr = d.BackupArchive(args[1])
	} else {
		backupErr = d.Backup(args[1])
	}
	if backupErr != nil {
		fatal(backupErr)
	}
	if strings.HasSuffix(args[1], ".gqlb") {
		fmt.Printf("backup OK: %s\n", args[1])
		return
	}
	copy, err := openCLI(args[1])
	if err != nil {
		fatal(fmt.Errorf("validate backup: %w", err))
	}
	if err := copy.CheckIntegrity(); err != nil {
		_ = copy.Close()
		fatal(fmt.Errorf("validate backup: %w", err))
	}
	_ = copy.Close()
	fmt.Printf("backup OK: %s\n", args[1])
}

func cmdRestore(args []string) {
	needExactArgs(args, 2)
	if strings.HasSuffix(args[0], ".gqlite") && !strings.HasSuffix(args[1], ".gqlite") {
		fatal(fmt.Errorf("native .gqlite restore requires a .gqlite destination; cross-format conversion is not supported"))
	}
	var err error
	if strings.HasSuffix(args[0], ".gqlite") && strings.HasSuffix(args[1], ".gqlite") {
		err = db.RestoreSingleFile(args[0], args[1])
	} else {
		err = db.RestoreArchive(args[0], args[1])
	}
	if err != nil {
		fatal(err)
	}
	fmt.Printf("restore OK: %s\n", args[1])
}

func cmdConvert(args []string) {
	needExactArgs(args, 2)
	if err := db.Convert(args[0], args[1]); err != nil {
		fatal(err)
	}
	fmt.Printf("convert OK: %s\n", args[1])
}

func printResult(res *cypher.Result) {
	b, err := marshalQueryResult(res)
	if err != nil {
		fatal(err)
	}
	fmt.Println(string(b))
}

func marshalQueryResult(res *cypher.Result) ([]byte, error) {
	out := map[string]any{"columns": res.Columns, "rows": res.Rows}
	if res.Plan != nil {
		out["plan"] = res.Plan
	}
	if res.Profile != nil {
		out["profile"] = res.Profile
	}
	return json.MarshalIndent(out, "", "  ")
}

func cmdMCP(args []string) {
	needExactArgs(args, 1)
	if err := mcpserver.Run(args[0]); err != nil {
		fatal(err)
	}
}

func cmdMemoryMCP(args []string) {
	needExactArgs(args, 0)
	if err := mcpserver.RunBoltMemory(os.Getenv("GQL_BOLT_URI"), os.Getenv("GQL_DATABASE"), os.Getenv("GQL_USERNAME"), os.Getenv("GQL_PASSWORD")); err != nil {
		fatal(err)
	}
}

// cmdServe opens the database and serves it over the Bolt wire protocol on a TCP port,
// compatible with standard neo4j drivers (e.g. bolt://localhost:<port>).
func cmdServe(args []string) {
	memlimit.Start()
	needAtLeastArgs(args, 1)
	dbPath := args[0]
	port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile, err := parseServeOptions(args[1:])
	if err != nil {
		fatal(err)
	}
	webEnabled, webPort, webListen, err := parseWebOptions(args[1:])
	if err != nil {
		fatal(err)
	}
	d, err := openCLI(dbPath)
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	var srv *boltserver.Server
	users := configuredUsers(user, password, readerUser, readerPassword, writerUser, writerPassword)
	if err := validateServeSecurity(listen, users); err != nil {
		fatal(err)
	}
	if len(users) != 0 {
		srv = boltserver.NewServerWithUsers(d, "GrafQLite 1.0", users)
	} else {
		srv = boltserver.NewServer(d, "GrafQLite 1.0")
	}
	addr := net.JoinHostPort(listen, port)
	var ln net.Listener
	if certFile != "" {
		tlsConfig, reloadTLS, err := newReloadableTLSConfig(certFile, keyFile)
		if err != nil {
			fatal(err)
		}
		srv.SetTLSReloader(reloadTLS)
		ln, err = tls.Listen("tcp", addr, tlsConfig)
	} else {
		ln, err = net.Listen("tcp", addr)
	}
	if err != nil {
		fatal(err)
	}
	if webEnabled {
		if err := validateWebSecurity(webListen); err != nil {
			fatal(err)
		}
		webLn, err := net.Listen("tcp", net.JoinHostPort(webListen, webPort))
		if err != nil {
			fatal(fmt.Errorf("start web UI: %w", err))
		}
		webSrv := &http.Server{Handler: webserver.NewHandler(d)}
		go func() {
			if err := webSrv.Serve(webLn); err != nil && err != http.ErrServerClosed {
				fmt.Fprintf(os.Stderr, "gql web UI: %v\n", err)
			}
		}()
		defer webLn.Close()
		fmt.Printf("Web UI listening on http://%s (database: %s)\n", webLn.Addr(), d.Path())
	}
	fmt.Printf("Bolt server listening on %s (database: %s)\n", ln.Addr(), d.Path())
	if err := srv.Serve(ln); err != nil {
		fatal(err)
	}
}

func parseWebOptions(args []string) (enabled bool, port, listen string, err error) {
	port, listen = "8080", "127.0.0.1"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--web":
			enabled = true
		case "--web-port":
			if i+1 >= len(args) {
				return false, "", "", fmt.Errorf("missing value for --web-port")
			}
			enabled, port = true, args[i+1]
			i++
		case "--web-listen":
			if i+1 >= len(args) {
				return false, "", "", fmt.Errorf("missing value for --web-listen")
			}
			enabled, listen = true, args[i+1]
			i++
		case "--port", "-p", "--listen", "--user", "--password",
			"--reader-user", "--reader-password", "--writer-user", "--writer-password",
			"--tls-cert", "--tls-key":
			if i+1 >= len(args) {
				return false, "", "", fmt.Errorf("missing value for %s", args[i])
			}
			i++
		default:
			return false, "", "", fmt.Errorf("unknown flag %q", args[i])
		}
	}
	if err := validatePort("--web-port", port); err != nil {
		return false, "", "", err
	}
	return enabled, port, listen, nil
}

func validateWebSecurity(listen string) error {
	if listen == "localhost" {
		return nil
	}
	if ip := net.ParseIP(listen); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("refusing non-loopback web UI bind %q; use localhost or a loopback address", listen)
}

// cmdServeRoot exposes a persistent catalog of named databases over Bolt.
// Each immediate subdirectory is opened as a database; gql is created as the
// default when absent. Network and authentication options mirror serve.
func cmdServeRoot(args []string) {
	memlimit.Start()
	needAtLeastArgs(args, 1)
	root := args[0]
	port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile, err := parseServeOptions(args[1:])
	if err != nil {
		fatal(err)
	}
	m, err := db.OpenManager(root)
	if err != nil {
		fatal(err)
	}
	defer m.Close()
	var srv *boltserver.Server
	users := configuredUsers(user, password, readerUser, readerPassword, writerUser, writerPassword)
	if err := validateServeSecurity(listen, users); err != nil {
		fatal(err)
	}
	if len(users) != 0 {
		srv = boltserver.NewServerWithManagerUsers(m, "GrafQLite 1.0", users)
	} else {
		srv = boltserver.NewServerWithManager(m, "GrafQLite 1.0")
	}
	addr := net.JoinHostPort(listen, port)
	var ln net.Listener
	if certFile != "" {
		tlsConfig, reloadTLS, err := newReloadableTLSConfig(certFile, keyFile)
		if err != nil {
			fatal(err)
		}
		srv.SetTLSReloader(reloadTLS)
		ln, err = tls.Listen("tcp", addr, tlsConfig)
	} else {
		ln, err = net.Listen("tcp", addr)
	}
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Bolt server listening on %s (database root: %s)\n", ln.Addr(), m.Root())
	if err := srv.Serve(ln); err != nil {
		fatal(err)
	}
}

func parseServeOptions(args []string) (port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile string, err error) {
	port, listen = "7687", "127.0.0.1"
	user, password = os.Getenv("GQL_BOLT_USERNAME"), os.Getenv("GQL_BOLT_PASSWORD")
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--port", "-p":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			port, i = value, next
		case "--listen":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			listen, i = value, next
		case "--user":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			user, i = value, next
		case "--password":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			password, i = value, next
		case "--reader-user":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			readerUser, i = value, next
		case "--reader-password":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			readerPassword, i = value, next
		case "--writer-user":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			writerUser, i = value, next
		case "--writer-password":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			writerPassword, i = value, next
		case "--tls-cert":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			certFile, i = value, next
		case "--tls-key":
			value, next, valueErr := requiredFlagValue(args, i)
			if valueErr != nil {
				return "", "", "", "", "", "", "", "", "", "", valueErr
			}
			keyFile, i = value, next
		case "--web-port", "--web-listen":
			// These belong to the optional HTTP listener. Consume their
			// values here so the legacy Bolt options that follow remain
			// order-independent; parseWebOptions validates them separately.
			if i+1 >= len(args) {
				return "", "", "", "", "", "", "", "", "", "", fmt.Errorf("missing value for %s", args[i])
			}
			i++
		case "--web":
			// Parsed separately by parseWebOptions.
		default:
			return "", "", "", "", "", "", "", "", "", "", fmt.Errorf("unknown flag %q", args[i])
		}
	}
	if (user == "") != (password == "") {
		return "", "", "", "", "", "", "", "", "", "", fmt.Errorf("--user and --password must be supplied together")
	}
	if (readerUser == "") != (readerPassword == "") {
		return "", "", "", "", "", "", "", "", "", "", fmt.Errorf("--reader-user and --reader-password must be supplied together")
	}
	if (writerUser == "") != (writerPassword == "") {
		return "", "", "", "", "", "", "", "", "", "", fmt.Errorf("--writer-user and --writer-password must be supplied together")
	}
	if (certFile == "") != (keyFile == "") {
		return "", "", "", "", "", "", "", "", "", "", fmt.Errorf("--tls-cert and --tls-key must be supplied together")
	}
	if err := validatePort("--port", port); err != nil {
		return "", "", "", "", "", "", "", "", "", "", err
	}
	return port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile, nil
}

func requiredFlagValue(args []string, index int) (string, int, error) {
	if index+1 >= len(args) {
		return "", index, fmt.Errorf("missing value for %s", args[index])
	}
	return args[index+1], index + 1, nil
}

func validatePort(flag, value string) error {
	port, err := strconv.Atoi(value)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("%s must be an integer between 0 and 65535, got %q", flag, value)
	}
	return nil
}

func configuredUsers(user, password, readerUser, readerPassword, writerUser, writerPassword string) map[string]boltserver.User {
	users := make(map[string]boltserver.User)
	addConfiguredUser := func(name, pass, role string) {
		if name == "" {
			return
		}
		current, exists := users[name]
		if !exists {
			current.Password = pass
		}
		// A principal may be configured through more than one role flag. Keep
		// the first password and compose capabilities instead of replacing the
		// previously configured role.
		for _, existingRole := range current.Roles {
			if existingRole == role {
				users[name] = current
				return
			}
		}
		current.Roles = append(current.Roles, role)
		users[name] = current
	}
	addConfiguredUser(user, password, "admin")
	addConfiguredUser(readerUser, readerPassword, "reader")
	addConfiguredUser(writerUser, writerPassword, "writer")
	return users
}

func validateServeSecurity(listen string, users map[string]boltserver.User) error {
	if len(users) != 0 || listen == "localhost" || listen == "127.0.0.1" || listen == "::1" {
		return nil
	}
	if ip := net.ParseIP(listen); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("refusing unauthenticated non-loopback Bolt bind %q; configure --user/--password (and TLS for untrusted networks)", listen)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "gql:", err)
	os.Exit(1)
}
