// Command gql is the GrafQLite CLI for the single-file property-graph database.
//
// Subcommands:
//
//	gql init  <file.db|file.gqlite>   create an empty database
//	gql query <file.db|file.gqlite> "<cypher>" run a read query, print JSON
//	gql exec  <file.db|file.gqlite> "<cypher>" run any query (writes commit), print JSON
//	gql stats <file.db|file.gqlite>  print node/rel counts, labels, types
//	gql check <file.db|file.gqlite>  validate storage and schema catalogs
//	gql backup <file.db> <backup.db> create a checkpointed backup copy
//	gql restore <backup.gqlb|backup.gqlite> <file.db|file.gqlite> restore and validate a backup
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
	"strings"

	"github.com/gzigurella/GrafQLite/internal/boltserver"
	"github.com/gzigurella/GrafQLite/internal/cypher"
	"github.com/gzigurella/GrafQLite/internal/db"
	"github.com/gzigurella/GrafQLite/internal/mcpserver"
	"github.com/gzigurella/GrafQLite/internal/webserver"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "init":
		cmdInit(os.Args[2:])
	case "query", "exec":
		cmdQuery(os.Args[2:])
	case "stats":
		cmdStats(os.Args[2:])
	case "check":
		cmdCheck(os.Args[2:])
	case "backup":
		cmdBackup(os.Args[2:])
	case "restore":
		cmdRestore(os.Args[2:])
	case "mcp":
		cmdMCP(os.Args[2:])
	case "serve":
		cmdServe(os.Args[2:])
	case "serve-root":
		cmdServeRoot(os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "gql: unknown command %q\n", os.Args[1])
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
	gql init  <file.db|file.gqlite>
	gql query <file.db|file.gqlite> "<cypher>" [--params JSON | --params-file FILE]
	gql exec  <file.db|file.gqlite> "<cypher>" [--params JSON | --params-file FILE]
	gql stats <file.db|file.gqlite>
	gql check <file.db|file.gqlite>
	gql backup <file.db> <backup.db>
	gql restore <backup.gqlb|backup.gqlite> <file.db|file.gqlite>
	gql mcp   <file.db>
	gql serve <file.db> [--listen ADDR] [--port N] [--user USER --password PASS]
	                    [--reader-user USER --reader-password PASS]
	                    [--writer-user USER --writer-password PASS]
	                    [--tls-cert FILE --tls-key FILE] [--web]
	                    [--web-listen ADDR --web-port N]
	gql serve-root <directory> [--listen ADDR] [--port N] [--user USER --password PASS]
	                         [--reader-user USER --reader-password PASS]
	                         [--writer-user USER --writer-password PASS]
                         [--tls-cert FILE --tls-key FILE]
`)
	os.Exit(2)
}

func openCLI(path string) (*db.DB, error) {
	if strings.HasSuffix(path, ".gqlite") {
		return db.OpenSingleFile(path)
	}
	return db.Open(path)
}

func needArgs(args []string, n int) {
	if len(args) < n {
		fmt.Fprintln(os.Stderr, "gql: missing arguments")
		usage()
	}
}

func cmdInit(args []string) {
	needArgs(args, 1)
	d, err := openCLI(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	fmt.Printf("initialized %s\n", d.Path())
}

// splitQueryArgs separates the cypher text from --params / --params-file flags.
func splitQueryArgs(args []string) (query string, paramsJSON string, err error) {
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
			query = args[i]
		}
	}
	if query == "" {
		return "", "", fmt.Errorf("missing cypher argument")
	}
	return query, paramsJSON, nil
}

func cmdQuery(args []string) {
	needArgs(args, 2)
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
	needArgs(args, 1)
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
	needArgs(args, 1)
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
	needArgs(args, 2)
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
	needArgs(args, 2)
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

func printResult(res *cypher.Result) {
	out := map[string]any{"columns": res.Columns, "rows": res.Rows}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		fatal(err)
	}
	fmt.Println(string(b))
}

func cmdMCP(args []string) {
	needArgs(args, 1)
	if err := mcpserver.Run(args[0]); err != nil {
		fatal(err)
	}
}

// cmdServe opens the database and serves it over the Bolt wire protocol on a TCP port,
// compatible with standard neo4j drivers (e.g. bolt://localhost:<port>).
func cmdServe(args []string) {
	needArgs(args, 1)
	dbPath := args[0]
	port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile := parseServeOptions(args[1:])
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
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			fatal(fmt.Errorf("load TLS certificate: %w", err))
		}
		ln, err = tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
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
		}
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
	needArgs(args, 1)
	root := args[0]
	port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile := parseServeOptions(args[1:])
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
		cert, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			fatal(fmt.Errorf("load TLS certificate: %w", err))
		}
		ln, err = tls.Listen("tcp", addr, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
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

func parseServeOptions(args []string) (port, listen, user, password, readerUser, readerPassword, writerUser, writerPassword, certFile, keyFile string) {
	port, listen = "7687", "127.0.0.1"
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--port", "-p":
			if i+1 < len(args) {
				port = args[i+1]
				i++
			}
		case "--listen":
			if i+1 < len(args) {
				listen = args[i+1]
				i++
			}
		case "--user":
			if i+1 < len(args) {
				user = args[i+1]
				i++
			}
		case "--password":
			if i+1 < len(args) {
				password = args[i+1]
				i++
			}
		case "--reader-user":
			if i+1 < len(args) {
				readerUser = args[i+1]
				i++
			}
		case "--reader-password":
			if i+1 < len(args) {
				readerPassword = args[i+1]
				i++
			}
		case "--writer-user":
			if i+1 < len(args) {
				writerUser = args[i+1]
				i++
			}
		case "--writer-password":
			if i+1 < len(args) {
				writerPassword = args[i+1]
				i++
			}
		case "--tls-cert":
			if i+1 < len(args) {
				certFile = args[i+1]
				i++
			}
		case "--tls-key":
			if i+1 < len(args) {
				keyFile = args[i+1]
				i++
			}
		case "--web-port", "--web-listen":
			// These belong to the optional HTTP listener. Consume their
			// values here so the legacy Bolt options that follow remain
			// order-independent; parseWebOptions validates them separately.
			if i+1 < len(args) {
				i++
			}
		}
	}
	if (user == "") != (password == "") {
		fatal(fmt.Errorf("--user and --password must be supplied together"))
	}
	if (readerUser == "") != (readerPassword == "") {
		fatal(fmt.Errorf("--reader-user and --reader-password must be supplied together"))
	}
	if (writerUser == "") != (writerPassword == "") {
		fatal(fmt.Errorf("--writer-user and --writer-password must be supplied together"))
	}
	if (certFile == "") != (keyFile == "") {
		fatal(fmt.Errorf("--tls-cert and --tls-key must be supplied together"))
	}
	return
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
