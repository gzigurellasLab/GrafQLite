package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"maps"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestReloadableTLSConfigSwapsCertificatesAtomically(t *testing.T) {
	certificateFile := filepath.Join(t.TempDir(), "server.crt")
	privateKeyFile := filepath.Join(filepath.Dir(certificateFile), "server.key")
	if _, _, err := newReloadableTLSConfig(certificateFile, privateKeyFile); err == nil {
		t.Fatal("newReloadableTLSConfig accepted missing certificate files")
	}
	if _, err := (&reloadableTLSCertificate{}).getCertificate(&tls.ClientHelloInfo{}); err == nil {
		t.Fatal("getCertificate succeeded before a certificate was loaded")
	}
	writeTLSFixture(t, certificateFile, privateKeyFile, 101)

	config, reload, err := newReloadableTLSConfig(certificateFile, privateKeyFile)
	if err != nil {
		t.Fatalf("newReloadableTLSConfig: %v", err)
	}
	if config.MinVersion != tls.VersionTLS12 {
		t.Fatalf("TLS minimum version = %d, want TLS 1.2", config.MinVersion)
	}
	serial := func() *big.Int {
		t.Helper()
		certificate, err := config.GetCertificate(&tls.ClientHelloInfo{})
		if err != nil {
			t.Fatalf("GetCertificate: %v", err)
		}
		parsed, err := x509.ParseCertificate(certificate.Certificate[0])
		if err != nil {
			t.Fatalf("parse active TLS certificate: %v", err)
		}
		return parsed.SerialNumber
	}
	if got := serial(); got.Cmp(big.NewInt(101)) != 0 {
		t.Fatalf("initial certificate serial = %s, want 101", got)
	}

	writeTLSFixture(t, certificateFile, privateKeyFile, 202)
	if err := reload(); err != nil {
		t.Fatalf("reload replacement certificate: %v", err)
	}
	if got := serial(); got.Cmp(big.NewInt(202)) != 0 {
		t.Fatalf("reloaded certificate serial = %s, want 202", got)
	}

	if err := os.WriteFile(certificateFile, []byte("invalid certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reload(); err == nil {
		t.Fatal("reload accepted a malformed certificate pair")
	}
	if got := serial(); got.Cmp(big.NewInt(202)) != 0 {
		t.Fatalf("failed reload replaced the active certificate with serial %s, want 202", got)
	}
}

func writeTLSFixture(t *testing.T, certificateFile, privateKeyFile string, serial int64) {
	t.Helper()
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(serial),
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost"},
	}
	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatal(err)
	}
	privateKeyDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(certificateFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(privateKeyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKeyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMarshalQueryResultIncludesExplainAndProfileWithoutChangingOrdinaryShape(t *testing.T) {
	ordinary, err := marshalQueryResult(&cypher.Result{Columns: []string{"n"}, Rows: [][]any{{int64(1)}}})
	if err != nil {
		t.Fatal(err)
	}
	var ordinaryObject map[string]json.RawMessage
	if err := json.Unmarshal(ordinary, &ordinaryObject); err != nil {
		t.Fatal(err)
	}
	if len(ordinaryObject) != 2 || ordinaryObject["columns"] == nil || ordinaryObject["rows"] == nil {
		t.Fatalf("ordinary query JSON keys = %#v, want only columns and rows", ordinaryObject)
	}

	planned, err := marshalQueryResult(&cypher.Result{
		Columns: []string{"n"}, Plan: map[string]any{"operatorType": "NodeByLabelScan", "args": map[string]any{"EstimatedRows": float64(3)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var plannedObject map[string]any
	if err := json.Unmarshal(planned, &plannedObject); err != nil {
		t.Fatal(err)
	}
	if plannedObject["plan"].(map[string]any)["operatorType"] != "NodeByLabelScan" {
		t.Fatalf("EXPLAIN plan was not serialized: %s", planned)
	}
	if plannedObject["profile"] != nil {
		t.Fatalf("EXPLAIN unexpectedly included profile: %s", planned)
	}

	profiled, err := marshalQueryResult(&cypher.Result{
		Columns: []string{"n"},
		Profile: map[string]any{"operatorType": "ProduceResults", "rows": int64(1), "dbHits": int64(3)},
	})
	if err != nil {
		t.Fatal(err)
	}
	var profiledObject map[string]any
	if err := json.Unmarshal(profiled, &profiledObject); err != nil {
		t.Fatal(err)
	}
	if profiledObject["plan"] != nil || profiledObject["profile"].(map[string]any)["dbHits"] != float64(3) {
		t.Fatalf("PROFILE operator tree/measurements were not serialized: %s", profiled)
	}
}

func TestCLIQueryResultSerializesRealExplainAndProfilePlans(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Query(`CREATE (:Person {name: "Ada"})`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`EXPLAIN MATCH (n:Person) RETURN n`, `PROFILE MATCH (n:Person) RETURN n`} {
		result, err := database.Query(query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		encoded, err := marshalQueryResult(result)
		if err != nil {
			t.Fatalf("%s JSON: %v", query, err)
		}
		var object map[string]any
		if err := json.Unmarshal(encoded, &object); err != nil {
			t.Fatalf("%s JSON decode: %v", query, err)
		}
		if strings.HasPrefix(query, "PROFILE") {
			profile, ok := object["profile"].(map[string]any)
			if !ok || profile["operatorType"] == nil {
				t.Errorf("%s did not expose profile measurements: %s", query, encoded)
			}
			if _, ok := object["plan"]; ok {
				t.Errorf("%s unexpectedly duplicated its profile tree in plan: %s", query, encoded)
			}
		} else if _, ok := object["profile"]; ok {
			t.Errorf("%s unexpectedly exposed profile measurements: %s", query, encoded)
		} else {
			plan, ok := object["plan"].(map[string]any)
			if !ok || plan["operatorType"] == nil {
				t.Errorf("%s did not expose an operator plan: %s", query, encoded)
			}
		}
	}
}

func TestCLIUsesStandaloneGqliteFileWithoutManagedDatabaseCatalog(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "standalone.gqlite")

	database, err := db.Open(path)
	if err != nil {
		t.Fatalf("open standalone file through CLI path: %v", err)
	}
	if _, err := database.Query(`CREATE (:Standalone {value: 42})`); err != nil {
		t.Fatalf("write standalone file: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("close standalone file: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat standalone database file: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("standalone database path is not a regular file: mode=%v", info.Mode())
	}
	if _, err := os.Stat(filepath.Join(directory, ".databases")); !os.IsNotExist(err) {
		t.Fatalf("ordinary CLI file workflow created or exposed a managed catalog: stat err=%v", err)
	}

	reopened, err := db.Open(path)
	if err != nil {
		t.Fatalf("reopen standalone file through CLI path: %v", err)
	}
	result, err := reopened.Query(`MATCH (n:Standalone) RETURN n.value AS value`)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != int64(42) {
		t.Fatalf("reopened standalone file query = %#v, err=%v", result, err)
	}

	backupPath := filepath.Join(directory, "standalone-backup.gqlite")
	if err := reopened.Backup(backupPath); err != nil {
		t.Fatalf("backup standalone file: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close standalone file before restore: %v", err)
	}

	restoredPath := filepath.Join(directory, "standalone-restored.gqlite")
	if err := db.RestoreSingleFile(backupPath, restoredPath); err != nil {
		t.Fatalf("restore standalone file backup: %v", err)
	}
	restored, err := db.Open(restoredPath)
	if err != nil {
		t.Fatalf("open restored standalone file through CLI path: %v", err)
	}
	defer restored.Close()
	result, err = restored.Query(`MATCH (n:Standalone) RETURN n.value AS value`)
	if err != nil || result.RowCount() != 1 || result.Rows[0][0] != int64(42) {
		t.Fatalf("restored standalone file query = %#v, err=%v", result, err)
	}
	if _, err := os.Stat(filepath.Join(directory, ".databases")); !os.IsNotExist(err) {
		t.Fatalf("standalone backup/restore created or exposed a managed catalog: stat err=%v", err)
	}
}

func TestConfiguredUsers(t *testing.T) {
	users := serveOptions{user: "admin", password: "admin-pass", readerUser: "reader", readerPassword: "reader-pass", writerUser: "writer", writerPassword: "writer-pass"}.users()
	if len(users) != 3 {
		t.Fatalf("configured users = %d, want 3", len(users))
	}
	cases := map[string]struct {
		password string
		role     string
	}{
		"admin":  {password: "admin-pass", role: "admin"},
		"reader": {password: "reader-pass", role: "reader"},
		"writer": {password: "writer-pass", role: "writer"},
	}
	for name, want := range cases {
		got, ok := users[name]
		if !ok || got.Password != want.password || len(got.Roles) != 1 || got.Roles[0] != want.role {
			t.Errorf("user %q = %#v, want password=%q role=%q", name, got, want.password, want.role)
		}
	}
}

func TestConfiguredUsersComposeRolesForOnePrincipal(t *testing.T) {
	users := serveOptions{user: "service", password: "service-pass", readerUser: "service", readerPassword: "service-pass", writerUser: "service", writerPassword: "service-pass"}.users()
	got, ok := users["service"]
	if !ok {
		t.Fatal("composed principal is missing")
	}
	if got.Password != "service-pass" {
		t.Fatalf("password = %q, want service-pass", got.Password)
	}
	wantRoles := []string{"admin", "reader", "writer"}
	if len(got.Roles) != len(wantRoles) {
		t.Fatalf("roles = %#v, want %#v", got.Roles, wantRoles)
	}
	for i, want := range wantRoles {
		if got.Roles[i] != want {
			t.Errorf("role[%d] = %q, want %q", i, got.Roles[i], want)
		}
	}
}

func TestSplitQueryArgs(t *testing.T) {
	q, p, err := splitQueryArgs([]string{"x.db", `MATCH (n) WHERE n.age >= $min RETURN n`})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q != `MATCH (n) WHERE n.age >= $min RETURN n` {
		t.Errorf("query = %q", q)
	}
	if p != "" {
		t.Errorf("paramsJSON = %q, want empty", p)
	}

	q, p, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--params", `{"min":18}`})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if q != `RETURN 1` || p != `{"min":18}` {
		t.Errorf("query=%q params=%q", q, p)
	}

	// --params-file reads the JSON from disk
	tmp := filepath.Join(t.TempDir(), "p.json")
	if err := os.WriteFile(tmp, []byte(`{"a":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	q, p, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--params-file", tmp})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if p != `{"a":2}` {
		t.Errorf("paramsJSON = %q, want file contents", p)
	}

	if _, _, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--params"}); err == nil {
		t.Error("expected error for dangling --params flag")
	}
	if _, _, err = splitQueryArgs([]string{"x.db"}); err == nil {
		t.Error("expected error for missing cypher argument")
	}
	if _, _, err = splitQueryArgs([]string{"x.db", `RETURN 1`, "--bogus"}); err == nil {
		t.Error("expected error for unknown flag")
	}
	if _, _, err = splitQueryArgs([]string{"x.db", "RETURN", "1"}); err == nil {
		t.Error("expected error for multiple cypher arguments")
	}
}

func TestParseServeOptions(t *testing.T) {
	t.Setenv("GQL_BOLT_USERNAME", "someone")
	t.Setenv("GQL_BOLT_PASSWORD", "secret")
	defaults := serveOptions{user: "someone", password: "secret", webPort: "8080", webListen: "127.0.0.1"}
	if options, err := parseServeOptions(nil); err != nil || !reflect.DeepEqual(options, defaults) {
		t.Errorf("defaults = %+v, %v", options, err)
	}
	options, err := parseServeOptions([]string{
		"-p", "9999", "--listen", "::1", "--user", "a", "--password", "b", "--reader-user", "c", "--reader-password", "d",
		"--writer-user", "e", "--writer-password", "f", "--tls-cert", "g", "--tls-key", "h", "--web-port", "9090", "--web-listen", "127.0.0.2", "--import-dir", "i", "--default-language", "25", "--config", "j", "--expand-commands",
		"--setting", "db.transaction.timeout=1s", "--setting", "db.checkpoint=PERIODIC"})
	if want := (serveOptions{"9999", "::1", "a", "b", "c", "d", "e", "f", "g", "h", true, "9090", "127.0.0.2", "i", "25", "j", true,
		[]string{"db.transaction.timeout=1s", "db.checkpoint=PERIODIC"}, nil, nil, false}); err != nil || !reflect.DeepEqual(options, want) {
		t.Errorf("options = %+v, %v, want %+v", options, err, want)
	}
	if options, err := parseServeOptions([]string{"--web", "--port", "1"}); err != nil || !options.web || options.port != "1" {
		t.Errorf("--web = %+v, %v", options, err)
	}
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"--unknown"}, `unknown flag "--unknown"`},
		{[]string{"--port"}, "missing value for --port"},
		{[]string{"--web-port"}, "missing value for --web-port"},
		{[]string{"--setting"}, "missing value for --setting"},
		{[]string{"--port", "70000"}, `--port must be an integer between 0 and 65535, got "70000"`},
		{[]string{"--web-port", "x"}, `--web-port must be an integer between 0 and 65535, got "x"`},
		{[]string{"--default-language", "4"}, `--default-language must be 5 or 25, got "4"`},
		{[]string{"--password", ""}, "--user and --password must be supplied together"},
		{[]string{"--reader-user", "a"}, "--reader-user and --reader-password must be supplied together"},
		{[]string{"--writer-password", "a"}, "--writer-user and --writer-password must be supplied together"},
		{[]string{"--tls-cert", "a"}, "--tls-cert and --tls-key must be supplied together"},
	} {
		if _, err := parseServeOptions(tc.args); err == nil || err.Error() != tc.message {
			t.Errorf("%v: got %v, want %s", tc.args, err, tc.message)
		}
	}
}

func TestValidateWebSecurity(t *testing.T) {
	for _, listen := range []string{"localhost", "127.0.0.2", "::1"} {
		if err := validateWebSecurity(listen); err != nil {
			t.Errorf("loopback web bind %q rejected: %v", listen, err)
		}
	}
	if err := validateWebSecurity("0.0.0.0"); err == nil {
		t.Error("expected non-loopback web bind to be rejected")
	}
}

func TestValidateServeSecurity(t *testing.T) {
	for _, listen := range []string{"127.0.0.1", "::1", "localhost", "127.0.0.2"} {
		if err := validateServeSecurity([]string{net.JoinHostPort(listen, "7687")}, false); err != nil {
			t.Errorf("loopback bind %q rejected: %v", listen, err)
		}
	}
	for _, listen := range []string{"0.0.0.0", "::", "192.0.2.10"} {
		if err := validateServeSecurity([]string{net.JoinHostPort(listen, "7687")}, false); err == nil || !strings.Contains(err.Error(), "unauthenticated") {
			t.Errorf("unauthenticated bind %q error = %v", listen, err)
		}
		if err := validateServeSecurity([]string{net.JoinHostPort(listen, "7687")}, true); err != nil {
			t.Errorf("authenticated bind %q rejected: %v", listen, err)
		}
	}
}

// TestCommandsAreDocumented compares the commands and flags with docs/cli.md and
// with the usage text: they are stable from 1.0.
func TestCommandsAreDocumented(t *testing.T) {
	manual, err := os.ReadFile("../../docs/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	names := slices.Collect(maps.Keys(commands))
	for _, flag := range append(slices.Collect(maps.Keys(new(serveOptions).flags())), "--expand-commands", "--web", "--params", "--params-file", "--from", "--to-path", "--temp-path", "--type", "--compress", "--prefer-diff-as-parent", "--skip-empty-diffs", "--skip-backup-chain-validation", "--from-path", "--keep-old-backup", "--include-metadata", "--keep-failed", "--source-database", "--restore-until", "--database", "--latest-backup", "--latest-chain", "--empty", "--format",
		"--nodes", "--relationships", "--delimiter", "--array-delimiter", "--vector-delimiter", "--quote", "--id-type", "--trim-strings", "--ignore-empty-strings",
		"--ignore-extra-columns", "--input-encoding", "--input-type", "--target-format", "--target-location", "--legacy-style-quoting", "--multiline-fields", "--auto-skip-subsequent-headers", "--overwrite-destination",
		"--skip-duplicate-nodes", "--skip-bad-relationships", "--bad-tolerance", "--report-file", "--skip-bad-entries-logging", "--path-pattern-style", "--schema", "--dry-run", "--additional-config", "--update-all-matching-relationships", "--force", "--stage", "--require-password-change",
		"--copy-schema", "--to-path-schema", "--compact-node-store", "--copy-only-nodes-with-labels", "--ignore-nodes-with-labels", "--copy-only-relationships-with-types", "--ignore-relationships-with-types",
		"--skip-labels", "--source-format", "--source-location", "--skip-properties", "--copy-only-node-properties", "--skip-node-properties", "--copy-only-relationship-properties", "--skip-relationship-properties", "--from-path-data", "--to-path-data") {
		names = append(names, flag)
		if !regexp.MustCompile(`[ \[]` + flag + `[ \]]`).MatchString(usageText) {
			t.Errorf("the usage has no %s", flag)
		}
	}
	var documented []string
	for _, row := range regexp.MustCompile("(?m)^\\| `(gql|-).*$").FindAllString(string(manual), -1) {
		for _, code := range regexp.MustCompile("`(?:gql ([^ `]+)|(-[^ `]+))").FindAllStringSubmatch(row, -1) {
			documented = append(documented, code[1]+code[2])
		}
	}
	slices.Sort(names)
	slices.Sort(documented)
	documented = slices.Compact(documented) // two commands can have the same option
	if !slices.Equal(names, documented) {
		t.Errorf("gql has %q\ndocs/cli.md has %q", names, documented)
	}
}
