package bulkimport

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Incremental changes a database with files. After an error it is as before.
func Incremental(path string, options Options) (Counts, error) {
	options.changes = true
	if err := options.check(); err != nil {
		return Counts{}, err
	}
	if !strings.HasSuffix(path, ".gqlite") {
		return Counts{}, fmt.Errorf("the name of the database must end with .gqlite, not %q", path)
	}
	i := &importer{Options: options, groups: map[string]bool{}, found: map[string][]identity{}}
	if options.Stage != "all" {
		if options.DryRun {
			return Counts{}, errors.New("a dry run has no stages")
		}
		stages := &stages{i, path, path + ".increment"}
		switch options.Stage {
		case "prepare":
			return Counts{}, stages.prepare()
		case "build":
			return stages.build()
		case "merge":
			return stages.merge()
		}
		return Counts{}, fmt.Errorf("%q is not a stage, which are prepare, build, merge, and all", options.Stage)
	}
	to := path
	if options.DryRun {
		to = ""
	}
	return i.change(path, to)
}

// change makes a changed copy of the database.
func (i *importer) change(from, to string) (Counts, error) {
	drops, commands, err := i.readSchema()
	if err != nil {
		return Counts{}, err
	}
	err = db.Change(from, to, func(target *db.DB) error {
		if err := runSchema(target, drops); err != nil {
			return err
		}
		if err := i.readConstraints(target); err != nil {
			return err
		}
		transaction := target.BeginWorking()
		i.graph = transaction.Work
		if err := i.run(); err != nil {
			return err
		}
		if err := target.CommitWorking(transaction); err != nil {
			return err
		}
		return runSchema(target, commands)
	})
	if err = errors.Join(err, i.closeReport()); err != nil {
		return Counts{}, err
	}
	return i.counts, nil
}

// identity says which nodes have the ids of a group: those with a label, whose
// properties a constraint makes unique.
type identity struct {
	label      string
	properties []string
	columns    []column // for these properties
}

// readConstraints finds the properties that are good for ids.
func (i *importer) readConstraints(target *db.DB) error {
	result, err := target.Query("SHOW CONSTRAINTS YIELD type, entityType, labelsOrTypes, properties WHERE entityType = 'NODE' AND (type CONTAINS 'UNIQUENESS' OR type = 'NODE_KEY') RETURN labelsOrTypes[0], properties")
	if err != nil {
		return err
	}
	for _, row := range result.RawRows {
		unique := identity{label: fmt.Sprint(row[0])}
		names, _ := row[1].([]any)
		for _, name := range names {
			unique.properties = append(unique.properties, fmt.Sprint(name))
		}
		i.unique = append(i.unique, unique)
	}
	return nil
}

// identify remembers which nodes have the ids of a file.
func (i *importer) identify(path string, columns []column) error {
	if i.IDType == "actual" {
		return nil
	}
	var id identity
	group := ""
	for _, c := range columns {
		if c.kind != idColumn {
			continue
		}
		label := c.options["label"]
		if label == "" && id.label == "" {
			return headerError(path, "%q needs the label of the nodes, such as %s{label:Person}", c.text, c.text)
		}
		if id.label != "" && label != "" && label != id.label {
			return headerError(path, "%q has another label than the id before it", c.text)
		}
		if label != "" {
			id.label = label
		}
		group = c.group
		id.properties, id.columns = append(id.properties, c.name), append(id.columns, c)
	}
	if id.label == "" {
		return headerError(path, "nodes need a column :ID")
	}
	if !slices.ContainsFunc(i.unique, func(unique identity) bool {
		return unique.label == id.label && slices.Equal(slices.Sorted(slices.Values(unique.properties)), slices.Sorted(slices.Values(id.properties)))
	}) {
		return headerError(path, "no constraint makes the property %s of the nodes with the label %s unique", strings.Join(id.properties, ", "), id.label)
	}
	i.found[group] = append(i.found[group], id)
	return nil
}

// node returns the node with an id.
func (i *importer) node(r record, kind columnKind) (number uint64, found bool, err error) {
	var parts []any
	group := ""
	for n, c := range r.columns {
		if value := r.value(n); value != nil && c.kind == kind {
			parts, group = append(parts, value), c.group
		}
	}
	if i.IDType == "actual" {
		number, err := strconv.ParseUint(strings.Join(textsOf(parts), ""), 10, 63)
		return number, err == nil && i.graph.Node(number) != nil, err
	}
	identities := i.found[group]
	if kind == idColumn {
		identities = identities[len(identities)-1:] // of this file
	}
	for _, id := range identities {
		if len(id.properties) != len(parts) {
			return 0, false, fmt.Errorf("the id has %d parts, and not %d", len(id.properties), len(parts))
		}
		values := map[string]any{}
		for n, part := range parts {
			if values[id.properties[n]], err = id.columns[n].convert(part); err != nil {
				return 0, false, errors.New(strings.TrimPrefix(err.Error(), "cypher: "))
			}
		}
		var nodes []uint64
		if len(values) == 1 {
			nodes = i.graph.NodeIDsByLabelProp(id.label, id.properties[0], values[id.properties[0]])
		} else {
			nodes = i.graph.NodeIDsByLabelProps(id.label, values)
		}
		if len(nodes) > 0 {
			return nodes[0], true, nil
		}
	}
	return 0, false, nil
}

// action returns what a line wants: C, U, or D. Without a column for it, those
// that take something away are updates.
func (r record) action() (string, error) {
	action := "C"
	for n, c := range r.columns {
		switch c.kind {
		case actionColumn:
			switch text, _ := r.field(n); strings.ToUpper(strings.TrimSpace(text)) {
			case "", "C", "CREATE":
				return "C", nil
			case "U", "UPDATE":
				return "U", nil
			case "D", "DELETE":
				return "D", nil
			default:
				return "", fmt.Errorf("%q is not an action, which are CREATE, UPDATE, and DELETE", text)
			}
		case removedLabelColumn, removedPropertyColumn:
			action = "U"
		}
	}
	return action, nil
}

func (i *importer) changeNode(r record) error {
	action, err := r.action()
	if err != nil {
		return err
	}
	properties, count, err := i.properties(r)
	if err != nil {
		return err
	}
	id, known, err := i.id(r, idColumn)
	if err != nil {
		return err
	}
	if !known {
		return errors.New("the node has no id")
	}
	number, exists, err := i.node(r, idColumn)
	if err != nil {
		return err
	}
	if exists && action == "C" {
		return &badNode{id}
	}
	if !exists && action != "C" {
		return fmt.Errorf("no node has the id %v", id)
	}
	labels := append(slices.Clone(r.source.Names), i.list(r, labelColumn)...)
	removed := i.list(r, removedLabelColumn)
	if slices.Contains(labels, "") || slices.Contains(removed, "") {
		return errors.New("a label has no name")
	}
	switch action {
	case "D":
		i.counts.Deleted++
		return i.graph.DeleteNode(number, true)
	case "U":
		i.counts.Updated++
		for _, label := range labels {
			i.graph.AddNodeLabel(number, label)
		}
		for _, label := range removed {
			i.graph.RemoveNodeLabel(number, label)
		}
		for _, name := range i.list(r, removedPropertyColumn) {
			i.graph.RemoveNodeProp(number, name)
		}
		for name, value := range properties {
			if err := i.graph.SetNodeProp(number, name, value); err != nil {
				return err
			}
		}
		return nil
	}
	if i.IDType != "actual" {
		identities := i.found[id.group]
		if label := identities[len(identities)-1].label; !slices.Contains(labels, label) {
			labels = append(labels, label)
		}
	}
	if _, err := i.createNode(id, true, labels, properties); err != nil {
		return err
	}
	i.counts.Nodes++
	i.counts.Properties += count
	return nil
}

func (i *importer) changeRelationship(r record) error {
	action, err := r.action()
	if err != nil {
		return err
	}
	properties, count, err := i.properties(r)
	if err != nil {
		return err
	}
	bad, err := i.describe(r)
	if err != nil {
		return err
	}
	var ends [2]uint64
	for n, kind := range []columnKind{startColumn, endColumn} {
		var found bool
		if ends[n], found, err = i.node(r, kind); err != nil {
			return err
		}
		if !found {
			bad.unknown = &bad.ids[n]
			return bad
		}
	}
	if action == "C" {
		if _, err := i.graph.AddRel(bad.kind, ends[0], ends[1], properties); err != nil {
			return err
		}
		i.counts.Relationships++
		i.counts.Properties += count
		return nil
	}
	identifiers := graph.Properties{}
	for _, c := range r.columns {
		if value, given := properties[c.name]; given && strings.EqualFold(c.options["identifier"], "true") {
			identifiers[c.name] = value
			delete(properties, c.name)
		}
	}
	matches := i.matching(bad.kind, ends, identifiers)
	if bad.matches = len(matches); bad.matches == 0 || bad.matches > 1 && !i.UpdateAllMatching {
		return bad
	}
	for _, number := range matches {
		if action == "D" {
			i.counts.Deleted++
			i.graph.DeleteRel(number)
			continue
		}
		i.counts.Updated++
		for _, name := range i.list(r, removedPropertyColumn) {
			i.graph.RemoveRelProp(number, name)
		}
		for name, value := range properties {
			if err := i.graph.SetRelProp(number, name, value); err != nil {
				return err
			}
		}
	}
	return nil
}

// matching returns the relationships of a type between two nodes that have some
// properties.
func (i *importer) matching(kind string, ends [2]uint64, properties graph.Properties) []uint64 {
	candidates, indexed := i.graph.RelationshipsBetweenNodes(ends[0], ends[1], graph.Outgoing, kind)
	if !indexed {
		candidates = i.graph.Neighbors(ends[0], graph.Outgoing, kind)
	}
	var found []uint64
	for _, r := range candidates {
		same := r.End == ends[1]
		for name, value := range properties {
			same = same && r.Props[name] != nil && cypher.Equal(r.Props[name], value)
		}
		if same {
			found = append(found, r.ID)
		}
	}
	return found
}
