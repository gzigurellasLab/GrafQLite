package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/databasecopy"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// copying has the two sides of gql copy. Each is a path, or archives in a folder.
type copying struct {
	from, to   string
	fromBackup string // the archives of the source, or ""
	toBackup   archiveTarget
	options    databasecopy.Options
}

// cmdCopy copies a database. Its options are those of neo4j-admin database copy.
func cmdCopy(args []string) {
	c, err := copyOptions(args)
	if err != nil {
		fatal(err)
	}
	to, counts, err := c.run()
	if err != nil {
		fatal(err)
	}
	fmt.Printf("copy OK: %s (%d nodes, %d relationships, %d properties)\n", to, counts.Nodes, counts.Relationships, counts.Properties)
	if counts.SchemaFile != "" {
		fmt.Printf("The commands for the indexes and constraints are in %s\n", counts.SchemaFile)
	}
}

func (c copying) run() (to string, counts databasecopy.Counts, err error) {
	from := c.from
	if c.fromBackup != "" {
		archive, remove, err := restoration{database: databaseName(c.from)}.find(c.fromBackup)
		if err != nil {
			return "", counts, err
		}
		defer remove()
		workplace, err := os.MkdirTemp(c.toBackup.temporary, ".copy-*")
		if err != nil {
			return "", counts, err
		}
		defer os.RemoveAll(workplace) //nolint:errcheck
		from = filepath.Join(workplace, databaseName(c.from)+".gqlite")
		if err := db.RestoreArchive(archive, from); err != nil {
			return "", counts, err
		}
	}
	if c.toBackup.folder == "" {
		counts, err = databasecopy.Copy(from, c.to, c.options)
		return c.to, counts, err
	}
	to, err = c.toBackup.write(databaseName(c.to), func(file string) error {
		counts, err = databasecopy.Copy(from, file, c.options)
		return err
	})
	return to, counts, err
}

// storeFormats are formats of Neo4j's files. GrafQLite has one of its own.
var storeFormats = []string{"same", "standard", "high_limit", "aligned", "block"}

func copyOptions(args []string) (c copying, err error) {
	options := &c.options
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
	sourceFormat, targetFormat := flags.String("source-format", "database", ""), flags.String("target-format", "database", "")
	flags.StringVar(&c.fromBackup, "source-location", "", "")
	flags.StringVar(&c.toBackup.folder, "target-location", "", "")
	flags.BoolVar(&c.toBackup.compress, "compress", false, "")
	flags.StringVar(&c.toBackup.temporary, "temp-path", "", "")
	var settings serveOptions
	flags.StringVar(&settings.configFile, "additional-config", "", "")
	flags.BoolVar(&settings.expandCommands, "expand-commands", false, "")
	// These say how Neo4j shall do its work.
	for _, name := range []string{"force", "verbose"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"from-pagecache", "max-off-heap-memory", "from-path-txn", "to-path-txn"} {
		flags.String(name, "", "")
	}
	if args, err = withArgumentFiles(args); err != nil {
		return c, err
	}
	paths, err := parseMixed(flags, args)
	if err != nil {
		return c, err
	}
	if len(paths) != 2 {
		return c, errors.New("gql copy needs a database, and the path of the copy")
	}
	if _, err := isBackup("source", *sourceFormat, c.fromBackup); err != nil {
		return c, err
	}
	if _, err := isBackup("target", *targetFormat, c.toBackup.folder); err != nil {
		return c, err
	}
	if settings.configFile != "" {
		err = settings.readConfigFile() // for cloud storage
	}
	c.from, c.to = databaseIn(*source, paths[0]), databaseIn(*target, paths[1])
	return c, err
}

// databaseIn returns the path of the database with a name in a directory. Without
// one, the name is the path.
func databaseIn(directory, name string) string {
	if directory == "" {
		return name
	}
	return filepath.Join(directory, name+".gqlite")
}
