package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// backupInspection shows what archives say about themselves. Its options are
// those of neo4j-admin backup inspect.
type backupInspection struct {
	path, database, format           string
	latestBackup, latestChain, empty bool
}

func cmdInspectBackup(args []string) {
	var inspection backupInspection
	flags := flag.NewFlagSet("inspect-backup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&inspection.database, "database", "", "")
	flags.StringVar(&inspection.format, "format", "TABULAR", "")
	flags.BoolVar(&inspection.latestBackup, "latest-backup", false, "")
	flags.BoolVar(&inspection.latestChain, "latest-chain", false, "")
	flags.BoolVar(&inspection.empty, "empty", false, "")
	// These say how Neo4j shall do its work.
	for _, name := range []string{"verbose", "expand-commands", "show-metadata"} {
		flags.Bool(name, false, "")
	}
	flags.String("additional-config", "", "")
	paths, err := parseMixed(flags, args)
	if err == nil && len(paths) != 1 {
		err = errors.New("gql inspect-backup needs an archive, or a directory of archives")
	}
	if err == nil {
		inspection.path = paths[0]
		err = inspection.run(os.Stdout, os.Stderr)
	}
	if err != nil {
		fatal(err)
	}
}

func (b backupInspection) run(out, problems io.Writer) error {
	format := strings.ToUpper(b.format)
	switch {
	case b.latestBackup && b.latestChain:
		return errors.New("--latest-backup and --latest-chain exclude each other")
	case format != "JSON" && format != "TABULAR":
		return fmt.Errorf("--format must be JSON or TABULAR, and not %q", b.format)
	}
	files, unreadable, err := b.find()
	if err != nil {
		return err
	}
	for _, problem := range unreadable {
		fmt.Fprintf(problems, "warning: %v\n", problem) //nolint:errcheck
	}
	descriptions := make([]backupDescription, len(files))
	for i, file := range files {
		if descriptions[i], err = describeBackup(file); err != nil {
			return err
		}
	}
	if format == "JSON" {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(descriptions)
	}
	return writeTable(out, descriptions)
}

// find returns the archives to show: a chain from its start on, and others from
// the newest one on.
func (b backupInspection) find() (files []storage.BackupFile, problems []error, err error) {
	status, err := os.Stat(b.path)
	if err != nil {
		return nil, nil, err
	}
	if !status.IsDir() {
		information, err := storage.ReadBackupInformation(b.path)
		if err != nil {
			return nil, nil, err
		}
		file := storage.BackupFile{Path: b.path, BackupInformation: information}
		if !b.latestChain {
			return []storage.BackupFile{file}, nil, nil
		}
		all, problems, err := storage.BackupsIn(filepath.Dir(b.path))
		if err != nil {
			return nil, nil, err
		}
		chain, err := storage.BackupChain(file, all, storage.Until{})
		return chain, problems, err
	}
	all, problems, err := storage.BackupsIn(b.path)
	if err != nil {
		return nil, nil, err
	}
	for _, file := range all {
		if (b.database == "" || strings.EqualFold(file.Database, b.database)) && (b.empty || !file.Empty) {
			files = append(files, file)
		}
	}
	newestFirst := func(a, b storage.BackupFile) int { return b.Time.Compare(a.Time) }
	if b.latestBackup || b.latestChain {
		var latest []storage.BackupFile
		if len(files) > 0 {
			if latest, err = latestBackups(files, "*"); err != nil {
				return nil, nil, err
			}
		}
		slices.SortStableFunc(latest, newestFirst)
		if b.latestBackup {
			return latest, problems, nil
		}
		files = nil
		for _, last := range latest {
			chain, err := storage.BackupChain(last, all, storage.Until{})
			if err != nil {
				problems = append(problems, err)
			}
			files = append(files, chain...)
		}
		return files, problems, nil
	}
	slices.SortStableFunc(files, newestFirst)
	return files, problems, nil
}

// backupDescription has the columns of the table.
type backupDescription struct {
	File        string `json:"file"`
	Database    string `json:"database"`
	DatabaseID  string `json:"databaseId"`
	Time        string `json:"time"`
	Full        bool   `json:"full"`
	Compressed  bool   `json:"compressed"`
	LowestTx    uint64 `json:"lowestTx"`
	HighestTx   uint64 `json:"highestTx"`
	StoreIDHash int32  `json:"storeIdHash"`
	Recovered   bool   `json:"recovered"`
	LowestLog   uint64 `json:"lowestLogPosition"`
	HighestLog  uint64 `json:"highestLogPosition"`
}

func describeBackup(file storage.BackupFile) (backupDescription, error) {
	path, err := filepath.Abs(file.Path)
	return backupDescription{
		File: "file://" + path, Database: file.Database, DatabaseID: asUUID(file.DatabaseID), Time: file.Time.UTC().Format("2006-01-02T15:04:05"),
		Full: file.Full, Compressed: file.Compressed, LowestTx: file.LowestTransaction, HighestTx: file.HighestTransaction,
		StoreIDHash: int32(crc32.ChecksumIEEE([]byte(file.Position.ID))), // #nosec G115 -- the same bits
		Recovered:   file.Recovered, LowestLog: file.LowestTransaction, HighestLog: file.HighestTransaction,
	}, err
}

// asUUID writes 32 digits as a UUID.
func asUUID(id string) string {
	if len(id) != 32 {
		return id
	}
	id = strings.ToLower(id)
	return strings.Join([]string{id[:8], id[8:12], id[12:16], id[16:20], id[20:]}, "-")
}

func writeTable(out io.Writer, backups []backupDescription) error {
	rows := [][]string{{
		"FILE", "DATABASE", "DATABASE ID", "TIME (UTC)", "FULL", "COMPRESSED", "LOWEST TX", "HIGHEST TX", "STORE ID HASH", "RECOVERED",
		"LOWEST LOG POSITION", "HIGHEST LOG POSITION",
	}}
	for _, b := range backups {
		var row []string
		for _, value := range []any{b.File, b.Database, b.DatabaseID, b.Time, b.Full, b.Compressed, b.LowestTx, b.HighestTx, b.StoreIDHash, b.Recovered, b.LowestLog, b.HighestLog} {
			row = append(row, fmt.Sprint(value))
		}
		rows = append(rows, row)
	}
	widths := make([]int, len(rows[0]))
	for _, row := range rows {
		for i, cell := range row {
			widths[i] = max(widths[i], len([]rune(cell)))
		}
	}
	for _, row := range rows {
		line := "|"
		for i, cell := range row {
			line += fmt.Sprintf(" %*s |", widths[i], cell)
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}
