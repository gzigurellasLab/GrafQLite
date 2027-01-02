package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// restoration makes databases of archives. Its options are those of neo4j-admin
// database restore.
type restoration struct {
	database, directory string
	until               storage.Until
	overwrite           bool
}

func cmdRestore(args []string) {
	var r restoration
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	from := flags.String("from-path", "", "")
	flags.StringVar(&r.database, "source-database", "", "")
	flags.StringVar(&r.directory, "to-path-data", "", "")
	flags.BoolVar(&r.overwrite, "overwrite-destination", false, "")
	flags.Func("restore-until", "", func(text string) (err error) {
		r.until, err = describeUntil(text)
		return err
	})
	// These say how Neo4j shall do its work.
	for _, name := range []string{"verbose", "expand-commands"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"temp-path", "additional-config", "to-path-txn"} {
		flags.String(name, "", "")
	}
	arguments, err := parseMixed(flags, args)
	if err == nil {
		err = r.run(*from, arguments)
	}
	if err != nil {
		fatal(err)
	}
}

func (r restoration) run(from string, arguments []string) error {
	if from == "" && len(arguments) > 0 {
		from, arguments = arguments[0], arguments[1:]
	}
	if from == "" || len(arguments) > 1 || (len(arguments) == 1) == (r.directory != "") {
		return errors.New("gql restore needs an archive and the file of the new database, or --from-path and --to-path-data")
	}
	sources := strings.Split(from, ",")
	if len(sources) > 1 && r.directory == "" {
		return errors.New("several archives need the directory of the new databases, --to-path-data")
	}
	var failures []error
	for _, source := range sources {
		destination := ""
		if r.directory == "" {
			destination = arguments[0]
		}
		if destination, err := r.restore(strings.TrimSpace(source), destination); err != nil {
			failures = append(failures, err)
		} else {
			fmt.Printf("restore OK: %s\n", destination)
		}
	}
	return errors.Join(failures...)
}

func (r restoration) restore(source, destination string) (string, error) {
	archive, remove, err := r.find(source)
	if err != nil {
		return "", err
	}
	defer remove()
	if destination == "" {
		information, err := storage.ReadBackupInformation(archive)
		if err != nil {
			return "", fmt.Errorf("%s does not name its database: %w", source, err)
		}
		if name := information.Database; name == "" || name != filepath.Base(name) {
			return "", fmt.Errorf("%s is of a database without a name", source)
		}
		destination = filepath.Join(r.directory, strings.ToLower(information.Database)+".gqlite")
	}
	if storage.IsSingleFile(archive) && !strings.HasSuffix(destination, ".gqlite") {
		return "", errors.New("the destination of a .gqlite file must end with .gqlite, as the format stays the same")
	}
	target := destination
	if _, err := os.Stat(destination); err == nil {
		if !r.overwrite {
			return "", fmt.Errorf("%s exists: --overwrite-destination replaces it", destination)
		}
		if !strings.HasSuffix(destination, ".gqlite") {
			return "", errors.New("--overwrite-destination needs a .gqlite file")
		}
		workplace, err := os.MkdirTemp(filepath.Dir(destination), ".restore-*")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(workplace) //nolint:errcheck
		target = filepath.Join(workplace, "restored.gqlite")
	}
	if r.until == (storage.Until{}) {
		err = db.RestoreArchive(archive, target)
	} else {
		err = db.RestoreArchiveUntil(archive, target, r.until)
	}
	if err == nil && target != destination {
		err = db.Overwrite(destination, target)
	}
	if err == nil && !storage.IsSingleFile(archive) {
		err = writeCommands(archive, destination)
	}
	return destination, err
}

// writeCommands writes the commands that create the users and roles of a
// database into a file beside it.
func writeCommands(archive, destination string) error {
	commands, err := storage.ReadCommands(archive)
	if err != nil || commands == "" {
		return err
	}
	file := strings.TrimSuffix(destination, ".gqlite") + ".restore_metadata.cypher"
	if err := os.WriteFile(file, []byte(commands), 0o600); err != nil {
		return err
	}
	fmt.Printf("the commands for its users and roles: %s\n", file)
	return nil
}

// find returns a file with an archive. Those that it continues are beside it.
func (r restoration) find(source string) (archive string, remove func(), err error) {
	nothing := func() {}
	if strings.Contains(source, "://") && !strings.HasPrefix(source, "file:") {
		if strings.HasSuffix(source, "/") && r.database == "" {
			return "", nil, errors.New("a folder in cloud storage needs --source-database")
		}
		if err := cypher.CheckSeedURI(source); err != nil {
			return "", nil, fmt.Errorf("%s: %w", source, err)
		}
		return db.FetchCloudArchive(context.Background(), os.TempDir(), source, r.database)
	}
	source = strings.TrimPrefix(source, "file://")
	status, err := os.Stat(source)
	if err != nil || !status.IsDir() || filepath.Ext(source) == ".db" {
		return source, nothing, err
	}
	files, _, err := storage.BackupsIn(source)
	if err != nil {
		return "", nil, err
	}
	pattern := r.database
	if pattern == "" {
		pattern = "*"
	}
	latest, err := latestBackups(files, pattern)
	if err != nil {
		return "", nil, err
	}
	if len(latest) > 1 {
		return "", nil, fmt.Errorf("%s has archives of several databases: choose one with --source-database", source)
	}
	return latest[0].Path, nothing, nil
}

// describeUntil reads an end as Neo4j writes it: the position of a transaction,
// or a time.
func describeUntil(text string) (storage.Until, error) {
	text = strings.TrimSpace(text)
	var transaction uint64
	if _, err := fmt.Sscanf(text, "%d", &transaction); err == nil && fmt.Sprint(transaction) == text && transaction != 0 {
		return storage.Until{Transaction: transaction}, nil
	}
	for _, layout := range []string{time.DateTime, "2006-01-02T15:04:05", time.RFC3339} {
		if at, err := time.Parse(layout, text); err == nil {
			return storage.Until{Time: at}, nil
		}
	}
	return storage.Until{}, fmt.Errorf("%s is neither the position of a transaction nor a time such as 2021-09-11 10:15:30", text)
}
