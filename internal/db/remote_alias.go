package db

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	neo4j "github.com/neo4j/neo4j-go-driver/v6/neo4j"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j/config"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j/dbtype"
	neo4jlog "github.com/neo4j/neo4j-go-driver/v6/neo4j/log"
)

const (
	remoteAliasesFile  = "remote-aliases.json"
	remoteAliasKeyFile = "remote-aliases.key"
)

// remoteAlias stores credentials in memory only. The catalog persists the
// password as AES-GCM ciphertext under a manager-local, mode-0600 key file.
type remoteAlias struct {
	Database        string
	URI             string
	Username        string
	Password        []byte
	Driver          map[string]any
	DefaultLanguage string
	Properties      map[string]any

	// name and drivers are empty for a database on a server of the catalog.
	name    string
	drivers *remoteDrivers
	relay   *Relay // for a database on another server of the cluster
}

type remoteAliasRecord struct {
	Database        string         `json:"database"`
	URI             string         `json:"uri"`
	Username        string         `json:"username,omitempty"`
	Password        string         `json:"password,omitempty"`
	Driver          map[string]any `json:"driver,omitempty"`
	DefaultLanguage string         `json:"defaultLanguage,omitempty"`
	Properties      map[string]any `json:"properties,omitempty"`
}

// RemoteTransaction is the transaction lifetime used by Bolt sessions that
// select a remote database alias.
type RemoteTransaction interface {
	Query(string, cypher.Params) (*cypher.Result, error)
	Commit() error
	Rollback() error
	CancelQuery()
}

// loadRemoteAliases reads the remote aliases. The key for their passwords is in
// the directory root.
func loadRemoteAliases(store schemaStore, root string) (map[string]remoteAlias, error) {
	aliases := map[string]remoteAlias{}
	var records map[string]remoteAliasRecord
	if err := loadCatalog(store, remoteAliasesFile, &records); err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return aliases, nil
	}
	key, err := remotePasswordKey(store, root, false)
	if err != nil {
		return nil, fmt.Errorf("read remote alias encryption key: %w", err)
	}
	for name, record := range records {
		if err := validateRemoteAlias(name, record.Database, record.URI); err != nil {
			return nil, fmt.Errorf("invalid remote alias %q: %w", name, err)
		}
		password, err := decryptRemotePassword(key, record.Password)
		if err != nil {
			return nil, fmt.Errorf("decrypt password for remote alias %q: %w", name, err)
		}
		driver, err := validateRemoteDriver(record.URI, record.Driver)
		if err != nil {
			return nil, fmt.Errorf("invalid driver options for remote alias %q: %w", name, err)
		}
		if record.DefaultLanguage != "" && record.DefaultLanguage != "5" && record.DefaultLanguage != "25" {
			return nil, fmt.Errorf("invalid default language for remote alias %q", name)
		}
		aliases[name] = remoteAlias{Database: record.Database, URI: record.URI, Username: record.Username, Password: password, Driver: driver, DefaultLanguage: record.DefaultLanguage, Properties: normalizeAliasProperties(record.Properties)}
	}
	return aliases, nil
}

// remotePasswordKey returns the key that encrypts the passwords for other
// servers. In a cluster, it is a catalog, as all servers need the same one.
func remotePasswordKey(store schemaStore, root string, create bool) ([]byte, error) {
	if _, alone := store.(fileSchemaStore); alone {
		return readRemoteAliasKey(root, create)
	}
	key, err := store.Load(remoteAliasKeyFile)
	if errors.Is(err, os.ErrNotExist) && create {
		key = make([]byte, 32)
		_, _ = rand.Read(key) // never fails
		return key, store.Save(remoteAliasKeyFile, key)
	}
	if err == nil && len(key) != 32 {
		err = errors.New("invalid key length")
	}
	return key, err
}

func readRemoteAliasKey(root string, create bool) ([]byte, error) {
	path := filepath.Join(root, remoteAliasKeyFile)
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != 32 {
			return nil, fmt.Errorf("invalid key length")
		}
		return key, nil
	}
	if !os.IsNotExist(err) || !create {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return readRemoteAliasKey(root, false)
	}
	if err != nil {
		return nil, err
	}
	if _, err := file.Write(key); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return nil, err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return nil, err
	}
	return key, nil
}

func encryptRemotePassword(key, password []byte) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nonce, nonce, password, nil)
	return base64.RawStdEncoding.EncodeToString(ciphertext), nil
}

func decryptRemotePassword(key []byte, encoded string) ([]byte, error) {
	if encoded == "" {
		return nil, nil
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize() {
		return nil, fmt.Errorf("ciphertext is truncated")
	}
	nonce, body := ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():]
	return gcm.Open(nil, nonce, body, nil)
}

func persistRemoteAliases(store schemaStore, root string, aliases map[string]remoteAlias) error {
	key, err := remotePasswordKey(store, root, len(aliases) > 0)
	if err != nil && len(aliases) > 0 {
		return err
	}
	records := make(map[string]remoteAliasRecord, len(aliases))
	for name, alias := range aliases {
		password, err := encryptRemotePassword(key, alias.Password)
		if err != nil {
			return err
		}
		records[name] = remoteAliasRecord{Database: alias.Database, URI: alias.URI, Username: alias.Username, Password: password, Driver: cloneAliasProperties(alias.Driver), DefaultLanguage: alias.DefaultLanguage, Properties: cloneAliasProperties(alias.Properties)}
	}
	return saveCatalog(store, remoteAliasesFile, records)
}

func normalizeRemoteDriver(driver map[string]any) map[string]any {
	if driver == nil {
		return nil
	}
	result := make(map[string]any, len(driver))
	for key, value := range driver {
		if number, ok := value.(json.Number); ok {
			if integer, err := number.Int64(); err == nil {
				value = integer
			}
		}
		if number, ok := value.(float64); ok && number == float64(int64(number)) {
			value = int64(number)
		}
		if duration, ok := value.(cypher.DurationValue); ok {
			if duration.Months == 0 && duration.Days == 0 {
				value = duration.Seconds*int64(time.Second) + int64(duration.Nanos)
			}
		}
		result[key] = value
	}
	return result
}

func cloneRemoteDriver(driver map[string]any) map[string]any {
	if driver == nil {
		return nil
	}
	return cloneTopologyValue(driver).(map[string]any)
}

func validateRemoteDriver(uri string, driver map[string]any) (map[string]any, error) {
	if driver == nil {
		driver = map[string]any{}
	}
	validated := normalizeRemoteDriver(driver)
	for key, value := range validated {
		switch key {
		case "ssl_enforced":
			secure, ok := value.(bool)
			if !ok {
				return nil, fmt.Errorf("remote alias driver setting %q must be BOOLEAN", key)
			}
			if secure {
				parsed, _ := url.Parse(uri)
				if !strings.HasSuffix(strings.ToLower(parsed.Scheme), "+s") && !strings.HasSuffix(strings.ToLower(parsed.Scheme), "+ssc") {
					return nil, fmt.Errorf("remote alias driver setting ssl_enforced requires a secure URI scheme")
				}
			}
		case "connection_timeout", "connection_pool_idle_test":
			nanos, ok := value.(int64)
			if !ok || nanos < 0 {
				return nil, fmt.Errorf("remote alias driver setting %q must be a non-negative DURATION", key)
			}
		case "connection_max_lifetime", "connection_pool_acquisition_timeout":
			if _, ok := value.(int64); !ok {
				return nil, fmt.Errorf("remote alias driver setting %q must be a DURATION", key)
			}
		case "connection_pool_max_size":
			size, ok := value.(int64)
			if !ok || size == 0 || size > int64(^uint(0)>>1) || size < -int64(^uint(0)>>1)-1 {
				return nil, fmt.Errorf("remote alias driver setting %q must be a non-zero INTEGER", key)
			}
		case "logging_level":
			level, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("remote alias driver setting %q must be STRING", key)
			}
			level = strings.ToUpper(level)
			if level != "DEBUG" && level != "INFO" && level != "WARN" && level != "ERROR" && level != "NONE" {
				return nil, fmt.Errorf("invalid remote alias logging_level %q", level)
			}
			validated[key] = level
		default:
			return nil, fmt.Errorf("unsupported remote alias driver setting %q", key)
		}
	}
	// Neo4j defaults ssl_enforced to TRUE. Apply that policy even when the
	// DRIVER map omits the setting; callers targeting plaintext endpoints must
	// opt out explicitly with ssl_enforced: false.
	if secure, configured := validated["ssl_enforced"].(bool); !configured || secure {
		parsed, err := url.Parse(uri)
		if err != nil || (!strings.HasSuffix(strings.ToLower(parsed.Scheme), "+s") && !strings.HasSuffix(strings.ToLower(parsed.Scheme), "+ssc")) {
			return nil, fmt.Errorf("remote alias driver setting ssl_enforced requires a secure URI scheme")
		}
	}
	return validated, nil
}

func remoteDriverConfig(driver map[string]any) func(*config.Config) {
	return func(config *config.Config) {
		useSettings(config)
		for key, raw := range driver {
			switch key {
			case "connection_timeout":
				config.SocketConnectTimeout = time.Duration(raw.(int64))
			case "connection_max_lifetime":
				config.MaxConnectionLifetime = time.Duration(raw.(int64))
			case "connection_pool_acquisition_timeout":
				config.ConnectionAcquisitionTimeout = time.Duration(raw.(int64))
			case "connection_pool_idle_test":
				config.ConnectionLivenessCheckTimeout = time.Duration(raw.(int64))
			case "connection_pool_max_size":
				config.MaxConnectionPoolSize = int(raw.(int64))
			case "logging_level":
				switch raw.(string) {
				case "DEBUG":
					config.Log = neo4jlog.ToConsole(neo4jlog.DEBUG)
				case "INFO":
					config.Log = neo4jlog.ToConsole(neo4jlog.INFO)
				case "WARN":
					config.Log = neo4jlog.ToConsole(neo4jlog.WARNING)
				case "ERROR":
					config.Log = neo4jlog.ToConsole(neo4jlog.ERROR)
				}
			}
		}
	}
}

func remoteDriverDisplay(driver map[string]any) map[string]any {
	if len(driver) == 0 {
		return nil
	}
	result := make(map[string]any, len(driver))
	for key, value := range driver {
		if nanos, ok := value.(int64); ok && strings.HasPrefix(key, "connection_") && key != "connection_pool_max_size" {
			value = cypher.DurationValue{Seconds: nanos / int64(time.Second), Nanos: nanos % int64(time.Second)}
		}
		result[key] = value
	}
	return result
}

// remoteQueryLanguage adds a version of Cypher to a query that names none.
func remoteQueryLanguage(query, language string) string {
	query = stripRemoteUseClause(query)
	prefix, text, err := cypher.SplitPrefix(query)
	if language == "" || prefix.Version != "" || err != nil {
		return query
	}
	// Options come after the version: CYPHER 25 runtime=slotted.
	if word := cypherWord.FindStringIndex(query[:len(query)-len(text)]); word != nil {
		return query[:word[1]] + " " + language + query[word[1]:]
	}
	return "CYPHER " + language + " " + query
}

var cypherWord = regexp.MustCompile(`(?i)\bCYPHER\b`)

// stripRemoteUseClause removes a leading USE clause after the manager has
// resolved it to a remote alias. It keeps a CYPHER prefix with its options.
func stripRemoteUseClause(query string) string {
	if before, _, after, found := cypher.SplitUse(query); found {
		return before + after
	}
	return query
}

func validateRemoteAlias(alias, database, uri string) error {
	if err := validateAliasName(alias); err != nil {
		return err
	}
	if err := validateDatabaseName(database); err != nil {
		return fmt.Errorf("invalid remote database name: %w", err)
	}
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("remote alias URI must include a host")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "bolt", "bolt+s", "bolt+ssc", "neo4j", "neo4j+s", "neo4j+ssc":
		return nil
	default:
		return fmt.Errorf("unsupported remote alias URI scheme %q", parsed.Scheme)
	}
}

// CreateRemoteAlias registers an executable alias to a database on a Bolt
// endpoint. Credentials are encrypted before they reach the durable catalog.
func (m *Manager) CreateRemoteAlias(alias, database, uri, username, password string) error {
	return m.CreateRemoteAliasWithProperties(alias, database, uri, username, password, nil)
}

// CreateRemoteAliasWithProperties registers a remote constituent and its
// visible graph-reference metadata.
func (m *Manager) CreateRemoteAliasWithProperties(alias, database, uri, username, password string, properties map[string]any) error {
	return m.CreateRemoteAliasWithOptions(alias, database, uri, username, password, nil, "", properties)
}

// CreateRemoteAliasWithOptions registers a remote alias with driver and language settings.
func (m *Manager) CreateRemoteAliasWithOptions(alias, database, uri, username, password string, driver map[string]any, defaultLanguage string, properties map[string]any) error {
	alias = m.FoldName(alias)
	if err := validateRemoteAlias(alias, database, uri); err != nil {
		return err
	}
	driver, err := validateRemoteDriver(uri, driver)
	if err != nil {
		return err
	}
	if defaultLanguage != "" && defaultLanguage != "5" && defaultLanguage != "25" {
		return fmt.Errorf("remote alias default language must be CYPHER 5 or CYPHER 25")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.compositeOfLocked(alias) == "" {
		if m.composites[alias] {
			return fmt.Errorf("database alias %q conflicts with a composite database", alias)
		}
		if m.isStandardLocked(alias) {
			return fmt.Errorf("database alias %q conflicts with a database", alias)
		}
	}
	if _, exists := m.aliases[alias]; exists {
		return fmt.Errorf("database alias %q already exists", alias)
	}
	if _, exists := m.remoteAliases[alias]; exists {
		return fmt.Errorf("database alias %q already exists", alias)
	}
	if _, exists := m.compositeAliases[alias]; exists {
		return fmt.Errorf("database alias %q already exists", alias)
	}
	next := make(map[string]remoteAlias, len(m.remoteAliases)+1)
	for name, value := range m.remoteAliases {
		next[name] = value
	}
	next[alias] = remoteAlias{Database: database, URI: uri, Username: username, Password: []byte(password), Driver: driver, DefaultLanguage: defaultLanguage, Properties: cloneAliasProperties(properties)}
	if err := persistRemoteAliases(m.catalogs, m.root, next); err != nil {
		return err
	}
	m.remoteAliases = next
	return nil
}

// CreateOrReplaceRemoteAliasWithOptions atomically replaces any existing
// local, composite, or remote alias while installing the remote target.
func (m *Manager) CreateOrReplaceRemoteAliasWithOptions(alias, database, uri, username, password string, driver map[string]any, defaultLanguage string, properties map[string]any) error {
	alias = m.FoldName(alias)
	if err := validateRemoteAlias(alias, database, uri); err != nil {
		return err
	}
	driver, err := validateRemoteDriver(uri, driver)
	if err != nil {
		return err
	}
	if defaultLanguage != "" && defaultLanguage != "5" && defaultLanguage != "25" {
		return fmt.Errorf("remote alias default language must be CYPHER 5 or CYPHER 25")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.compositeOfLocked(alias) == "" {
		if m.isStandardLocked(alias) {
			return fmt.Errorf("database alias %q conflicts with a database", alias)
		}
		if m.composites[alias] {
			return fmt.Errorf("database alias %q conflicts with a composite database", alias)
		}
	}

	oldAliases, oldCompositeAliases := m.aliases, m.compositeAliases
	oldProperties, oldRemoteAliases := m.compositeAliasProperties, m.remoteAliases
	newAliases := make(map[string]string, len(oldAliases))
	for name, value := range oldAliases {
		if name != alias {
			newAliases[name] = value
		}
	}
	newCompositeAliases := make(map[string]string, len(oldCompositeAliases))
	for name, value := range oldCompositeAliases {
		if name != alias {
			newCompositeAliases[name] = value
		}
	}
	newProperties := cloneAliasPropertiesMap(oldProperties)
	delete(newProperties, alias)
	newRemoteAliases := make(map[string]remoteAlias, len(oldRemoteAliases)+1)
	for name, value := range oldRemoteAliases {
		if name != alias {
			newRemoteAliases[name] = value
		}
	}
	newRemoteAliases[alias] = remoteAlias{
		Database: database, URI: uri, Username: username, Password: []byte(password),
		Driver: driver, DefaultLanguage: defaultLanguage, Properties: cloneAliasProperties(properties),
	}

	if err := persistRemoteAliases(m.catalogs, m.root, newRemoteAliases); err != nil {
		return err
	}
	if err := saveCatalog(m.catalogs, aliasesCatalog, newAliases); err != nil {
		if restoreErr := persistRemoteAliases(m.catalogs, m.root, oldRemoteAliases); restoreErr != nil {
			return fmt.Errorf("persist remote alias replacement: %v; restore remote aliases: %w", err, restoreErr)
		}
		return err
	}
	m.aliases, m.compositeAliases, m.compositeAliasProperties = newAliases, newCompositeAliases, newProperties
	if err := m.persistCompositesLocked(); err != nil {
		m.aliases, m.compositeAliases, m.compositeAliasProperties = oldAliases, oldCompositeAliases, oldProperties
		rollbackErrors := make([]string, 0, 2)
		if restoreErr := saveCatalog(m.catalogs, aliasesCatalog, oldAliases); restoreErr != nil {
			rollbackErrors = append(rollbackErrors, "restore aliases: "+restoreErr.Error())
		}
		if restoreErr := persistRemoteAliases(m.catalogs, m.root, oldRemoteAliases); restoreErr != nil {
			rollbackErrors = append(rollbackErrors, "restore remote aliases: "+restoreErr.Error())
		}
		clear(newRemoteAliases[alias].Password)
		if len(rollbackErrors) > 0 {
			return fmt.Errorf("persist remote alias replacement: %v; %s", err, strings.Join(rollbackErrors, "; "))
		}
		return err
	}
	m.remoteAliases = newRemoteAliases
	if previous, existed := oldRemoteAliases[alias]; existed {
		clear(previous.Password)
	}
	return nil
}

func (m *Manager) getRemoteAlias(name string) (remoteAlias, bool, error) {
	name = m.FoldName(name)
	m.mu.RLock()
	defer m.mu.RUnlock()
	if err := m.checkStartedLocked(name); err != nil {
		return remoteAlias{}, false, err
	}
	if value, ok := m.remoteAliases[name]; ok {
		value.Password = append([]byte(nil), value.Password...)
		value.name, value.drivers = name, &m.remoteDrivers
		return value, true, nil
	}
	database := m.resolveNameLocked(name)
	serverID, assigned := m.topology.Allocations[database]
	if !assigned {
		return remoteAlias{}, false, nil
	}
	serverIndex := findManagedServer(m.topology, serverID)
	if serverIndex < 0 {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to missing server %q", database, serverID)
	}
	server := m.topology.Servers[serverIndex]
	if server.Local {
		return remoteAlias{}, false, nil
	}
	if server.State != "Enabled" && server.State != "Cordoned" && server.State != "Deallocating" {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to server %q in state %s", database, server.Name, server.State)
	}
	if !strings.EqualFold(server.Health, "Available") {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to unavailable server %q", database, server.Name)
	}
	address := strings.TrimSpace(server.Address)
	if address == "" {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to server %q without a Bolt address", database, server.Name)
	}
	if !strings.Contains(address, "://") {
		address = "bolt://" + address
	}
	if err := validateRemoteAlias(database, database, address); err != nil {
		return remoteAlias{}, true, fmt.Errorf("database %q server address: %w", database, err)
	}
	defaultLanguage := strings.TrimPrefix(m.defaultLanguages[database], "CYPHER ")
	return remoteAlias{
		Database:        database,
		URI:             address,
		Username:        server.Username,
		Password:        append([]byte(nil), server.Password...),
		Driver:          cloneRemoteDriver(server.Driver),
		DefaultLanguage: defaultLanguage,
	}, true, nil
}

// managedServerAlias returns the remote Bolt endpoint hosting a database's
// primary allocation. Unlike getRemoteAlias, it deliberately ignores the
// local offline catalog: START DATABASE must be able to contact a database
// whose local routing state is stopped.
func (m *Manager) managedServerAlias(name string) (remoteAlias, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	serverID, assigned := m.topology.Allocations[name]
	if !assigned {
		return remoteAlias{}, false, nil
	}
	serverIndex := findManagedServer(m.topology, serverID)
	if serverIndex < 0 {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to missing server %q", name, serverID)
	}
	server := m.topology.Servers[serverIndex]
	if server.Local {
		return remoteAlias{}, false, nil
	}
	if server.State != "Enabled" && server.State != "Cordoned" && server.State != "Deallocating" {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to server %q in state %s", name, server.Name, server.State)
	}
	if !strings.EqualFold(server.Health, "Available") {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to unavailable server %q", name, server.Name)
	}
	address := strings.TrimSpace(server.Address)
	if address == "" {
		return remoteAlias{}, true, fmt.Errorf("database %q is allocated to server %q without a Bolt address", name, server.Name)
	}
	if !strings.Contains(address, "://") {
		address = "bolt://" + address
	}
	if err := validateRemoteAlias(name, "system", address); err != nil {
		return remoteAlias{}, true, fmt.Errorf("database %q server address: %w", name, err)
	}
	return remoteAlias{
		Database: "system",
		URI:      address,
		Username: server.Username,
		Password: append([]byte(nil), server.Password...),
		Driver:   cloneRemoteDriver(server.Driver),
	}, true, nil
}

func runRemoteDatabaseLifecycle(alias remoteAlias, action, database string, bearerToken ...string) error {
	quotedName := "`" + strings.ReplaceAll(database, "`", "``") + "`"
	// Internal allocation/reallocation calls need the remote lifecycle change
	// to finish before the local topology catalog is updated.
	return runRemoteDatabaseAdminCommand(alias, action+" DATABASE "+quotedName+" WAIT", bearerToken...)
}

func runRemoteDatabaseAdminCommand(alias remoteAlias, command string, bearerToken ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	token := ""
	if len(bearerToken) > 0 {
		token = bearerToken[0]
	}
	auth := remoteAliasAuth(alias, token)
	defer clear(alias.Password)
	driver, err := neo4j.NewDriver(alias.URI, auth, remoteDriverConfig(alias.Driver))
	if err != nil {
		return err
	}
	defer driver.Close(ctx)
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: "system"})
	defer session.Close(ctx)
	result, err := session.Run(ctx, command, nil)
	if err != nil {
		return err
	}
	_, err = result.Consume(ctx)
	return err
}

// IsAlias reports whether there is a local or remote alias with the name.
func (m *Manager) IsAlias(name string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	name = m.foldNameLocked(name)
	_, local := m.aliases[name]
	_, constituent := m.compositeAliases[name]
	_, remote := m.remoteAliases[name]
	return local || constituent || remote
}

// IsRemoteAlias reports whether name selects a remote database alias.
func (m *Manager) IsRemoteAlias(name string) bool {
	name = m.FoldName(name)
	m.mu.RLock()
	_, ok := m.remoteAliases[name]
	m.mu.RUnlock()
	if !ok {
		_, ok, _ = m.getRemoteAlias(name)
	}
	return ok
}

// BeginRemoteTransaction opens an explicit transaction at the configured
// remote database. The transaction owns its driver/session until completion.
func (m *Manager) BeginRemoteTransaction(name string) (RemoteTransaction, error) {
	return m.BeginRemoteTransactionWithMetadata(name, nil)
}

// BeginRemoteTransactionWithMetadata opens a remote transaction and attaches
// the Bolt transaction metadata map to its Neo4j driver configuration.
func (m *Manager) BeginRemoteTransactionWithMetadata(name string, metadata map[string]any, bearerToken ...string) (RemoteTransaction, error) {
	return m.beginRemoteTransaction(name, metadata, nil, bearerToken...)
}

func (m *Manager) beginRemoteTransaction(name string, metadata map[string]any, relay *Relay, bearerToken ...string) (RemoteTransaction, error) {
	alias, ok, err := m.remoteGraph(name, false, relay)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("remote database alias %q does not exist", name)
	}
	token := ""
	if len(bearerToken) > 0 {
		token = bearerToken[0]
	}
	return beginRemoteAliasTransactionWithBearer(alias, metadata, neo4j.AccessModeWrite, token)
}

func beginRemoteAliasTransaction(alias remoteAlias, metadata map[string]any) (RemoteTransaction, error) {
	return beginRemoteAliasTransactionWithAccessMode(alias, metadata, neo4j.AccessModeWrite)
}

func beginRemoteAliasReadTransaction(alias remoteAlias) (RemoteTransaction, error) {
	return beginRemoteAliasTransactionWithAccessMode(alias, nil, neo4j.AccessModeRead)
}

func beginRemoteAliasTransactionWithAccessMode(alias remoteAlias, metadata map[string]any, accessMode neo4j.AccessMode) (RemoteTransaction, error) {
	return beginRemoteAliasTransactionWithBearer(alias, metadata, accessMode, "")
}

func beginRemoteAliasTransactionWithBearer(alias remoteAlias, metadata map[string]any, accessMode neo4j.AccessMode, bearerToken string) (RemoteTransaction, error) {
	driver, release, err := alias.connect(bearerToken)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	session := driver.NewSession(ctx, alias.relay.session(neo4j.SessionConfig{DatabaseName: alias.Database, AccessMode: accessMode}))
	configurers := []func(*neo4j.TransactionConfig){}
	if metadata != nil {
		configurers = append(configurers, neo4j.WithTxMetadata(remoteParams(metadata)))
	}
	tx, err := session.BeginTransaction(ctx, configurers...)
	if err != nil {
		closeRemote(session)
		release()
		cancel()
		return nil, alias.error(err, false)
	}
	return &remoteAliasTransaction{ctx: ctx, cancel: cancel, release: release, session: session, tx: tx, alias: alias}, nil
}

func (alias remoteAlias) query(query string, params cypher.Params) (*cypher.Result, error) {
	bearerToken, _ := params[cypher.RemoteBearerTokenParam].(string)
	driver, release, err := alias.connect(bearerToken)
	if err != nil {
		return nil, err
	}
	defer release()
	query = stripRemoteUseClause(query)
	ctx, cancel := whileQueryRuns(context.Background(), params)
	defer cancel(nil)
	params = paramsWithoutRemoteBearerToken(params)
	session := driver.NewSession(ctx, alias.relay.session(neo4j.SessionConfig{DatabaseName: alias.Database}))
	defer closeRemote(session)
	configurers := []func(*neo4j.TransactionConfig){}
	if metadata, ok := params[cypher.TransactionMetadataParam].(map[string]any); ok {
		configurers = append(configurers, neo4j.WithTxMetadata(remoteParams(metadata)))
	}
	result, err := session.Run(ctx, remoteQueryLanguage(query, alias.DefaultLanguage), remoteParams(params), configurers...)
	if err != nil {
		return nil, alias.endOfQuery(ctx, err, true)
	}
	rows, err := collectRemoteResult(ctx, alias.URI, result, params)
	alias.relay.finished(session, err)
	return rows, alias.endOfQuery(ctx, err, true)
}

// whileQueryRuns returns a context for a part of a query on another server. It
// ends when somebody stops the query, or when its time is over. The driver then
// closes the connection, so the other server stops too.
func whileQueryRuns(parent context.Context, params cypher.Params) (context.Context, context.CancelCauseFunc) {
	// The driver notices the end of a context only if it has a deadline.
	late, release := context.WithTimeout(parent, 10*365*24*time.Hour)
	ctx, end := context.WithCancelCause(late)
	cancel := func(reason error) {
		end(reason)
		release()
	}
	if cancellation, ok := params["__gql.cancel"].(cypher.Cancellation); ok {
		go func() {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if cancellation.IsCancelled() {
						cancel(cypher.ErrQueryTerminated)
					}
				}
			}
		}()
	}
	return ctx, cancel
}

// endOfQuery returns the error of a part of a query on another server: why
// this server stopped it, or what the other one said.
func (alias remoteAlias) endOfQuery(ctx context.Context, err error, committing bool) error {
	if err != nil && context.Cause(ctx) == cypher.ErrQueryTerminated {
		return cypher.ErrQueryTerminated
	}
	return alias.error(err, committing)
}

func (alias remoteAlias) error(err error, committing bool) error {
	if alias.relay != nil {
		return relayError(err, committing && alias.relay.Write)
	}
	return remoteError(err)
}

// closeRemote closes a driver or a session, also after the end of a query.
func closeRemote(connection interface{ Close(context.Context) error }) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = connection.Close(ctx)
}

// checkForwarding returns an error if the alias would pass on the token of a
// user and the server does not allow it.
func (alias remoteAlias) checkForwarding(bearerToken string) error {
	if alias.name == "" || bearerToken == "" || alias.Username != "" || len(alias.Password) > 0 || cypher.ForwardsTokens() {
		return nil
	}
	return NewCommandError("Neo.ClientError.Security.Forbidden",
		"The remote alias '"+alias.name+"' passes on the token of the user, which this server does not allow. Set '"+cypher.TokenForwardingSetting+"' to true to allow it.",
		gqlstatus.New("42NFF"))
}

func remoteAliasAuth(alias remoteAlias, bearerToken string) neo4j.AuthToken {
	if alias.relay != nil {
		return alias.relay.Login
	}
	// Credentials explicitly configured on an alias take precedence over the
	// caller identity. Forward a Bolt bearer token only for credential-less
	// aliases, so it is never silently substituted for stored credentials.
	if alias.Username != "" || len(alias.Password) > 0 {
		return neo4j.BasicAuth(alias.Username, string(alias.Password), "")
	}
	if bearerToken != "" {
		return neo4j.BearerAuth(bearerToken)
	}
	return neo4j.AuthToken{}
}

func verifyManagedServerConnectivity(server ManagedServer, timeout time.Duration) error {
	address := strings.TrimSpace(server.Address)
	if address == "" {
		return fmt.Errorf("server %q has no Bolt address", server.Name)
	}
	if !strings.Contains(address, "://") {
		address = "bolt://" + address
	}
	alias := remoteAlias{
		URI:      address,
		Username: server.Username,
		Password: append([]byte(nil), server.Password...),
		Driver:   cloneRemoteDriver(server.Driver),
	}
	defer clear(alias.Password)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	driver, err := neo4j.NewDriver(alias.URI, remoteAliasAuth(alias, ""), func(config *config.Config) {
		remoteDriverConfig(alias.Driver)(config)
		config.SocketConnectTimeout = timeout
	})
	if err != nil {
		return err
	}
	defer driver.Close(ctx)
	return driver.VerifyConnectivity(ctx)
}

func managedServerAgent(server ManagedServer, timeout time.Duration) (string, error) {
	address := strings.TrimSpace(server.Address)
	if address == "" {
		return "", fmt.Errorf("server %q has no Bolt address", server.Name)
	}
	if !strings.Contains(address, "://") {
		address = "bolt://" + address
	}
	alias := remoteAlias{
		URI:      address,
		Username: server.Username,
		Password: append([]byte(nil), server.Password...),
		Driver:   cloneRemoteDriver(server.Driver),
	}
	defer clear(alias.Password)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	driver, err := neo4j.NewDriver(alias.URI, remoteAliasAuth(alias, ""), func(config *config.Config) {
		remoteDriverConfig(alias.Driver)(config)
		config.SocketConnectTimeout = timeout
	})
	if err != nil {
		return "", err
	}
	defer driver.Close(ctx)
	info, err := driver.GetServerInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.Agent(), nil
}

func paramsWithoutRemoteBearerToken(params cypher.Params) cypher.Params {
	if params == nil {
		return nil
	}
	copyParams := make(cypher.Params, len(params))
	for key, value := range params {
		if key != cypher.RemoteBearerTokenParam {
			copyParams[key] = value
		}
	}
	return copyParams
}

type remoteAliasTransaction struct {
	mu           sync.Mutex
	ctx          context.Context
	cancel       context.CancelFunc
	release      func() // gives the driver back
	session      neo4j.Session
	tx           neo4j.ExplicitTransaction
	activeCancel context.CancelFunc
	closed       bool
	alias        remoteAlias // without its password
}

func (tx *remoteAliasTransaction) Query(query string, params cypher.Params) (*cypher.Result, error) {
	tx.mu.Lock()
	if tx.closed {
		tx.mu.Unlock()
		return nil, fmt.Errorf("remote transaction is closed")
	}
	ctx, cancel := whileQueryRuns(tx.ctx, params)
	tx.activeCancel = func() { cancel(cypher.ErrQueryTerminated) }
	tx.mu.Unlock()
	defer func() {
		cancel(nil)
		tx.mu.Lock()
		tx.activeCancel = nil
		tx.mu.Unlock()
	}()
	result, err := tx.tx.Run(ctx, remoteQueryLanguage(query, tx.alias.DefaultLanguage), remoteParams(params))
	if err != nil {
		return nil, tx.alias.endOfQuery(ctx, err, false)
	}
	rows, err := collectRemoteResult(ctx, tx.alias.URI, result, params)
	return rows, tx.alias.endOfQuery(ctx, err, false)
}

func (tx *remoteAliasTransaction) Commit() error   { return tx.finish(true) }
func (tx *remoteAliasTransaction) Rollback() error { return tx.finish(false) }

func (tx *remoteAliasTransaction) CancelQuery() {
	tx.mu.Lock()
	if tx.activeCancel != nil {
		tx.activeCancel()
	}
	tx.mu.Unlock()
}

func (tx *remoteAliasTransaction) finish(commit bool) error {
	tx.mu.Lock()
	if tx.closed {
		tx.mu.Unlock()
		return nil
	}
	tx.closed = true
	tx.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var err error
	if commit {
		err = tx.tx.Commit(tx.ctx) // a big transaction takes its time
		tx.alias.relay.finished(tx.session, err)
	} else {
		err = tx.tx.Rollback(ctx)
	}
	_ = tx.tx.Close(ctx)
	_ = tx.session.Close(ctx)
	tx.release()
	tx.cancel()
	return tx.alias.error(err, commit)
}

func remoteParams(params cypher.Params) map[string]any {
	values := make(map[string]any, len(params))
	for key, value := range params {
		if !strings.HasPrefix(key, "__gql.") {
			values[key] = normalizeRemoteParam(value)
		}
	}
	return values
}

// collectRemoteResult reads the result of a query. It adds the changes that the
// query made to those of the whole query, which the params have.
func collectRemoteResult(ctx context.Context, server string, result neo4j.Result, params cypher.Params) (*cypher.Result, error) {
	keys, err := result.Keys()
	if err != nil {
		return nil, err
	}
	rows := &cypher.Result{Columns: append([]string(nil), keys...), Foreign: &cypher.ForeignElements{}}
	for result.Next(ctx) {
		record := result.Record()
		values := make([]any, len(record.Values))
		for i, value := range record.Values {
			values[i] = normalizeRemoteValue(value, remoteElements{rows.Foreign, server})
		}
		rows.Rows = append(rows.Rows, values)
		rows.RawRows = append(rows.RawRows, append([]any(nil), values...))
	}
	if err := result.Err(); err != nil {
		return nil, err
	}
	summary, err := result.Consume(ctx)
	if err != nil {
		return nil, err
	}
	recordRemoteChanges(params, summary.Counters())
	// The driver derives both lists from the same data, in the same order. The
	// status list also has the outcome of the query, which is not a notification.
	statusObjects := slices.DeleteFunc(slices.Clone(summary.GqlStatusObjects()), func(status neo4j.GqlStatusObject) bool {
		return !status.IsNotification()
	})
	for index, notification := range summary.Notifications() {
		gqlStatus := notification.Code()
		statusDescription := notification.Description()
		diagnostic := map[string]any{
			"OPERATION":       "",
			"OPERATION_CODE":  "0",
			"CURRENT_SCHEMA":  "/",
			"_classification": notification.RawCategory(),
			"_severity":       notification.RawSeverityLevel(),
		}
		if position := notification.Position(); position != nil {
			diagnostic["_position"] = map[string]any{
				"offset": int64(position.Offset()),
				"line":   int64(position.Line()),
				"column": int64(position.Column()),
			}
		}
		if index < len(statusObjects) {
			status := statusObjects[index]
			gqlStatus, statusDescription = status.GqlStatus(), status.StatusDescription()
			for key, value := range status.DiagnosticRecord() {
				diagnostic[key] = value
			}
		}
		rows.Statuses = append(rows.Statuses, map[string]any{
			"gql_status":         gqlStatus,
			"neo4j_code":         notification.Code(),
			"title":              notification.Title(),
			"description":        notification.Description(),
			"status_description": statusDescription,
			"diagnostic_record":  diagnostic,
		})
	}
	if len(summary.Notifications()) == 0 {
		for _, status := range statusObjects {
			rows.Statuses = append(rows.Statuses, map[string]any{
				"gql_status":         status.GqlStatus(),
				"neo4j_code":         status.GqlStatus(),
				"title":              status.StatusDescription(),
				"description":        status.StatusDescription(),
				"status_description": status.StatusDescription(),
				"diagnostic_record":  status.DiagnosticRecord(),
			})
		}
	}
	return rows, nil
}

func normalizeRemoteParam(value any) any {
	switch value := value.(type) {
	case cypher.DateValue:
		return dbtype.Date(value.Time())
	case cypher.DateTimeValue:
		return withOffsetZone(value.Time())
	case cypher.LocalDateTimeValue:
		return dbtype.LocalDateTime(value.Time())
	case cypher.TimeValue:
		return dbtype.Time(value.Time())
	case cypher.LocalTimeValue:
		return dbtype.LocalTime(value.Time())
	case cypher.DurationValue:
		return dbtype.Duration{Months: value.Months, Days: value.Days, Seconds: value.Seconds, Nanos: int(value.Nanos)}
	case cypher.PointValue:
		if value.HasZ {
			return dbtype.Point3D{X: value.X, Y: value.Y, Z: value.Z, SpatialRefId: uint32(value.SRID)}
		}
		return dbtype.Point2D{X: value.X, Y: value.Y, SpatialRefId: uint32(value.SRID)}
	case graph.ByteArray:
		return []byte(value)
	case graph.Float32List:
		coordinates := make([]float64, len(value))
		for index, coordinate := range value {
			coordinates[index] = float64(coordinate)
		}
		return coordinates
	case []float32:
		coordinates := make([]float64, len(value))
		for index, coordinate := range value {
			coordinates[index] = float64(coordinate)
		}
		return coordinates
	case graph.Vector:
		return remoteVector(value)
	case cypher.UUIDValue:
		return dbtype.UUID(value)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = normalizeRemoteParam(item)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[key] = normalizeRemoteParam(item)
		}
		return out
	default:
		return value
	}
}

// remoteVector converts a vector for the driver.
func remoteVector(vector graph.Vector) any {
	coordinates := vector.Coordinates()
	switch vector.CoordinateType() {
	case "INTEGER8":
		return remoteCoordinates[int8](coordinates)
	case "INTEGER16":
		return remoteCoordinates[int16](coordinates)
	case "INTEGER32":
		return remoteCoordinates[int32](coordinates)
	case "INTEGER64":
		return remoteCoordinates[int64](coordinates)
	case "FLOAT32":
		return remoteCoordinates[float32](coordinates)
	}
	return remoteCoordinates[float64](coordinates)
}

func remoteCoordinates[T dbtype.VectorElement](coordinates []any) dbtype.Vector[T] {
	numbers := make([]T, len(coordinates))
	for i, coordinate := range coordinates {
		switch coordinate := coordinate.(type) {
		case int64:
			numbers[i] = T(coordinate)
		case float32:
			numbers[i] = T(coordinate)
		case float64:
			numbers[i] = T(coordinate)
		}
	}
	return dbtype.Vector[T]{Elems: numbers}
}

// vectorOf converts a vector of the driver.
func vectorOf[T dbtype.VectorElement](coordinateType string, numbers []T) graph.Vector {
	coordinates := make([]any, len(numbers))
	for i, number := range numbers {
		switch number := any(number).(type) {
		case float32, float64:
			coordinates[i] = number
		default:
			coordinates[i] = int64(numbers[i])
		}
	}
	return graph.NewVector(coordinateType, coordinates)
}

func recordRemoteChanges(params cypher.Params, counters neo4j.Counters) {
	for metric, count := range map[string]int{
		"nodesCreated":         counters.NodesCreated(),
		"nodesDeleted":         counters.NodesDeleted(),
		"relationshipsCreated": counters.RelationshipsCreated(),
		"relationshipsDeleted": counters.RelationshipsDeleted(),
		"propertiesSet":        counters.PropertiesSet(),
		"labelsAdded":          counters.LabelsAdded(),
		"labelsRemoved":        counters.LabelsRemoved(),
		"indexesAdded":         counters.IndexesAdded(),
		"indexesRemoved":       counters.IndexesRemoved(),
		"constraintsAdded":     counters.ConstraintsAdded(),
		"constraintsRemoved":   counters.ConstraintsRemoved(),
	} {
		cypher.RecordQueryProgress(params, metric, int64(count))
	}
}

// remoteElements receives the elements of a result.
type remoteElements struct {
	*cypher.ForeignElements
	server string
}

// source returns the number for the elements of a database. Their ids begin
// with the database and end with a number.
func (r remoteElements) source(elementID string) uint32 {
	database := elementID[:strings.LastIndex(elementID, ":")+1]
	return graph.SourceNamed(r.server + " " + database)
}

func normalizeRemoteValue(value any, elements remoteElements) any {
	switch value := value.(type) {
	case neo4j.Node:
		node := &graph.Node{ID: uint64(value.Id), Labels: append([]string(nil), value.Labels...), Props: normalizeRemoteMap(value.Props, elements), Source: elements.source(value.ElementId)}
		elements.Add(node, cypher.ElementIDs{Element: value.ElementId})
		return node
	case neo4j.Relationship:
		relationship := &graph.Relationship{ID: uint64(value.Id), Start: uint64(value.StartId), End: uint64(value.EndId), Type: value.Type, Props: normalizeRemoteMap(value.Props, elements), Source: elements.source(value.ElementId)}
		elements.Add(relationship, cypher.ElementIDs{Element: value.ElementId, Start: value.StartElementId, End: value.EndElementId})
		return relationship
	case neo4j.Path:
		return normalizeRemotePath(value, elements)
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			out[i] = normalizeRemoteValue(item, elements)
		}
		return out
	case map[string]any:
		return normalizeRemoteMap(value, elements)
	case time.Time:
		return withoutOffsetZone(value)
	case []byte:
		return graph.ByteArray(value)
	case dbtype.Date:
		return cypher.NewDateValue(time.Time(value))
	case dbtype.LocalDateTime:
		return cypher.NewLocalDateTimeValue(time.Time(value))
	case dbtype.Time:
		return cypher.NewTimeValue(time.Time(value))
	case dbtype.LocalTime:
		return cypher.NewLocalTimeValue(time.Time(value))
	case dbtype.Duration:
		return cypher.NewDurationValue(value.Months, value.Days, value.Seconds, int64(value.Nanos))
	case dbtype.Point2D:
		return cypher.NewPointValueWithSRID(value.X, value.Y, int64(value.SpatialRefId))
	case dbtype.Point3D:
		return cypher.NewPoint3DValue(value.X, value.Y, value.Z, int64(value.SpatialRefId))
	case dbtype.UUID:
		return cypher.UUIDValue(value)
	case dbtype.Vector[int8]:
		return vectorOf("INTEGER8", value.Elems)
	case dbtype.Vector[int16]:
		return vectorOf("INTEGER16", value.Elems)
	case dbtype.Vector[int32]:
		return vectorOf("INTEGER32", value.Elems)
	case dbtype.Vector[int64]:
		return vectorOf("INTEGER64", value.Elems)
	case dbtype.Vector[float32]:
		return vectorOf("FLOAT32", value.Elems)
	case dbtype.Vector[float64]:
		return vectorOf("FLOAT64", value.Elems)
	default:
		return value
	}
}

// normalizeRemotePath returns the nodes and the relationships of a path in their
// order. The driver lists each node once, and the first one begins the path.
func normalizeRemotePath(path neo4j.Path, elements remoteElements) cypher.PathValue {
	if len(path.Nodes) == 0 {
		return cypher.PathValue{}
	}
	nodes := make(map[string]any, len(path.Nodes))
	for _, node := range path.Nodes {
		nodes[node.ElementId] = normalizeRemoteValue(node, elements)
	}
	current := path.Nodes[0].ElementId
	steps := cypher.PathValue{nodes[current]}
	for _, relationship := range path.Relationships {
		if relationship.StartElementId == current {
			current = relationship.EndElementId
		} else {
			current = relationship.StartElementId
		}
		steps = append(steps, normalizeRemoteValue(relationship, elements), nodes[current])
	}
	return steps
}

// offsetZone is the name that the driver gives to a zone with an offset alone.
const offsetZone = "Offset"

func withOffsetZone(t time.Time) time.Time {
	if cypher.ZoneName(t) != "" {
		return t
	}
	_, offset := t.Zone()
	return t.In(time.FixedZone(offsetZone, offset))
}

func withoutOffsetZone(t time.Time) cypher.DateTimeValue {
	zone := t.Location()
	switch _, offset := t.Zone(); {
	case zone == time.UTC: // the driver has read the name
		zone = time.FixedZone("UTC", 0)
	case zone.String() != offsetZone:
	case offset == 0:
		zone = time.UTC
	default:
		zone = time.FixedZone("", offset)
	}
	return cypher.NewDateTimeValue(t.In(zone))
}

func normalizeRemoteMap(values map[string]any, elements remoteElements) map[string]any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = normalizeRemoteValue(value, elements)
	}
	return out
}

func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}
