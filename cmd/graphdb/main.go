// Command graphdb is the CLI for the single-file property-graph database.
//
// Subcommands:
//
//	graphdb init  <file.db>              create an empty database
//	graphdb query <file.db> "<cypher>"   run a read query, print JSON
//	graphdb exec  <file.db> "<cypher>"   run any query (writes commit), print JSON
//	graphdb stats <file.db>              print node/rel counts, labels, types
//	graphdb mcp   <file.db>              serve the MCP protocol over stdio
package main

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"os"

	"graphdb/internal/boltserver"
	"graphdb/internal/cypher"
	"graphdb/internal/db"
	"graphdb/internal/mcpserver"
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
	case "mcp":
		cmdMCP(os.Args[2:])
	case "serve":
		cmdServe(os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "graphdb: unknown command %q\n", os.Args[1])
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  graphdb init  <file.db>
  graphdb query <file.db> "<cypher>"
  graphdb exec  <file.db> "<cypher>"
  graphdb stats <file.db>
  graphdb mcp   <file.db>
	graphdb serve <file.db> [--listen ADDR] [--port N] [--user USER --password PASS]
                    [--tls-cert FILE --tls-key FILE]
`)
	os.Exit(2)
}

func needArgs(args []string, n int) {
	if len(args) < n {
		fmt.Fprintln(os.Stderr, "graphdb: missing arguments")
		usage()
	}
}

func cmdInit(args []string) {
	needArgs(args, 1)
	d, err := db.Open(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	fmt.Printf("initialized %s\n", d.Path())
}

func cmdQuery(args []string) {
	needArgs(args, 2)
	d, err := db.Open(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	res, err := d.Query(args[1])
	if err != nil {
		fatal(err)
	}
	printResult(res)
}

func cmdStats(args []string) {
	needArgs(args, 1)
	d, err := db.Open(args[0])
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	stats := d.Stats()
	out, _ := json.MarshalIndent(stats, "", "  ")
	fmt.Println(string(out))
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
	port := "7687" // canonical Neo4j Bolt port
	listen := "127.0.0.1"
	user, password := "", ""
	certFile, keyFile := "", ""
	for i := 1; i < len(args); i++ {
		if (args[i] == "--port" || args[i] == "-p") && i+1 < len(args) {
			port = args[i+1]
			i++
		} else if args[i] == "--listen" && i+1 < len(args) {
			listen = args[i+1]
			i++
		} else if args[i] == "--user" && i+1 < len(args) {
			user = args[i+1]
			i++
		} else if args[i] == "--password" && i+1 < len(args) {
			password = args[i+1]
			i++
		} else if args[i] == "--tls-cert" && i+1 < len(args) {
			certFile = args[i+1]
			i++
		} else if args[i] == "--tls-key" && i+1 < len(args) {
			keyFile = args[i+1]
			i++
		}
	}
	if (user == "") != (password == "") {
		fatal(fmt.Errorf("--user and --password must be supplied together"))
	}
	if (certFile == "") != (keyFile == "") {
		fatal(fmt.Errorf("--tls-cert and --tls-key must be supplied together"))
	}
	d, err := db.Open(dbPath)
	if err != nil {
		fatal(err)
	}
	defer d.Close()
	var srv *boltserver.Server
	if user != "" {
		srv = boltserver.NewServerWithAuth(d, "graphdb 1.0", user, password)
	} else {
		srv = boltserver.NewServer(d, "graphdb 1.0")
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
	fmt.Printf("Bolt server listening on %s (database: %s)\n", ln.Addr(), d.Path())
	if err := srv.Serve(ln); err != nil {
		fatal(err)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "graphdb:", err)
	os.Exit(1)
}
