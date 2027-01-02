// Command gql is the GrafQLite CLI for the single-file property-graph database.
//
// Subcommands:
//
//	gql init  <file.db|file.gqlite>   create an empty database
//	gql query <file.db|file.gqlite> "<cypher>" run any query, print JSON
//	gql stats <file.db|file.gqlite>  print node/rel counts, labels, types
//	gql check <file.db|file.gqlite>  validate storage and schema catalogs
//	gql info <file.gqlite|directory>  show the format and last transaction of files
//	gql backup <source.db|source.gqlite> <dest.db|dest.gqlite|dest.gqlb> create a checkpointed backup copy
//	gql restore <archive|directory|backup.gqlite> <file.db|file.gqlite> restore and validate a backup
//	gql convert <source.db|source.gqlite> <destination.db|destination.gqlite> convert storage format
//	gql inspect-backup <archive|directory> show what archives contain
//	gql aggregate-backup --from-path <archive|directory> [<database>] make one archive of a chain
//	gql copy <source> <copy.gqlite|copy.gqlb> copy a part of a database
//	gql import full <file.gqlite> --nodes=... make a database from CSV or Parquet files
//	gql import incremental <file.gqlite> --nodes=... change a database with CSV or Parquet files
//	gql mcp   <file.db>              serve the MCP protocol over stdio
//	gql serve-root <directory>       serve a named-database catalog over Bolt
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/errorcode"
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
	password        string // of the private key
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
	chain, err := os.ReadFile(r.certificateFile)
	if err != nil {
		return fmt.Errorf("load TLS certificate: %w", err)
	}
	key, err := readPrivateKey(r.privateKeyFile, r.password)
	if err != nil {
		return fmt.Errorf("load TLS certificate: %w", err)
	}
	certificate, err := tls.X509KeyPair(chain, key)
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
	run, known := commands[os.Args[1]]
	if !known {
		fmt.Fprintf(os.Stderr, "gql: unknown command %q\n", os.Args[1])
		usage()
	}
	run(os.Args[2:])
}

// commands has the commands of gql. docs/cli.md describes them.
var commands = map[string]func(args []string){
	"init":                 cmdInit,
	"query":                cmdQuery,
	"stats":                cmdStats,
	"info":                 cmdInfo,
	"check":                cmdCheck,
	"backup":               cmdBackup,
	"restore":              cmdRestore,
	"aggregate-backup":     cmdAggregateBackup,
	"inspect-backup":       cmdInspectBackup,
	"convert":              cmdConvert,
	"copy":                 cmdCopy,
	"import":               cmdImport,
	"mcp":                  cmdMCP,
	"memory-mcp":           cmdMemoryMCP,
	"serve":                cmdServe,
	"serve-root":           cmdServeRoot,
	"set-initial-password": cmdSetInitialPassword,
	"unbind-system-db":     cmdUnbindSystem,
	"unbind-server":        cmdUnbindServer,
	"validate-config":      cmdValidateConfig,
	"help":                 cmdHelp,
	"-h":                   cmdHelp,
	"--help":               cmdHelp,
	"version":              cmdVersion,
	"-v":                   cmdVersion,
	"--version":            cmdVersion,
}

func cmdHelp([]string) { printUsage(os.Stdout) }

func cmdVersion([]string) { fmt.Printf("GrafQLite %s\n", buildVersion) }

func usage() {
	printUsage(os.Stderr)
	os.Exit(2)
}

func printUsage(w io.Writer) { fmt.Fprint(w, usageText) }

const usageText = `usage:
	gql init  <file.db|file.gqlite>
	gql query <file.db|file.gqlite> "<cypher>" [--params JSON | --params-file FILE]
	gql stats <file.db|file.gqlite>
	gql check <file.db|file.gqlite>
	gql info <file.gqlite|directory> [--format text|json]
	gql info --from-path DIRECTORY [--format text|json] [NAME]
	gql backup <source.db|source.gqlite> <dest.db|dest.gqlite|dest.gqlb>
	gql backup --from <bolt://server:port>[,<bolt://server:port>...] --to-path <directory> [--temp-path <directory>] [--user USER --password PASS] [--type FULL|DIFF|AUTO] [--include-metadata none|all|users|roles] [--keep-failed] [--compress | --compress=false] [--prefer-diff-as-parent] [--skip-empty-diffs] [--skip-backup-chain-validation] [<database>...]
	gql restore <archive|directory|backup.gqlite> <file.db|file.gqlite> [--source-database NAME]
	            [--restore-until TIME|TRANSACTION] [--overwrite-destination]
	gql restore --from-path PATH[,PATH...] --to-path-data DIRECTORY
	gql convert <source.db|source.gqlite> <destination.db|destination.gqlite>
	gql inspect-backup <archive|directory> [--database NAME] [--latest-backup | --latest-chain] [--empty] [--format TABULAR|JSON]
	gql aggregate-backup --from-path <archive|directory> [--keep-old-backup] [<database>]
	gql copy <source> <copy.gqlite|copy.gqlb> [--copy-schema] [--to-path-schema DIR] [--compact-node-store]
	         [--copy-only-nodes-with-labels LABEL[,LABEL]... | --ignore-nodes-with-labels LABEL[,LABEL]...]
	         [--copy-only-relationships-with-types TYPE[,TYPE]... | --ignore-relationships-with-types TYPE[,TYPE]...]
	         [--skip-labels LABEL[,LABEL]...] [--skip-properties KEY[,KEY]...]
	         [--copy-only-node-properties LABEL.KEY[,LABEL.KEY]... | --skip-node-properties LABEL.KEY[,LABEL.KEY]...]
	         [--copy-only-relationship-properties TYPE.KEY[,TYPE.KEY]... | --skip-relationship-properties TYPE.KEY[,TYPE.KEY]...]
	         [--from-path-data DIR] [--to-path-data DIR]
	         [--source-format database|backup] [--source-location PATH] [--target-format database|backup]
	         [--target-location DIR] [--compress] [--temp-path DIR]
	                         copy a part of a database, or make its file smaller
	gql import full <file.gqlite> [--nodes [LABEL[:LABEL]...=]FILE[,FILE]...]...
	                [--relationships [TYPE=]FILE[,FILE]...]...
	                [--delimiter CHAR] [--array-delimiter CHAR] [--vector-delimiter CHAR]
	                [--quote CHAR] [--id-type string|integer|actual] [--input-encoding NAME] [--input-type csv|parquet]
	                [--trim-strings]
	                [--ignore-empty-strings] [--ignore-extra-columns] [--legacy-style-quoting]
	                [--multiline-fields true|false|FILE[,FILE]...] [--auto-skip-subsequent-headers] [--overwrite-destination]
	                [--skip-duplicate-nodes] [--skip-bad-relationships] [--bad-tolerance N]
	                [--report-file FILE] [--skip-bad-entries-logging]
	                [--path-pattern-style regex|glob|none] [--schema FILE] [--dry-run]
	                [--additional-config FILE] [--expand-commands] [@ARGUMENTS-FILE]
	                [--target-format database|backup] [--target-location DIR] [--compress] [--temp-path DIR]
	gql import incremental <file.gqlite> [options of import full] [--update-all-matching-relationships] [--force]
	                [--stage all|prepare|build|merge]
	                         change a database with CSV or Parquet files
	gql mcp   <file.db>
	gql memory-mcp             serve curated GrafQLite memory tools over Bolt (env-configured)
	gql serve <file.db> [--listen ADDR] [--port N | -p N] [--user USER --password PASS]
	                    [--reader-user USER --reader-password PASS]
	                    [--writer-user USER --writer-password PASS]
	                    [--tls-cert FILE --tls-key FILE] [--web]
	                    [--web-listen ADDR --web-port N] [--import-dir DIR]
	                    [--default-language 5|25] [--setting NAME=VALUE]...
	                    [--config FILE] [--expand-commands]
	gql serve-root <directory> [--listen ADDR] [--port N | -p N] [--user USER --password PASS]
	                         [--reader-user USER --reader-password PASS]
	                         [--writer-user USER --writer-password PASS]
	                         [--tls-cert FILE --tls-key FILE] [--import-dir DIR]
	                         [--default-language 5|25] [--setting NAME=VALUE]...
	                         [--config FILE] [--expand-commands]
	gql set-initial-password <database|directory> [PASSWORD] [--require-password-change] [--additional-config FILE]
	gql validate-config <file> [--expand-commands]
	gql unbind-system-db <directory> [--archive-path FILE|DIRECTORY]
	                         take the catalogs of a stopped server out of a lost cluster
	gql unbind-server <directory> [--archive-path FILE|DIRECTORY]
	                         let a stopped server forget its cluster
	gql version
`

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
	d, err := db.Open(args[0])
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
	d, err := db.Open(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	var params cypher.Params
	if strings.TrimSpace(paramsJSON) != "" {
		if params, err = cypher.ParamsFromJSON([]byte(paramsJSON)); err != nil {
			fatal(fmt.Errorf("invalid --params JSON: %w", err))
		}
	}
	res, err := d.QueryParams(query, params)
	if err != nil {
		fatal(errors.New(errorcode.InQuery(err, query)))
	}
	printResult(res)
}

func cmdStats(args []string) {
	needExactArgs(args, 1)
	d, err := db.OpenExisting(args[0])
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
	d, err := db.OpenExisting(args[0])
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
	if len(args) > 0 { // the older way to inspect them
		if path, found := strings.CutPrefix(args[0], "--inspect-path"); found {
			cmdInspectBackup(append(slices.DeleteFunc([]string{strings.TrimPrefix(path, "=")}, func(text string) bool { return text == "" }), args[1:]...))
			return
		}
	}
	if slices.ContainsFunc(args, func(text string) bool { return text == "--from" || strings.HasPrefix(text, "--from=") }) {
		backup, err := parseServerBackup(args)
		if err == nil {
			err = backup.run(context.Background())
		}
		if err != nil {
			fatal(err)
		}
		return
	}
	needExactArgs(args, 2)
	if !strings.HasSuffix(args[1], ".gqlb") && strings.HasSuffix(args[0], ".gqlite") != strings.HasSuffix(args[1], ".gqlite") {
		fatal(fmt.Errorf("backup cannot change storage format; use a matching destination suffix or a .gqlb archive"))
	}
	d, err := db.OpenExisting(args[0])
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
	copy, err := db.Open(args[1])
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
	out := map[string]any{"columns": res.JSONColumns(), "rows": res.JSONRows()}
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
	options, err := parseServeOptions(args[1:])
	if err != nil {
		fatal(err)
	}
	if err := options.apply(); err != nil {
		fatal(err)
	}
	if inCluster() {
		fatal(fmt.Errorf("%s needs serve-root, as a cluster has several databases", cypher.ClusterEndpointsSetting))
	}
	if cypher.FirstDatabaseName() != cypher.DefaultDatabaseName {
		fatal(errors.New("initial.dbms.default_database needs serve-root: the database of a file is neo4j"))
	}
	d, err := db.Open(dbPath)
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	var srv *boltserver.Server
	users, err := options.decideLogin(func() (bool, error) { return boltserver.HasUsers(d) })
	if err != nil {
		fatal(err)
	}
	if options.login {
		srv = boltserver.NewServerWithUsers(d, serverVersion, users)
	} else {
		srv = boltserver.NewServer(d, serverVersion)
	}
	if err := srv.UseLoginSettings(); err != nil {
		fatal(err)
	}
	listeners, err := options.openListeners(srv)
	if err != nil {
		fatal(err)
	}
	if options.web {
		if err := validateWebSecurity(options.webListen); err != nil {
			fatal(err)
		}
		webLn, err := net.Listen("tcp", net.JoinHostPort(options.webListen, options.webPort))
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
	web, err := options.serveHTTP(srv, listeners[0].Addr(), false)
	if err != nil {
		fatal(err)
	}
	if err := serveBolt(srv, listeners, web, "database: "+d.Path()); err != nil {
		fatal(err)
	}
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

// serverVersion is what clients see of this server.
const serverVersion = "GrafQLite 1.0"

// cmdServeRoot exposes a persistent catalog of named databases over Bolt.
// Each immediate subdirectory is opened as a database; gql is created as the
// default when absent. Network and authentication options mirror serve.
func cmdServeRoot(args []string) {
	memlimit.Start()
	needAtLeastArgs(args, 1)
	root := args[0]
	options, err := parseServeOptions(args[1:])
	if err != nil {
		fatal(err)
	}
	if options.web {
		fatal(errors.New("serve-root has no web editor; use gql serve for one database"))
	}
	if err := options.apply(); err != nil {
		fatal(err)
	}
	m, node, err := openRoot(root, &options)
	if err != nil {
		fatal(err)
	}
	if node != nil {
		defer node.Close()
	} else {
		defer m.Close()
	}
	for name, err := range m.FailedDatabases() {
		fmt.Fprintf(os.Stderr, "gql: database %q is unavailable: %v\n", name, err)
	}
	var srv *boltserver.Server
	users, err := options.decideLogin(func() (bool, error) { return boltserver.HasUsersOf(m) })
	if err != nil {
		fatal(err)
	}
	if options.login {
		srv = boltserver.NewServerWithManagerUsers(m, serverVersion, users)
	} else {
		srv = boltserver.NewServerWithManager(m, serverVersion)
	}
	if err := srv.UseLoginSettings(); err != nil {
		fatal(err)
	}
	listeners, err := options.openListeners(srv)
	if err != nil {
		fatal(err)
	}
	if node != nil {
		if err := serveRelays(srv, &options); err != nil {
			fatal(err)
		}
	}
	web, err := options.serveHTTP(srv, listeners[0].Addr(), node != nil)
	if err != nil {
		fatal(err)
	}
	if node != nil {
		node.Start()
	}
	if err := serveBolt(srv, listeners, web, "database root: "+m.Root()); err != nil {
		fatal(err)
	}
	if node != nil {
		node.HandOver(5 * time.Second)
	}
}

func validateServeSecurity(addresses []string, login bool) error {
	open, err := openToOthers(addresses, login)
	if open != "" {
		return fmt.Errorf("refusing unauthenticated non-loopback Bolt bind %q; configure --user/--password (and TLS for untrusted networks)", open)
	}
	return err
}

// openToOthers returns the first host that other computers reach without a
// login, or "" if there is none.
func openToOthers(addresses []string, login bool) (string, error) {
	for _, address := range addresses {
		listen, _, err := net.SplitHostPort(address)
		if err != nil {
			return "", err
		}
		ip := net.ParseIP(listen)
		if !login && listen != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return listen, nil
		}
	}
	return "", nil
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "gql:", err)
	os.Exit(1)
}
