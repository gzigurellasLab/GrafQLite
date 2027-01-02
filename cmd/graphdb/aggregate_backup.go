package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// cmdAggregateBackup makes one archive of a chain. Its options are those of
// neo4j-admin backup aggregate.
func cmdAggregateBackup(args []string) {
	flags := flag.NewFlagSet("aggregate-backup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	from := flags.String("from-path", "", "")
	keep := flags.Bool("keep-old-backup", false, "")
	// These say how Neo4j shall do its work.
	for _, name := range []string{"verbose", "expand-commands", "parallel-recovery"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"temp-path", "additional-config"} {
		flags.String(name, "", "")
	}
	databases, err := parseMixed(flags, args)
	if err == nil {
		err = aggregateBackups(*from, databases, *keep)
	}
	if err != nil {
		fatal(err)
	}
}

func aggregateBackups(from string, databases []string, keep bool) error {
	if from == "" {
		return errors.New("--from-path must name an archive, or a directory of archives")
	}
	status, err := os.Stat(from)
	if err != nil {
		return err
	}
	folder := from
	var last []storage.BackupFile
	if !status.IsDir() {
		if len(databases) != 0 {
			return errors.New("the name of a database is only for a directory of archives")
		}
		information, err := storage.ReadBackupInformation(from)
		if err != nil {
			return err
		}
		folder, last = filepath.Dir(from), []storage.BackupFile{{Path: from, BackupInformation: information}}
	}
	files, _, err := storage.BackupsIn(folder)
	if err != nil {
		return err
	}
	if status.IsDir() {
		if len(databases) != 1 {
			return errors.New("give the name of one database, or a pattern such as 'film*'")
		}
		if last, err = latestBackups(files, databases[0]); err != nil {
			return err
		}
	}
	var failures []error
	for _, file := range last {
		if err := aggregateBackup(file, files, keep); err != nil {
			failures = append(failures, fmt.Errorf("aggregate %s: %w", file.Database, err))
		}
	}
	return errors.Join(failures...)
}

// latestBackups returns the last archive of each database with such a name.
func latestBackups(files []storage.BackupFile, pattern string) ([]storage.BackupFile, error) {
	var names []string
	latest := map[string]storage.BackupFile{}
	for _, file := range files {
		name := strings.ToLower(file.Database)
		matches, err := path.Match(strings.ToLower(pattern), name)
		if err != nil {
			return nil, fmt.Errorf("the pattern %q: %w", pattern, err)
		}
		if !matches {
			continue
		}
		known, found := latest[name]
		if !found {
			names = append(names, name)
		}
		if !found || file.Time.After(known.Time) {
			latest[name] = file
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no archive is of a database with a name like %q", pattern)
	}
	last := make([]storage.BackupFile, len(names))
	for i, name := range names {
		last[i] = latest[name]
	}
	return last, nil
}

func aggregateBackup(last storage.BackupFile, files []storage.BackupFile, keep bool) error {
	chain, err := storage.BackupChain(last, files, storage.Until{})
	if err != nil {
		return err
	}
	if len(chain) == 1 {
		fmt.Printf("already a full backup: %s\n", last.Path)
		return nil
	}
	archive, err := storage.AggregateChain(chain)
	if err != nil {
		return err
	}
	part, err := os.CreateTemp(filepath.Dir(last.Path), ".backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(part.Name()) //nolint:errcheck
	_, err = part.Write(archive)
	if err := errors.Join(err, part.Sync(), part.Close()); err != nil {
		return err
	}
	commands, err := storage.ReadCommands(last.Path)
	if err != nil {
		return err
	}
	if commands != "" {
		if err := storage.AddCommands(part.Name(), commands); err != nil {
			return err
		}
	}
	name, err := nameArchive(part.Name(), filepath.Dir(last.Path), last.Database)
	if err != nil {
		return err
	}
	fmt.Printf("backup OK: %s (from %d archives)\n", name, len(chain))
	if keep {
		return nil
	}
	for _, file := range chain {
		err = errors.Join(err, os.Remove(file.Path))
	}
	return err
}

// nameArchive gives an archive its name. It never replaces another file.
func nameArchive(part, folder, database string) (string, error) {
	for {
		archive := filepath.Join(folder, strings.ToLower(database)+"-"+time.Now().UTC().Format("2006-01-02T15-04-05")+".backup")
		if err := os.Link(part, archive); !os.IsExist(err) {
			return archive, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}
