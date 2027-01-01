package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// The entries of the manager's store.
const (
	aliasesCatalog          = "aliases.json"
	compositesCatalog       = "composites.json"
	offlineCatalog          = "offline.json"
	defaultDatabaseCatalog  = "default-database.json"
	defaultLanguagesCatalog = "default-languages.json"
	databaseOptionsCatalog  = "database-options.json"
	quarantineCatalog       = "quarantine.json"
)

// managerCatalogs is what a manager stores about its databases, apart from
// the servers.
type managerCatalogs struct {
	defaultName              string
	defaultAbsent            bool // a start does not create the default database
	aliases                  map[string]string
	remoteAliases            map[string]remoteAlias
	composites               map[string]bool
	stoppedComposites        map[string]bool
	compositeAliases         map[string]string
	compositeAliasProperties map[string]map[string]any
	offline                  map[string]bool
	quarantined              map[string]quarantine
	defaultLanguages         map[string]string
	databaseOptions          map[string]map[string]any
	lifecycleStatuses        map[string]DatabaseLifecycleStatus
}

type compositeCatalog struct {
	Databases  map[string]bool           `json:"databases"`
	Aliases    map[string]string         `json:"aliases"`
	Properties map[string]map[string]any `json:"aliasProperties"`
	Stopped    map[string]bool           `json:"stopped,omitempty"`
}

// loadCatalog reads an entry into value, which stays as it is without one.
func loadCatalog(store schemaStore, name string, value any) error {
	data, err := store.Load(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("unexpected data after the end")
	}
	return nil
}

func saveCatalog(store schemaStore, name string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return store.Save(name, data)
}

// loadManagerCatalogs reads all catalogs. The directory root has the key for
// the passwords of remote aliases.
func loadManagerCatalogs(store schemaStore, root string) (c managerCatalogs, err error) {
	c.aliases = map[string]string{}
	if err := loadCatalog(store, aliasesCatalog, &c.aliases); err != nil {
		return c, fmt.Errorf("load database aliases: %w", err)
	}
	if c.remoteAliases, err = loadRemoteAliases(store, root); err != nil {
		return c, fmt.Errorf("load remote database aliases: %w", err)
	}
	var composites compositeCatalog
	if err := loadCatalog(store, compositesCatalog, &composites); err != nil {
		return c, fmt.Errorf("load composite database catalog: %w", err)
	}
	for alias, properties := range composites.Properties {
		composites.Properties[alias] = normalizeAliasProperties(properties)
	}
	c.composites, c.compositeAliases = composites.Databases, composites.Aliases
	c.compositeAliasProperties, c.stoppedComposites = composites.Properties, composites.Stopped
	if c.composites == nil {
		c.composites = map[string]bool{}
	}
	if c.compositeAliases == nil {
		c.compositeAliases = map[string]string{}
	}
	if c.compositeAliasProperties == nil {
		c.compositeAliasProperties = map[string]map[string]any{}
	}
	c.offline = map[string]bool{}
	if err := loadCatalog(store, offlineCatalog, &c.offline); err != nil {
		return c, fmt.Errorf("load database status catalog: %w", err)
	}
	if err := c.loadDefaultName(store); err != nil {
		return c, err
	}
	c.defaultLanguages = map[string]string{}
	if err := loadCatalog(store, defaultLanguagesCatalog, &c.defaultLanguages); err != nil {
		return c, fmt.Errorf("load database default languages: %w", err)
	}
	for name, language := range c.defaultLanguages {
		if err := validateDatabaseName(name); err != nil || (language != "CYPHER 5" && language != "CYPHER 25") {
			return c, fmt.Errorf("invalid database default language entry %q=%q", name, language)
		}
	}
	if err := c.loadDatabaseOptions(store); err != nil {
		return c, err
	}
	if c.lifecycleStatuses, err = loadDatabaseLifecycleStatuses(store); err != nil {
		return c, err
	}
	c.quarantined = map[string]quarantine{}
	if err := loadCatalog(store, quarantineCatalog, &c.quarantined); err != nil {
		return c, fmt.Errorf("load quarantined databases: %w", err)
	}
	for name, entry := range c.quarantined {
		entry.stopped = c.offline[name]
		c.quarantined[name], c.offline[name] = entry, true
	}
	for name := range c.remoteAliases {
		if _, conflict := c.compositeAliases[name]; conflict {
			return c, fmt.Errorf("remote alias %q conflicts with a local composite alias", name)
		}
	}
	return c, nil
}

func (c *managerCatalogs) loadDefaultName(store schemaStore) error {
	catalog := struct {
		Version  int    `json:"version"`
		Database string `json:"database"`
		Absent   bool   `json:"absent"`
	}{}
	data, err := store.Load(defaultDatabaseCatalog)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(data, &catalog)
	}
	if err != nil {
		return fmt.Errorf("load default database catalog: %w", err)
	}
	if catalog.Version != 1 || validateAliasName(catalog.Database) != nil {
		return fmt.Errorf("invalid default database catalog")
	}
	c.defaultName, c.defaultAbsent = catalog.Database, catalog.Absent
	return nil
}

func (c *managerCatalogs) loadDatabaseOptions(store schemaStore) error {
	c.databaseOptions = map[string]map[string]any{}
	if err := loadCatalog(store, databaseOptionsCatalog, &c.databaseOptions); err != nil {
		return fmt.Errorf("load database options: %w", err)
	}
	for name, options := range c.databaseOptions {
		if err := validateDatabaseName(name); err != nil {
			return fmt.Errorf("invalid database options entry %q: %w", name, err)
		}
		for option, value := range options {
			if err := validateDatabaseOption(option, value); err != nil {
				return fmt.Errorf("invalid database option %q for %q: %w", option, name, err)
			}
			delete(options, option)
			options["txLogEnrichment"] = strings.ToUpper(strings.TrimSpace(value.(string)))
		}
	}
	return nil
}
