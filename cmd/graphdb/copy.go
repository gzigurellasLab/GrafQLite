package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/databasecopy"
)

// cmdCopy copies a database. Its options are those of neo4j-admin database copy.
func cmdCopy(args []string) {
	from, to, options, err := copyOptions(args)
	if err != nil {
		fatal(err)
	}
	counts, err := databasecopy.Copy(from, to, options)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("copy OK: %s (%d nodes, %d relationships, %d properties)\n", to, counts.Nodes, counts.Relationships, counts.Properties)
	if counts.SchemaFile != "" {
		fmt.Printf("The commands for the indexes and constraints are in %s\n", counts.SchemaFile)
	}
}

// storeFormats are formats of Neo4j's files. GrafQLite has one of its own.
var storeFormats = []string{"same", "standard", "high_limit", "aligned", "block"}

func copyOptions(args []string) (from, to string, options databasecopy.Options, err error) {
	flags := flag.NewFlagSet("copy", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	names := func(list *[]string) func(string) error {
		return func(text string) error {
			more, err := databasecopy.Names(text)
			*list = append(*list, more...)
			return err
		}
	}
	properties := func(list *[]databasecopy.Property) func(string) error {
		return func(text string) error {
			more, err := databasecopy.Properties(text)
			*list = append(*list, more...)
			return err
		}
	}
	flags.Func("copy-only-nodes-with-labels", "", names(&options.OnlyNodesWithLabels))
	flags.Func("ignore-nodes-with-labels", "", names(&options.IgnoreNodesWithLabels))
	flags.Func("copy-only-relationships-with-types", "", names(&options.OnlyRelationshipsWithTypes))
	flags.Func("ignore-relationships-with-types", "", names(&options.IgnoreRelationshipsWithTypes))
	flags.Func("skip-labels", "", names(&options.SkipLabels))
	flags.Func("skip-properties", "", names(&options.SkipProperties))
	flags.Func("copy-only-node-properties", "", properties(&options.OnlyNodeProperties))
	flags.Func("skip-node-properties", "", properties(&options.SkipNodeProperties))
	flags.Func("copy-only-relationship-properties", "", properties(&options.OnlyRelationshipProperties))
	flags.Func("skip-relationship-properties", "", properties(&options.SkipRelationshipProperties))
	flags.BoolVar(&options.CompactIDs, "compact-node-store", false, "")
	flags.BoolVar(&options.CopySchema, "copy-schema", false, "")
	flags.StringVar(&options.SchemaDirectory, "to-path-schema", ".", "")
	source, target := flags.String("from-path-data", "", ""), flags.String("to-path-data", "", "")
	flags.Func("to-format", "", func(text string) error {
		if !slices.Contains(storeFormats, text) {
			return fmt.Errorf("the format must be one of %s", strings.Join(storeFormats, ", "))
		}
		return nil
	})
	// These say how Neo4j shall do its work.
	for _, name := range []string{"force", "verbose", "expand-commands"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"from-pagecache", "max-off-heap-memory", "temp-path", "from-path-txn", "to-path-txn", "additional-config"} {
		flags.String(name, "", "")
	}
	if args, err = withArgumentFiles(args); err != nil {
		return "", "", options, err
	}
	paths, err := parseMixed(flags, args)
	if err != nil {
		return "", "", options, err
	}
	if len(paths) != 2 {
		return "", "", options, errors.New("gql copy needs a database, and the path of the copy")
	}
	return databaseIn(*source, paths[0]), databaseIn(*target, paths[1]), options, nil
}

// databaseIn returns the path of the database with a name in a directory. Without
// one, the name is the path.
func databaseIn(directory, name string) string {
	if directory == "" {
		return name
	}
	return filepath.Join(directory, name+".gqlite")
}
