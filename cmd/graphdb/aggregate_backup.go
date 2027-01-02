package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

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
	flags.String("additional-config", "", "")
	temporary := flags.String("temp-path", "", "")
	databases, err := parseMixed(flags, args)
	if err == nil {
		err = aggregateBackups(context.Background(), *from, *temporary, databases, *keep)
	}
	if err != nil {
		fatal(err)
	}
}

func aggregateBackups(ctx context.Context, from, temporary string, databases []string, keep bool) error {
	if from == "" {
		return errors.New("--from-path must name an archive, or a folder of archives")
	}
	backups, err := openBackups(ctx, from)
	if err != nil {
		return err
	}
	var last []storage.BackupFile
	switch {
	case backups.named != nil && len(databases) != 0:
		return errors.New("the name of a database is only for a folder of archives")
	case backups.named != nil:
		last = []storage.BackupFile{*backups.named}
	case len(databases) != 1:
		return errors.New("give the name of one database, or a pattern such as 'film*'")
	default:
		if last, err = latestBackups(backups.files, databases[0]); err != nil {
			return err
		}
	}
	var failures []error
	for _, file := range last {
		if err := backups.aggregate(ctx, file, temporary, keep); err != nil {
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

// aggregate makes one archive of the chain that ends with a file.
func (b backups) aggregate(ctx context.Context, last storage.BackupFile, temporary string, keep bool) error {
	chain, err := storage.BackupChain(last, b.files, storage.Until{})
	if err != nil {
		return err
	}
	if len(chain) == 1 {
		fmt.Printf("already a full backup: %s\n", last.Path)
		return nil
	}
	workplace, err := b.folder.workplace(temporary)
	if err != nil {
		return err
	}
	defer os.RemoveAll(workplace) //nolint:errcheck
	here := slices.Clone(chain)
	for i, file := range chain {
		if here[i].Path, err = b.folder.fetch(ctx, file.Path, workplace); err != nil {
			return err
		}
	}
	archive, err := storage.AggregateChain(here, workplace)
	if err != nil {
		return err
	}
	part := filepath.Join(workplace, "archive")
	if err := writeFile(part, archive); err != nil {
		return err
	}
	commands, err := storage.ReadCommands(here[len(here)-1].Path)
	if err != nil {
		return err
	}
	if commands != "" {
		if err := storage.AddCommands(part, commands); err != nil {
			return err
		}
	}
	name, err := b.folder.add(ctx, part, last.Database)
	if err != nil {
		return err
	}
	fmt.Printf("backup OK: %s (from %d archives)\n", name, len(chain))
	if keep {
		return nil
	}
	for _, file := range chain {
		err = errors.Join(err, b.folder.remove(ctx, file.Path))
	}
	return err
}

// writeFile writes a file that is on the disk when it returns.
func writeFile(name string, data []byte) error {
	out, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = out.Write(data)
	return errors.Join(err, out.Sync(), out.Close())
}
