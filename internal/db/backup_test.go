package db

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestBackupIsCheckpointedAndIntegrityChecked(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.db")
	d, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (a:Person {name: "Alice"})-[:KNOWS]->(b:Person {name: "Bob"})`); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "backup.db")
	if err := d.Backup(destination); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if err := d.CheckIntegrity(); err != nil {
		t.Fatalf("source integrity: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}

	copy, err := Open(destination)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer copy.Close() //nolint:errcheck
	if err := copy.CheckIntegrity(); err != nil {
		t.Fatalf("backup integrity: %v", err)
	}
	stats := copy.Stats()
	if stats.Nodes != 2 || stats.Relationships != 1 {
		t.Fatalf("backup stats = %+v, want 2 nodes/1 relationship", stats)
	}
	if _, err := os.Stat(filepath.Join(destination, "snapshot.bin")); err != nil {
		t.Fatalf("backup snapshot missing: %v", err)
	}
}

func TestBackupRefusesExistingDestination(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "source.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close() //nolint:errcheck
	destination := filepath.Join(t.TempDir(), "backup.db")
	if err := os.MkdirAll(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := d.Backup(destination); err == nil {
		t.Fatal("backup unexpectedly overwrote an existing destination")
	}
}

func TestOnlineBackupDuringConcurrentWrites(t *testing.T) {
	root := t.TempDir()
	d, err := Open(filepath.Join(root, "source.db"))
	if err != nil {
		t.Fatal(err)
	}

	const writes = 80
	var writer sync.WaitGroup
	errCh := make(chan error, 1)
	writer.Add(1)
	go func() {
		defer writer.Done()
		for i := 0; i < writes; i++ {
			if _, err := d.Query(fmt.Sprintf("CREATE (:OnlineBackup {seq: %d})", i)); err != nil {
				errCh <- err
				return
			}
		}
	}()

	for i := 0; i < 4; i++ {
		destination := filepath.Join(root, fmt.Sprintf("backup-%d.db", i))
		if err := d.Backup(destination); err != nil {
			t.Fatal(err)
		}
		copy, err := Open(destination)
		if err != nil {
			t.Fatalf("open concurrent backup %d: %v", i, err)
		}
		if err := copy.CheckIntegrity(); err != nil {
			_ = copy.Close()
			t.Fatalf("concurrent backup %d integrity: %v", i, err)
		}
		if got := copy.Stats().Nodes; got > writes {
			_ = copy.Close()
			t.Fatalf("concurrent backup %d has impossible node count %d", i, got)
		}
		if err := copy.Close(); err != nil {
			t.Fatal(err)
		}
	}

	writer.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if got := d.Stats().Nodes; got != writes {
		t.Fatalf("source lost concurrent writes: nodes=%d, want %d", got, writes)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileBackupArchiveRoundTrip(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.db")
	d, err := Open(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Query(`CREATE (a:Person {name: "Alice"})-[:KNOWS]->(b:Person {name: "Bob"})`); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.gqlb")
	if err := d.BackupArchive(archive); err != nil {
		t.Fatalf("archive backup: %v", err)
	}
	first, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	secondArchive := filepath.Join(t.TempDir(), "backup-2.gqlb")
	if err := d.BackupArchive(secondArchive); err != nil {
		t.Fatalf("second archive backup: %v", err)
	}
	second, err := os.ReadFile(secondArchive)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatal("repeated backups are not byte-identical")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	restoredPath := filepath.Join(t.TempDir(), "restored.db")
	if err := RestoreArchive(archive, restoredPath); err != nil {
		t.Fatalf("archive restore: %v", err)
	}
	restored, err := Open(restoredPath)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close() //nolint:errcheck
	if stats := restored.Stats(); stats.Nodes != 2 || stats.Relationships != 1 {
		t.Fatalf("restored stats = %+v, want 2 nodes/1 relationship", stats)
	}
}
