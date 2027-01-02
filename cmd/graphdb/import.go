package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gzigurellasLab/GrafQLite/internal/bulkimport"
)

// cmdImport makes a database from CSV files. Its options are those of
// neo4j-admin database import.
func cmdImport(args []string) {
	if len(args) == 0 {
		fatal(errors.New("gql import needs full and then the options"))
	}
	if args[0] != "full" {
		fatal(fmt.Errorf("gql import does not know %q, only full", args[0]))
	}
	path, options, err := importOptions(args[1:])
	if err != nil {
		fatal(err)
	}
	counts, err := bulkimport.Full(path, options)
	if err != nil {
		fatal(err)
	}
	done := "import OK: " + path
	if options.DryRun {
		done = "dry run OK, nothing is written"
	}
	fmt.Printf("%s (%d nodes, %d relationships, %d properties)\n", done, counts.Nodes, counts.Relationships, counts.Properties)
	if counts.Skipped == 0 {
		return
	}
	fmt.Printf("%d bad entries are not in the database", counts.Skipped)
	if !options.SkipReport {
		fmt.Printf(", see %s", options.ReportFile)
	}
	fmt.Println()
}

// importFlags returns the options of gql import.
func importFlags(o *bulkimport.Options) *flag.FlagSet {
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
	only := func(accepted string) func(string) error {
		return func(text string) error {
			if !strings.EqualFold(text, accepted) {
				return fmt.Errorf("gql reads only %s", accepted)
			}
			return nil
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
	flags.BoolVar(&o.MultilineFields, "multiline-fields", false, "")
	flags.BoolVar(&o.SkipRepeatedHeaders, "auto-skip-subsequent-headers", false, "")
	flags.BoolVar(&o.OverwriteDestination, "overwrite-destination", false, "")
	flags.BoolVar(&o.SkipDuplicateNodes, "skip-duplicate-nodes", false, "")
	flags.BoolVar(&o.SkipBadRelationships, "skip-bad-relationships", false, "")
	flags.Int64Var(&o.BadTolerance, "bad-tolerance", o.BadTolerance, "")
	flags.StringVar(&o.ReportFile, "report-file", o.ReportFile, "")
	flags.BoolVar(&o.SkipReport, "skip-bad-entries-logging", false, "")
	flags.StringVar(&o.Schema, "schema", "", "")
	flags.BoolVar(&o.DryRun, "dry-run", false, "")
	flags.Func("input-type", "", only("csv"))
	flags.Func("input-encoding", "", only("UTF-8"))
	// These say how Neo4j shall do its work.
	for _, name := range []string{"normalize-types", "strict", "verbose"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"threads", "read-buffer-size", "max-off-heap-memory", "high-parallel-io", "format"} {
		flags.String(name, "", "")
	}
	return flags
}

func importOptions(args []string) (path string, options bulkimport.Options, err error) {
	options = bulkimport.DefaultOptions()
	flags := importFlags(&options)
	var paths []string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return "", options, err
		}
		if args = flags.Args(); len(args) > 0 {
			paths, args = append(paths, args[0]), args[1:]
		}
	}
	if len(paths) != 1 {
		return "", options, fmt.Errorf("gql import full needs one file for the database, not %d", len(paths))
	}
	return paths[0], options, nil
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
