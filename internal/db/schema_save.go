package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"

	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// pendingSchemaName is the name of the entry that has the changes of
// saveTogether while they are saved.
const pendingSchemaName = "schema_changes.json"

// schemaEntry has nil as its data if it does not exist.
type schemaEntry = storage.MetadataEntry

// collectedEntries is a store that only collects what is saved.
type collectedEntries struct {
	schemaStore
	entries []schemaEntry
}

func (c *collectedEntries) Save(name string, data []byte) error {
	c.entries = append(c.entries, schemaEntry{Name: name, Data: data})
	return nil
}

// jointStore can save several entries at once, or tells that it cannot.
type jointStore interface {
	saveEntries([]schemaEntry) (done bool, err error)
}

func (s singleFileSchemaStore) saveEntries(entries []schemaEntry) (bool, error) {
	if file, ok := s.store.(*storage.SingleFileStore); ok && file.Replicated() {
		return true, file.PutMetadataTogether(entries)
	}
	return false, nil
}

// saveTogether saves all entries that save writes, or none of them, also if
// the power fails. After an error the store has the entries from before.
func saveTogether(store schemaStore, save func(schemaStore) error) error {
	next := &collectedEntries{schemaStore: store}
	if err := save(next); err != nil {
		return err
	}
	switch len(next.entries) {
	case 0:
		return nil
	case 1:
		return store.Save(next.entries[0].Name, next.entries[0].Data)
	}
	if store, ok := store.(jointStore); ok {
		if done, err := store.saveEntries(next.entries); done {
			return err
		}
	}
	previous := make([]schemaEntry, len(next.entries))
	for i, entry := range next.entries {
		data, err := store.Load(entry.Name)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		previous[i] = schemaEntry{Name: entry.Name, Data: data}
	}
	err := replaceEntries(store, next.entries)
	if err == nil {
		return nil
	}
	if restoreErr := replaceEntries(store, previous); restoreErr != nil {
		return fmt.Errorf("%w; restore the previous schema: %w", err, restoreErr)
	}
	return err
}

func replaceEntries(store schemaStore, entries []schemaEntry) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if err := store.Save(pendingSchemaName, data); err != nil {
		return err
	}
	return finishSaving(store)
}

// finishSaving saves the entries of a saveTogether that did not end.
func finishSaving(store schemaStore) error {
	data, err := store.Load(pendingSchemaName)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var entries []schemaEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return fmt.Errorf("load the pending schema changes: %w", err)
	}
	for _, entry := range entries {
		if entry.Data == nil {
			err = store.Remove(entry.Name)
		} else {
			err = store.Save(entry.Name, entry.Data)
		}
		if err != nil {
			return err
		}
	}
	return store.Remove(pendingSchemaName)
}
