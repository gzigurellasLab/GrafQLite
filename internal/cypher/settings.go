package cypher

import (
	"errors"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/gzigurellasLab/GrafQLite/internal/fulltext"
)

// setting is a row of SHOW SETTINGS and dbms.listConfig.
type setting struct {
	name, value, description string
	valid                    validValues
	startup                  string // replaces value, see SetImportDirectory
	dynamic, nullable        bool
	used                     bool // a change of the value has an effect
	secret                   bool // nobody can see the value
	accepted                 bool // the server may start with any value, although it is not used
}

// validValues describes the values that a setting can have.
type validValues struct {
	text    string
	accepts func(string) bool
}

const (
	attributeSetting         = "dbms.security.abac.authorization_providers"
	authEnabledSetting       = "dbms.security.auth_enabled"
	batchStrategySetting     = "dbms.cypher.transactions.default_subquery_batch_strategy"
	legacyQuotesSetting      = "db.import.csv.legacy_quote_escaping"
	analyzerSetting          = "db.index.fulltext.default_analyzer"
	lockTimeSetting          = "dbms.security.auth_lock_time"
	timeZoneSetting          = "db.temporal.timezone"
	fileURLSetting           = "dbms.security.allow_csv_import_from_file_urls"
	firstDatabaseSetting     = "initial.dbms.default_database"
	maxFailedSetting         = "dbms.security.auth_max_failed_attempts"
	loggedLoginsSetting      = "dbms.security.log_successful_authentication"
	passwordSetting          = "dbms.security.auth_minimum_password_length"
	transactionsSetting      = "db.transaction.concurrent.maximum"
	bookmarkTimeoutSetting   = "db.transaction.bookmark_ready_timeout"
	timeoutSetting           = "db.transaction.timeout"
	databasesSetting         = "dbms.max_databases"
	exhaustiveSetting        = "dbms.cypher.forbid_exhaustive_shortestpath"
	sameEndsSetting          = "dbms.cypher.forbid_shortestpath_common_nodes"
	lenientCreateSetting     = "dbms.cypher.lenient_create_relationship"
	hintErrorsSetting        = "dbms.cypher.hints_error"
	transactionMemorySetting = "db.memory.transaction.max"
	databaseMemorySetting    = "db.memory.transaction.total.max"
	allMemorySetting         = "dbms.memory.transaction.total.max"
	dynamicSetting           = "server.dynamic.setting.allowlist"
	readOnlySetting          = "server.databases.default_to_read_only"
	readOnlyNamesSetting     = "server.databases.read_only"
	writableNamesSetting     = "server.databases.writable"
	lockTimeoutSetting       = "db.lock.acquisition.timeout"
	shutdownTimeoutSetting   = "db.shutdown_transaction_end_timeout"
	logDirectorySetting      = "server.directories.logs"
	queryLogSetting          = "db.logs.query.enabled"
	queryLogThreshold        = "db.logs.query.threshold"
	queryLogParameters       = "db.logs.query.parameter_logging_enabled"
	queryLogLength           = "db.logs.query.max_parameter_length"
	hideLiteralsSetting      = "db.logs.query.obfuscate_literals"
	transactionLogSetting    = "db.logs.query.transaction.enabled"
	transactionLogThreshold  = "db.logs.query.transaction.threshold"
	queryLogHidesErrors      = "db.logs.query.obfuscate_errors"
	otherRegionsSetting      = "dbms.integrations.cloud_storage.s3.cross_region_access_enabled"
	debuggerSetting          = "server.cypher.debugger.enabled"
	azureSuffixSetting       = "dbms.integrations.cloud_storage.azb.blob_endpoint_suffix"
	azureAuthoritySetting    = "dbms.integrations.cloud_storage.azb.authority_endpoint"
	defaultRouterSetting     = "dbms.routing.default_router"
	clientRoutingSetting     = "dbms.routing.client_side.enforce_for_domains"
	shuffleSetting           = "dbms.routing.load_balancing.shuffle_enabled"
	readsOnPrimariesSetting  = "dbms.routing.reads_on_primaries_enabled"
	readsOnWritersSetting    = "dbms.routing.reads_on_writers_enabled"
	routingTimeSetting       = "dbms.routing_ttl"
	retryTimeoutSetting      = "dbms.cypher.transactions.default_subquery_retry_timeout"
	durationText             = "A duration (Valid units are: `ns`, `μs`, `ms`, `s`, `m`, `h` and `d`; default unit is `s`)"
	byteSizeText             = "A byte size (valid multipliers are `B`, `KiB`, `KB`, `K`, `MiB`, `MB`, `M`, `GiB`, `GB`, `G`, `TiB`, `TB`, `PiB`, `PB`, `EiB`, `EB`)"
	checkpointsOfItsOwn      = " GrafQLite writes checkpoints on its own and does not use the value."
)

var (
	aBoolean = oneOfText("A boolean.", "true", "false")
	anInt    = anInteger("", math.MinInt64)
	aPath    = validValues{"A path.", func(string) bool { return true }}
	aText    = validValues{"A string.", func(string) bool { return true }}
	analyzer = validValues{"A string.", fulltext.IsAnalyzer}

	aTimeZone     = validValues{"The name or the offset of a time zone.", func(value string) bool { return knownZone(value) != nil }}
	aDatabaseName = validValues{"The name of a database: letters, digits, dots, and hyphens, between 3 and 63 characters, not beginning with system.", func(value string) bool {
		return databaseNameRE.MatchString(value) && !strings.HasPrefix(strings.ToLower(value), "system")
	}}
	databaseNames = validValues{"A comma-separated set of names of databases, without system.", func(value string) bool {
		return !slices.ContainsFunc(namesIn(value), func(name string) bool {
			return name == "" || strings.EqualFold(name, "system") || strings.ContainsFunc(name, unicode.IsSpace)
		})
	}}
)

// namesIn returns the names in a text such as `films, people` or
// `["films", "people"]`.
func namesIn(value string) []string {
	value = strings.TrimSpace(value)
	if inner, list := strings.CutPrefix(value, "["); list {
		value = strings.TrimSpace(strings.TrimSuffix(inner, "]"))
	}
	if value == "" {
		return nil
	}
	names := strings.Split(value, ",")
	for i, name := range names {
		names[i] = strings.Trim(strings.TrimSpace(name), `"`)
	}
	return names
}

func oneOfText(text string, values ...string) validValues {
	return validValues{text, func(value string) bool {
		return slices.ContainsFunc(values, func(v string) bool { return strings.EqualFold(v, value) })
	}}
}

func oneOf(values ...string) validValues {
	return oneOfText("One of ["+strings.Join(values, ", ")+"].", values...)
}

func withMinimum(text, minimum string) string {
	if minimum != "" {
		text += " that is minimum `" + minimum + "`"
	}
	return text + "."
}

func anInteger(minimum string, least int64) validValues {
	return validValues{withMinimum("An integer", minimum), func(value string) bool {
		number, err := strconv.ParseInt(value, 10, 64)
		return err == nil && number >= least
	}}
}

func aDuration(minimum string, least time.Duration) validValues {
	return validValues{withMinimum(durationText, minimum), func(value string) bool {
		duration, err := parseConfigDuration(value)
		return err == nil && duration >= least
	}}
}

// aLimit is a byte size, or zero for no limit.
func aLimit(minimum string, least float64) validValues {
	size := aByteSize(minimum, least)
	return validValues{strings.TrimSuffix(size.text, ".") + " or is `0B`.", func(value string) bool {
		bytes, valid := parseConfigByteSize(value)
		return valid && (bytes == 0 || bytes >= least)
	}}
}

func aByteSize(minimum string, least float64) validValues {
	return validValues{withMinimum(byteSizeText, minimum), func(value string) bool {
		bytes, valid := parseConfigByteSize(value)
		return valid && bytes >= least
	}}
}

var settings = slices.Concat(generalSettings, loginSettings, allDirectorySettings, allMetricsSettings, boltPolicySettings, remoteSettings, unixSocketSettings, httpSettings, clusterSettings, retentionSettings)

var generalSettings = []setting{
	{name: dynamicSetting, value: "*", valid: someTexts, used: true,
		description: "Which settings `dbms.setConfigValue` can change: names, separated by commas, where `*` stands for any characters. An empty list allows none."},
	{name: "db.checkpoint", value: "PERIODIC", valid: oneOf("PERIODIC", "CONTINUOUS", "VOLUME", "VOLUMETRIC"),
		description: "When checkpoints happen." + checkpointsOfItsOwn},
	{name: "db.checkpoint.interval.time", value: "15m", valid: aDuration("", 0),
		description: "The time between two checkpoints." + checkpointsOfItsOwn},
	{name: "db.checkpoint.interval.tx", value: "100000", valid: anInteger("1", 1),
		description: "The number of transactions between two checkpoints." + checkpointsOfItsOwn},
	{name: "db.checkpoint.interval.volume", value: "250.00MiB", valid: aByteSize("1.00KiB", 1<<10),
		description: "The size of the transaction log between two checkpoints." + checkpointsOfItsOwn},
	{name: "db.checkpoint.iops.limit", value: "600", valid: anInt, dynamic: true,
		description: "The number of writes per second of a checkpoint." + checkpointsOfItsOwn},
	{name: "db.checkpoint.throughput.limit", valid: aByteSize("8.00KiB", 8<<10), dynamic: true, nullable: true,
		description: "The number of bytes per second that a checkpoint writes." + checkpointsOfItsOwn},
	{name: "db.filewatcher.enabled", value: "true", valid: aBoolean,
		description: "Whether the server notices that files of a database disappear. GrafQLite does not use the value."},
	{name: legacyQuotesSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether a backslash escapes a quote in the files of LOAD CSV."},
	{name: analyzerSetting, value: "standard-no-stop-words", valid: analyzer, used: true,
		description: "The analyzer of full-text indexes that name none."},
	{name: "db.index.fulltext.eventually_consistent", value: "false", valid: aBoolean,
		description: "Whether full-text indexes that do not say so are updated after the transaction. GrafQLite always updates them with it."},
	{name: shutdownTimeoutSetting, value: "10s", valid: aDuration("", 0), used: true,
		description: "How long a server that stops waits for the end of open transactions."},
	{name: lockTimeoutSetting, value: "0s", valid: aDuration("", 0), dynamic: true, used: true,
		description: "How long a transaction waits for a lock. 0 stands for no limit."},
	{name: queryLogSetting, value: "VERBOSE", valid: oneOf("OFF", "INFO", "VERBOSE"), dynamic: true, used: true,
		description: "Which entries the query log has: OFF for none, INFO for the end of queries, VERBOSE also for their start. Needs " + logDirectorySetting + "."},
	{name: queryLogLength, value: "2147483647", valid: anInt, dynamic: true, used: true,
		description: "The number of characters of the value of a parameter in the query log."},
	{name: queryLogHidesErrors, value: "false", valid: aBoolean, dynamic: true, used: true,
		description: "Whether the query log has ****** in place of error messages."},
	{name: hideLiteralsSetting, value: "false", valid: aBoolean, dynamic: true, used: true,
		description: "Whether the query log and SHOW TRANSACTIONS have ****** in place of the literals of queries."},
	{name: queryLogParameters, value: "true", valid: aBoolean, dynamic: true, used: true,
		description: "Whether the query log has the parameters of queries."},
	{name: queryLogThreshold, value: "0s", valid: aDuration("", 0), dynamic: true, used: true,
		description: "How long a query takes at least to be in the query log if " + queryLogSetting + " is INFO."},
	{name: transactionLogSetting, value: "OFF", valid: oneOf("OFF", "INFO", "VERBOSE"), dynamic: true, used: true,
		description: "What the query log has: OFF for no transactions, INFO for the end of the transactions that take longer than the threshold, VERBOSE for the start and the end of all transactions."},
	{name: transactionLogThreshold, value: "0s", valid: aDuration("", 0), dynamic: true, used: true,
		description: "How long a transaction takes at least to be in the query log if " + transactionLogSetting + " is INFO."},
	{name: defaultLanguageSetting, value: "CYPHER_5", valid: oneOf("CYPHER_5", "CYPHER_25"), used: true,
		description: "The version of Cypher of queries that name none. A server with several databases gives it to new ones."},
	{name: transactionsSetting, value: "1000", valid: anInt, dynamic: true, used: true,
		description: "The number of transactions of a database that can be open at once. 0 stands for no limit."},
	{name: bookmarkTimeoutSetting, value: "30s", valid: aDuration("1s", time.Second), dynamic: true, used: true,
		description: "How long a server of a cluster waits for the changes that a client has seen on another one."},
	{name: timeoutSetting, value: "0s", valid: aDuration("", 0), dynamic: true, used: true,
		description: "How long a transaction may take if the client gives no limit. 0 stands for no limit."},
	{name: transactionMemorySetting, value: "0B", valid: aLimit("1.00MiB", 1<<20), dynamic: true, used: true,
		description: "About how much memory a transaction can take for the rows of its queries and for its changes. 0 stands for no limit."},
	{name: databaseMemorySetting, value: "0B", valid: aLimit("10.00MiB", 10<<20), dynamic: true, used: true,
		description: "About how much memory all transactions of a database can take. 0 stands for no limit."},
	{name: allMemorySetting, value: "0B", valid: aLimit("10.00MiB", 10<<20), dynamic: true, used: true,
		description: "About how much memory all transactions can take. 0 stands for no limit."},
	{name: exhaustiveSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether shortestPath() fails instead of trying all paths if the shortest one does not meet the conditions of the WHERE."},
	{name: sameEndsSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether shortestPath() fails if both ends are the same node. Otherwise it finds no path."},
	{name: hintErrorsSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether a query fails if it has a hint for an index that does not exist or for a join that is not possible, instead of giving a notification."},
	{name: "dbms.cypher.infer_schema_parts", value: "OFF", valid: oneOf("MOST_SELECTIVE_LABEL", "OFF"),
		description: "Whether estimates use labels that the query does not name. GrafQLite never does."},
	{name: lenientCreateSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether CREATE and MERGE skip a relationship if one of its nodes is null, instead of failing."},
	{name: batchStrategySetting, value: "DEFAULT", valid: oneOf("DEFAULT", "NONE", "AUTO"), dynamic: true, used: true,
		description: "How CALL { ... } IN CONCURRENT TRANSACTIONS forms batches."},
	{name: retryTimeoutSetting, value: "30s", valid: aDuration("", 0), dynamic: true, used: true,
		description: "How long CALL { ... } IN TRANSACTIONS ON ERROR RETRY tries a batch again if the query gives no time."},
	{name: defaultRouterSetting, value: "CLIENT", valid: oneOf("SERVER", "CLIENT"), used: true,
		description: "Who finds the server for a query in a cluster: the driver of a client, or the server that the client has chosen."},
	{name: clientRoutingSetting, valid: someTexts, dynamic: true, used: true,
		description: "The names of the server, separated by commas, for which the driver finds the server for a query even if " + defaultRouterSetting + " is SERVER. A * stands for any characters."},
	{name: readsOnPrimariesSetting, value: "true", valid: aBoolean, dynamic: true, used: true,
		description: "Whether drivers also read from the primaries of a database that do not take its writes. Without secondaries, they always do."},
	{name: readsOnWritersSetting, value: "false", valid: aBoolean, dynamic: true, used: true,
		description: "Whether drivers also read from the server that takes the writes of a database. They always do if there is no other one."},
	{name: "dbms.routing.load_balancing.plugin", value: "server_policies", valid: oneOf("server_policies"), used: true,
		description: "What chooses the servers from which the clients of a cluster read: the routing policies in the settings " + policySettings + "<name>."},
	{name: shuffleSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether each routing table of a cluster has its servers in another order."},
	{name: routingTimeSetting, value: "5m", valid: aDuration("1s", time.Second), used: true,
		description: "How long drivers use a routing table before they ask for the next one."},
	{name: authEnabledSetting, value: "true", valid: aBoolean,
		description: "Whether clients must log in."},
	{name: azureAuthoritySetting, valid: aText, used: true,
		description: "The address that gives LOAD CSV tokens for Azure, if it is not the one of the public cloud, such as https://login.microsoftonline.us."},
	{name: azureSuffixSetting, value: "blob.core.windows.net", valid: aText, used: true,
		description: "How the host names of the storage of Azure end."},
	{name: otherRegionsSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether LOAD CSV also reads buckets of Amazon S3 in another region than the configured one."},
	{name: attributeSetting, valid: someTexts, used: true,
		description: "Whose attributes of users auth rules and property rules can read: native for the tags of users, and oidc-NAME for the claims in a token. Without one, the server does not evaluate auth rules."},
	{name: lockTimeSetting, value: "5s", valid: aDuration("0s", 0), used: true,
		description: "How long a user cannot log in after too many wrong passwords in a row."},
	{name: timeZoneSetting, value: "Z", valid: aTimeZone, used: true,
		description: "The time zone of the values of datetime() and time() that name none, such as Europe/Rome or +02:00."},
	{name: fileURLSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether LOAD CSV can read files of the server."},
	{name: firstDatabaseSetting, value: DefaultDatabaseName, valid: aDatabaseName, used: true,
		description: "The name of the default database that the first start creates. Later, dbms.setDefaultDatabase changes it."},
	{name: maxFailedSetting, value: "3", valid: anInteger("0", 0), used: true,
		description: "The number of wrong passwords in a row after which a user cannot log in for a time. 0 stands for no limit."},
	{name: loggedLoginsSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether the security log has the logins that succeed."},
	{name: passwordSetting, value: "8", valid: anInteger("1", 1), used: true,
		description: "The smallest number of characters of a password."},
	{name: databasesSetting, value: "100", valid: validValues{withMinimum("A long", "2"), anInteger("2", 2).accepts}, used: true,
		description: "The number of databases, with system and those that are stopped, above which no more can be created."},
	{name: debuggerSetting, value: "false", valid: aBoolean, dynamic: true, used: true,
		description: "Enable the Cypher Debugger: the debug.* procedures."},
	{name: "server.bolt.connection_keep_alive", value: "1m", valid: aDuration("1ms", time.Millisecond),
		description: "How long the server is silent before it tells a waiting client that the connection is alive."},
	{name: "server.bolt.connection_keep_alive_for_requests", value: "ALL", valid: oneOf("ALL", "STREAMING", "OFF"),
		description: "The requests during which the server tells the client that the connection is alive."},
	{name: "server.bolt.enabled", value: "true", valid: aBoolean,
		description: "Whether the server accepts Bolt connections."},
	{name: readOnlySetting, value: "false", valid: aBoolean, dynamic: true, used: true,
		description: "Whether databases are read-only unless " + writableNamesSetting + " has their name."},
	{name: readOnlyNamesSetting, valid: databaseNames, dynamic: true, used: true,
		description: "The names of databases that are read-only. They need not exist yet."},
	{name: writableNamesSetting, valid: databaseNames, dynamic: true, used: true,
		description: "The names of databases that are not read-only if " + readOnlySetting + " is true. They need not exist yet."},
	{name: seedProvidersSetting, value: "CloudSeedProvider,FileSeedProvider,ServerSeedProvider", valid: someSeedProviders, used: true,
		description: "From where CREATE DATABASE reads archives: CloudSeedProvider for s3:, gs:, and azb:, FileSeedProvider for file:, ServerSeedProvider for server:, and URLConnectionSeedProvider for http:, https:, and ftp:."},
	{name: seedDirectorySetting, value: "seeds", valid: aPath, used: true,
		description: "The directory of the archives that server: names. It is relative to the directory of the databases."},
	{name: logDirectorySetting, valid: aPath, nullable: true, used: true,
		description: "The directory of the query log. Without it, there is none."},
	{name: importDirectorySetting, valid: aPath, nullable: true, used: true,
		description: "The root directory of file URLs and paths in LOAD CSV. Without it, LOAD CSV can read every file that the server can read."},
}

// settingNamed returns the setting with a name, or nil. The case of letters
// only matters in the names of routing policies.
func settingNamed(name string) *setting {
	at := slices.IndexFunc(settings, func(s setting) bool {
		return strings.EqualFold(s.name, name) && (s.name == name || !strings.HasPrefix(s.name, policySettings))
	})
	if at < 0 {
		return nil
	}
	return &settings[at]
}

// changedSettings has the values that dbms.setConfigValue set, until the server
// stops.
var changedSettings = struct {
	sync.RWMutex
	values map[string]string
}{values: map[string]string{}}

func (s *setting) current() string {
	changedSettings.RLock()
	defer changedSettings.RUnlock()
	if value, changed := changedSettings.values[s.name]; changed {
		return value
	}
	return s.atStartup()
}

func (s *setting) atStartup() string {
	if s.startup != "" {
		return s.startup
	}
	return s.value
}

func (s *setting) shown(value string) any {
	if s.nullable && value == "" {
		return nil
	}
	if s.secret && value != "" {
		return "*******"
	}
	return value
}

func setSetting(name, value string) error {
	s := settingNamed(name)
	if s != nil && (strings.HasPrefix(s.name, singleSignOnSettings) || strings.HasPrefix(s.name, directorySettings)) {
		defer loginSettingsVersion.Add(1)
	}
	if s != nil && s.name == debuggerSetting {
		defer func() {
			if s.current() != "true" {
				closeDebugSessions()
			}
		}()
	}
	switch {
	case s == nil:
		return argumentError("Unknown configuration setting %q", name)
	case !s.dynamic:
		return argumentError("The configuration setting %q is not dynamic. Changing it needs a restart.", s.name)
	case !mayChange(s.name):
		return argumentError("The configuration setting %q cannot change while the server runs. The setting %q does not list it.", s.name, dynamicSetting)
	}
	if value == "" || s.nullable && strings.EqualFold(strings.TrimSpace(value), "null") {
		changedSettings.Lock()
		defer changedSettings.Unlock()
		delete(changedSettings.values, s.name)
		return nil
	}
	if valid, message := checkSetting(name, value); !valid {
		return argumentError("%s", message)
	}
	changedSettings.Lock()
	defer changedSettings.Unlock()
	changedSettings.values[s.name] = value
	return nil
}

// mayChange reports whether the list of dynamic settings has a setting.
func mayChange(name string) bool {
	return slices.ContainsFunc(namesIn(settingNamed(dynamicSetting).atStartup()), func(pattern string) bool {
		pattern = strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*")
		return regexp.MustCompile("(?i)^" + pattern + "$").MatchString(name)
	})
}

// checkSetting reports whether a setting can have a value, and why not. The
// message of a valid value says whether it needs a restart.
func checkSetting(name, value string) (valid bool, message string) {
	s := settingNamed(name)
	if s == nil {
		return false, fmt.Sprintf("Unknown configuration setting %q", name)
	}
	value = strings.TrimSpace(value)
	if !s.valid.accepts(value) && !(s.nullable && strings.EqualFold(value, "null")) {
		return false, fmt.Sprintf("Invalid value %q for setting %q; expected %s", value, s.name, s.valid.text)
	}
	if !s.dynamic {
		return true, "requires restart"
	}
	return true, ""
}

// SetAtStartup gives a setting the value of a text such as
// "db.transaction.timeout=10s". Call it before the first query runs.
func SetAtStartup(assignment string) error {
	name, value, found := strings.Cut(assignment, "=")
	if !found {
		return fmt.Errorf("expected NAME=VALUE, got %q", assignment)
	}
	name, value = strings.TrimSpace(name), strings.TrimSpace(value)
	addSetting(name)
	if valid, message := checkSetting(name, value); !valid {
		return errors.New(message)
	}
	s := settingNamed(name)
	switch {
	case s.name == importDirectorySetting:
		directory, err := filepath.Abs(value) // need not exist, as in Neo4j
		s.startup = directory
		return err
	case s.name == authEnabledSetting && strings.EqualFold(value, s.atStartup()):
		return nil
	case s.name == authEnabledSetting:
		return fmt.Errorf("%q follows from the options --user and --password", s.name)
	case !s.used && !s.accepted && !strings.EqualFold(value, s.value):
		return fmt.Errorf("GrafQLite does not use the setting %q", s.name)
	}
	if s.name == seedProvidersSetting && value == "" {
		value = "[]" // no provider, and not the default ones
	}
	if s.name == dynamicSetting && value == "" {
		value = "[]" // no setting, and not all
	}
	s.startup = value
	return nil
}

func integerSetting(name string) int {
	number, _ := strconv.Atoi(settingNamed(name).current())
	return number
}

var databaseNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{2,62}$`)

// FirstDatabaseName is the name of the default database of a new server.
func FirstDatabaseName() string {
	return strings.ToLower(settingNamed(firstDatabaseSetting).atStartup())
}

// LoginLimit returns how many wrong passwords in a row lock a user, or 0 if
// none do, and for how long.
func LoginLimit() (failures int, lock time.Duration) {
	return integerSetting(maxFailedSetting), durationSetting(lockTimeSetting)
}

// MaximumTransactions returns how many transactions of a database can be open at
// once, or a number below 1 for any.
func MaximumTransactions() int { return integerSetting(transactionsSetting) }

// ReadOnlyBySettings reports whether the settings prevent writes to a database.
func ReadOnlyBySettings(database string) bool {
	listed := func(setting string) bool {
		names := settingNamed(setting).current()
		return names != "" && slices.ContainsFunc(namesIn(names), func(name string) bool { return strings.EqualFold(name, database) })
	}
	return listed(readOnlyNamesSetting) ||
		strings.EqualFold(settingNamed(readOnlySetting).current(), "true") && !listed(writableNamesSetting)
}

// MaximumDatabases returns how many databases a server can have.
func MaximumDatabases() int { return integerSetting(databasesSetting) }

// MinimumPasswordLength returns how many characters a new password needs.
func MinimumPasswordLength() int { return integerSetting(passwordSetting) }

// RoutingSettings says what the routing tables of a cluster contain.
type RoutingSettings struct {
	ByServer, ReadsOnPrimaries, ReadsOnWriters, Shuffle bool
}

// CurrentRoutingSettings returns what holds for a client that has reached the
// server at a host.
func CurrentRoutingSettings(host string) RoutingSettings {
	byClient := slices.ContainsFunc(namesIn(settingNamed(clientRoutingSetting).current()), func(domain string) bool {
		matches, _ := path.Match(strings.ToLower(domain), strings.ToLower(host))
		return matches
	})
	return RoutingSettings{
		ByServer:         !byClient && strings.EqualFold(settingNamed(defaultRouterSetting).current(), "SERVER"),
		Shuffle:          strings.EqualFold(settingNamed(shuffleSetting).current(), "true"),
		ReadsOnPrimaries: strings.EqualFold(settingNamed(readsOnPrimariesSetting).current(), "true"),
		ReadsOnWriters:   strings.EqualFold(settingNamed(readsOnWritersSetting).current(), "true"),
	}
}

// RoutingTime is how long clients use a routing table.
func RoutingTime() time.Duration { return durationSetting(routingTimeSetting) }

// DefaultFulltextAnalyzer returns the analyzer of a new full-text index that
// names none.
func DefaultFulltextAnalyzer() string { return settingNamed(analyzerSetting).current() }

// LogDirectory returns the directory of the log files, or "" for no logs.
func LogDirectory() string { return settingNamed(logDirectorySetting).current() }

// LogsSuccessfulLogins reports whether the security log has the logins that
// succeed.
func LogsSuccessfulLogins() bool {
	return strings.EqualFold(settingNamed(loggedLoginsSetting).current(), "true")
}

// HidesLiterals reports whether administrators see queries without their
// literals.
func HidesLiterals() bool {
	return strings.EqualFold(settingNamed(hideLiteralsSetting).current(), "true")
}

// QueryLogSettings says what the query log has.
type QueryLogSettings struct {
	Queries, Transactions LoggedEvents
	Parameters            bool
	ParameterLength       int
	HidesErrors           bool
}

// LoggedEvents says whether the log has the starts and the ends of something.
type LoggedEvents struct {
	Starts, Ends bool
	Threshold    time.Duration // how long it takes at least to have its end in the log
}

func loggedEvents(level, threshold string) LoggedEvents {
	switch strings.ToUpper(settingNamed(level).current()) {
	case "OFF":
		return LoggedEvents{}
	case "VERBOSE":
		return LoggedEvents{Starts: true, Ends: true}
	default:
		return LoggedEvents{Ends: true, Threshold: durationSetting(threshold)}
	}
}

func CurrentQueryLogSettings() QueryLogSettings {
	is := func(setting, value string) bool { return strings.EqualFold(settingNamed(setting).current(), value) }
	return QueryLogSettings{
		Queries:      loggedEvents(queryLogSetting, queryLogThreshold),
		Transactions: loggedEvents(transactionLogSetting, transactionLogThreshold),
		Parameters:   is(queryLogParameters, "true"), ParameterLength: integerSetting(queryLogLength),
		HidesErrors: is(queryLogHidesErrors, "true"),
	}
}

func durationSetting(name string) time.Duration {
	duration, _ := parseConfigDuration(settingNamed(name).current())
	return duration
}

func defaultSubqueryRetryTimeout() time.Duration { return durationSetting(retryTimeoutSetting) }

// LockAcquisitionTimeout returns how long a transaction waits for a lock, or 0
// if there is no limit.
func LockAcquisitionTimeout() time.Duration { return durationSetting(lockTimeoutSetting) }

// ShutdownTimeout returns how long a server that stops waits for transactions.
func ShutdownTimeout() time.Duration { return durationSetting(shutdownTimeoutSetting) }

// BookmarkTimeout returns how long a transaction waits for the changes of its
// bookmarks.
func BookmarkTimeout() time.Duration { return durationSetting(bookmarkTimeoutSetting) }

// TransactionTimeout returns how long a transaction may take if its client gives
// no limit, or 0 if there is no limit.
func TransactionTimeout() time.Duration { return durationSetting(timeoutSetting) }

// defaultSubqueryBatchStrategy returns NONE or AUTO.
func defaultSubqueryBatchStrategy() string {
	strategy := strings.ToUpper(strings.TrimSpace(settingNamed(batchStrategySetting).current()))
	if strategy == "DEFAULT" {
		return "NONE"
	}
	return strategy
}

func legacyCSVQuoteEscapingEnabled() bool {
	return strings.EqualFold(settingNamed(legacyQuotesSetting).current(), "true")
}

// SetAuthEnabled records whether clients must log in. Call it before the first
// query runs.
func SetAuthEnabled(enabled bool) {
	settingNamed(authEnabledSetting).startup = strconv.FormatBool(enabled)
}

// ConfigurationSettingsResult returns the rows of SHOW SETTINGS for the given
// names, or for all settings if names is nil.
func ConfigurationSettingsResult(names []string) *Result {
	result := &Result{Columns: []string{"name", "value", "isDynamic", "defaultValue", "description", "startupValue", "isExplicitlySet", "validValues", "isDeprecated"}}
	for _, s := range sortedSettings() {
		if names != nil && !slices.Contains(names, s.name) {
			continue
		}
		value := s.current()
		result.Rows = append(result.Rows, []any{s.name, s.shown(value), s.dynamic, s.shown(s.value), s.description,
			s.shown(s.atStartup()), value != s.value, s.valid.text, false})
	}
	result.RawRows = slices.Clone(result.Rows)
	return result
}

// listedSettings returns the rows of dbms.listConfig.
func listedSettings(search string) [][]any {
	search = strings.TrimSpace(strings.ToLower(search))
	rows := [][]any{}
	for _, s := range sortedSettings() {
		if strings.Contains(s.name, search) {
			value := s.current()
			rows = append(rows, []any{s.name, s.description, s.shown(value), s.dynamic, s.shown(s.value),
				s.shown(s.atStartup()), value != s.value, s.valid.text})
		}
	}
	return rows
}

func sortedSettings() []setting {
	return slices.SortedFunc(slices.Values(settings), func(a, b setting) int { return strings.Compare(a.name, b.name) })
}

func parseConfigDuration(value string) (time.Duration, error) {
	const longest = float64(math.MaxInt64)
	amount, unit := strings.TrimSpace(value), float64(time.Second)
	if days, found := strings.CutSuffix(strings.ToLower(amount), "d"); found {
		amount, unit = strings.TrimSpace(days), float64(24*time.Hour)
	}
	if number, err := strconv.ParseFloat(amount, 64); err == nil {
		if nanoseconds := number * unit; nanoseconds >= 0 && nanoseconds < longest {
			return time.Duration(nanoseconds), nil
		}
		return 0, fmt.Errorf("invalid duration %q", value)
	}
	return time.ParseDuration(amount)
}

// parseConfigByteSize reads a number of bytes with a unit. All units are powers
// of 1024.
func parseConfigByteSize(value string) (bytes float64, valid bool) {
	number, scale := strings.ToUpper(strings.TrimSpace(value)), 1.0
	number = strings.TrimSuffix(number, "B")
	for power, letter := range []string{"K", "M", "G", "T", "P", "E"} {
		if amount, found := strings.CutSuffix(strings.TrimSuffix(number, "I"), letter); found {
			number, scale = amount, math.Pow(1024, float64(power+1))
			break
		}
	}
	amount, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
	if err != nil || !(amount >= 0) || math.IsInf(amount, 0) {
		return 0, false
	}
	return amount * scale, true
}
