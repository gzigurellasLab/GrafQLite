package db

import (
	"strings"

	"github.com/gzigurella/GrafQLite/internal/cypher"
)

// querySchemaStatement handles schema and index administration before the
// general Cypher parser is invoked.
func (d *DB) querySchemaStatement(src string) (*cypher.Result, bool, error) {
	if c, ok, err := constraintStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.createConstraint(c)
	}
	if m := dropConstraintRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.dropConstraint(m[1], strings.TrimSpace(m[2]) != "")
	}
	if idx, ok, err := indexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.createIndex(idx)
	}
	if idx, ok, err := fulltextIndexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.createFulltextIndex(idx)
	}
	if idx, ok, err := vectorIndexStatement(src); ok {
		if err != nil {
			return &cypher.Result{}, true, err
		}
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.createVectorIndex(idx)
	}
	if m := dropFulltextIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.dropFulltextIndex(m[1], strings.TrimSpace(m[2]) != "")
	}
	if m := dropVectorIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.dropVectorIndex(m[1], strings.TrimSpace(m[2]) != "")
	}
	if m := dropIndexRE.FindStringSubmatch(src); m != nil {
		if err := d.ensureWritable(); err != nil {
			return &cypher.Result{}, true, err
		}
		return &cypher.Result{}, true, d.dropAnyIndex(m[1], strings.TrimSpace(m[2]) != "")
	}
	return nil, false, nil
}
