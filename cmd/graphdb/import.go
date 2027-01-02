package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/bulkimport"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// cmdImport makes or changes a database with CSV files. Its options are those of
// neo4j-admin database import.
func cmdImport(args []string) {
	if len(args) == 0 {
		fatal(errors.New("gql import needs full or incremental, and then the options"))
	}
	run := bulkimport.Full
	switch args[0] {
	case "full":
	case "incremental":
		run = bulkimport.Incremental
	default:
		fatal(fmt.Errorf("gql import does not know %q, only full and incremental", args[0]))
	}
	path, options, err := importOptions(args[0], args[1:])
	if err != nil {
		fatal(err)
	}
	if options.BackupFolder != "" && !options.DryRun {
		run = importIntoBackup(&path)
	}
	counts, err := run(path, options)
	if err != nil {
		fatal(err)
	}
	done := "import OK: " + path
	if options.DryRun {
		done = "dry run OK, nothing is written"
	}
	switch options.Stage {
	case "prepare":
		fmt.Printf("prepare OK: %s, the next stage is build\n", path)
		return
	case "build":
		done = "build OK: " + path + ", the next stage is merge"
	}
	fmt.Printf("%s (%d nodes, %d relationships, %d properties)\n", done, counts.Nodes, counts.Relationships, counts.Properties)
	if counts.Updated+counts.Deleted != 0 {
		fmt.Printf("%d updated, %d deleted\n", counts.Updated, counts.Deleted)
	}
	if counts.Skipped == 0 {
		return
	}
	fmt.Printf("%d bad entries are not in the database", counts.Skipped)
	if !options.SkipReport {
		fmt.Printf(", see %s", options.ReportFile)
	}
	fmt.Println()
}

// importIntoBackup returns the function that makes a database and leaves only an
// archive of it, whose name path gets.
func importIntoBackup(path *string) func(string, bulkimport.Options) (bulkimport.Counts, error) {
	return func(target string, options bulkimport.Options) (bulkimport.Counts, error) {
		folder, err := openBackupFolder(options.BackupFolder)
		if err != nil {
			return bulkimport.Counts{}, err
		}
		workplace, err := folder.workplace(options.TemporaryStorage)
		if err != nil {
			return bulkimport.Counts{}, err
		}
		defer os.RemoveAll(workplace) //nolint:errcheck
		file, part := filepath.Join(workplace, filepath.Base(target)), filepath.Join(workplace, "archive")
		counts, err := bulkimport.Full(file, options)
		if err != nil {
			return counts, err
		}
		name := strings.TrimSuffix(filepath.Base(target), ".gqlite")
		if err := db.WriteArchive(file, name, part, options.CompressBackup); err != nil {
			return counts, err
		}
		*path, err = folder.add(context.Background(), part, name)
		return counts, err
	}
}

// importFlags returns the options of gql import.
func importFlags(mode string, o *bulkimport.Options, settings *serveOptions) *flag.FlagSet {
	flags := flag.NewFlagSet("import", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	sources := func(list *[]bulkimport.Source) func(string) error {
		return func(text string) error {
			source, err := importSource(text)
			*list = append(*list, source)
			return err
		}
	}
	character := func(c *rune) func(string) error {
		return func(text string) (err error) {
			*c, err = importCharacter(text)
			return err
		}
	}
	flags.Func("nodes", "", sources(&o.Nodes))
	flags.Func("relationships", "", sources(&o.Relationships))
	flags.Func("delimiter", "", character(&o.Delimiter))
	flags.Func("array-delimiter", "", character(&o.ArrayDelimiter))
	flags.Func("vector-delimiter", "", character(&o.VectorDelimiter))
	flags.Func("quote", "", character(&o.Quote))
	flags.Func("id-type", "", func(text string) error { o.IDType = strings.ToLower(text); return nil })
	flags.Func("path-pattern-style", "", func(text string) error { o.PatternStyle = strings.ToLower(text); return nil })
	flags.BoolVar(&o.TrimStrings, "trim-strings", false, "")
	flags.BoolVar(&o.IgnoreEmptyStrings, "ignore-empty-strings", false, "")
	flags.BoolVar(&o.IgnoreExtraColumns, "ignore-extra-columns", false, "")
	flags.BoolVar(&o.LegacyQuoting, "legacy-style-quoting", false, "")
	flags.Var(multilineFields{o}, "multiline-fields", "")
	flags.Func("multiline-fields-format", "", func(text string) error {
		if text != "v1" && text != "v2" {
			return errors.New("the format is v1 or v2")
		}
		return nil // the value of --multiline-fields shows it
	})
	flags.BoolVar(&o.SkipRepeatedHeaders, "auto-skip-subsequent-headers", false, "")
	if mode == "full" {
		flags.BoolVar(&o.OverwriteDestination, "overwrite-destination", false, "")
		flags.String("target-format", "database", "")
		flags.StringVar(&o.BackupFolder, "target-location", "", "")
		flags.BoolVar(&o.CompressBackup, "compress", false, "")
	} else {
		flags.BoolVar(&o.UpdateAllMatching, "update-all-matching-relationships", false, "")
		flags.Bool("force", false, "") // the import changes all or nothing
		flags.StringVar(&o.Stage, "stage", o.Stage, "")
	}
	flags.BoolVar(&o.SkipDuplicateNodes, "skip-duplicate-nodes", false, "")
	flags.BoolVar(&o.SkipBadRelationships, "skip-bad-relationships", false, "")
	flags.Int64Var(&o.BadTolerance, "bad-tolerance", o.BadTolerance, "")
	flags.StringVar(&o.ReportFile, "report-file", o.ReportFile, "")
	flags.BoolVar(&o.SkipReport, "skip-bad-entries-logging", false, "")
	flags.StringVar(&o.Schema, "schema", "", "")
	flags.BoolVar(&o.DryRun, "dry-run", false, "")
	flags.Func("input-type", "", func(text string) error {
		o.Parquet = strings.EqualFold(text, "parquet")
		if !o.Parquet && !strings.EqualFold(text, "csv") {
			return errors.New("the type is csv or parquet")
		}
		return nil
	})
	flags.Func("input-encoding", "", o.SetEncoding)
	flags.StringVar(&settings.configFile, "additional-config", "", "")
	flags.BoolVar(&settings.expandCommands, "expand-commands", false, "")
	flags.StringVar(&o.TemporaryStorage, "temp-path", "", "")
	// These say how Neo4j shall do its work.
	for _, name := range []string{"normalize-types", "strict", "verbose", "profile"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"threads", "read-buffer-size", "max-off-heap-memory", "high-parallel-io", "format", "profile-results-path"} {
		flags.String(name, "", "")
	}
	return flags
}

func importOptions(mode string, args []string) (path string, options bulkimport.Options, err error) {
	options = bulkimport.DefaultOptions()
	var settings serveOptions
	flags := importFlags(mode, &options, &settings)
	if args, err = withArgumentFiles(args); err != nil {
		return "", options, err
	}
	paths, err := parseMixed(flags, withEachSource(args))
	if err != nil {
		return "", options, err
	}
	if len(paths) != 1 {
		return "", options, fmt.Errorf("gql import %s needs one file for the database, not %d", mode, len(paths))
	}
	intoBackup := false
	if format := flags.Lookup("target-format"); format != nil {
		intoBackup = strings.EqualFold(format.Value.String(), "backup")
		if !intoBackup && !strings.EqualFold(format.Value.String(), "database") {
			return "", options, errors.New("--target-format: the format is database or backup")
		}
	}
	switch {
	case intoBackup && options.BackupFolder == "":
		return "", options, errors.New("--target-format=backup needs --target-location, the directory for the archive")
	case !intoBackup && options.BackupFolder != "":
		return "", options, errors.New("--target-location is only with --target-format=backup")
	}
	if settings.configFile != "" {
		err = settings.readConfigFile()
	}
	return paths[0], options, err
}

// withEachSource repeats --nodes and --relationships before each of the files
// that follow them. The name of a database ends with .gqlite.
func withEachSource(args []string) []string {
	var all []string
	option, given := "", false // the option has its first value
	for i, arg := range args {
		name, _, hasValue := strings.Cut(arg, "=")
		switch {
		case arg == "--":
			return append(all, args[i:]...)
		case option != "" && !given:
			given = true
		case name == "--nodes" || name == "--relationships":
			option, given = name, hasValue
		case strings.HasPrefix(arg, "-") || strings.HasSuffix(arg, ".gqlite"):
			option = ""
		case option != "":
			arg = option + "=" + arg
		}
		all = append(all, arg)
	}
	return all
}

// multilineFields is the option for fields with more than one line: true, false,
// or the files that have some.
type multilineFields struct{ *bulkimport.Options }

func (multilineFields) String() string   { return "" }
func (multilineFields) IsBoolFlag() bool { return true }

func (m multilineFields) Set(text string) error {
	m.MultilineFields, m.MultilineFiles = false, nil
	if value, err := strconv.ParseBool(text); err == nil {
		m.MultilineFields = value
	} else {
		m.MultilineFiles = bulkimport.SplitFiles(text)
	}
	return nil
}

// importSource reads [NAME[:NAME]...=]FILE[,FILE]...
func importSource(text string) (bulkimport.Source, error) {
	var source bulkimport.Source
	files := text
	if names, rest, found := strings.Cut(text, "="); found && !strings.Contains(names, "/") {
		source.Names, files = strings.Split(names, ":"), rest
	}
	source.Files = bulkimport.SplitFiles(files)
	if source.Files == nil {
		return source, fmt.Errorf("%q has no files", text)
	}
	return source, nil
}

// importCharacter reads a character, TAB, \t, \ and a number, or U+ and a
// hexadecimal number.
func importCharacter(text string) (rune, error) {
	if utf8.RuneCountInString(text) == 1 {
		c, _ := utf8.DecodeRuneInString(text)
		return c, nil
	}
	if text == `\t` || strings.EqualFold(text, "tab") {
		return '\t', nil
	}
	digits, isDecimal := strings.CutPrefix(text, `\`)
	base := 10
	if !isDecimal {
		if len(text) < 2 || !strings.EqualFold(text[:2], "U+") {
			return 0, fmt.Errorf("%q is not a character", text)
		}
		digits, base = text[2:], 16
	}
	number, err := strconv.ParseUint(digits, base, 31)
	if err != nil || !utf8.ValidRune(rune(number)) {
		return 0, fmt.Errorf("%q is not a character", text)
	}
	return rune(number), nil
}
