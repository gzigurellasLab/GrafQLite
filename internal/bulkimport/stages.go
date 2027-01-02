package bulkimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// stages are the parts of an incremental import. The database can have readers
// during the longest one, which is build. The directory has what one stage leaves
// for the next one.
type stages struct {
	*importer
	path      string // of the database
	directory string
}

func (s *stages) prepared() string { return filepath.Join(s.directory, "prepared.gqlite") }
func (s *stages) built() string    { return filepath.Join(s.directory, "built.gqlite") }

// progress is in a file of the directory.
type progress struct {
	Before string  `json:"before"` // the state of the database
	Counts *Counts `json:"counts"` // nil before the stage build
}

// prepare copies the database, and checks the headers of the files and the
// commands of the schema.
func (s *stages) prepare() error {
	if _, _, err := s.readSchema(); err != nil {
		return err
	}
	s.onlyHeaders = true
	var before string
	err := db.Change(s.path, s.prepared(), func(copy *db.DB) (err error) {
		if before, err = state(copy); err != nil {
			return err
		}
		if err := s.readConstraints(copy); err != nil {
			return err
		}
		return s.run()
	})
	if err != nil {
		if _, loadErr := s.load(); loadErr != nil { // there is nothing from before
			err = errors.Join(err, os.RemoveAll(s.directory))
		}
		return err
	}
	return s.save(progress{Before: before})
}

// build changes the copy.
func (s *stages) build() (Counts, error) {
	done, err := s.load()
	if err != nil {
		return Counts{}, err
	}
	counts, err := s.change(s.prepared(), s.built())
	if err != nil {
		return Counts{}, err
	}
	done.Counts = &counts
	return counts, s.save(done)
}

// merge puts the copy in the place of the database.
func (s *stages) merge() (Counts, error) {
	done, err := s.load()
	if err != nil {
		return Counts{}, err
	}
	if done.Counts == nil {
		return Counts{}, errors.New("the stage build comes before merge")
	}
	if err := db.Replace(s.path, s.built(), func(current *db.DB) error {
		now, err := state(current)
		if err == nil && now != done.Before {
			return errors.New("the database has changed since the stage prepare, which has to begin again")
		}
		return err
	}); err != nil {
		return Counts{}, err
	}
	return *done.Counts, os.RemoveAll(s.directory)
}

func (s *stages) progressFile() string { return filepath.Join(s.directory, "progress.json") }

func (s *stages) save(p progress) error {
	text, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return os.WriteFile(s.progressFile(), text, 0o600)
}

func (s *stages) load() (progress, error) {
	var p progress
	text, err := os.ReadFile(s.progressFile())
	if errors.Is(err, os.ErrNotExist) {
		return p, fmt.Errorf("the stage prepare comes before %s", s.Stage)
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(text, &p)
}

// state returns a text that is another one after each change of a database.
func state(d *db.DB) (string, error) {
	number, _ := d.LastCommittedLSN()
	parts := []any{number}
	for _, query := range []string{
		"SHOW INDEXES YIELD id, name, type, entityType, labelsOrTypes, properties, owningConstraint",
		"SHOW CONSTRAINTS YIELD id, name, type, entityType, labelsOrTypes, properties, propertyType",
	} {
		result, err := d.Query(query)
		if err != nil {
			return "", err
		}
		parts = append(parts, result.Rows)
	}
	text, err := json.Marshal(parts)
	return string(text), err
}
