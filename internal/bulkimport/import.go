// Package bulkimport makes a database from CSV files, as the command
// neo4j-admin database import does.
package bulkimport

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Source has files that are read as if they were one. The header is the first
// line of the first file.
type Source struct {
	Names []string // labels for all nodes, or the type of relationships without one
	Files []string
}

// Options are those of neo4j-admin.
type Options struct {
	Nodes, Relationships []Source

	Delimiter, ArrayDelimiter, VectorDelimiter, Quote rune

	IDType               string   // string, integer, or actual
	LegacyQuoting        bool     // \" and \\ inside quotes stand for " and \
	MultilineFields      bool     // in all files
	MultilineFiles       []string // files with such fields, or patterns for them
	TrimStrings          bool
	IgnoreEmptyStrings   bool
	IgnoreExtraColumns   bool
	SkipRepeatedHeaders  bool // in files after the first one
	OverwriteDestination bool
	PatternStyle         string // of files: regex, glob, or none

	Schema string // a file with commands for indexes and constraints, or ""
	DryRun bool   // read all files and write nothing

	SkipDuplicateNodes   bool   // after the first node with an id
	SkipBadRelationships bool   // without one of their nodes or a type
	BadTolerance         int64  // how many of them are not an error, or -1
	ReportFile           string // gets a line for each of them
	SkipReport           bool
}

// DefaultOptions returns the options without files.
func DefaultOptions() Options {
	return Options{Delimiter: ',', ArrayDelimiter: ';', VectorDelimiter: ';', Quote: '"', IDType: "string", PatternStyle: "regex", BadTolerance: -1, ReportFile: "import.report"}
}

// form says how a file is written. multiline has those with fields of more than
// one line.
func (o *Options) form(file string, multiline []string) cypher.CSVForm {
	oneLine := !o.MultilineFields && !slices.Contains(multiline, file)
	return cypher.CSVForm{Delimiter: o.Delimiter, Quote: o.Quote, BackslashEscapes: o.LegacyQuoting, OneLine: oneLine}
}

func (o *Options) check() error {
	switch {
	case len(o.Nodes) == 0:
		return errors.New("there are no files with nodes")
	case o.Delimiter == o.Quote || o.Delimiter == o.ArrayDelimiter:
		return errors.New("the delimiter must be another character than the quote and the delimiter of arrays")
	case o.IDType != "string" && o.IDType != "integer" && o.IDType != "actual":
		return fmt.Errorf("%q is not a type for ids, which are string, integer, or actual", o.IDType)
	case o.PatternStyle != "regex" && o.PatternStyle != "glob" && o.PatternStyle != "none":
		return fmt.Errorf("%q is not a style for patterns, which are regex, glob, or none", o.PatternStyle)
	}
	for _, source := range o.Relationships {
		if len(source.Names) > 1 {
			return fmt.Errorf("a relationship has one type, not %s", strings.Join(source.Names, ":"))
		}
	}
	return nil
}

// Counts says what an import has made.
type Counts struct{ Nodes, Relationships, Properties, Skipped int64 }

// Full makes a database from files. After an error there is none.
func Full(path string, options Options) (Counts, error) {
	if err := options.check(); err != nil {
		return Counts{}, err
	}
	if !strings.HasSuffix(path, ".gqlite") {
		return Counts{}, fmt.Errorf("the name of the database must end with .gqlite, not %q", path)
	}
	schema, err := options.readSchema()
	if err != nil {
		return Counts{}, err
	}
	i := &importer{Options: options, graph: graph.New(), nodes: map[nodeID]uint64{}, groups: map[string]bool{}}
	if options.DryRun {
		if err := errors.Join(i.run(), i.closeReport()); err != nil {
			return Counts{}, err
		}
		return i.counts, nil
	}
	err = db.Create(path, options.OverwriteDestination, func(target *db.DB) error {
		if err := i.run(); err != nil {
			return err
		}
		if err := target.Load(i.graph); err != nil {
			return err
		}
		for _, command := range schema {
			if _, err := target.Query(command); err != nil {
				return fmt.Errorf("%s: %w", command, err)
			}
		}
		return nil
	})
	if err = errors.Join(err, i.closeReport()); err != nil {
		return Counts{}, err
	}
	return i.counts, nil
}

// readSchema returns the commands in the file for the schema.
func (o *Options) readSchema() ([]string, error) {
	if o.Schema == "" {
		return nil, nil
	}
	file, err := open(o.Schema)
	if err != nil {
		return nil, err
	}
	script, err := io.ReadAll(file)
	if err = errors.Join(err, file.Close()); err != nil {
		return nil, fmt.Errorf("%s: %w", o.Schema, err)
	}
	commands, err := cypher.SchemaScript(string(script))
	if err != nil {
		return nil, fmt.Errorf("%s: %s", o.Schema, strings.TrimPrefix(err.Error(), "cypher: "))
	}
	return commands, nil
}

// nodeID is the id of a node in the files.
type nodeID struct{ group, id string }

func (n nodeID) String() string {
	if n.group == "" {
		return strconv.Quote(n.id)
	}
	return strconv.Quote(n.id) + " of the group " + n.group
}

type importer struct {
	Options
	graph  *graph.Graph
	nodes  map[nodeID]uint64
	groups map[string]bool // of these ids
	counts Counts
	report *os.File // nil before the first bad entry
}

func (i *importer) run() error {
	for _, source := range i.Nodes {
		if err := i.read(source, true, i.addNode); err != nil {
			return err
		}
	}
	for _, source := range i.Relationships {
		if err := i.read(source, false, i.addRelationship); err != nil {
			return err
		}
	}
	return nil
}

// record is a line of a file, with its place for errors.
type record struct {
	source  Source
	columns []column
	fields  []any
}

// field returns the text of a column, if it has one.
func (r record) field(i int) (string, bool) {
	if i >= len(r.fields) {
		return "", false
	}
	text, present := r.fields[i].(string)
	return text, present
}

func (i *importer) read(source Source, nodes bool, add func(record) error) error {
	var columns []column
	var header []any
	files, err := i.expand(source.Files)
	if err != nil {
		return err
	}
	multiline, err := i.expand(i.MultilineFiles)
	if err != nil {
		return err
	}
	for _, path := range files {
		file, err := open(path)
		if err != nil {
			return err
		}
		reader := cypher.NewCSVReader(file, path, i.form(path, multiline))
		for first := true; err == nil; first = false {
			var fields []any
			if fields, err = reader.Read(); err != nil {
				break
			}
			switch {
			case columns == nil:
				header = fields
				if columns, err = i.parseHeader(path, fields, nodes); err == nil {
					err = i.checkGroups(path, columns)
				}
				continue
			case first && i.SkipRepeatedHeaders && sameFields(header, fields):
				continue
			case len(fields) > len(columns) && !i.IgnoreExtraColumns:
				err = fmt.Errorf("the line has %d fields, but the header has %d", len(fields), len(columns))
			default:
				if err = add(record{source, columns, i.clean(fields)}); err != nil {
					err = i.skip(path, reader.Line(), err)
				}
			}
			if err != nil && !errors.As(err, new(*tooManyError)) {
				err = fmt.Errorf("%s, line %d: %w", path, reader.Line(), err)
			}
		}
		_ = file.Close()
		if !errors.Is(err, io.EOF) {
			return err
		}
	}
	return nil
}

// checkGroups remembers the groups of nodes, and finds those of relationships
// that no nodes have.
func (i *importer) checkGroups(path string, columns []column) error {
	for _, c := range columns {
		switch c.kind {
		case idColumn:
			i.groups[c.group] = true
		case startColumn, endColumn:
			if i.groups[c.group] {
				continue
			}
			if c.group == "" {
				return headerError(path, "%q has no group, but all ids of nodes have one", c.text)
			}
			return headerError(path, "%q has a group without nodes", c.text)
		}
	}
	return nil
}

func sameFields(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// clean trims fields and removes those without text, if the options say so.
func (i *importer) clean(fields []any) []any {
	if !i.TrimStrings && !i.IgnoreEmptyStrings {
		return fields
	}
	for n, field := range fields {
		text, present := field.(string)
		if !present {
			continue
		}
		if i.TrimStrings {
			text = strings.TrimSpace(text)
			fields[n] = text
		}
		if text == "" && i.IgnoreEmptyStrings {
			fields[n] = nil
		}
	}
	return fields
}

func (i *importer) addNode(r record) error {
	properties, count, err := i.properties(r)
	if err != nil {
		return err
	}
	id, known, err := i.id(r, idColumn)
	if err != nil {
		return err
	}
	if _, repeated := i.nodes[id]; known && repeated {
		return &badNode{id}
	}
	labels := append([]string(nil), r.source.Names...)
	for n, c := range r.columns {
		if text, present := r.field(n); present && c.kind == labelColumn {
			labels = append(labels, strings.Split(text, string(i.ArrayDelimiter))...)
		}
	}
	number, err := i.createNode(id, known, labels, properties)
	if err != nil {
		return err
	}
	if known {
		i.nodes[id] = number
	}
	i.counts.Nodes++
	i.counts.Properties += count
	return nil
}

func (i *importer) createNode(id nodeID, known bool, labels []string, properties graph.Properties) (uint64, error) {
	for _, label := range labels {
		if label == "" {
			return 0, errors.New("a label has no name")
		}
	}
	if i.IDType != "actual" || !known {
		return i.graph.AddNode(labels, properties)
	}
	number, err := strconv.ParseUint(id.id, 10, 63)
	if err != nil {
		return 0, fmt.Errorf("%v cannot be the number of a node", id)
	}
	return number, i.graph.AdoptNode(number, labels, properties)
}

func (i *importer) addRelationship(r record) error {
	properties, count, err := i.properties(r)
	if err != nil {
		return err
	}
	kind := strings.Join(r.source.Names, "")
	for n, c := range r.columns {
		if text, _ := r.field(n); c.kind == typeColumn && text != "" {
			kind = text
		}
	}
	var ids [2]nodeID
	var given [2]bool
	for n, end := range []columnKind{startColumn, endColumn} {
		if ids[n], given[n], err = i.id(r, end); err != nil {
			return err
		}
	}
	bad := &badRelationship{kind: kind, ids: ids, given: given}
	switch {
	case kind == "":
		bad.missing = "type"
	case !given[0]:
		bad.missing = ":START_ID"
	case !given[1]:
		bad.missing = ":END_ID"
	}
	if bad.missing != "" {
		return bad
	}
	var ends [2]uint64
	for n, id := range ids {
		var known bool
		if ends[n], known = i.nodes[id]; !known {
			bad.unknown = &id
			return bad
		}
	}
	if _, err := i.graph.AddRel(kind, ends[0], ends[1], properties); err != nil {
		return err
	}
	i.counts.Relationships++
	i.counts.Properties += count
	return nil
}

// id returns the id of a node. Several columns make one id together.
func (i *importer) id(r record, kind columnKind) (nodeID, bool, error) {
	var id nodeID
	known := false
	for n, c := range r.columns {
		if c.kind != kind {
			continue
		}
		text, present := r.field(n)
		if !present {
			continue
		}
		if i.IDType != "string" {
			number, err := parseInteger(text)
			if err != nil {
				return id, false, err
			}
			text = strconv.FormatInt(number, 10)
		}
		id.group, id.id, known = c.group, id.id+text, true
	}
	return id, known, nil
}

func (i *importer) properties(r record) (_ graph.Properties, count int64, _ error) {
	properties := graph.Properties{}
	for n, c := range r.columns {
		text, present := r.field(n)
		if c.value == nil || !present || text == "" && !c.isText {
			continue
		}
		value, err := c.value(text)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %s", c.text, strings.TrimPrefix(err.Error(), "cypher: "))
		}
		if value != nil {
			properties[c.name] = value
			count++
		}
	}
	return properties, count, nil
}
