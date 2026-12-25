package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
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

	database, err := openCLI(path)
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

	reopened, err := openCLI(path)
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
	restored, err := openCLI(restoredPath)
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
	users := configuredUsers("admin", "admin-pass", "reader", "reader-pass", "writer", "writer-pass")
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
	users := configuredUsers("service", "service-pass", "service", "service-pass", "service", "service-pass")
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

func TestParseWebOptions(t *testing.T) {
	enabled, port, listen, err := parseWebOptions([]string{"--port", "7687", "--web", "--web-port", "9090", "--web-listen", "127.0.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	if !enabled || port != "9090" || listen != "127.0.0.2" {
		t.Fatalf("web options = enabled=%v port=%q listen=%q", enabled, port, listen)
	}

	enabled, port, listen, err = parseWebOptions(nil)
	if err != nil || enabled || port != "8080" || listen != "127.0.0.1" {
		t.Fatalf("web defaults = enabled=%v port=%q listen=%q err=%v", enabled, port, listen, err)
	}
	if _, _, _, err = parseWebOptions([]string{"--web-port"}); err == nil {
		t.Fatal("expected an error for a dangling --web-port flag")
	}
	boltPort, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--web", "--web-port", "9090", "--port", "9999"})
	if err != nil {
		t.Fatal(err)
	}
	if boltPort != "9999" {
		t.Fatalf("Bolt port after web flags = %q, want 9999", boltPort)
	}
	for _, listen := range []string{"localhost", "127.0.0.2", "::1"} {
		if err := validateWebSecurity(listen); err != nil {
			t.Errorf("loopback web bind %q rejected: %v", listen, err)
		}
	}
	if err := validateWebSecurity("0.0.0.0"); err == nil {
		t.Error("expected non-loopback web bind to be rejected")
	}

	if _, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--unknown"}); err == nil {
		t.Error("expected unknown serve flag to be rejected")
	}
	if _, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--port"}); err == nil {
		t.Error("expected dangling serve flag to be rejected")
	}
	if _, _, _, _, _, _, _, _, _, _, err := parseServeOptions([]string{"--port", "70000"}); err == nil {
		t.Error("expected out-of-range port to be rejected")
	}
}

func TestValidateServeSecurity(t *testing.T) {
	users := map[string]boltserver.User{"admin": {Password: "secret", Roles: []string{"admin"}}}
	for _, listen := range []string{"127.0.0.1", "::1", "localhost", "127.0.0.2"} {
		if err := validateServeSecurity(listen, nil); err != nil {
			t.Errorf("loopback bind %q rejected: %v", listen, err)
		}
	}
	for _, listen := range []string{"0.0.0.0", "::", "192.0.2.10"} {
		if err := validateServeSecurity(listen, nil); err == nil || !strings.Contains(err.Error(), "unauthenticated") {
			t.Errorf("unauthenticated bind %q error = %v", listen, err)
		}
		if err := validateServeSecurity(listen, users); err != nil {
			t.Errorf("authenticated bind %q rejected: %v", listen, err)
		}
	}
}
