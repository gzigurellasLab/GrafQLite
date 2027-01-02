// Package databasecopy copies a database that no server has open. The copy can
// have a part of the data. It follows the documentation of neo4j-admin database
// copy.
package databasecopy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// Counts is what the copy has.
type Counts struct {
	Nodes, Relationships, Properties int64
	SchemaFile                       string // "" if there is none
}

// Copy writes the database in the path from to the path to. These can be the
// same, and then a smaller file is there. Each can be an archive too. After an
// error, all is as before.
func Copy(from, to string, options Options) (Counts, error) {
	if err := options.check(); err != nil {
		return Counts{}, err
	}
	archive := isArchive(to)
	if !archive && !strings.HasSuffix(to, ".gqlite") {
		return Counts{}, fmt.Errorf("the name of the copy must end with .gqlite, .gqlb, or .backup, not %q", to)
	}
	if _, err := os.Stat(from); err != nil {
		return Counts{}, err
	}
	same := sameFile(from, to)
	if _, err := os.Lstat(to); err == nil && !same {
		return Counts{}, fmt.Errorf("%s already exists", to)
	}
	target := to
	if archive || same || isArchive(from) {
		work, err := os.MkdirTemp(filepath.Dir(to), ".copy-")
		if err != nil {
			return Counts{}, err
		}
		defer func() { _ = os.RemoveAll(work) }()
		if isArchive(from) {
			restored := filepath.Join(work, "source.gqlite")
			if err := db.RestoreArchive(from, restored); err != nil {
				return Counts{}, err
			}
			from = restored
		}
		if archive || same {
			target = filepath.Join(work, "copy.gqlite")
		}
	}
	c := &copier{Options: options, graph: graph.New(), ids: map[uint64]uint64{}}
	source, err := db.OpenExisting(from)
	if err != nil {
		return Counts{}, err
	}
	if same && source.Replicated() {
		err = fmt.Errorf("%s belongs to a cluster. Make the copy in another file, and create the database from it", from)
	} else {
		err = c.copy(source, target, strings.TrimSuffix(filepath.Base(to), filepath.Ext(to)))
	}
	version, _ := source.Version()
	if err := errors.Join(err, source.Close()); err != nil {
		return Counts{}, err
	}
	switch {
	case archive:
		err = writeArchive(target, to)
	case same:
		err = db.Replace(to, target, func(before *db.DB) error {
			if now, _ := before.Version(); now != version {
				return fmt.Errorf("%s has changed during the copy", to)
			}
			return nil
		})
	}
	return c.counts, err
}

func isArchive(path string) bool {
	return strings.HasSuffix(path, ".gqlb") || strings.HasSuffix(path, ".backup")
}

func sameFile(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

func writeArchive(path, to string) error {
	d, err := db.OpenExisting(path)
	if err != nil {
		return err
	}
	return errors.Join(d.BackupArchive(to), d.Close())
}

type copier struct {
	Options
	graph  *graph.Graph      // of the copy
	ids    map[uint64]uint64 // of the nodes, from the source to the copy
	counts Counts
}

// copy makes a database with the name in the file target.
func (c *copier) copy(source *db.DB, target, name string) error {
	commands, err := schemaCommands(source)
	if err != nil {
		return err
	}
	if err := c.copyGraph(source.View()); err != nil {
		return err
	}
	err = db.Create(target, false, func(target *db.DB) error {
		if err := target.Load(c.graph); err != nil {
			return err
		}
		if c.CopySchema {
			for _, command := range commands {
				if _, err := target.Query(command); err != nil {
					return fmt.Errorf("%s: %w", command, err)
				}
			}
		}
		if !source.ReadOnly() {
			return nil
		}
		return target.SetReadOnly(true)
	})
	if err != nil || c.CopySchema || c.SchemaDirectory == "" || commands == nil {
		return err
	}
	c.counts.SchemaFile = filepath.Join(c.SchemaDirectory, name+"-schema.cypher")
	return os.WriteFile(c.counts.SchemaFile, []byte(strings.Join(commands, ";\n")+";\n"), 0o600)
}

// copyGraph shares values with the source, as nobody changes them.
func (c *copier) copyGraph(source *graph.Graph) error {
	vectors := source.AllVectors()
	for _, id := range source.AllNodeIDs() {
		node := source.Node(id)
		if !c.keepsNode(node.Labels) {
			continue
		}
		properties := c.keptProperties(node.Labels, node.Props, c.OnlyNodeProperties, c.SkipNodeProperties)
		c.ids[id] = id
		if c.CompactIDs {
			c.ids[id] = uint64(c.counts.Nodes) // #nosec G115 -- a count
		}
		if err := c.graph.AdoptNode(c.ids[id], c.labels(node.Labels), properties); err != nil {
			return fmt.Errorf("copy the node %d: %w", id, err)
		}
		if vector, found := vectors[id]; found {
			if err := c.graph.SetVector(c.ids[id], vector); err != nil {
				return fmt.Errorf("copy the vector of the node %d: %w", id, err)
			}
		}
		c.counts.Nodes++
		c.counts.Properties += int64(len(properties))
	}
	for _, id := range source.AllRelIDs() {
		relationship := source.Rel(id)
		start, hasStart := c.ids[relationship.Start]
		end, hasEnd := c.ids[relationship.End]
		if !hasStart || !hasEnd || !c.keepsRelationship(relationship.Type) {
			continue
		}
		properties := c.keptProperties([]string{relationship.Type}, relationship.Props, c.OnlyRelationshipProperties, c.SkipRelationshipProperties)
		if c.CompactIDs {
			id = uint64(c.counts.Relationships) // #nosec G115 -- a count
		}
		if err := c.graph.AdoptRel(id, relationship.Type, start, end, properties); err != nil {
			return fmt.Errorf("copy the relationship %d: %w", id, err)
		}
		c.counts.Relationships++
		c.counts.Properties += int64(len(properties))
	}
	return nil
}

// schemaCommands returns what creates the indexes and constraints of a database.
// A new database has lookup indexes already.
func schemaCommands(d *db.DB) ([]string, error) {
	constraints, err := d.Query("CYPHER 25 SHOW CONSTRAINTS YIELD name, createStatement ORDER BY name RETURN createStatement")
	if err != nil {
		return nil, err
	}
	var commands []string
	for _, row := range constraints.Rows {
		command, independent := row[0].(string)
		if !independent { // it is a part of an element type, which has no command of its own
			graphType, err := d.Query("CYPHER 25 SHOW CURRENT GRAPH TYPE")
			if err != nil {
				return nil, err
			}
			commands = []string{"CYPHER 25 ALTER CURRENT GRAPH TYPE SET " + graphType.Rows[0][0].(string)}
			break
		}
		commands = append(commands, command)
	}
	indexes, err := d.Query("CYPHER 25 SHOW INDEXES YIELD name, type, owningConstraint, createStatement WHERE owningConstraint IS NULL AND type <> 'LOOKUP' RETURN createStatement ORDER BY name")
	if err != nil {
		return nil, err
	}
	for _, row := range indexes.Rows {
		command := row[0].(string)
		if _, err := cypher.Parse("CYPHER 5 " + command); err != nil {
			command = "CYPHER 25 " + command
		}
		commands = append(commands, command)
	}
	return commands, nil
}
