package storage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatabaseLockProcessHelper(t *testing.T) {
	dir := os.Getenv("GQLITE_LOCK_DIR")
	if dir == "" {
		t.Skip("subprocess lock helper")
	}
	if os.Getenv("GQLITE_LOCK_HOLDER") == "1" {
		ds, err := OpenDurable(dir, 0)
		if err != nil {
			os.Exit(41)
		}
		if err := os.WriteFile(filepath.Join(dir, "holder.ready"), []byte("ready"), 0o600); err != nil {
			os.Exit(42)
		}
		// Keep the file descriptor and advisory lock alive until the parent
		// closes stdin, modelling a separate long-lived database process.
		buf := make([]byte, 1)
		_, _ = os.Stdin.Read(buf)
		_ = ds.Close()
		os.Exit(43)
	}
	if os.Getenv("GQLITE_LOCK_PROBE") == "1" {
		if _, err := OpenDurable(dir, 0); err == nil || !strings.Contains(err.Error(), "already open") {
			os.Exit(44)
		}
		os.Exit(45)
	}
	t.Skip("subprocess lock helper")
}

func TestDatabaseLockWorksAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	holder := exec.Command(os.Args[0], "-test.run=^TestDatabaseLockProcessHelper$")
	holder.Env = append(os.Environ(), "GQLITE_LOCK_DIR="+dir, "GQLITE_LOCK_HOLDER=1")
	stdin, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(dir, "holder.ready")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = stdin.Close()
			_ = holder.Wait()
			t.Fatal("lock holder did not become ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	probe := exec.Command(os.Args[0], "-test.run=^TestDatabaseLockProcessHelper$")
	probe.Env = append(os.Environ(), "GQLITE_LOCK_DIR="+dir, "GQLITE_LOCK_PROBE=1")
	if err := probe.Run(); err == nil {
		t.Fatal("second process opened a database already owned by the holder")
	} else if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 45 {
		t.Fatalf("probe exit = %v, want lock rejection status 45", err)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := holder.Wait(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 43 {
			t.Fatalf("holder exit = %v, want status 43", err)
		}
	}
	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("open after holder exit: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseLockPreventsConcurrentOpenAndReleasesOnClose(t *testing.T) {
	dir := t.TempDir()
	first, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDurable(dir, 0); err == nil || !strings.Contains(err.Error(), "already open") {
		t.Fatalf("second open error = %v, want already-open error", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("open after close: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}
