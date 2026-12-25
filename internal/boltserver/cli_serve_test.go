package boltserver

import (
	"bytes"
	"fmt"
	"net"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	neo4j "github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// freePort asks the OS for an available TCP port on localhost.
func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("alloc port: %v", err)
	}
	defer l.Close()
	return fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
}

// TestServeCLISmoke builds the real graphdb binary, launches it with `serve <file.db> --port`,
// and drives it end-to-end through a standard neo4j driver over TCP — verifying the full
// CLI -> Bolt server -> database path as an external process.
func TestServeCLISmoke(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "graphdb")
	if out, err := exec.Command("go", "build", "-o", bin, "github.com/gzigurellasLab/GrafQLite/cmd/graphdb").CombinedOutput(); err != nil {
		t.Fatalf("build graphdb: %v\n%s", err, out)
	}

	port := freePort(t)
	dbfile := filepath.Join(dir, "serve.db")
	var buf bytes.Buffer
	cmd := exec.Command(bin, "serve", dbfile, "--port", port)
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	uri := fmt.Sprintf("bolt://127.0.0.1:%s", port)
	drv, err := neo4j.NewDriver(uri, neo4j.BasicAuth("neo4j", "password", ""))
	if err != nil {
		t.Fatalf("new driver: %v", err)
	}
	defer drv.Close()

	// Poll until the server accepts a connection (the binary needs a moment to bind).
	deadline := time.Now().Add(15 * time.Second)
	var lastErr error
	for {
		if err := drv.VerifyConnectivity(); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("server never became ready: %v\nserver output:\n%s", lastErr, buf.String())
		}
		lastErr = err
		time.Sleep(50 * time.Millisecond)
	}

	sess := drv.NewSession(neo4j.SessionConfig{AccessMode: neo4j.AccessModeWrite})
	defer sess.Close()
	if _, err := sess.Run(`CREATE (:Smoke {n: 7})`, nil); err != nil {
		t.Fatalf("create via CLI server: %v", err)
	}
	res, err := sess.Run(`MATCH (s:Smoke) RETURN s.n AS n`, nil)
	if err != nil {
		t.Fatalf("read via CLI server: %v", err)
	}
	recs, err := res.Collect()
	if err != nil {
		t.Fatalf("collect via CLI server: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("want 1 row via CLI server, got %d", len(recs))
	}
	v, _ := recs[0].Get("n")
	assertVal(t, v, int64(7))
}
