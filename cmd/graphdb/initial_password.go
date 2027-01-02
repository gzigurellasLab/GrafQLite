package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cluster"
)

// cmdSetInitialPassword is neo4j-admin dbms set-initial-password. Without the
// password as an argument, it reads one from the standard input.
func cmdSetInitialPassword(args []string) {
	if err := setInitialPassword(args, os.Stdin); err != nil {
		fatal(err)
	}
	fmt.Println("The user neo4j has this password at the first start.")
}

func setInitialPassword(args []string, input io.Reader) error {
	flags := flag.NewFlagSet("set-initial-password", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	change := flags.Bool("require-password-change", false, "")
	flags.Bool("verbose", false, "")
	var settings serveOptions
	flags.StringVar(&settings.configFile, "additional-config", "", "")
	flags.BoolVar(&settings.expandCommands, "expand-commands", false, "")
	arguments, err := parseMixed(flags, args)
	if err != nil {
		return err
	}
	if len(arguments) != 1 && len(arguments) != 2 {
		return errors.New("gql set-initial-password needs a database or a directory, and the password")
	}
	if settings.configFile != "" { // for the minimum length
		if err := settings.readConfigFile(); err != nil {
			return err
		}
	}
	path, password := arguments[0], ""
	if len(arguments) == 2 {
		password = arguments[1]
	} else if password, err = bufio.NewReader(input).ReadString('\n'); err != nil && password == "" {
		return fmt.Errorf("there is no password at the standard input: %w", err)
	}
	several := severalDatabases(path)
	if several {
		if bound, err := cluster.Bound(path); err != nil {
			return err
		} else if bound {
			return fmt.Errorf("%s belongs to a cluster, which has the users", path)
		}
	}
	return boltserver.SetInitialPassword(path, several, strings.TrimRight(password, "\r\n"), *change)
}

// severalDatabases tells whether a path is for serve-root, and not for serve.
func severalDatabases(path string) bool {
	_, err := os.Stat(filepath.Join(path, "wal")) // of a database that is a directory
	return err != nil && !strings.HasSuffix(path, ".gqlite") && !strings.HasSuffix(path, ".db")
}

// parseMixed reads options that can stand before, between, and after the
// arguments, which it returns.
func parseMixed(flags *flag.FlagSet, args []string) (arguments []string, err error) {
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		if args = flags.Args(); len(args) > 0 {
			arguments, args = append(arguments, args[0]), args[1:]
		}
	}
	return arguments, nil
}
