package cypher

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
)

// DatabaseCheckpointParam is an adapter-owned callback installed by the DB
// layer. It keeps persistence operations out of the graph transaction API.
const DatabaseCheckpointParam = "__gql.databaseCheckpoint"

// DatabaseBackupParam carries a function that returns an archive of the
// database, or of what it has changed after another archive.
const DatabaseBackupParam = "__gql.databaseBackup"

// backupPart is the size of a row of grafqlite.backup().
const backupPart = 1 << 20

func registerBackupProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:        "grafqlite.backup",
		Description: "Returns an archive of the database in parts, as gql backup writes it.",
		Args: []ProcParam{
			{Name: "after", Type: "STRING", Default: "", HasDefault: true, Optional: true, Description: "What another archive says about itself, in JSON. The result has only the changes after this archive."},
			{Name: "compress", Type: "BOOLEAN", Default: true, HasDefault: true, Optional: true, Description: "Whether to compress the archive."},
		},
		Outs: []ProcOut{{Name: "data", Type: "BYTEARRAY", Description: "The next part of the archive."}},
		Mode: TxReadOnly, Admin: true, BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			value, _ := tx.ContextValue(DatabaseBackupParam)
			backup, _ := value.(func(compress bool, after string) ([]byte, error))
			if backup == nil {
				return nil, errors.New("grafqlite.backup requires a database storage context")
			}
			after, _ := args[0].(string)
			compress, _ := args[1].(bool)
			archive, err := backup(compress, after)
			if err != nil {
				return nil, err
			}
			var rows [][]any
			for part := range slices.Chunk(archive, backupPart) {
				rows = append(rows, []any{part})
			}
			return rows, nil
		},
	})
}

// DatabaseTLSReloadParam carries the host's atomic TLS-certificate reload
// callback into the DBMS procedure context.
const DatabaseTLSReloadParam = "__gql.databaseTLSReload"

// DatabaseTransactionIDParam carries the DBMS-visible ID into storage lock
// bookkeeping without exposing it as a Cypher parameter.
const DatabaseTransactionIDParam = "__gql.databaseTransactionId"

// DatabaseListLocksParam is an adapter-owned callback for the current
// database's granted storage locks.
const DatabaseListLocksParam = "__gql.databaseListLocks"

// DatabaseListActiveLocksParam is an adapter-owned callback for granted
// locks associated with a database query ID.
const DatabaseListActiveLocksParam = "__gql.databaseListActiveLocks"

// DatabaseRecreateParam is an adapter-owned callback used to schedule the
// post-query recreation of a managed database. The manager must wait until the
// procedure's containing query has completed before replacing its backing file.
const DatabaseRecreateParam = "__gql.databaseRecreate"

// DatabasePromoteReplicaParam carries a manager-owned callback that schedules
// promotion after the procedure's containing query has committed.
const DatabasePromoteReplicaParam = "__gql.databasePromoteReplica"

// ServerProceduresParam has the implementation of the procedures about the
// servers and the default database, a ServerProcedures. A server sets it for
// queries on the system database.
const ServerProceduresParam = "__gql.serverProcedures"

// ServerProcedures runs a procedure by its name for a user and returns its
// rows.
type ServerProcedures func(user, name string, arguments []any) ([][]any, error)

func serverProcedure(name string) func(*Tx, []any) ([][]any, error) {
	return func(tx *Tx, arguments []any) ([][]any, error) {
		value, _ := tx.ContextValue(ServerProceduresParam)
		call, _ := value.(ServerProcedures)
		if call == nil {
			return nil, fmt.Errorf("%s must be called against the system database of a catalog server", name)
		}
		user, _ := currentUserProcedureRow(tx)[0].(string)
		return call(user, name, arguments)
	}
}

// DatabaseRecreator recreates a database with the options of the procedure, or
// notes that this is to do after the query.
type DatabaseRecreator func(name string, options map[string]any) error

func registerDatabaseRecreateProcedureLocked() {
	recreate := Procedure{
		Name:        "dbms.recreateDatabase",
		Description: "Recreates a database while keeping all RBAC settings.",
		Args: []ProcParam{
			{Name: "database", Type: "STRING", Description: "The name of the database to recreate."},
			{Name: "options", Type: "MAP", Default: map[string]any{}, Description: "The seeding and topology options to use for recreating the database."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			name, _ := args[0].(string)
			options, _ := args[1].(map[string]any)
			callback, _ := tx.ContextValue(DatabaseRecreateParam)
			if recreate, _ := callback.(DatabaseRecreator); recreate != nil {
				return nil, recreate(name, options)
			}
			return serverProcedure("dbms.recreateDatabase")(tx, args)
		},
	}
	old := recreate
	old.Name, old.IsDeprecated, old.DeprecatedBy = "dbms.cluster.recreateDatabase", true, "dbms.recreateDatabase"
	storeUnlocked(&recreate)
	storeUnlocked(&old)
}

func registerDatabasePromoteReplicaProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:        "dbms.promoteReplicaDatabase",
		Description: "Converts a managed secondary database into the primary while preserving its data.",
		Args: []ProcParam{
			{Name: "database", Type: "STRING", Description: "database :: STRING"},
			{Name: "options", Type: "MAP", Description: "Topology options for the promoted database"},
		},
		Mode: TxWrite, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			database, ok := args[0].(string)
			if !ok || strings.TrimSpace(database) == "" {
				return nil, fmt.Errorf("dbms.promoteReplicaDatabase: database must be a non-empty string")
			}
			options, ok := args[1].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("dbms.promoteReplicaDatabase: options must be a map")
			}
			callback, ok := tx.ContextValue(DatabasePromoteReplicaParam)
			if !ok {
				return serverProcedure("dbms.promoteReplicaDatabase")(tx, args)
			}
			schedule, valid := callback.(func(string, map[string]any) error)
			if !valid || schedule == nil {
				return nil, fmt.Errorf("dbms.promoteReplicaDatabase requires a managed database context")
			}
			if err := schedule(database, options); err != nil {
				return nil, fmt.Errorf("dbms.promoteReplicaDatabase: %w", err)
			}
			return nil, nil
		},
	})
}

func registerDatabaseCheckpointProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:        "db.checkpoint",
		Description: "Forces a checkpoint of the database store.",
		Outs: []ProcOut{
			{Name: "success", Type: "BOOLEAN", Description: "Whether the checkpoint has successfully completed."},
			{Name: "message", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		Mode: TxReadOnly, Admin: true, BuiltIn: true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			callback, ok := tx.ContextValue(DatabaseCheckpointParam)
			checkpoint, valid := callback.(func() error)
			if !ok || !valid || checkpoint == nil {
				return nil, fmt.Errorf("db.checkpoint requires a database storage context")
			}
			if err := checkpoint(); err != nil {
				return [][]any{{false, err.Error()}}, nil
			}
			return [][]any{{true, "Checkpoint completed."}}, nil
		},
	})
}

func registerDatabaseListLocksProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:        "db.listLocks",
		Description: "Lists the locks currently held by transactions in this database.",
		Outs: []ProcOut{
			{Name: "mode", Type: "STRING", Description: "The locking mode this lock is using, either \"SHARED\" or \"EXCLUSIVE\"."},
			{Name: "resourceType", Type: "STRING", Description: "The type of resource (e.g. nodes, relationships, labels) this lock protects."},
			{Name: "resourceId", Type: "INTEGER", Description: "The id of the resource this lock protects."},
			{Name: "transactionId", Type: "STRING", Description: "The id of the transaction that owns this lock."},
		},
		Mode: TxReadOnly, Admin: true, BuiltIn: true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			callback, ok := tx.ContextValue(DatabaseListLocksParam)
			list, valid := callback.(func() ([][]any, error))
			if !ok || !valid || list == nil {
				return nil, fmt.Errorf("db.listLocks requires a database lock context")
			}
			return list()
		},
	})
}

func registerDatabaseListActiveLocksProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:        "dbms.listActiveLocks",
		Description: "Lists locks held by the transaction executing the specified query.",
		Args:        []ProcParam{{Name: "queryId", Type: "STRING", Description: "The id of the query to check for active locks on."}},
		Outs: []ProcOut{
			{Name: "mode", Type: "STRING", Description: "The lock type: ('SHARED', 'EXCLUSIVE')."},
			{Name: "resourceType", Type: "STRING", Description: "The locked resource."},
			{Name: "resourceId", Type: "INTEGER", Description: "The id of the locked resource."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			queryID, validID := args[0].(string)
			if !validID {
				return nil, fmt.Errorf("dbms.listActiveLocks queryId must be a string")
			}
			callback, ok := tx.ContextValue(DatabaseListActiveLocksParam)
			list, valid := callback.(func(string) ([][]any, error))
			if !ok || !valid || list == nil {
				return nil, fmt.Errorf("dbms.listActiveLocks requires a database lock context")
			}
			return list(queryID)
		},
	})
}

func serverPlacementProcedureOutputs() []ProcOut {
	return []ProcOut{
		{Name: "database", Type: "STRING", Description: "The name of the database."},
		{Name: "fromServerName", Type: "STRING", Description: "The name of the server."},
		{Name: "fromServerId", Type: "STRING", Description: "The id of the server."},
		{Name: "toServerName", Type: "STRING", Description: "The name of the server."},
		{Name: "toServerId", Type: "STRING", Description: "The id of the server."},
		{Name: "mode", Type: "STRING", Description: "The mode in which the database is hosted."},
	}
}

func registerClearAuthCacheProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:          "dbms.security.clearAuthCache",
		Description:   "Clears authentication and authorization cache.",
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		// The embedded server does not retain authentication or authorization
		// decisions between requests, so there is no cache state to invalidate.
		Fn: func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
}

func registerReloadTLSProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:          "dbms.security.reloadTLS",
		Description:   "Trigger the dynamic reloading of all TLS certificates and configuration.",
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			value, ok := tx.ContextValue(DatabaseTLSReloadParam)
			reload, valid := value.(func() error)
			if !ok || !valid || reload == nil {
				return nil, fmt.Errorf("dbms.security.reloadTLS requires a TLS-enabled server context")
			}
			if err := reload(); err != nil {
				return nil, fmt.Errorf("reload TLS certificates: %w", err)
			}
			return nil, nil
		},
	})
}

func registerReloadProceduresProcedureLocked() {
	storeUnlocked(&Procedure{
		Name:          "dbms.reloadProcedures",
		Description:   "Reload procedures from disk.",
		Args:          []ProcParam{{Name: "namespaces", Type: "STRING", Default: "*", HasDefault: true, Optional: true, Description: "namespaces = * :: STRING"}},
		Outs:          []ProcOut{{Name: "name", Type: "STRING", Description: "name :: STRING"}, {Name: "type", Type: "STRING", Description: "type :: STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			namespaces := "*"
			if len(args) > 0 {
				value, ok := args[0].(string)
				if !ok {
					return nil, fmt.Errorf("dbms.reloadProcedures: namespaces must be a string")
				}
				namespaces = value
			}
			return ReloadWASMProcedures(namespaces)
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.reloadFunctions",
		Description:   "Reload scalar user-defined functions from configured WebAssembly files.",
		Args:          []ProcParam{{Name: "namespaces", Type: "STRING", Default: "*", HasDefault: true, Optional: true, Description: "namespaces = * :: STRING"}},
		Outs:          []ProcOut{{Name: "name", Type: "STRING", Description: "name :: STRING"}, {Name: "type", Type: "STRING", Description: "type :: STRING"}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			namespaces := "*"
			if len(args) > 0 {
				value, ok := args[0].(string)
				if !ok {
					return nil, fmt.Errorf("dbms.reloadFunctions: namespaces must be a string")
				}
				namespaces = value
			}
			return ReloadWASMFunctions(namespaces)
		},
	})
}

// registerAdminBuiltinsLocked registers the administration and core built-ins. Caller holds procMu.
func registerAdminBuiltinsLocked() {
	registerStandaloneSchedulerProceduresLocked()
	registerDatabaseRecreateProcedureLocked()
	registerDatabasePromoteReplicaProcedureLocked()
	registerDatabaseCheckpointProcedureLocked()
	registerBackupProcedureLocked()
	registerDatabaseListLocksProcedureLocked()
	registerDatabaseListActiveLocksProcedureLocked()
	registerClearAuthCacheProcedureLocked()
	registerReloadTLSProcedureLocked()
	registerReloadProceduresProcedureLocked()
	storeUnlocked(&Procedure{
		Name:        "dbms.upgradeStatus",
		Description: "Report the current status of the system database sub-graph schema.",
		Outs: []ProcOut{
			{Name: "status", Type: "STRING", Description: "The upgrade status of the system database."},
			{Name: "description", Type: "STRING", Description: "Information describing the upgrade status."},
			{Name: "resolution", Type: "STRING", Description: "Information about the steps necessary to upgrade."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		IsDeprecated:  true,
		DeprecatedBy:  "Automatic upgrade",
		Options:       map[string]any{"deprecated": true},
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"CURRENT", "The sub-graph is already at the current version", "nothing to do"}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.upgrade",
		Description: "Upgrade the system database schema if it is not the current schema.",
		Outs: []ProcOut{
			{Name: "status", Type: "STRING", Description: "The upgrade status of the system database."},
			{Name: "upgradeResult", Type: "STRING", Description: "Information about the upgrade outcome."},
		},
		Mode:          TxWrite,
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		IsDeprecated:  true,
		DeprecatedBy:  "Automatic upgrade",
		Options:       map[string]any{"deprecated": true},
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"CURRENT", "nothing to do"}}, nil
		},
	})

	routingTable := &Procedure{
		Name:        "dbms.routing.getRoutingTable",
		Description: "Returns the advertised bolt capable endpoints for a given database, divided by each endpoint's capabilities. For example, an endpoint may serve read queries, write queries, and/or future `getRoutingTable` requests.",
		Args: []ProcParam{
			{Name: "context", Type: "MAP", Description: "Routing context, for example, routing policies."},
			{Name: "database", Type: "STRING", Optional: true, Default: nil, HasDefault: true, Description: "The database to get a routing table for."},
		},
		Outs: []ProcOut{
			{Name: "ttl", Type: "INTEGER", Description: "Time to live (in seconds) for the routing table."},
			{Name: "servers", Type: "LIST<MAP>", Description: "Servers grouped by whether they are readers, writers, or routers."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			table, ok := tx.params[RoutingTableParam].(RoutingTable)
			if !ok {
				return nil, fmt.Errorf("dbms.routing.getRoutingTable needs a server")
			}
			context, _ := args[0].(map[string]any)
			database := ""
			if len(args) > 1 {
				database, _ = args[1].(string)
			}
			ttl, servers, err := table(context, database)
			if err != nil {
				return nil, err
			}
			return [][]any{{ttl, servers}}, nil
		},
	}
	storeUnlocked(routingTable)
	legacyRoutingTable := *routingTable
	legacyRoutingTable.Name = "dbms.cluster.routing.getRoutingTable"
	legacyRoutingTable.IsDeprecated = true
	legacyRoutingTable.Options = map[string]any{"deprecated": true}
	legacyRoutingTable.DeprecatedBy = "dbms.routing.getRoutingTable"
	storeUnlocked(&legacyRoutingTable)

	storeUnlocked(&Procedure{
		Name:          "dbms.checkConfigValue",
		Description:   "Checks whether a potential configuration setting value is valid.",
		WorksOnSystem: true,
		Args: []ProcParam{
			{Name: "setting", Type: "STRING", Description: "The name of the setting."},
			{Name: "value", Type: "STRING", Description: "The setting value to verify."},
		},
		Outs: []ProcOut{
			{Name: "valid", Type: "BOOLEAN", Description: "Whether or not the setting value is valid."},
			{Name: "message", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", Admin: true, BuiltIn: true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			if len(args) != 2 {
				return nil, fmt.Errorf("dbms.checkConfigValue requires setting and value")
			}
			name, nameOK := args[0].(string)
			value, valueOK := args[1].(string)
			if !nameOK {
				return nil, fmt.Errorf("dbms.checkConfigValue expects STRING setting and value arguments")
			}
			if args[1] == nil {
				value, valueOK = "null", true
			}
			if !valueOK {
				return nil, fmt.Errorf("dbms.checkConfigValue expects STRING setting and value arguments")
			}
			valid, message := checkSetting(name, value)
			return [][]any{{valid, message}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.setConfigValue",
		Description: "Dynamically updates a supported configuration setting; an empty value restores its default.",
		Args: []ProcParam{
			{Name: "setting", Type: "STRING", Description: "The name of the setting."},
			{Name: "value", Type: "STRING", Description: "The value to set."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			if len(args) != 2 {
				return nil, fmt.Errorf("dbms.setConfigValue requires setting and value")
			}
			name, nameOK := args[0].(string)
			value, valueOK := args[1].(string)
			if !nameOK || !valueOK {
				return nil, fmt.Errorf("dbms.setConfigValue expects STRING setting and value arguments")
			}
			if err := setSetting(name, value); err != nil {
				return nil, err
			}
			return nil, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.setDefaultDatabase",
		Description:   "Changes the default database after the current default database has been stopped.",
		Args:          []ProcParam{{Name: "databaseName", Type: "STRING", Description: "The name of the database."}},
		Outs:          []ProcOut{{Name: "result", Type: "STRING", Description: "Information about the default database."}},
		Mode:          TxWrite,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn:            serverProcedure("dbms.setDefaultDatabase"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.setDefaultAllocationNumbers",
		Description: "Sets the default number of primary and secondary allocations for databases created without an explicit topology.",
		Args: []ProcParam{
			{Name: "primaries", Type: "INTEGER", Description: "The default number of primaries."},
			{Name: "secondaries", Type: "INTEGER", Description: "The default number of secondaries."},
			{Name: "propertyShardReplicas", Type: "INTEGER", Optional: true, Default: nil, HasDefault: true, Description: "The default number of property shard replicas."},
		},
		Mode: TxWrite, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.setDefaultAllocationNumbers"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.showTopologyGraphConfig",
		Description: "Shows the persisted logical database-allocation defaults.",
		Outs: []ProcOut{
			{Name: "allocator", Type: "STRING", Description: "The name of the allocator."},
			{Name: "defaultPrimariesCount", Type: "INTEGER", Description: "The default number of primaries."},
			{Name: "defaultSecondariesCount", Type: "INTEGER", Description: "The default number of secondaries."},
			{Name: "defaultDatabase", Type: "STRING", Description: "The name of the default database."},
			{Name: "autoEnableFreeServers", Type: "BOOLEAN", Description: "Whether or not to automatically enable free servers."},
			{Name: "propertyShardReplicas", Type: "INTEGER", Description: "The default number of property shard replicas."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.showTopologyGraphConfig"),
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.cluster.cordonServer",
		Description:   "Marks a server as unsuitable for new database allocations while preserving its current allocations.",
		Args:          []ProcParam{{Name: "server", Type: "STRING", Description: "The name or id of the server to be cordoned."}},
		Mode:          TxWrite,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn:            serverProcedure("dbms.cluster.cordonServer"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.checkConnectivity",
		Description: "Check the connectivity of this instance to other cluster members. Not all ports are relevant to all members. Valid values for 'port-name' are: [CLUSTER, INTRA_BOLT, RAFT]",
		Args: []ProcParam{
			{Name: "port-name", Type: "STRING", Optional: true, Default: nil, Description: "The name of the port: ('CLUSTER', 'RAFT')."},
			{Name: "server", Type: "STRING", Optional: true, Default: nil, Description: "The id of the server to check connectivity of."},
		},
		Outs: []ProcOut{
			{Name: "serverId", Type: "STRING", Description: "The id of the checked server."},
			{Name: "name", Type: "STRING", Description: "name :: STRING"},
			{Name: "address", Type: "STRING", Description: "address :: STRING"},
			{Name: "mode-constraint", Type: "STRING", Description: "The instance mode constraint of the server."},
			{Name: "port-name", Type: "STRING", Description: "The name of the checked port."},
			{Name: "port-address", Type: "STRING", Description: "The address of the checked port."},
			{Name: "result", Type: "STRING", Description: "Whether the check was successful or not."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.checkConnectivity"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.protocols",
		Description: "Overview of installed protocols",
		Outs: []ProcOut{
			{Name: "orientation", Type: "STRING", Description: "Direction of the protocol (inbound or outbound)."},
			{Name: "remoteAddress", Type: "STRING", Description: "The socket address this protocol is available on."},
			{Name: "applicationProtocol", Type: "STRING", Description: "The name of the protocol."},
			{Name: "applicationProtocolVersion", Type: "INTEGER", Description: "The version of the protocol."},
			{Name: "modifierProtocols", Type: "STRING", Description: "Installed modifier protocols, for example, compression."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.protocols"),
	})
	pauseSecondary := Procedure{
		Name:        "dbms.cluster.secondaryReplicationDisable",
		Description: "The toggle can pause or resume the secondary replication process.",
		Args: []ProcParam{
			{Name: "databaseName", Type: "STRING", Description: "The name of the database to toggle the secondary replication process for."},
			{Name: "pause", Type: "BOOLEAN", Description: "Whether or not to enable/disable the secondary replication process."},
		},
		Outs: []ProcOut{{Name: "state", Type: "STRING", Description: "The current state of the secondary replication process."}},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.secondaryReplicationDisable"),
	}
	storeUnlocked(&pauseSecondary)
	pauseReadReplica := pauseSecondary
	pauseReadReplica.Name = "dbms.cluster.readReplicaToggle"
	pauseReadReplica.Description = "The toggle can pause or resume read replica (deprecated in favor of dbms.cluster.secondaryReplicationDisable)"
	pauseReadReplica.IsDeprecated = true
	pauseReadReplica.Options = map[string]any{"deprecated": true}
	pauseReadReplica.DeprecatedBy = "dbms.cluster.secondaryReplicationDisable"
	pauseReadReplica.Fn = serverProcedure(pauseReadReplica.Name)
	storeUnlocked(&pauseReadReplica)
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.statusCheck",
		Description: "Performs a rafted status check.",
		Args: []ProcParam{
			{Name: "databases", Type: "LIST<STRING>", Description: "Databases for which the status check should run. Providing an empty list runs the status check for all clustered databases on that server, i.e. it does not run on singles or secondaries."},
			{Name: "timeoutMilliseconds", Type: "INTEGER", Optional: true, Default: nil, Description: "Specifies the maximum wait time for replication before marking it unsuccessful. Default value is 1000 milliseconds."},
		},
		Outs: []ProcOut{
			{Name: "database", Type: "STRING", Description: "The database for which a status check entry was replicated."},
			{Name: "serverId", Type: "STRING", Description: "The UUID of the server, which did or did not participate in a successful replication of the status check entry."},
			{Name: "serverName", Type: "STRING", Description: "The friendly name of the server, or its UUID if no name is set."},
			{Name: "address", Type: "STRING", Description: "The address of the Bolt port for the server."},
			{Name: "replicationSuccessful", Type: "BOOLEAN", Description: "Indicates if the server (on which the procedure is run) can replicate a transaction."},
			{Name: "memberStatus", Type: "STRING", Description: "The status of each primary member."},
			{Name: "recognisedLeader", Type: "STRING", Description: "The server id of the perceived leader of each primary member."},
			{Name: "recognisedLeaderTerm", Type: "INTEGER", Description: "The term of the perceived leader of each primary member. If the members report different leaders, the one with the highest term should be trusted."},
			{Name: "requester", Type: "BOOLEAN", Description: "Whether a server is the requester or not."},
			{Name: "error", Type: "STRING", Description: "Contains any error message if present. An example of an error is that one or more of the requested databases do not exist on the requester."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.statusCheck"),
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.cluster.uncordonServer",
		Description:   "Removes a server cordon and returns it to the enabled state. Deprecated in Cypher 5.23 and removed in Cypher 25; use ENABLE SERVER.",
		Args:          []ProcParam{{Name: "server", Type: "STRING", Description: "Name or ID of the server to uncordon."}},
		Mode:          TxWrite,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn:            serverProcedure("dbms.cluster.uncordonServer"),
	})
	storeUnlocked(&Procedure{
		Name:          "dbms.cluster.setAutomaticallyEnableFreeServers",
		Description:   "Sets whether newly discovered free servers are automatically enabled.",
		Args:          []ProcParam{{Name: "autoEnable", Type: "BOOLEAN", Description: "Whether or not to automatically enable free servers."}},
		Mode:          TxWrite,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn:            serverProcedure("dbms.cluster.setAutomaticallyEnableFreeServers"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.deallocateDatabaseFromServer",
		Description: "Moves one database placement away from a server without deallocating the server itself.",
		Args: []ProcParam{
			{Name: "server", Type: "STRING", Description: "The id of the server to deallocate from."},
			{Name: "database", Type: "STRING", Description: "The name of the database to deallocate."},
			{Name: "dryrun", Type: "BOOLEAN", Optional: true, Default: false, Description: "Set to `true` to dry run the procedure."},
		},
		Outs: serverPlacementProcedureOutputs(),
		Mode: TxWrite, WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.deallocateDatabaseFromServer"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.deallocateNumberOfDatabases",
		Description: "Deallocates up to a specified number of user databases from one server without deallocating the server.",
		Args: []ProcParam{
			{Name: "server", Type: "STRING", Description: "The id of the server to deallocate from."},
			{Name: "number", Type: "INTEGER", Description: "The number of databases to deallocate."},
			{Name: "dryrun", Type: "BOOLEAN", Optional: true, Default: false, Description: "Set to `true` to dry run the procedure."},
		},
		Outs: serverPlacementProcedureOutputs(),
		Mode: TxWrite, WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.deallocateNumberOfDatabases"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.reallocateNumberOfDatabases",
		Description: "Reallocates up to a specified number of user databases across eligible servers.",
		Args: []ProcParam{
			{Name: "number", Type: "INTEGER", Description: "The number of databases to reallocate."},
			{Name: "dryrun", Type: "BOOLEAN", Optional: true, Default: false, Description: "Set to `true` to dry run the procedure."},
		},
		Outs: serverPlacementProcedureOutputs(),
		Mode: TxWrite, WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.reallocateNumberOfDatabases"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.reallocateDatabase",
		Description: "Reallocates a specific database to an eligible server.",
		Args: []ProcParam{
			{Name: "database", Type: "STRING", Description: "The name of the database to reallocate."},
			{Name: "dryrun", Type: "BOOLEAN", Optional: true, Default: false, Description: "Set to `true` to dry run the procedure."},
		},
		Outs: serverPlacementProcedureOutputs(),
		Mode: TxWrite, WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.reallocateDatabase"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.cluster.deallocateDatabaseFromServers",
		Description: "Moves one database placement away from selected servers without deallocating those servers.",
		Args: []ProcParam{
			{Name: "servers", Type: "LIST<STRING>", Description: "The ids of the servers to deallocate from."},
			{Name: "database", Type: "STRING", Description: "The id of the database to deallocate."},
			{Name: "dryrun", Type: "BOOLEAN", Optional: true, Default: false, Description: "Set to `true` to dry run the procedure."},
		},
		Outs: serverPlacementProcedureOutputs(),
		Mode: TxWrite, WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.cluster.deallocateDatabaseFromServers"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.quarantineDatabase",
		Description: "Place a database into quarantine or remove it from it.",
		Args: []ProcParam{
			{Name: "databaseName", Type: "STRING", Description: "The name of the database to set the quarantine status of."},
			{Name: "setStatus", Type: "BOOLEAN", Description: "Whether or not to quarantine the database."},
			{Name: "reason", Type: "STRING", Optional: true, HasDefault: true, Default: "No reason given", Description: "The reason to quarantine the database."},
		},
		Outs: []ProcOut{
			{Name: "databaseName", Type: "STRING", Description: "The name of the database."},
			{Name: "quarantined", Type: "BOOLEAN", Description: "Whether or not the database is quarantined."},
			{Name: "result", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		Mode: TxWrite, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		IsDeprecated: true, DeprecatedBy: "dbms.unquarantineDatabase",
		Fn: serverProcedure("dbms.quarantineDatabase"),
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.unquarantineDatabase",
		Description: "Lift quarantine from a database on a given server.",
		Args: []ProcParam{
			{Name: "server", Type: "STRING", Description: "The identifier of the server where the quarantine for database will be lifted."},
			{Name: "databaseName", Type: "STRING", Description: "The name of the database for the quarantine will be lifted."},
			{Name: "operation", Type: "STRING", Optional: true, HasDefault: true, Default: "keepStateKeepStore", Description: "Optional operation to apply while lifting the quarantine."},
		},
		Mode: TxWrite, DisplayMode: "DBMS", WorksOnSystem: true, Admin: true, BuiltIn: true,
		Fn: serverProcedure("dbms.unquarantineDatabase"),
	})
	storeUnlocked(&Procedure{
		Name:          "db.ping",
		Description:   "This procedure can be used by client side tooling to test whether they are correctly connected to a database. The procedure is available in all databases and always returns true. A faulty connection can be detected by not being able to call this procedure.",
		Outs:          []ProcOut{{Name: "success", Type: "BOOLEAN", Description: "Whether or not the connection call to the database has been successful."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{true}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.showCurrentUser",
		Description: "Show the current user.",
		Outs: []ProcOut{
			{Name: "username", Type: "STRING", Description: "The name of the current user."},
			{Name: "roles", Type: "LIST<STRING>", Description: "The roles assigned to the current user."},
			{Name: "flags", Type: "LIST<STRING>", Description: "The flags set on the current user."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(tx *Tx, _ []any) ([][]any, error) { return [][]any{currentUserProcedureRow(tx)}, nil },
	})
	storeUnlocked(&Procedure{
		Name:        "db.info",
		Description: "Provides information regarding the database.",
		Outs: []ProcOut{
			{Name: "id", Type: "STRING", Description: "The id of the database."},
			{Name: "name", Type: "STRING", Description: "The name of the database."},
			{Name: "creationDate", Type: "STRING", Description: "The creation date of the database, formatted according to the ISO-8601 Standard."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			return [][]any{{databaseContextValue(tx, "id", DefaultDatabaseName), databaseContextValue(tx, "name", DefaultDatabaseName), databaseContextValue(tx, "creationDate", "")}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.info",
		Description: "Provides information regarding the DBMS.",
		Outs: []ProcOut{
			{Name: "id", Type: "STRING", Description: "The id of the DBMS."},
			{Name: "name", Type: "STRING", Description: "The name of the DBMS."},
			{Name: "creationDate", Type: "STRING", Description: "The creation date of the DBMS."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			id := databaseContextValue(tx, "id", DefaultDatabaseName)
			return [][]any{{"dbms-" + id, "system", databaseContextValue(tx, "creationDate", "")}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.listCapabilities",
		Description: "List capabilities.",
		Outs: []ProcOut{
			{Name: "name", Type: "STRING", Description: `The full name of the capability (e.g. "dbms.instance.version").`},
			{Name: "description", Type: "STRING", Description: `The capability description (e.g. "Neo4j version this instance is running").`},
			{Name: "value", Type: "ANY", Description: `The capability object if it is present in the system (e.g. "5.20.0").`},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.listConfig",
		Description: "List the currently active configuration settings of Neo4j.",
		Args:        []ProcParam{{Name: "searchString", Type: "STRING", Optional: true, Default: "", HasDefault: true, Description: "A string that filters on the name of config settings."}},
		Outs: []ProcOut{
			{Name: "name", Type: "STRING", Description: "The name of the setting."},
			{Name: "description", Type: "STRING", Description: "The description of the setting."},
			{Name: "value", Type: "STRING", Description: "The set value of the setting."},
			{Name: "dynamic", Type: "BOOLEAN", Description: "If the setting can be set dynamically or not."},
			{Name: "defaultValue", Type: "STRING", Description: "The default value of the setting."},
			{Name: "startupValue", Type: "STRING", Description: "The value of the setting when the database started."},
			{Name: "explicitlySet", Type: "BOOLEAN", Description: "Whether or not the setting was explicitly set."},
			{Name: "validValues", Type: "STRING", Description: "A description of the valid values."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			search := ""
			if len(args) > 0 && args[0] != nil {
				var ok bool
				search, ok = args[0].(string)
				if !ok {
					return nil, fmt.Errorf("dbms.listConfig: searchString must be a string")
				}
			}
			return listedSettings(search), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.listPools",
		Description: "List the Go process heap pool visible to the user; memory cannot be attributed to an individual database and native allocations are not measurable.",
		Outs: []ProcOut{
			{Name: "pool", Type: "STRING", Description: "The name of the memory pool."},
			{Name: "databaseName", Type: "STRING", Description: "The name of the database."},
			{Name: "heapMemoryUsed", Type: "STRING", Description: "The amount of heap memory used."},
			{Name: "heapMemoryUsedBytes", Type: "STRING", Description: "The amount of heap memory used in bytes."},
			{Name: "nativeMemoryUsed", Type: "STRING", Description: "The amount of native memory used."},
			{Name: "nativeMemoryUsedBytes", Type: "STRING", Description: "The amount of native memory used in bytes."},
			{Name: "freeMemory", Type: "STRING", Description: "The amount of free memory."},
			{Name: "freeMemoryBytes", Type: "STRING", Description: "The amount of free memory in bytes."},
			{Name: "totalPoolMemory", Type: "STRING", Description: "The total pool memory."},
			{Name: "totalPoolMemoryBytes", Type: "STRING", Description: "The total pool memory in bytes."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			pools := [][]any{localRuntimeMemoryPool()}
			if debuggerEnabled() {
				pools = append(pools, debuggerMemoryPool())
			}
			return pools, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.listConnections",
		Description: "List all accepted network connections at this instance that are visible to the user.",
		Outs: []ProcOut{
			{Name: "connectionId", Type: "STRING", Description: "The id of the connection."},
			{Name: "connectTime", Type: "STRING", Description: "The time the connection was established, formatted according to the ISO-8601 Standard."},
			{Name: "connector", Type: "STRING", Description: "The protocol of the connector."},
			{Name: "username", Type: "STRING", Description: "The username of the connected user."},
			{Name: "userAgent", Type: "STRING", Description: "The active agent."},
			{Name: "serverAddress", Type: "STRING", Description: "The address of the connected server."},
			{Name: "clientAddress", Type: "STRING", Description: "The address of the connected client."},
		},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			if raw, ok := tx.ContextValue("__gql.connections"); ok {
				if values, ok := raw.([]map[string]any); ok {
					rows := make([][]any, 0, len(values))
					for _, value := range values {
						rows = append(rows, []any{value["connectionId"], value["connectTime"], value["connector"], value["username"], value["userAgent"], value["serverAddress"], value["clientAddress"]})
					}
					sort.Slice(rows, func(i, j int) bool { return rows[i][0].(string) < rows[j][0].(string) })
					return rows, nil
				}
			}
			raw, ok := tx.ContextValue("__gql.connection")
			if !ok {
				return nil, nil
			}
			values, ok := raw.(map[string]any)
			if !ok {
				return nil, nil
			}
			return [][]any{{values["connectionId"], values["connectTime"], values["connector"], values["username"], values["userAgent"], values["serverAddress"], values["clientAddress"]}}, nil
		},
	})
	storeUnlocked(dbmsListTransactionsProcedure())
	for _, name := range []string{"dbms.killTransaction", "dbms.killTransactions", "dbms.killQuery", "dbms.killQueries"} {
		storeUnlocked(dbmsKillTransactionsProcedure(name))
	}
	storeUnlocked(dbmsKillConnectionsProcedure(false))
	storeUnlocked(dbmsKillConnectionsProcedure(true))
	storeUnlocked(&Procedure{
		Name:        "db.stats.retrieve",
		Description: "Retrieve statistical data about the current database. Valid sections are 'GRAPH COUNTS', 'TOKENS', 'QUERIES', 'META'",
		Args: []ProcParam{
			{Name: "section", Type: "STRING", Description: "A section of stats to retrieve: ('GRAPH COUNTS', 'TOKENS', 'QUERIES', 'META')."},
			{Name: "config", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "{maxInvocations = 100 :: INTEGER}"},
		},
		Outs: []ProcOut{
			{Name: "section", Type: "STRING", Description: "The section retrieved."},
			{Name: "data", Type: "MAP", Description: "Data pertaining to the retrieved statistics."},
		},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			section, err := statsSection(args[0], "db.stats.retrieve")
			if err != nil {
				return nil, err
			}
			var data map[string]any
			switch section {
			case "GRAPH COUNTS":
				data = statsGraphCounts(tx)
			case "TOKENS":
				data = statsTokens(tx)
			case "META":
				data = statsMeta(tx, nil)
			case "QUERIES":
				limit, err := statsOption(args, "maxInvocations", 100, "db.stats.retrieve")
				if err != nil {
					return nil, err
				}
				return tx.queryStatistics().rows(limit, nil), nil
			}
			return [][]any{{section, data}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.stats.status",
		Description: "Retrieve the status of all available collector daemons, for this database.",
		Outs: []ProcOut{
			{Name: "section", Type: "STRING", Description: `String with the message "QUERIES".`},
			{Name: "status", Type: "STRING", Description: `The status of the QueryCollector: "idle" or "collecting".`},
			{Name: "data", Type: "MAP", Description: "data :: MAP"},
		},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			status := "idle"
			if tx.queryStatistics().Collecting() {
				status = "collecting"
			}
			return [][]any{{"QUERIES", status, map[string]any{}}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.stats.retrieveAllAnonymized",
		Description: "Retrieve all available statistical data about the current database, in an anonymized form.",
		Args: []ProcParam{
			{Name: "graphToken", Type: "STRING", Description: "The name of the graph token."},
			{Name: "config", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "{maxInvocations = 100 :: INTEGER}"},
		},
		Outs: []ProcOut{
			{Name: "section", Type: "STRING", Description: "The section retrieved."},
			{Name: "data", Type: "MAP", Description: "Data pertaining to the retrieved statistics."},
		},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			token, _ := args[0].(string)
			if token == "" {
				return nil, &IndexError{invalidArgumentsCode, "Graph token must be a non-empty string", gqlstatus.New("52N37", "db.stats.retrieveAllAnonymized")}
			}
			limit, err := statsOption(args, "maxInvocations", 100, "db.stats.retrieveAllAnonymized")
			if err != nil {
				return nil, err
			}
			names := newAnonymizer(tx)
			return append([][]any{
				{"META", statsMeta(tx, token)},
				{"GRAPH COUNTS", names.graphCounts(statsGraphCounts(tx))},
			}, tx.queryStatistics().rows(limit, &names)...), nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.stats.collect",
		Description: "Start data collection of a given data section. Valid sections are 'QUERIES'",
		Args: []ProcParam{
			{Name: "section", Type: "STRING", Description: "The section to collect. The only available section is: 'QUERIES'."},
			{Name: "config", Type: "MAP", Optional: true, Default: map[string]any{}, HasDefault: true, Description: "{durationSeconds = -1 :: INTEGER}"},
		},
		Outs: []ProcOut{
			{Name: "section", Type: "STRING", Description: "The section collected."},
			{Name: "success", Type: "BOOLEAN", Description: "Whether the section was successfully collected."},
			{Name: "message", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			section, err := collectedStatsSection(args[0], "db.stats.collect")
			if err != nil {
				return nil, err
			}
			limit, err := statsOption(args, "durationSeconds", 0, "db.stats.collect")
			if err != nil {
				return nil, err
			}
			message := "Collection started."
			if !tx.queryStatistics().start(statsDuration(limit)) {
				message = "Collection is already ongoing."
			}
			return [][]any{{section, true, message}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.stats.stop",
		Description: "Stop data collection of a given data section. Valid sections are 'QUERIES'",
		Args:        []ProcParam{{Name: "section", Type: "STRING", Description: "The section to stop. The only available section is: 'QUERIES'."}},
		Outs: []ProcOut{
			{Name: "section", Type: "STRING", Description: "The stopped section."},
			{Name: "success", Type: "BOOLEAN", Description: "Whether the section was successfully stopped."},
			{Name: "message", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			section, err := collectedStatsSection(args[0], "db.stats.stop")
			if err != nil {
				return nil, err
			}
			if !tx.queryStatistics().stop() {
				return [][]any{{section, true, "Collector is idle, no collection ongoing."}}, nil
			}
			return [][]any{{section, true, "Collection stopped."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.stats.clear",
		Description: "Clear collected data of a given data section. Valid sections are 'QUERIES'",
		Args:        []ProcParam{{Name: "section", Type: "STRING", Description: "The section to clear. The only available section is: 'QUERIES'."}},
		Outs: []ProcOut{
			{Name: "section", Type: "STRING", Description: "The section cleared."},
			{Name: "success", Type: "BOOLEAN", Description: "Whether the section was successfully cleared."},
			{Name: "message", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			section, err := collectedStatsSection(args[0], "db.stats.clear")
			if err != nil {
				return nil, err
			}
			if !tx.queryStatistics().clear() {
				return [][]any{{section, false, "Collected data cannot be cleared while collecting."}}, nil
			}
			return [][]any{{section, true, "Data cleared."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "dbms.queryJmx",
		Description: "Query JMX management data by domain and name. For instance, use `*:*` to find all JMX beans.",
		Args:        []ProcParam{{Name: "query", Type: "STRING", Description: `A query for MBeans on this MBeanServer (e.g. '*:*,name=*neo4j*' for all metrics in neo4j database).`}},
		Outs: []ProcOut{
			{Name: "name", Type: "STRING", Description: "The name of the metric."},
			{Name: "description", Type: "STRING", Description: "The description of the metric."},
			{Name: "attributes", Type: "MAP", Description: "A collection with the attributes (values) of that metric."},
		},
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			if len(args) == 0 || args[0] == nil {
				return nil, fmt.Errorf("dbms.queryJmx: query must be a non-empty JMX object-name pattern")
			}
			query, ok := args[0].(string)
			if !ok || strings.TrimSpace(query) == "" || !strings.Contains(query, ":") {
				return nil, fmt.Errorf("dbms.queryJmx: invalid JMX name pattern %q", args[0])
			}
			// gql has no JVM management runtime. Valid but unknown domains
			// therefore have the same observable result as Neo4j: no rows.
			return nil, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.clearQueryCaches",
		Description:   "Clears all query caches.",
		Outs:          []ProcOut{{Name: "value", Type: "STRING", Description: "Information about the number of cleared query caches."}},
		Mode:          TxReadOnly,
		DisplayMode:   "DBMS",
		WorksOnSystem: true,
		Admin:         true,
		BuiltIn:       true,
		Fn: func(_ *Tx, _ []any) ([][]any, error) {
			return [][]any{{"Query caches successfully cleared of 0 queries."}}, nil
		},
	})
	storeUnlocked(&Procedure{
		Name:        "db.awaitIndex",
		Description: "Wait for an index to come online (for example: CALL db.awaitIndex(\"MyIndex\", 300)).",
		Args: []ProcParam{
			{Name: "indexName", Type: "STRING", Description: "The name of the awaited index."},
			{Name: "timeOutSeconds", Type: "INTEGER", Optional: true, Default: int64(300), HasDefault: true, Description: "The maximum time to wait in seconds."},
		},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			return nil, findIndex(tx, args[0], "db.awaitIndexByName")
		},
	})
	storeUnlocked(&Procedure{
		Name:          "db.awaitIndexes",
		Description:   "Wait for all indexes to come online (for example: CALL db.awaitIndexes(300)).",
		Args:          []ProcParam{{Name: "timeOutSeconds", Type: "INTEGER", Optional: true, Default: int64(300), HasDefault: true, Description: "The maximum time to wait in seconds."}},
		Mode:          TxReadOnly,
		WorksOnSystem: true,
		BuiltIn:       true,
		Fn:            func(_ *Tx, _ []any) ([][]any, error) { return nil, nil },
	})
}

// registerStandaloneSchedulerProceduresLocked exposes the scheduler
// introspection surface without pretending that the standalone runtime runs
// Neo4j's asynchronous server jobs. This process currently schedules no
// background jobs, so the three read-only catalog procedures correctly return
// no rows. Keeping the signatures lets clients discover and call the same
// introspection API while the single-file runtime remains free of a fabricated
// cluster/server scheduler.
func registerStandaloneSchedulerProceduresLocked() {
	for _, procedure := range []*Procedure{
		{
			Name:        "dbms.scheduler.groups",
			Description: "Lists scheduler groups with their configured worker counts.",
			Outs: []ProcOut{
				{Name: "group", Type: "STRING", Description: "The name of the job group."},
				{Name: "threads", Type: "INTEGER", Description: "The number of active threads in that job group."},
			},
		},
		{
			Name:        "dbms.scheduler.jobs",
			Description: "Lists scheduled background jobs for the current runtime.",
			Outs: []ProcOut{
				{Name: "jobId", Type: "STRING", Description: "The id of the job."},
				{Name: "group", Type: "STRING", Description: "The category of the job."},
				{Name: "submitted", Type: "STRING", Description: "The submission time of the job."},
				{Name: "database", Type: "STRING", Description: "The name of the database the job is in."},
				{Name: "submitter", Type: "STRING", Description: "The creator of the job."},
				{Name: "description", Type: "STRING", Description: "Information about the job."},
				{Name: "type", Type: "STRING", Description: "The interval of the job."},
				{Name: "scheduledAt", Type: "STRING", Description: "The start time of the job."},
				{Name: "period", Type: "STRING", Description: "The interval for jobs run periodically."},
				{Name: "state", Type: "STRING", Description: "The state of the job: ('EXECUTING', 'SCHEDULED')."},
				{Name: "currentStateDescription", Type: "STRING", Description: "A description of the job state."},
			},
		},
		{
			Name:        "dbms.scheduler.failedJobs",
			Description: "Lists failed background jobs for the current runtime.",
			Outs: []ProcOut{
				{Name: "jobId", Type: "STRING", Description: "The id of the failed job."},
				{Name: "group", Type: "STRING", Description: "The category of the failed job."},
				{Name: "database", Type: "STRING", Description: "The name of the database the job failed in."},
				{Name: "submitter", Type: "STRING", Description: "The creator of the failed job."},
				{Name: "description", Type: "STRING", Description: "Information about the failed job."},
				{Name: "type", Type: "STRING", Description: "The interval of the failed job."},
				{Name: "submitted", Type: "STRING", Description: "The submission time of the failed job."},
				{Name: "executionStart", Type: "STRING", Description: "The start time of the failed job."},
				{Name: "failureTime", Type: "STRING", Description: "The failure time of the failed job."},
				{Name: "failureDescription", Type: "STRING", Description: "Information about the job failure."},
			},
		},
	} {
		procedure.Mode = TxReadOnly
		procedure.DisplayMode = "DBMS"
		procedure.WorksOnSystem = true
		procedure.Admin = true
		procedure.BuiltIn = true
		procedure.Fn = func(_ *Tx, _ []any) ([][]any, error) { return nil, nil }
		storeUnlocked(procedure)
	}
}

// dbmsListTransactionsProcedure is the deprecated, procedure-form equivalent
// of SHOW TRANSACTIONS. The Bolt server supplies a security-filtered snapshot;
// keeping the callback server-owned prevents this DBMS operation from becoming
// a way for embedded callers to enumerate unrelated process state.
func currentUserProcedureRow(tx *Tx) []any {
	principal, _ := tx.ContextValue("__gql.principal")
	username, _ := principal.(string)
	if username == "" {
		username = "neo4j"
	}
	var roles any
	showRoles, _ := tx.ContextValue("__gql.showCurrentUserRoles")
	if showRoles == true {
		if raw, ok := tx.ContextValue("__gql.roles"); ok {
			if names, ok := raw.([]string); ok {
				visible := make([]string, 0, len(names)+1)
				for _, name := range names {
					if !strings.EqualFold(name, "PUBLIC") {
						visible = append(visible, name)
					}
				}
				sort.Slice(visible, func(i, j int) bool { return strings.ToLower(visible[i]) < strings.ToLower(visible[j]) })
				visible = append(visible, "PUBLIC")
				roles = visible
			}
		}
	}
	return []any{username, roles, []any{}}
}

func dbmsListTransactionsProcedure() *Procedure {
	outs := []ProcOut{
		{Name: "transactionId", Type: "STRING"}, {Name: "username", Type: "STRING"},
		{Name: "metaData", Type: "MAP"}, {Name: "startTime", Type: "STRING"},
		{Name: "protocol", Type: "STRING"}, {Name: "clientAddress", Type: "STRING"},
		{Name: "requestUri", Type: "STRING"}, {Name: "currentQueryId", Type: "STRING"},
		{Name: "currentQuery", Type: "STRING"}, {Name: "activeLockCount", Type: "INTEGER"},
		{Name: "status", Type: "STRING"}, {Name: "resourceInformation", Type: "MAP"},
		{Name: "elapsedTimeMillis", Type: "INTEGER"}, {Name: "cpuTimeMillis", Type: "INTEGER"},
		{Name: "waitTimeMillis", Type: "INTEGER"}, {Name: "idleTimeMillis", Type: "INTEGER"},
		{Name: "allocatedBytes", Type: "INTEGER"}, {Name: "allocatedDirectBytes", Type: "INTEGER"},
		{Name: "pageHits", Type: "INTEGER"}, {Name: "pageFaults", Type: "INTEGER"},
		{Name: "connectionId", Type: "STRING"}, {Name: "initializationStackTrace", Type: "STRING"},
		{Name: "database", Type: "STRING"}, {Name: "estimatedUsedHeapMemory", Type: "INTEGER"},
	}
	return &Procedure{
		Name: "dbms.listTransactions", Description: "List active transactions (deprecated; use SHOW TRANSACTIONS).",
		Outs: outs, Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true,
		BuiltIn: true, IsDeprecated: true, DeprecatedBy: "SHOW TRANSACTIONS",
		Options: map[string]any{"deprecated": true},
		Fn: func(tx *Tx, _ []any) ([][]any, error) {
			value, exists := tx.ContextValue("__gql.listTransactions")
			list, ok := value.(func() ([][]any, error))
			if !exists || !ok || list == nil {
				return nil, fmt.Errorf("dbms.listTransactions requires a live Bolt server context")
			}
			return list()
		},
	}
}

func dbmsKillTransactionsProcedure(name string) *Procedure {
	argument, argumentType := "transactionId", "STRING"
	idOutput := "transactionId"
	if strings.Contains(strings.ToLower(name), "quer") {
		idOutput = "queryId"
	}
	if strings.HasSuffix(strings.ToLower(name), "transactions") || strings.HasSuffix(strings.ToLower(name), "queries") {
		argument, argumentType = "transactionIds", "LIST<STRING>"
	}
	return &Procedure{
		Name: name, Description: "Terminate the transaction or query with the given id (deprecated; use TERMINATE TRANSACTIONS).",
		Args: []ProcParam{{Name: argument, Type: argumentType}},
		Outs: []ProcOut{{Name: idOutput, Type: "STRING"}, {Name: "username", Type: "STRING"}, {Name: "message", Type: "STRING"}},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, BuiltIn: true,
		IsDeprecated: true, DeprecatedBy: "TERMINATE TRANSACTIONS", Options: map[string]any{"deprecated": true},
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			var ids []string
			if argumentType == "STRING" {
				id, ok := args[0].(string)
				if !ok {
					return nil, fmt.Errorf("%s transactionId must be a string", name)
				}
				ids = []string{id}
			} else {
				values, ok := args[0].([]any)
				if !ok {
					return nil, fmt.Errorf("%s transactionIds must be a list of strings", name)
				}
				ids = make([]string, len(values))
				for index, value := range values {
					id, ok := value.(string)
					if !ok {
						return nil, fmt.Errorf("%s transactionIds must contain only strings", name)
					}
					ids[index] = id
				}
			}
			callbackValue, exists := tx.ContextValue("__gql.killTransactions")
			callback, ok := callbackValue.(func([]string, string) ([][]any, error))
			if !exists || !ok || callback == nil {
				return nil, fmt.Errorf("%s requires a live Bolt server context", name)
			}
			kind := "transaction"
			if strings.Contains(strings.ToLower(name), "quer") {
				kind = "query"
			}
			return callback(ids, kind)
		},
	}
}

func dbmsKillConnectionsProcedure(single bool) *Procedure {
	name, argument, argumentType, description := "dbms.killConnections", "ids", "LIST<STRING>", "Kill all network connections with the given connection ids."
	if single {
		name, argument, argumentType, description = "dbms.killConnection", "id", "STRING", "Kill network connection with the given connection id."
	}
	return &Procedure{
		Name: name, Description: description,
		Args: []ProcParam{{Name: argument, Type: argumentType, Description: map[bool]string{true: "The id of the connection to kill.", false: "The ids of the connections to kill."}[single]}},
		Outs: []ProcOut{
			{Name: "connectionId", Type: "STRING", Description: "The id of the connection killed."},
			{Name: "username", Type: "STRING", Description: "The username of the user of the killed connection."},
			{Name: "message", Type: "STRING", Description: "Details about the outcome of the procedure."},
		},
		Mode: TxReadOnly, DisplayMode: "DBMS", WorksOnSystem: true, BuiltIn: true,
		Fn: func(tx *Tx, args []any) ([][]any, error) {
			var ids []string
			if single {
				id, ok := args[0].(string)
				if !ok {
					return nil, fmt.Errorf("%s id must be a string", name)
				}
				ids = []string{id}
			} else {
				values, ok := args[0].([]any)
				if !ok {
					return nil, fmt.Errorf("%s ids must be a list of strings", name)
				}
				ids = make([]string, len(values))
				for index, value := range values {
					id, ok := value.(string)
					if !ok {
						return nil, fmt.Errorf("%s ids must contain only strings", name)
					}
					ids[index] = id
				}
			}
			callbackValue, ok := tx.ContextValue("__gql.killConnections")
			callback, valid := callbackValue.(func([]string) ([][]any, error))
			if !ok || !valid || callback == nil {
				return nil, fmt.Errorf("%s requires a live Bolt server context", name)
			}
			return callback(ids)
		},
	}
}
