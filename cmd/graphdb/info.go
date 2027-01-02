package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// databaseInformation has the keys of neo4j-admin database info --format=json.
type databaseInformation struct {
	Name       string  `json:"databaseName"`
	InUse      string  `json:"inUse"`
	Format     *string `json:"storeFormat"`
	Introduced *string `json:"storeFormatIntroduced"`
	Superseded *string `json:"storeFormatSuperseded"`
	LastTx     *string `json:"lastCommittedTransaction"`
	Recovery   *string `json:"recoveryRequired"`
}

func cmdInfo(args []string) {
	flags := flag.NewFlagSet("info", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	folder := flags.String("from-path", "", "")
	format := flags.String("format", "text", "")
	// These say how Neo4j shall do its work.
	for _, name := range []string{"verbose", "expand-commands"} {
		flags.Bool(name, false, "")
	}
	flags.String("additional-config", "", "")
	names, err := parseMixed(flags, args)
	if err == nil {
		err = showInfo(os.Stdout, *folder, *format, names)
	}
	if err != nil {
		fatal(err)
	}
}

func showInfo(out io.Writer, folder, format string, names []string) error {
	format = strings.ToLower(format)
	switch {
	case format != "text" && format != "json":
		return fmt.Errorf("--format must be text or json, and not %q", format)
	case len(names) > 1 || folder == "" && len(names) == 0:
		return errors.New("gql info needs a database file, or --from-path with a directory and the name of one database, or a pattern")
	}
	var files []string
	if folder != "" {
		pattern := "*"
		if len(names) == 1 {
			pattern = names[0]
		}
		var err error
		if files, err = databaseFiles(folder, pattern); err != nil {
			return err
		}
	} else if status, err := os.Stat(names[0]); err != nil {
		return err
	} else if !status.IsDir() {
		files = names
	} else if files, err = databaseFiles(names[0], "*"); err != nil {
		return err
	}
	for i, file := range files {
		information, err := describeDatabase(file)
		if err != nil {
			return err
		}
		if format == "json" {
			if err := json.NewEncoder(out).Encode(information); err != nil {
				return err
			}
			continue
		}
		if i > 0 {
			fmt.Fprintln(out) //nolint:errcheck
		}
		if err := information.write(out); err != nil {
			return err
		}
	}
	return nil
}

// databaseFiles returns the files of a server's directory, or of the one in it
// that has the databases.
func databaseFiles(folder, pattern string) (files []string, err error) {
	folder = strings.TrimPrefix(folder, "file://")
	if status, err := os.Stat(filepath.Join(folder, ".databases")); err == nil && status.IsDir() {
		folder = filepath.Join(folder, ".databases")
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name, isDatabase := strings.CutSuffix(entry.Name(), ".gqlite")
		if !isDatabase || entry.IsDir() {
			continue
		}
		matches, err := path.Match(strings.ToLower(pattern), strings.ToLower(name))
		if err != nil {
			return nil, fmt.Errorf("the pattern %q: %w", pattern, err)
		}
		if matches {
			files = append(files, filepath.Join(folder, entry.Name()))
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s has no file of a database with a name like %q", folder, pattern)
	}
	return files, nil
}

func describeDatabase(file string) (databaseInformation, error) {
	information := databaseInformation{Name: strings.TrimSuffix(filepath.Base(file), ".gqlite"), InUse: "false"}
	known, err := storage.ReadFileInformation(file)
	if errors.Is(err, storage.ErrInUse) {
		information.InUse = "true"
		return information, nil
	}
	if err != nil {
		return information, err
	}
	// The first release could already write all formats there are.
	format, introduced := fmt.Sprintf("single-file-%d", known.Format), "0.1.0"
	lastTx, recovery := strconv.FormatUint(known.LastTransaction, 10), strconv.FormatBool(known.Unfinished)
	information.Format, information.Introduced, information.LastTx, information.Recovery = &format, &introduced, &lastTx, &recovery
	if known.Format != known.NewestFormat {
		information.Superseded = &introduced
	}
	return information, nil
}

func (d databaseInformation) write(out io.Writer) error {
	for _, line := range []struct {
		title string
		value *string
	}{
		{"Database name:", &d.Name},
		{"Database in use:", &d.InUse},
		{"Store format version:", d.Format},
		{"Store format introduced in:", d.Introduced},
		{"Store format superseded in:", d.Superseded},
		{"Last committed transaction id:", d.LastTx},
		{"Store needs recovery:", d.Recovery},
	} {
		if line.value == nil {
			continue
		}
		if _, err := fmt.Fprintf(out, "%-30s%s\n", line.title, *line.value); err != nil {
			return err
		}
	}
	return nil
}
