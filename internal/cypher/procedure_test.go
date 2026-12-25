package cypher

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestCallOutputsForCatalogProcedures(t *testing.T) {
	tests := map[string][]string{
		"db.labels":            {"label"},
		"db.relationshipTypes": {"relationshipType"},
		"db.propertyKeys":      {"propertyKey"},
		"test.unknown":         nil,
	}
	for proc, want := range tests {
		got := callOutputs(proc)
		if len(got) != len(want) {
			t.Fatalf("callOutputs(%q) = %v, want %v", proc, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("callOutputs(%q) = %v, want %v", proc, got, want)
			}
		}
	}
}

func TestCurrentUserProcedureRoleProjectionModes(t *testing.T) {
	tests := []struct {
		name   string
		params Params
		want   []any
	}{
		{name: "community default", params: Params{"__gql.principal": "alice", "__gql.roles": []string{"reader"}}, want: []any{"alice", nil, []any{}}},
		{name: "enterprise manager roles", params: Params{"__gql.principal": "alice", "__gql.roles": []string{"reader", "admin", "PUBLIC"}, "__gql.showCurrentUserRoles": true}, want: []any{"alice", []string{"admin", "reader", "PUBLIC"}, []any{}}},
		{name: "enterprise without role context", params: Params{"__gql.showCurrentUserRoles": true}, want: []any{"neo4j", nil, []any{}}},
		{name: "enterprise malformed roles context", params: Params{"__gql.principal": "alice", "__gql.roles": "admin", "__gql.showCurrentUserRoles": true}, want: []any{"alice", nil, []any{}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := currentUserProcedureRow(newTx(graph.New(), TxReadOnly, test.params)); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("currentUserProcedureRow() = %#v, want %#v", got, test.want)
			}
		})
	}
}

func TestVectorQueryProceduresExposeDeprecationMetadata(t *testing.T) {
	for _, name := range []string{"db.index.vector.queryNodes", "db.index.vector.queryRelationships"} {
		deprecated, replacement, ok := ProcedureDeprecation(name)
		if !ok || !deprecated || replacement != "SEARCH" {
			t.Errorf("ProcedureDeprecation(%q) = %v, %q, %v; want true, SEARCH, true", name, deprecated, replacement, ok)
		}
		options, ok := ProcedureOptions(name)
		if !ok || options["deprecated"] != true {
			t.Errorf("ProcedureOptions(%q) = %#v, %v; want deprecated=true", name, options, ok)
		}
	}
}

func TestProcedureMetadataAccessorsReflectLiveRegistry(t *testing.T) {
	const name = "test.metadataAccessors"
	previous, hadPrevious := lookupProcedure(name)
	t.Cleanup(func() {
		procMu.Lock()
		defer procMu.Unlock()
		if hadPrevious {
			storeProcedure(previous)
		} else {
			delete(procs, name)
		}
	})
	executionRoles := []string{"reader"}
	boostedRoles := []string{"admin"}
	RegisterFn(&Procedure{
		Name: name, Mode: TxReadOnly, WritesSecrets: true,
		RolesExecution: executionRoles, RolesBoostedExecution: boostedRoles,
		Fn: func(*Tx, []any) ([][]any, error) { return nil, nil },
	})
	executionRoles[0] = "mutated"
	boostedRoles[0] = "mutated"

	execution, boosted, ok := ProcedureExecutionRoles(name)
	if !ok || !reflect.DeepEqual(execution, []string{"reader"}) || !reflect.DeepEqual(boosted, []string{"admin"}) {
		t.Fatalf("ProcedureExecutionRoles = %v, %v, %v", execution, boosted, ok)
	}
	if !ProcedureIsReadOnly(name) || !ProcedureWritesSecrets(name) || ProcedureIsBuiltIn(name) {
		t.Fatalf("registered extension metadata: readOnly=%v writesSecrets=%v builtIn=%v", ProcedureIsReadOnly(name), ProcedureWritesSecrets(name), ProcedureIsBuiltIn(name))
	}
	if !ProcedureIsBuiltIn("db.labels") || !ProcedureIsReadOnly("db.labels") || ProcedureWritesSecrets("db.labels") {
		t.Fatal("built-in procedure metadata does not match the registry")
	}
	if _, _, ok := ProcedureExecutionRoles("test.missing"); ok || ProcedureIsBuiltIn("test.missing") || ProcedureIsReadOnly("test.missing") || ProcedureWritesSecrets("test.missing") {
		t.Fatal("unknown procedure unexpectedly has registered metadata")
	}
}

func TestKillConnectionsProcedureValidatesInputsAndUsesServerCallback(t *testing.T) {
	callback := func(ids []string) ([][]any, error) {
		rows := make([][]any, len(ids))
		for index, id := range ids {
			rows[index] = []any{id, "alice", "terminated"}
		}
		return rows, nil
	}
	ctx := Params{"__gql.killConnections": callback}
	for _, tc := range []struct {
		procedure *Procedure
		args      []any
		want      []string
	}{
		{procedure: dbmsKillConnectionsProcedure(true), args: []any{"conn-1"}, want: []string{"conn-1"}},
		{procedure: dbmsKillConnectionsProcedure(false), args: []any{[]any{"conn-1", "conn-2"}}, want: []string{"conn-1", "conn-2"}},
	} {
		rows, err := tc.procedure.Fn(&Tx{params: ctx}, tc.args)
		if err != nil || len(rows) != len(tc.want) {
			t.Fatalf("%s(%#v) = %#v, %v", tc.procedure.Name, tc.args, rows, err)
		}
		for index, id := range tc.want {
			if rows[index][0] != id {
				t.Errorf("%s row %d = %#v, want connection %q", tc.procedure.Name, index, rows[index], id)
			}
		}
	}
	for _, tc := range []struct {
		procedure *Procedure
		args      []any
		message   string
	}{
		{procedure: dbmsKillConnectionsProcedure(true), args: []any{int64(1)}, message: "id must be a string"},
		{procedure: dbmsKillConnectionsProcedure(false), args: []any{"conn-1"}, message: "ids must be a list"},
		{procedure: dbmsKillConnectionsProcedure(false), args: []any{[]any{"conn-1", 2}}, message: "only strings"},
	} {
		if _, err := tc.procedure.Fn(&Tx{params: ctx}, tc.args); err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("%s(%#v) error = %v, want %q", tc.procedure.Name, tc.args, err, tc.message)
		}
	}
	for _, tc := range []struct {
		procedure *Procedure
		args      []any
	}{
		{procedure: dbmsKillConnectionsProcedure(true), args: []any{"conn-1"}},
		{procedure: dbmsKillConnectionsProcedure(false), args: []any{[]any{"conn-1"}}},
	} {
		if _, err := tc.procedure.Fn(&Tx{}, tc.args); err == nil || !strings.Contains(err.Error(), "live Bolt server context") {
			t.Errorf("%s without server context error = %v", tc.procedure.Name, err)
		}
	}
}

func TestValidConfigByteSizeAcceptsDocumentedUnits(t *testing.T) {
	for _, value := range []string{"0B", "1 B", "1KiB", "1MiB", "1GiB", "1TiB", "1KB", "1MB", "1GB", "1TB", "0.5 MiB"} {
		if !validConfigByteSize(value) {
			t.Errorf("validConfigByteSize(%q) = false", value)
		}
	}
	for _, value := range []string{"", "100", "-1MB", "not-a-size", "1PB", "MB", "1.2.3GB"} {
		if validConfigByteSize(value) {
			t.Errorf("validConfigByteSize(%q) = true", value)
		}
	}
}

func TestDynamicSubqueryRetryTimeoutConfiguration(t *testing.T) {
	const name = "dbms.cypher.transactions.default_subquery_retry_timeout"
	if err := setDBMSConfigValue(name, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setDBMSConfigValue(name, ""); err != nil {
			t.Errorf("reset dynamic retry timeout: %v", err)
		}
	})
	g := graph.New()
	if valid, message := checkConfigValue(name, "1.5"); !valid || message != "" {
		t.Fatalf("numeric-seconds config validation = %v, %q", valid, message)
	}
	if valid, _ := checkConfigValue(name, "-1"); valid {
		t.Fatal("negative retry timeout passed config validation")
	}
	if _, err := Exec(g, mustParse(t, `CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_retry_timeout', '250ms')`)); err != nil {
		t.Fatalf("set dynamic retry timeout: %v", err)
	}
	listed := run(t, g, `CALL dbms.listConfig('dbms.cypher.transactions.default_subquery_retry_timeout') YIELD name, value, dynamic, defaultValue, explicitlySet RETURN name, value, dynamic, defaultValue, explicitlySet`)
	want := [][]any{{name, "250ms", true, "30s", true}}
	if !reflect.DeepEqual(listed.Rows, want) {
		t.Fatalf("dbms.listConfig retry timeout = %#v, want %#v", listed.Rows, want)
	}
	settings := ConfigurationSettingsResult([]string{name})
	if settings.RowCount() != 1 || settings.Rows[0][1] != "250ms" || settings.Rows[0][2] != true || settings.Rows[0][3] != "30s" || settings.Rows[0][6] != true {
		t.Fatalf("SHOW SETTINGS retry timeout row = %#v", settings.Rows)
	}
	if _, err := Exec(g, mustParse(t, `CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_retry_timeout', 'tomorrow')`)); err == nil {
		t.Fatal("invalid dynamic retry timeout was accepted")
	}
	if _, err := Exec(g, mustParse(t, `CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_retry_timeout', '')`)); err != nil {
		t.Fatalf("reset dynamic retry timeout: %v", err)
	}
	reset := ConfigurationSettingsResult([]string{name})
	if reset.Rows[0][1] != "30s" || reset.Rows[0][6] != false {
		t.Fatalf("reset retry timeout settings row = %#v", reset.Rows[0])
	}
}

func TestDynamicSubqueryBatchStrategyConfiguration(t *testing.T) {
	const name = "dbms.cypher.transactions.default_subquery_batch_strategy"
	if err := setDBMSConfigValue(name, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setDBMSConfigValue(name, ""); err != nil {
			t.Errorf("reset dynamic batch strategy: %v", err)
		}
	})
	if valid, message := checkConfigValue(name, "AUTO"); !valid || message != "" {
		t.Fatalf("AUTO batch strategy validation = %v, %q", valid, message)
	}
	if valid, _ := checkConfigValue(name, "SERIAL"); valid {
		t.Fatal("unsupported batch strategy passed validation")
	}
	g := graph.New()
	if _, err := Exec(g, mustParse(t, `CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_batch_strategy', 'AUTO')`)); err != nil {
		t.Fatalf("set dynamic batch strategy: %v", err)
	}
	listed := run(t, g, `CALL dbms.listConfig('dbms.cypher.transactions.default_subquery_batch_strategy') YIELD name, value, dynamic, defaultValue, explicitlySet RETURN name, value, dynamic, defaultValue, explicitlySet`)
	want := [][]any{{name, "AUTO", true, "DEFAULT", true}}
	if !reflect.DeepEqual(listed.Rows, want) {
		t.Fatalf("dbms.listConfig batch strategy = %#v, want %#v", listed.Rows, want)
	}
	if _, err := Exec(g, mustParse(t, `CALL dbms.setConfigValue('dbms.cypher.transactions.default_subquery_batch_strategy', '')`)); err != nil {
		t.Fatalf("reset dynamic batch strategy: %v", err)
	}
	if got := defaultSubqueryBatchStrategy(); got != "NONE" {
		t.Fatalf("DEFAULT batch strategy resolves to %q, want current product default NONE", got)
	}
}

func TestCheckpointThroughputConfigurationIsNullableAndValidated(t *testing.T) {
	const name = "db.checkpoint.throughput.limit"
	if err := setDBMSConfigValue(name, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setDBMSConfigValue(name, ""); err != nil {
			t.Errorf("reset checkpoint throughput limit: %v", err)
		}
	})
	for _, value := range []string{"null", "8KiB", "8192B", "1MiB"} {
		if valid, message := checkConfigValue(name, value); !valid || message != "" {
			t.Errorf("checkConfigValue(%q) = %v, %q; want valid", value, valid, message)
		}
	}
	for _, value := range []string{"7KiB", "8191B", "-8KiB", "not-a-size"} {
		if valid, _ := checkConfigValue(name, value); valid {
			t.Errorf("checkConfigValue(%q) unexpectedly accepted a value below 8KiB or malformed", value)
		}
	}

	g := graph.New()
	listed := run(t, g, `CALL dbms.listConfig('db.checkpoint.throughput.limit') YIELD name, value, dynamic, defaultValue, startupValue, explicitlySet RETURN name, value, dynamic, defaultValue, startupValue, explicitlySet`)
	if want := [][]any{{name, nil, true, nil, nil, false}}; !reflect.DeepEqual(listed.Rows, want) {
		t.Fatalf("default throughput setting row = %#v, want %#v", listed.Rows, want)
	}
	checked := run(t, g, `CALL dbms.checkConfigValue('db.checkpoint.throughput.limit', null) YIELD valid, message RETURN valid, message`)
	if want := [][]any{{true, ""}}; !reflect.DeepEqual(checked.Rows, want) {
		t.Fatalf("check nullable throughput setting = %#v, want %#v", checked.Rows, want)
	}
	if err := setDBMSConfigValue(name, "8KiB"); err != nil {
		t.Fatalf("set checkpoint throughput limit: %v", err)
	}
	listed = run(t, g, `CALL dbms.listConfig('db.checkpoint.throughput.limit') YIELD name, value, dynamic, defaultValue, startupValue, explicitlySet RETURN name, value, dynamic, defaultValue, startupValue, explicitlySet`)
	if want := [][]any{{name, "8KiB", true, nil, nil, true}}; !reflect.DeepEqual(listed.Rows, want) {
		t.Fatalf("set throughput setting row = %#v, want %#v", listed.Rows, want)
	}
	settings := ConfigurationSettingsResult([]string{name})
	if settings.RowCount() != 1 || settings.Rows[0][1] != "8KiB" || settings.Rows[0][2] != true || settings.Rows[0][3] != nil || settings.Rows[0][5] != nil || settings.Rows[0][6] != true {
		t.Fatalf("SHOW SETTINGS throughput row = %#v", settings.Rows)
	}
	if err := setDBMSConfigValue(name, "null"); err != nil {
		t.Fatalf("restore null checkpoint throughput limit: %v", err)
	}
	reset := run(t, g, `CALL dbms.listConfig('db.checkpoint.throughput.limit') YIELD name, value, explicitlySet RETURN name, value, explicitlySet`)
	if want := [][]any{{name, nil, false}}; !reflect.DeepEqual(reset.Rows, want) {
		t.Fatalf("null throughput setting reset = %#v, want %#v", reset.Rows, want)
	}
}

func TestDynamicLockAcquisitionTimeoutConfiguration(t *testing.T) {
	const name = "db.lock.acquisition.timeout"
	if err := setDBMSConfigValue(name, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := setDBMSConfigValue(name, ""); err != nil {
			t.Errorf("reset dynamic lock timeout: %v", err)
		}
	})
	if valid, message := checkConfigValue(name, "25ms"); !valid || message != "" {
		t.Fatalf("lock timeout validation = %v, %q", valid, message)
	}
	if valid, _ := checkConfigValue(name, "-1s"); valid {
		t.Fatal("negative lock timeout passed config validation")
	}
	if got := LockAcquisitionTimeout(); got != 30*time.Second {
		t.Fatalf("default lock timeout = %s, want 30s", got)
	}
	if err := setDBMSConfigValue(name, "125ms"); err != nil {
		t.Fatal(err)
	}
	if got := LockAcquisitionTimeout(); got != 125*time.Millisecond {
		t.Fatalf("active lock timeout = %s, want 125ms", got)
	}
	g := graph.New()
	listed := run(t, g, `CALL dbms.listConfig('db.lock.acquisition.timeout') YIELD name, value, dynamic, defaultValue, explicitlySet RETURN name, value, dynamic, defaultValue, explicitlySet`)
	want := [][]any{{name, "125ms", true, "30s", true}}
	if !reflect.DeepEqual(listed.Rows, want) {
		t.Fatalf("listed lock timeout = %#v, want %#v", listed.Rows, want)
	}
	dbmsDynamicConfig.Lock()
	dbmsDynamicConfig.values[strings.ToLower(name)] = "not-a-duration"
	dbmsDynamicConfig.Unlock()
	if got := LockAcquisitionTimeout(); got != 30*time.Second {
		t.Fatalf("invalid active lock timeout fallback = %s, want 30s", got)
	}
}

func TestSafeForAuthorizationPreflightClassifiesSideEffects(t *testing.T) {
	const customName = "test.preflight.sideEffect"
	procMu.Lock()
	previous, hadPrevious := procs[customName]
	storeProcedure(&Procedure{
		Name:          customName,
		Mode:          TxWrite,
		PreflightSafe: true,
		Fn:            func(*Tx, []any) ([][]any, error) { return nil, nil },
	})
	procMu.Unlock()
	t.Cleanup(func() {
		procMu.Lock()
		if hadPrevious {
			procs[customName] = previous
		} else {
			delete(procs, customName)
		}
		procMu.Unlock()
	})

	tests := []struct {
		query string
		want  bool
	}{
		{`CALL db.labels() YIELD label RETURN label`, true},
		{`CALL { MATCH (n) RETURN n } RETURN n`, true},
		{`USE gql CALL db.labels() YIELD label RETURN label`, true},
		{`CALL db.createNode('Person', 'Alice')`, true},
		{`CALL db.create.setNodeVectorProperty(null, 'embedding', [])`, true},
		{`CALL db.create.setRelationshipVectorProperty(null, 'embedding', [])`, true},
		{`CALL test.preflight.sideEffect()`, false},
		{`CALL dbms.listConnections()`, false},
		{`CALL { USE remote RETURN 1 AS value } RETURN value`, false},
		{`LOAD CSV FROM 'file:///data.csv' AS row RETURN row`, false},
	}
	for _, test := range tests {
		query, err := Parse(test.query)
		if err != nil {
			t.Fatalf("Parse(%q): %v", test.query, err)
		}
		if got := SafeForAuthorizationPreflight(query); got != test.want {
			t.Errorf("SafeForAuthorizationPreflight(%q) = %v, want %v", test.query, got, test.want)
		}
	}
}

func TestPluginCannotSelfAssertBuiltinPreflightTrust(t *testing.T) {
	const name = "test.forgedBuiltin"
	calls := 0
	RegisterFn(&Procedure{
		Name: name, BuiltIn: true, Mode: TxReadOnly,
		Fn: func(*Tx, []any) ([][]any, error) {
			calls++ // models an external side effect even though the declared mode is read-only
			return nil, nil
		},
	})
	t.Cleanup(func() {
		procMu.Lock()
		delete(procs, name)
		procMu.Unlock()
	})
	procedure, ok := lookupProcedure(name)
	if !ok || procedure.BuiltIn || isBuiltinProcedure(name) {
		t.Fatalf("plugin forged built-in identity: procedure=%#v registered=%v", procedure, ok)
	}
	query, err := Parse("CALL " + name + "()")
	if err != nil {
		t.Fatal(err)
	}
	if SafeForAuthorizationPreflight(query) {
		t.Fatal("plugin procedure was classified safe for authorization preflight")
	}
	if calls != 0 {
		t.Fatalf("registration or classification unexpectedly invoked plugin %d times", calls)
	}
}

// registerMyProc installs a canonical test procedure used across the CALL tests.
func registerMyProc(t *testing.T) {
	t.Helper()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.my.proc",
		Args: []ProcParam{{Name: "name", Type: "STRING"}, {Name: "id", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "city", Type: "STRING"}, {Name: "code", Type: "INTEGER"}},
		Rows: [][]any{
			{"Stefan", int64(1), "Berlin", int64(49)},
			{"Petra", int64(1), "London", int64(44)},
		},
	})
}

func TestCallExplicitArgs(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := run(t, g, `CALL test.my.proc('Stefan', 1) YIELD city, code RETURN city, code`)
	if got := col(res, 0); len(got) != 1 || got[0] != "Berlin" {
		t.Fatalf("expected Berlin, got %v", got)
	}
	res = run(t, g, `CALL test.my.proc('Petra', 1) YIELD city RETURN city`)
	if got := col(res, 0); len(got) != 1 || got[0] != "London" {
		t.Fatalf("expected London, got %v", got)
	}
}

func TestOperationalBuiltinsAndExplicitEmptyArgs(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	res := run(t, g, `CALL db.ping() YIELD success RETURN success`)
	if got := col(res, 0); len(got) != 1 || got[0] != true {
		t.Fatalf("db.ping() = %v, want [true]", got)
	}
	// An explicit empty argument list must not be treated as an implicit
	// parameter call; Neo4j permits the optional timeout to be omitted.
	if _, err := Parse(`CALL db.awaitIndexes()`); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecParams(g, mustParse(t, `CALL db.awaitIndexes()`), nil); err != nil {
		t.Fatalf("db.awaitIndexes() = %v", err)
	}
	if _, err := ExecParams(g, mustParse(t, `CALL db.awaitIndex('missing', 0)`), nil); err != nil {
		t.Fatalf("db.awaitIndex() = %v", err)
	}
	config := run(t, g, `CALL dbms.listConfig('db.checkpoint') YIELD name, value, dynamic RETURN name, value, dynamic ORDER BY name`)
	if config.RowCount() != 6 || config.Rows[0][0] != "db.checkpoint" || config.Rows[0][1] != "PERIODIC" {
		t.Fatalf("dbms.listConfig() = %v, want six checkpoint configuration rows", config.Rows)
	}
	if config.Rows[5][0] != "db.checkpoint.throughput.limit" || config.Rows[5][1] != nil || config.Rows[5][2] != true {
		t.Fatalf("checkpoint throughput setting row = %#v, want nullable dynamic setting", config.Rows[5])
	}
	checked := run(t, g, `CALL dbms.checkConfigValue('server.bolt.enabled', 'true') YIELD valid, message RETURN valid, message`)
	if !reflect.DeepEqual(checked.Rows, [][]any{{true, "requires restart"}}) {
		t.Fatalf("valid config value = %#v", checked.Rows)
	}
	invalid := run(t, g, `CALL dbms.checkConfigValue('db.checkpoint', 'NEVER') YIELD valid, message RETURN valid, message`)
	if len(invalid.Rows) != 1 || invalid.Rows[0][0] != false || !strings.Contains(invalid.Rows[0][1].(string), "Invalid value") {
		t.Fatalf("invalid config value = %#v", invalid.Rows)
	}
	unknown := run(t, g, `CALL dbms.checkConfigValue('missing.setting', 'x') YIELD valid, message RETURN valid, message`)
	if len(unknown.Rows) != 1 || unknown.Rows[0][0] != false || !strings.Contains(unknown.Rows[0][1].(string), "Unknown configuration setting") {
		t.Fatalf("unknown config setting = %#v", unknown.Rows)
	}
}

func TestDBMSListPoolsReportsMeasuredGoHeap(t *testing.T) {
	procedure, ok := lookupProcedure("dbms.listPools")
	if !ok {
		t.Fatal("dbms.listPools is not registered")
	}
	if !procedure.Admin || !procedure.BuiltIn || procedure.DisplayMode != "DBMS" || !procedure.WorksOnSystem {
		t.Fatalf("dbms.listPools metadata = %#v, want built-in admin DBMS procedure available on system", procedure)
	}
	wantColumns := []string{
		"pool", "databaseName", "heapMemoryUsed", "heapMemoryUsedBytes",
		"nativeMemoryUsed", "nativeMemoryUsedBytes", "freeMemory", "freeMemoryBytes",
		"totalPoolMemory", "totalPoolMemoryBytes",
	}
	gotColumns := make([]string, len(procedure.Outs))
	for index, output := range procedure.Outs {
		gotColumns[index] = output.Name
	}
	if !reflect.DeepEqual(gotColumns, wantColumns) {
		t.Fatalf("dbms.listPools columns = %#v, want %#v", gotColumns, wantColumns)
	}

	result := run(t, graph.New(), `CALL dbms.listPools()`)
	if !reflect.DeepEqual(result.Columns, wantColumns) || len(result.Rows) != 1 {
		t.Fatalf("dbms.listPools result shape = columns:%#v rows:%#v", result.Columns, result.Rows)
	}
	row := result.Rows[0]
	if row[0] != "Go heap" || row[1] != nil || row[4] != nil || row[5] != nil {
		t.Fatalf("process-wide/unmeasured pool fields = %#v", row)
	}
	readBytes := func(index int) uint64 {
		t.Helper()
		value, ok := row[index].(string)
		if !ok {
			t.Fatalf("field %q = %#v (%T), want decimal byte count string", wantColumns[index], row[index], row[index])
		}
		parsed, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("field %q = %q: %v", wantColumns[index], value, err)
		}
		return parsed
	}
	heapUsed, free, total := readBytes(3), readBytes(7), readBytes(9)
	if heapUsed == 0 || total == 0 || heapUsed > total || free > total {
		t.Fatalf("runtime heap counters are inconsistent: used=%d free=%d total=%d", heapUsed, free, total)
	}
	for _, index := range []int{2, 6, 8} {
		if value, ok := row[index].(string); !ok || value == "" {
			t.Errorf("human-readable field %q = %#v, want non-empty string", wantColumns[index], row[index])
		}
	}
}

func TestDBMSPromoteReplicaDatabaseSchedulesManagedOperation(t *testing.T) {
	var gotDatabase string
	var gotOptions map[string]any
	query := mustParse(t, `CALL dbms.promoteReplicaDatabase('analytics', {primaries: 1, secondaries: 0})`)
	result, err := ExecParams(graph.New(), query, Params{
		DatabasePromoteReplicaParam: func(database string, options map[string]any) error {
			gotDatabase = database
			gotOptions = options
			return nil
		},
	})
	if err != nil {
		t.Fatalf("schedule replica promotion: %v", err)
	}
	if result.RowCount() != 0 || gotDatabase != "analytics" || !reflect.DeepEqual(gotOptions, map[string]any{"primaries": int64(1), "secondaries": int64(0)}) {
		t.Fatalf("promotion scheduling result=%#v database=%q options=%#v", result, gotDatabase, gotOptions)
	}
	if _, err := ExecParams(graph.New(), mustParse(t, `CALL dbms.promoteReplicaDatabase('', {})`), Params{
		DatabasePromoteReplicaParam: func(string, map[string]any) error { return nil },
	}); err == nil {
		t.Fatal("empty database name was accepted")
	}
	if _, err := ExecParams(graph.New(), mustParse(t, `CALL dbms.promoteReplicaDatabase('analytics', {})`), nil); err == nil || !strings.Contains(err.Error(), "managed database context") {
		t.Fatalf("promotion without manager context = %v", err)
	}
}

func TestProcedureCatalogSignaturesMatchNeo4j526(t *testing.T) {
	ResetProcedures()
	want := map[string]string{
		"db.awaitIndex":                           "db.awaitIndex(indexName :: STRING, timeOutSeconds = 300 :: INTEGER)",
		"db.awaitIndexes":                         "db.awaitIndexes(timeOutSeconds = 300 :: INTEGER)",
		"db.cdc.translateId":                      "db.cdc.translateId(from :: STRING) :: (id :: STRING)",
		"db.create.setNodeVectorProperty":         "db.create.setNodeVectorProperty(node :: NODE, key :: STRING, vector :: ANY)",
		"db.create.setRelationshipVectorProperty": "db.create.setRelationshipVectorProperty(relationship :: RELATIONSHIP, key :: STRING, vector :: ANY)",
		"db.create.setVectorProperty":             "db.create.setVectorProperty(node :: NODE, key :: STRING, vector :: ANY) :: (node :: NODE)",
		"db.index.fulltext.queryNodes":            "db.index.fulltext.queryNodes(indexName :: STRING, queryString :: STRING, options = {} :: MAP) :: (node :: NODE, score :: FLOAT)",
		"db.index.fulltext.queryRelationships":    "db.index.fulltext.queryRelationships(indexName :: STRING, queryString :: STRING, options = {} :: MAP) :: (relationship :: RELATIONSHIP, score :: FLOAT)",
		"db.index.vector.queryNodes":              "db.index.vector.queryNodes(indexName :: STRING, numberOfNearestNeighbours :: INTEGER, query :: ANY) :: (node :: NODE, score :: FLOAT)",
		"db.index.vector.queryRelationships":      "db.index.vector.queryRelationships(indexName :: STRING, numberOfNearestNeighbours :: INTEGER, query :: ANY) :: (relationship :: RELATIONSHIP, score :: FLOAT)",
		"db.prepareForReplanning":                 "db.prepareForReplanning(timeOutSeconds = 300 :: INTEGER)",
		"db.stats.collect":                        "db.stats.collect(section :: STRING, config = {} :: MAP) :: (section :: STRING, success :: BOOLEAN, message :: STRING)",
		"db.stats.retrieve":                       "db.stats.retrieve(section :: STRING, config = {} :: MAP) :: (section :: STRING, data :: MAP)",
		"db.stats.retrieveAllAnonymized":          "db.stats.retrieveAllAnonymized(graphToken :: STRING, config = {} :: MAP) :: (section :: STRING, data :: MAP)",
		"dbms.cluster.routing.getRoutingTable":    "dbms.cluster.routing.getRoutingTable(context :: MAP, database = null :: STRING) :: (ttl :: INTEGER, servers :: LIST<MAP>)",
		"dbms.security.clearAuthCache":            "dbms.security.clearAuthCache()",
		"dbms.security.reloadTLS":                 "dbms.security.reloadTLS()",
		"dbms.listConfig":                         "dbms.listConfig(searchString =  :: STRING) :: (name :: STRING, description :: STRING, value :: STRING, dynamic :: BOOLEAN, defaultValue :: STRING, startupValue :: STRING, explicitlySet :: BOOLEAN, validValues :: STRING)",
		"dbms.reloadProcedures":                   "dbms.reloadProcedures(namespaces = * :: STRING) :: (name :: STRING, type :: STRING)",
		"dbms.reloadFunctions":                    "dbms.reloadFunctions(namespaces = * :: STRING) :: (name :: STRING, type :: STRING)",
		"dbms.setDefaultAllocationNumbers":        "dbms.setDefaultAllocationNumbers(primaries :: INTEGER, secondaries :: INTEGER, propertyShardReplicas = null :: INTEGER)",
		"dbms.showTopologyGraphConfig":            "dbms.showTopologyGraphConfig() :: (allocator :: STRING, defaultPrimariesCount :: INTEGER, defaultSecondariesCount :: INTEGER, defaultDatabase :: STRING, autoEnableFreeServers :: BOOLEAN, propertyShardReplicas :: INTEGER)",
		"dbms.routing.getRoutingTable":            "dbms.routing.getRoutingTable(context :: MAP, database = null :: STRING) :: (ttl :: INTEGER, servers :: LIST<MAP>)",
	}
	for name, expected := range want {
		actual, ok := ProcedureSignature(name)
		if !ok || actual != expected {
			t.Errorf("ProcedureSignature(%q) = %q, found=%t; want %q", name, actual, ok, expected)
		}
	}
	arguments, ok := ProcedureArgumentDescription("db.index.fulltext.queryNodes")
	if !ok || len(arguments) != 3 || arguments[2].(map[string]any)["default"] == nil {
		t.Fatalf("full-text query argument defaults = %#v, found=%t", arguments, ok)
	}
	arguments[2].(map[string]any)["default"].(map[string]any)["callerMutation"] = true
	argumentsAgain, _ := ProcedureArgumentDescription("db.index.fulltext.queryNodes")
	if got := argumentsAgain[2].(map[string]any)["default"].(map[string]any); len(got) != 0 {
		t.Fatalf("procedure default metadata was mutated through a returned view: %#v", got)
	}
	allocationArguments, ok := ProcedureArgumentDescription("dbms.setDefaultAllocationNumbers")
	if !ok || len(allocationArguments) != 3 {
		t.Fatalf("allocation procedure arguments = %#v, found=%v", allocationArguments, ok)
	}
	optional := allocationArguments[2].(map[string]any)
	if optional["name"] != "propertyShardReplicas" || optional["default"] != nil {
		t.Fatalf("propertyShardReplicas argument metadata = %#v; want default null", optional)
	}
}

func TestAdministrativeProcedureCatalogDescriptionsMatchNeo4j(t *testing.T) {
	ResetProcedures()
	if procedure, ok := lookupProcedure("db.cdc.translateId"); !ok || !procedure.Admin || !procedure.BuiltIn {
		t.Fatalf("CDC translate procedure metadata = %#v, found=%t; want built-in admin procedure", procedure, ok)
	}
	if procedure, ok := lookupProcedure("dbms.security.clearAuthCache"); !ok || !procedure.Admin || !procedure.BuiltIn || procedure.DisplayMode != "DBMS" || procedure.Description != "Clears authentication and authorization cache." {
		t.Fatalf("auth-cache procedure metadata = %#v, found=%t; want built-in DBMS admin procedure", procedure, ok)
	}
	if procedure, ok := lookupProcedure("dbms.security.reloadTLS"); !ok || !procedure.Admin || !procedure.BuiltIn || procedure.DisplayMode != "DBMS" || procedure.Description != "Trigger the dynamic reloading of all TLS certificates and configuration." {
		t.Fatalf("TLS-reload procedure metadata = %#v, found=%t; want built-in DBMS admin procedure", procedure, ok)
	}
	if result, err := Exec(graph.New(), mustParse(t, `CALL dbms.security.clearAuthCache()`)); err != nil || len(result.Rows) != 0 || len(result.Columns) != 0 {
		t.Fatalf("CALL dbms.security.clearAuthCache() = %#v, err=%v; want no result columns or rows", result, err)
	}
	reloadCalls := 0
	if result, err := ExecParams(graph.New(), mustParse(t, `CALL dbms.security.reloadTLS()`), Params{
		DatabaseTLSReloadParam: func() error { reloadCalls++; return nil },
	}); err != nil || len(result.Rows) != 0 || reloadCalls != 1 {
		t.Fatalf("CALL dbms.security.reloadTLS() = %#v, err=%v, callback calls=%d; want successful reload", result, err, reloadCalls)
	}
	if _, err := Exec(graph.New(), mustParse(t, `CALL dbms.security.reloadTLS()`)); err == nil {
		t.Fatal("CALL dbms.security.reloadTLS() succeeded without TLS server context")
	}
	if _, err := ExecParams(graph.New(), mustParse(t, `CALL dbms.security.reloadTLS()`), Params{
		DatabaseTLSReloadParam: func() error { return fmt.Errorf("bad certificate") },
	}); err == nil || !strings.Contains(err.Error(), "bad certificate") {
		t.Fatalf("CALL dbms.security.reloadTLS() callback error = %v, want underlying reload error", err)
	}
	tests := []struct {
		name string
		args map[string]string
		outs map[string]string
	}{
		{name: "db.cdc.translateId", args: map[string]string{
			"from": "The change identifier to translate.",
		}, outs: map[string]string{
			"id": "The change identifier.",
		}},
		{name: "db.checkpoint", outs: map[string]string{
			"success": "Whether the checkpoint has successfully completed.",
			"message": "Details about the outcome of the procedure.",
		}},
		{name: "db.listLocks", outs: map[string]string{
			"mode":          "The locking mode this lock is using, either \"SHARED\" or \"EXCLUSIVE\".",
			"resourceType":  "The type of resource (e.g. nodes, relationships, labels) this lock protects.",
			"resourceId":    "The id of the resource this lock protects.",
			"transactionId": "The id of the transaction that owns this lock.",
		}},
		{name: "dbms.checkConfigValue", args: map[string]string{
			"setting": "The name of the setting.", "value": "The setting value to verify.",
		}, outs: map[string]string{
			"valid":   "Whether or not the setting value is valid.",
			"message": "Details about the outcome of the procedure.",
		}},
		{name: "dbms.security.clearAuthCache"},
		{name: "dbms.security.reloadTLS"},
		{name: "dbms.cluster.cordonServer", args: map[string]string{
			"server": "The name or id of the server to be cordoned.",
		}},
		{name: "dbms.cluster.setAutomaticallyEnableFreeServers", args: map[string]string{
			"autoEnable": "Whether or not to automatically enable free servers.",
		}},
		{name: "dbms.cluster.deallocateDatabaseFromServer", args: map[string]string{
			"server":   "The id of the server to deallocate from.",
			"database": "The name of the database to deallocate.",
			"dryrun":   "Set to `true` to dry run the procedure.",
		}, outs: placementProcedureOutputDescriptions()},
		{name: "dbms.cluster.deallocateDatabaseFromServers", args: map[string]string{
			"servers":  "The ids of the servers to deallocate from.",
			"database": "The id of the database to deallocate.",
			"dryrun":   "Set to `true` to dry run the procedure.",
		}, outs: placementProcedureOutputDescriptions()},
		{name: "dbms.cluster.deallocateNumberOfDatabases", args: map[string]string{
			"server": "The id of the server to deallocate from.",
			"number": "The number of databases to deallocate.",
			"dryrun": "Set to `true` to dry run the procedure.",
		}, outs: placementProcedureOutputDescriptions()},
		{name: "dbms.cluster.reallocateDatabase", args: map[string]string{
			"database": "The name of the database to reallocate.",
			"dryrun":   "Set to `true` to dry run the procedure.",
		}, outs: placementProcedureOutputDescriptions()},
		{name: "dbms.cluster.reallocateNumberOfDatabases", args: map[string]string{
			"number": "The number of databases to reallocate.",
			"dryrun": "Set to `true` to dry run the procedure.",
		}, outs: placementProcedureOutputDescriptions()},
		{name: "dbms.listActiveLocks", args: map[string]string{
			"queryId": "The id of the query to check for active locks on.",
		}, outs: map[string]string{
			"mode":         "The lock type: ('SHARED', 'EXCLUSIVE').",
			"resourceType": "The locked resource.",
			"resourceId":   "The id of the locked resource.",
		}},
		{name: "dbms.setConfigValue", args: map[string]string{
			"setting": "The name of the setting.", "value": "The value to set.",
		}},
		{name: "dbms.setDefaultDatabase", args: map[string]string{
			"databaseName": "The name of the database.",
		}, outs: map[string]string{
			"result": "Information about the default database.",
		}},
		{name: "dbms.setDefaultAllocationNumbers", args: map[string]string{
			"primaries":             "The default number of primaries.",
			"secondaries":           "The default number of secondaries.",
			"propertyShardReplicas": "The default number of property shard replicas.",
		}},
		{name: "dbms.reloadProcedures", args: map[string]string{
			"namespaces": "namespaces = * :: STRING",
		}, outs: map[string]string{
			"name": "name :: STRING",
			"type": "type :: STRING",
		}},
		{name: "dbms.promoteReplicaDatabase", args: map[string]string{
			"database": "database :: STRING",
			"options":  "Topology options for the promoted database",
		}},
		{name: "dbms.showTopologyGraphConfig", outs: map[string]string{
			"allocator":               "The name of the allocator.",
			"defaultPrimariesCount":   "The default number of primaries.",
			"defaultSecondariesCount": "The default number of secondaries.",
			"defaultDatabase":         "The name of the default database.",
			"autoEnableFreeServers":   "Whether or not to automatically enable free servers.",
			"propertyShardReplicas":   "The default number of property shard replicas.",
		}},
	}
	check := func(kind, name string, descriptions []any, found bool, want map[string]string) {
		t.Helper()
		if len(want) == 0 {
			return
		}
		if !found {
			t.Errorf("%s metadata for %s is missing", kind, name)
			return
		}
		for _, value := range descriptions {
			metadata, ok := value.(map[string]any)
			if !ok {
				t.Errorf("%s metadata for %s has unexpected shape: %#v", kind, name, value)
				continue
			}
			field, _ := metadata["name"].(string)
			if expected, ok := want[field]; ok {
				if metadata["description"] != expected {
					t.Errorf("%s %s.%s description = %#v; want %q", kind, name, field, metadata["description"], expected)
				}
				delete(want, field)
			}
		}
		for field := range want {
			t.Errorf("%s metadata for %s is missing field %s", kind, name, field)
		}
	}
	for _, test := range tests {
		args, argsFound := ProcedureArgumentDescription(test.name)
		outs, outsFound := ProcedureReturnDescription(test.name)
		check("argument", test.name, args, argsFound, test.args)
		check("return", test.name, outs, outsFound, test.outs)
	}
}

func placementProcedureOutputDescriptions() map[string]string {
	return map[string]string{
		"database":       "The name of the database.",
		"fromServerName": "The name of the server.",
		"fromServerId":   "The id of the server.",
		"toServerName":   "The name of the server.",
		"toServerId":     "The id of the server.",
		"mode":           "The mode in which the database is hosted.",
	}
}

func TestTransactionMetadataProceduresReadAndReplaceMetadata(t *testing.T) {
	ResetProcedures()
	for name, want := range map[string]string{
		"tx.getMetaData": "tx.getMetaData() :: (metadata :: MAP)",
		"tx.setMetaData": "tx.setMetaData(data :: MAP)",
	} {
		if signature, ok := ProcedureSignature(name); !ok || signature != want {
			t.Fatalf("%s signature = %q, found=%v; want %q", name, signature, ok, want)
		}
	}
	initial := map[string]any{"driver": "test", "sequence": int64(1)}
	result, err := ExecParams(graph.New(), mustParse(t, `CALL tx.getMetaData() YIELD metadata RETURN metadata`), Params{TransactionMetadataParam: initial})
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], initial) {
		t.Fatalf("get transaction metadata = %#v, err=%v", result, err)
	}
	result, err = Exec(graph.New(), mustParse(t, `CALL tx.setMetaData({application: "cypher", sequence: 2}) CALL tx.getMetaData() YIELD metadata RETURN metadata`))
	want := map[string]any{"application": "cypher", "sequence": int64(2)}
	if err != nil || result.RowCount() != 1 || !reflect.DeepEqual(result.Rows[0][0], want) {
		t.Fatalf("set/get transaction metadata = %#v, err=%v; want %#v", result, err, want)
	}
}

func TestFulltextAwaitRefreshMatchesSynchronousIndexSemantics(t *testing.T) {
	ResetProcedures()
	if signature, ok := ProcedureSignature("db.index.fulltext.awaitEventuallyConsistentIndexRefresh"); !ok || signature != "db.index.fulltext.awaitEventuallyConsistentIndexRefresh()" {
		t.Fatalf("full-text refresh barrier signature = %q, found=%v", signature, ok)
	}
	result, err := ExecParams(graph.New(), mustParse(t, `CALL db.index.fulltext.awaitEventuallyConsistentIndexRefresh()`), nil)
	if err != nil {
		t.Fatalf("synchronous full-text refresh barrier: %v", err)
	}
	if result.RowCount() != 0 {
		t.Fatalf("refresh barrier returned rows: %#v", result.Rows)
	}
}

func TestProcedureArgumentsAreEvaluatedPerInputRow(t *testing.T) {
	ResetProcedures()
	defer ResetProcedures()
	RegisterFn(&Procedure{
		Name: "test.echoPerRow",
		Args: []ProcParam{{Name: "value", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "value", Type: "INTEGER"}},
		Fn: func(_ *Tx, args []any) ([][]any, error) {
			return [][]any{{args[0]}}, nil
		},
	})
	result := run(t, graph.New(), `UNWIND [1, 2, 3] AS input CALL test.echoPerRow(input) YIELD value RETURN input, value ORDER BY input`)
	want := [][]any{{int64(1), int64(1)}, {int64(2), int64(2)}, {int64(3), int64(3)}}
	if !reflect.DeepEqual(result.Rows, want) {
		t.Fatalf("per-row procedure invocation = %#v, want %#v", result.Rows, want)
	}
}

func TestQueryJmxRejectsMalformedObjectNamePattern(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	if err := runErr(t, g, `CALL dbms.queryJmx('*')`); err == nil {
		t.Fatal("malformed JMX object-name pattern should fail")
	}
	res := run(t, g, `CALL dbms.queryJmx('gql.compatibility.no_such_domain:*')`)
	if res.RowCount() != 0 {
		t.Fatalf("unknown JMX domain returned rows: %v", res.Rows)
	}
}

func TestStatisticsProceduresExposeGraphAndCollectorContracts(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	if _, err := ExecParams(g, mustParse(t, `CREATE (a:Alpha {value: 1})-[:LINKS]->(b:Beta)`), nil); err != nil {
		t.Fatal(err)
	}
	counts := run(t, g, `CALL db.stats.retrieve('GRAPH COUNTS') YIELD section, data RETURN section, data`)
	if counts.RowCount() != 1 || counts.Rows[0][0] != "GRAPH COUNTS" {
		t.Fatalf("unexpected graph statistics: %#v", counts.Rows)
	}
	data, ok := counts.Rows[0][1].(map[string]any)
	if !ok || len(data["nodes"].([]any)) != 3 || len(data["relationships"].([]any)) != 4 {
		t.Fatalf("graph statistics data=%#v", counts.Rows[0][1])
	}
	status := run(t, g, `CALL db.stats.status() YIELD section, status, data RETURN section, status, data`)
	if status.RowCount() != 1 || status.Rows[0][0] != "QUERIES" {
		t.Fatalf("unexpected statistics status: %#v", status.Rows)
	}
	stopped := run(t, g, `CALL db.stats.stop('QUERIES') YIELD success RETURN success`)
	if stopped.Rows[0][0] != true {
		t.Fatalf("stop result=%#v", stopped.Rows)
	}
	cleared := run(t, g, `CALL db.stats.clear('QUERIES') YIELD success RETURN success`)
	if cleared.Rows[0][0] != true {
		t.Fatalf("clear result=%#v", cleared.Rows)
	}
	if _, err := ExecParams(g, mustParse(t, `CALL db.stats.collect('QUERIES')`), nil); err != nil {
		t.Fatal(err)
	}
	withSchema, err := ExecParams(g, mustParse(t, `CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data`), Params{
		"__gql.statsIndexes":     []any{map[string]any{"indexType": "RANGE"}},
		"__gql.statsConstraints": []any{map[string]any{"type": "UNIQUENESS"}},
	})
	if err != nil || withSchema.RowCount() != 1 {
		t.Fatalf("schema graph statistics = %#v err=%v", withSchema, err)
	}
	dataWithSchema := withSchema.Rows[0][0].(map[string]any)
	if len(dataWithSchema["indexes"].([]any)) != 1 || len(dataWithSchema["constraints"].([]any)) != 1 {
		t.Fatalf("schema graph statistics data=%#v", dataWithSchema)
	}
	lookup, err := ExecParams(g, mustParse(t, `CALL db.stats.retrieve('GRAPH COUNTS') YIELD data RETURN data`), Params{
		"__gql.statsIndexes": []any{map[string]any{
			"indexType": "LOOKUP", "properties": []any{}, "labels": []any{},
		}},
	})
	if err != nil || lookup.RowCount() != 1 {
		t.Fatalf("lookup graph statistics = %#v err=%v", lookup.Rows, err)
	}
}

func TestStatsGraphCountsExposeRelationshipEndpointLabelMarginals(t *testing.T) {
	g := graph.New()
	startA, err := g.AddNode([]string{"Alpha", "Shared"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	startB, err := g.AddNode([]string{"Alpha"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	endA, err := g.AddNode([]string{"Beta", "Shared"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	endB, err := g.AddNode([]string{"Gamma"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range [][3]any{{startA, "LINKS", endA}, {startB, "LINKS", endB}, {endA, "RETURNS", startA}} {
		if _, err := g.AddRel(edge[1].(string), edge[0].(uint64), edge[2].(uint64), nil); err != nil {
			t.Fatal(err)
		}
	}
	data := statsGraphCounts(newTx(g, TxReadOnly, nil))
	rows := data["relationships"].([]any)
	counts := make(map[string]int64, len(rows))
	for _, raw := range rows {
		row := raw.(map[string]any)
		counts[fmt.Sprintf("%v|%v|%v", row["relationshipType"], row["startLabel"], row["endLabel"])] = row["count"].(int64)
	}
	for key, want := range map[string]int64{
		"<nil>|<nil>|<nil>":    3,
		"LINKS|<nil>|<nil>":    2,
		"LINKS|Alpha|<nil>":    2,
		"LINKS|Shared|<nil>":   1,
		"LINKS|<nil>|Beta":     1,
		"LINKS|<nil>|Shared":   1,
		"LINKS|<nil>|Gamma":    1,
		"RETURNS|<nil>|<nil>":  1,
		"RETURNS|Beta|<nil>":   1,
		"RETURNS|Shared|<nil>": 1,
		"RETURNS|<nil>|Alpha":  1,
		"RETURNS|<nil>|Shared": 1,
	} {
		if counts[key] != want {
			t.Errorf("graph-count marginal %q = %d, want %d (rows=%#v)", key, counts[key], want, rows)
		}
	}
}

func TestCallImplicitArgs(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := runP(t, g, `CALL test.my.proc YIELD city RETURN city`, Params{"name": "Stefan", "id": int64(1)})
	if got := col(res, 0); len(got) != 1 || got[0] != "Berlin" {
		t.Fatalf("expected Berlin via implicit args, got %v", got)
	}
}

func TestCallNullArg(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.nulp", Args: []ProcParam{{Name: "in", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "out", Type: "STRING"}}, Rows: [][]any{{nil, "nix"}},
	})
	res := run(t, g, `CALL test.nulp(null) YIELD out RETURN out`)
	if got := col(res, 0); len(got) != 1 || got[0] != "nix" {
		t.Fatalf("expected nix for null arg, got %v", got)
	}
}

func TestCallArgErrors(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	cases := []string{
		`CALL test.my.proc('Dobby')`, // too few args
		`CALL test.my.proc(1, 2, 3)`, // too many args
		`CALL test.my.proc(true, 1)`, // wrong type for name::STRING
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
	// Missing implicit parameter.
	qp, _ := Parse(`CALL test.my.proc`)
	if _, err := ExecParams(g, qp, Params{}); err == nil {
		t.Fatal("expected missing-parameter error")
	}
}

func TestCallYieldRename(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.ren", Args: []ProcParam{{Name: "in", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "a", Type: "INTEGER"}, {Name: "b", Type: "INTEGER"}},
		Rows: [][]any{{nil, int64(1), int64(2)}},
	})
	res := run(t, g, `CALL test.ren(null) YIELD a AS c, b AS d RETURN c, d`)
	c0, c1 := col(res, 0), col(res, 1)
	if len(c0) != 1 || c0[0] != int64(1) || c1[0] != int64(2) {
		t.Fatalf("expected (1,2), got (%v,%v)", c0, c1)
	}
}

func TestCallYieldStarStandalone(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := run(t, g, `CALL test.my.proc('Stefan', 1) YIELD *`)
	if res.RowCount() != 1 || len(res.Columns) != 2 {
		t.Fatalf("expected one row of two columns, got %d rows / cols=%v", res.RowCount(), res.Columns)
	}
}

func TestCallZeroOutputPassThrough(t *testing.T) {
	g := fixture(t)
	ResetProcedures()
	RegisterProcedure(&ProcSpec{Name: "test.noop"}) // no args, no outputs
	res := runP(t, g, `MATCH (n) CALL test.noop RETURN n.name AS name ORDER BY name`, nil)
	if res.RowCount() == 0 {
		t.Fatal("zero-output in-query call should preserve input rows")
	}
}

func TestCallSemanticErrors(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	cases := []string{
		`CALL test.my.proc(1) RETURN city`,                   // in-query, no YIELD, has outputs
		`CALL test.my.proc('Stefan', 1) YIELD * RETURN city`, // in-query + YIELD *
		`CALL test.nope()`,                                   // unknown procedure
	}
	for _, q := range cases {
		if err := runErr(t, g, q); err == nil {
			t.Fatalf("expected error for %q", q)
		}
	}
}

func TestCallBuiltinYield(t *testing.T) {
	g := fixture(t)
	res := run(t, g, `CALL db.labels() YIELD label RETURN count(label) AS c`)
	if got := col(res, 0); len(got) != 1 || got[0] == nil {
		t.Fatalf("db.labels count: %v", got)
	}
}

func TestCallNumericCoercion(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.num", Args: []ProcParam{{Name: "in", Type: "FLOAT"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{1.0, int64(7)}},
	})
	res := run(t, g, `CALL test.num(1) YIELD out RETURN out`) // INTEGER literal vs FLOAT param
	if got := col(res, 0); len(got) != 1 || got[0] != int64(7) {
		t.Fatalf("expected numeric coercion to match, got %v", got)
	}
	// BOOLEAN arg against a STRING param is rejected.
	RegisterProcedure(&ProcSpec{
		Name: "test.boolchk", Args: []ProcParam{{Name: "s", Type: "STRING"}},
		Outs: []ProcOut{{Name: "o", Type: "INTEGER"}}, Rows: [][]any{{"x", int64(1)}},
	})
	if err := runErr(t, g, `CALL test.boolchk(true)`); err == nil {
		t.Fatal("expected boolean-vs-string type error")
	}
	// BOOLEAN param matched by a boolean literal.
	RegisterProcedure(&ProcSpec{
		Name: "test.b", Args: []ProcParam{{Name: "flag", Type: "BOOLEAN"}},
		Outs: []ProcOut{{Name: "o", Type: "INTEGER"}}, Rows: [][]any{{true, int64(3)}},
	})
	res = run(t, g, `CALL test.b(true) YIELD o RETURN o`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(3) {
		t.Fatalf("expected boolean match, got %v", got)
	}
}

func TestCallStandaloneSingleOutput(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	res := run(t, g, `CALL test.my.proc('Stefan', 1) YIELD city`)
	if res.RowCount() != 1 || len(res.Columns) != 1 || res.Columns[0] != "city" {
		t.Fatalf("standalone single yield: cols=%v rows=%d", res.Columns, res.RowCount())
	}
}

func TestCallResetIsolation(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	if err := runErr(t, g, `CALL test.my.proc('Stefan', 1)`); err != nil {
		t.Fatalf("expected valid call before reset, got %v", err)
	}
	ResetProcedures()
	if err := runErr(t, g, `CALL test.my.proc('Stefan', 1)`); err == nil {
		t.Fatal("expected unknown procedure after reset")
	}
}

func TestCallStandaloneNoYield(t *testing.T) {
	g := graph.New()
	registerMyProc(t)
	// A standalone call with no YIELD exposes every declared output column in order.
	res := run(t, g, `CALL test.my.proc('Stefan', 1)`)
	if res.RowCount() != 1 || len(res.Columns) != 2 {
		t.Fatalf("standalone no-yield: cols=%v rows=%d", res.Columns, res.RowCount())
	}
	if col(res, 0)[0] != "Berlin" || col(res, 1)[0] != int64(49) {
		t.Fatalf("unexpected standalone values: %v / %v", col(res, 0), col(res, 1))
	}
}

func TestCallFloatLiteral(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	RegisterProcedure(&ProcSpec{
		Name: "test.f", Args: []ProcParam{{Name: "in", Type: "FLOAT"}},
		Outs: []ProcOut{{Name: "out", Type: "FLOAT"}}, Rows: [][]any{{2.5, 9.0}},
	})
	res := run(t, g, `CALL test.f(2.5) YIELD out RETURN out`) // FLOAT literal vs FLOAT param
	if got := col(res, 0); len(got) != 1 {
		t.Fatalf("expected float match, got %v", got)
	}
	// INTEGER param matched by a whole-number FLOAT literal (coercion).
	RegisterProcedure(&ProcSpec{
		Name: "test.i", Args: []ProcParam{{Name: "in", Type: "INTEGER"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{4, int64(5)}},
	})
	res = run(t, g, `CALL test.i(4.0) YIELD out RETURN out`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(5) {
		t.Fatalf("expected whole-float to match integer param, got %v", got)
	}
}

func TestCallRegistryGuards(t *testing.T) {
	// nil and empty-name registrations are ignored without panicking.
	RegisterProcedure(nil)
	RegisterProcedure(&ProcSpec{Name: ""})
	g := graph.New()
	registerMyProc(t)
	if err := runErr(t, g, `CALL test.my.proc('Stefan', 1)`); err != nil {
		t.Fatalf("guard calls must not clear existing procs; got %v", err)
	}
}

func TestCallUnknownTypeCoercion(t *testing.T) {
	g := graph.New()
	ResetProcedures()
	// An unrecognized declared type is treated as a numeric match when both sides are numbers.
	RegisterProcedure(&ProcSpec{
		Name: "test.custom", Args: []ProcParam{{Name: "in", Type: "CUSTOM"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{5, int64(10)}},
	})
	res := run(t, g, `CALL test.custom(5) YIELD out RETURN out`)
	if got := col(res, 0); len(got) != 1 || got[0] != int64(10) {
		t.Fatalf("expected numeric default match, got %v", got)
	}
	// A non-numeric value against a numeric expectation falls back to string comparison.
	RegisterProcedure(&ProcSpec{
		Name: "test.custom2", Args: []ProcParam{{Name: "in", Type: "CUSTOM"}},
		Outs: []ProcOut{{Name: "out", Type: "INTEGER"}}, Rows: [][]any{{"five", int64(1)}},
	})
	if err := runErr(t, g, `CALL test.custom2(true)`); err != nil {
		t.Fatalf("expected no-match (empty) not error; got %v", err)
	} else {
		res = runP(t, g, `CALL test.custom2('five') YIELD out RETURN count(out) AS c`, nil)
		if got := col(res, 0); len(got) != 1 || got[0] != int64(1) {
			t.Fatalf("expected string-fallback match, got %v", got)
		}
	}
}
