package storage

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gzigurella/GrafQLite/internal/graph"
)

func TestSingleFileCrashHelperAfterSync(t *testing.T) {
	path := os.Getenv("GQLITE_SINGLE_FILE_CRASH_PATH")
	if path == "" || os.Getenv("GQLITE_SINGLE_FILE_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		os.Exit(51)
	}
	s.testAfterSync = func() { os.Exit(52) }
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 77, Props: graph.Properties{"confirmed": true}}}); err != nil {
		os.Exit(53)
	}
	os.Exit(54)
}

func TestSingleFileCrashAfterSyncRecoversCommit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.gqlite")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSingleFileCrashHelperAfterSync$")
	cmd.Env = append(os.Environ(), "GQLITE_SINGLE_FILE_CRASH_HELPER=1", "GQLITE_SINGLE_FILE_CRASH_PATH="+path)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 52 {
		t.Fatalf("single-file crash helper exit = %v, want status 52", err)
	}
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck
	n := s.Graph().Node(77)
	if n == nil || n.Props["confirmed"] != true || s.LSN() != 1 {
		t.Fatalf("confirmed single-file commit was not recovered: node=%v lsn=%d", n, s.LSN())
	}
}

func TestSingleFileCrashHelperAfterCheckpointRename(t *testing.T) {
	path := os.Getenv("GQLITE_SINGLE_FILE_CHECKPOINT_CRASH_PATH")
	if path == "" || os.Getenv("GQLITE_SINGLE_FILE_CHECKPOINT_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		os.Exit(55)
	}
	if err := s.Commit([]Mutation{
		{Op: opCreateNode, ID: 1, Labels: []string{"Checkpoint"}, Props: graph.Properties{"ordinal": int64(1)}},
		{Op: opCreateNode, ID: 8, Labels: []string{"Checkpoint"}, Props: graph.Properties{"ordinal": int64(8)}},
		{Op: opCreateRel, ID: 500, Type: "EDGE", Start: 1, End: 8, Props: graph.Properties{"weight": int64(7)}},
	}); err != nil {
		os.Exit(56)
	}
	s.testAfterCheckpointRename = func() { os.Exit(61) }
	if err := s.Checkpoint(); err != nil {
		os.Exit(57)
	}
	os.Exit(58)
}

func TestSingleFileCrashAfterCheckpointRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checkpoint-crash.gqlite")
	cmd := exec.Command(os.Args[0], "-test.run=^TestSingleFileCrashHelperAfterCheckpointRename$")
	cmd.Env = append(os.Environ(),
		"GQLITE_SINGLE_FILE_CHECKPOINT_CRASH_HELPER=1",
		"GQLITE_SINGLE_FILE_CHECKPOINT_CRASH_PATH="+path,
	)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 61 {
		t.Fatalf("single-file checkpoint crash helper exit = %v, want status 61", err)
	}

	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatalf("reopen after single-file checkpoint crash: %v", err)
	}
	defer s.Close() //nolint:errcheck
	if err := s.CheckIntegrity(); err != nil {
		t.Fatalf("single-file integrity after checkpoint crash: %v", err)
	}
	if s.Graph().NodeCount() != 2 || s.Graph().RelCount() != 1 || s.LSN() != 1 {
		t.Fatalf("recovered single-file state nodes=%d rels=%d lsn=%d, want 2/1/1", s.Graph().NodeCount(), s.Graph().RelCount(), s.LSN())
	}
	if n := s.Graph().Node(8); n == nil || n.Props["ordinal"] != int64(8) {
		t.Fatalf("single-file checkpointed node 8 = %+v", n)
	}
	if r := s.Graph().Rel(500); r == nil || r.Props["weight"] != int64(7) {
		t.Fatalf("single-file checkpointed relationship 500 = %+v", r)
	}
}

func TestSingleFileInvalidCommitDoesNotLeaveRecoverableFrame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.gqlite")
	s, err := OpenSingleFile(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opSetVector, ID: 1}}); err == nil {
		t.Fatal("invalid empty-vector commit unexpectedly succeeded")
	}
	if s.Graph().NodeCount() != 0 || s.LSN() != 0 {
		t.Fatalf("failed native commit published state: nodes=%d lsn=%d", s.Graph().NodeCount(), s.LSN())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 0)
	if err != nil {
		t.Fatalf("reopen after failed native commit: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.Graph().NodeCount() != 0 || reopened.LSN() != 0 {
		t.Fatalf("failed native commit became recoverable: nodes=%d lsn=%d", reopened.Graph().NodeCount(), reopened.LSN())
	}
}

func TestSingleFileCommitSyncFailureDoesNotLeaveRecoverableFrame(t *testing.T) {
	path := filepath.Join(t.TempDir(), "commit-sync-failure.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	s.testBeforeCommitSync = func() error { return fmt.Errorf("injected fsync failure") }
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"failed": true}}}); err == nil {
		t.Fatal("commit unexpectedly succeeded after injected fsync failure")
	}
	if s.Graph().NodeCount() != 0 || s.LSN() != 0 {
		t.Fatalf("failed commit published state: nodes=%d lsn=%d", s.Graph().NodeCount(), s.LSN())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatalf("reopen after failed commit: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.Graph().NodeCount() != 0 || reopened.LSN() != 0 {
		t.Fatalf("failed commit became recoverable: nodes=%d lsn=%d", reopened.Graph().NodeCount(), reopened.LSN())
	}
}

func TestSingleFileCommitRecoveryAndCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"name": "one"}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	beforeCompact, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(2); id <= 20; id++ {
		if err := s.Commit([]Mutation{{Op: opCreateNode, ID: id}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	afterCompact, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if afterCompact.Size() >= beforeCompact.Size()+int64(19*singleFrameHeader) {
		t.Fatalf("checkpoint did not compact single-file log: before=%d after=%d", beforeCompact.Size(), afterCompact.Size())
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 21}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.LSN() != 21 || reopened.Graph().NodeCount() != 21 {
		t.Fatalf("recovered lsn=%d nodes=%d, want 21/21", reopened.LSN(), reopened.Graph().NodeCount())
	}
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileCheckpointInjectedWriteFailurePreservesState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checkpoint-write-failure.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 2}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s.testBeforeCheckpointWrite = func([]byte) error { return fmt.Errorf("injected ENOSPC") }
	if err := s.Checkpoint(); err == nil {
		t.Fatal("checkpoint unexpectedly succeeded after injected write failure")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatal("failed single-file checkpoint replaced the previous file")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("failed single-file checkpoint left temporary file: %v", err)
	}
	if s.Graph().NodeCount() != 2 {
		t.Fatalf("failed checkpoint changed live state: nodes=%d", s.Graph().NodeCount())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileCheckpointInjectedSyncFailurePreservesState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "checkpoint-sync-failure.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 2}}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s.testBeforeCheckpointSync = func([]byte) error { return fmt.Errorf("injected fsync failure") }
	if err := s.Checkpoint(); err == nil {
		t.Fatal("checkpoint unexpectedly succeeded after injected sync failure")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, before) {
		t.Fatal("failed single-file fsync checkpoint replaced the previous file")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("failed single-file fsync checkpoint left temporary file: %v", err)
	}
	if s.Graph().NodeCount() != 2 {
		t.Fatalf("failed fsync checkpoint changed live state: nodes=%d", s.Graph().NodeCount())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestSingleFileConcurrentWritersAndReaders applies the same no-lost-commit
// invariant as the directory-backed durability test to the production
// single-file backend.
func TestSingleFileConcurrentWritersAndReaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	const writers = 6
	const commitsPerWriter = 40
	const total = writers * commitsPerWriter
	var wg sync.WaitGroup
	errCh := make(chan error, writers+8)
	for writer := 0; writer < writers; writer++ {
		writer := writer
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < commitsPerWriter; i++ {
				id := uint64(writer*commitsPerWriter + i + 1)
				if err := s.Commit([]Mutation{{Op: opCreateNode, ID: id}}); err != nil {
					errCh <- fmt.Errorf("writer %d commit %d: %w", writer, i, err)
					return
				}
			}
		}()
	}

	readersDone := make(chan struct{})
	var readers sync.WaitGroup
	for i := 0; i < 8; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-readersDone:
					return
				default:
				}
				lsn, g := s.Snapshot()
				if g.NodeCount() > int(lsn) {
					errCh <- fmt.Errorf("single-file snapshot skew: lsn=%d nodes=%d", lsn, g.NodeCount())
					return
				}
			}
		}()
	}

	wg.Wait()
	close(readersDone)
	readers.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if s.LSN() != total || s.Graph().NodeCount() != total {
		t.Fatalf("single-file final state lsn=%d nodes=%d, want %d/%d", s.LSN(), s.Graph().NodeCount(), total, total)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.LSN() != total || reopened.Graph().NodeCount() != total {
		t.Fatalf("single-file recovered state lsn=%d nodes=%d, want %d/%d", reopened.LSN(), reopened.Graph().NodeCount(), total, total)
	}
}

func TestSingleFileOversizedMutationIsRejectedBeforeAppend(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limited.gqlite")
	s, err := OpenSingleFileWithOptions(path, 1<<20, 128)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"payload": string(make([]byte, 512))}}}); err == nil {
		t.Fatal("oversized single-file transaction unexpectedly succeeded")
	}
	if s.LSN() != 0 || s.Graph().NodeCount() != 0 {
		t.Fatalf("oversized single-file transaction changed state: lsn=%d nodes=%d", s.LSN(), s.Graph().NodeCount())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFileWithOptions(path, 1<<20, 128)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.LSN() != 0 || reopened.Graph().NodeCount() != 0 {
		t.Fatalf("oversized single-file transaction became recoverable: lsn=%d nodes=%d", reopened.LSN(), reopened.Graph().NodeCount())
	}
}

func TestSingleFileOnlineBackupDuringConcurrentWrites(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "source.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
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
			if err := s.Commit([]Mutation{{Op: opCreateNode, ID: uint64(i + 1)}}); err != nil {
				errCh <- err
				return
			}
		}
	}()

	for i := 0; i < 4; i++ {
		backup := filepath.Join(root, fmt.Sprintf("backup-%d.gqlite", i))
		if err := s.Backup(backup); err != nil {
			t.Fatal(err)
		}
		copy, err := OpenSingleFile(backup, 1<<20)
		if err != nil {
			t.Fatalf("open concurrent single-file backup %d: %v", i, err)
		}
		if err := copy.CheckIntegrity(); err != nil {
			_ = copy.Close()
			t.Fatalf("single-file backup %d integrity: %v", i, err)
		}
		if got := copy.Graph().NodeCount(); got > writes {
			_ = copy.Close()
			t.Fatalf("single-file backup %d has impossible node count %d", i, got)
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
	if s.Graph().NodeCount() != writes || s.LSN() != writes {
		t.Fatalf("single-file source lost concurrent writes: nodes=%d lsn=%d, want %d", s.Graph().NodeCount(), s.LSN(), writes)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSingleFileTornTailIsRecovered(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, info.Size()-3); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.Graph().NodeCount() != 0 || reopened.LSN() != 0 {
		t.Fatalf("torn first commit was recovered: nodes=%d lsn=%d", reopened.Graph().NodeCount(), reopened.LSN())
	}
	trimmed, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if trimmed.Size() != 16 { // current single-file header; the torn mutation is gone
		t.Fatalf("recovered single-file size=%d, want header-only size 16", trimmed.Size())
	}
}

func TestSingleFileCorruptionFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-9] ^= 0x01
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSingleFile(path, 1<<20); err == nil {
		t.Fatal("corrupt single-file database opened successfully")
	}
}

func TestSingleFileFutureVersionFailsClosed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.gqlite")
	data := singleFileHeader()
	data[11] = 3
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenSingleFile(path, 1<<20); err == nil {
		t.Fatal("future single-file version opened successfully")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(data) {
		t.Fatal("future-version file was modified after failed open")
	}
}

func TestSingleFileV1MigratesToV2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-v1.gqlite")
	frame := encodeSingleFrame(singleMutationKind, 1, MarshalMutations([]Mutation{{Op: opCreateNode, ID: 42}}))
	data := append(singleFileHeaderV1Bytes(), frame...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if s.Graph().Node(42) == nil {
		t.Fatal("v1 mutation was lost during migration")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(migrated) < singleFileHeaderSize || binary.BigEndian.Uint32(migrated[8:12]) != singleFileVersion {
		t.Fatalf("migrated header = %x, want version %d", migrated[:min(len(migrated), singleFileHeaderSize)], singleFileVersion)
	}
}

func TestSingleFileBackupAndValidatedRestore(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source.gqlite")
	s, err := OpenSingleFile(source, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 9, Props: graph.Properties{"backup": true}}}); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), "backup.gqlite")
	if err := s.Backup(backup); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored.gqlite")
	if err := RestoreSingleFile(backup, restored); err != nil {
		t.Fatal(err)
	}
	r, err := OpenSingleFile(restored, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if r.Graph().Node(9) == nil || r.Graph().Node(9).Props["backup"] != true {
		t.Fatal("restored single-file graph lost committed data")
	}
	_ = r.Close()

	tampered := filepath.Join(t.TempDir(), "tampered.gqlite")
	data, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 0x01
	if err := os.WriteFile(tampered, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSingleFile(tampered, filepath.Join(t.TempDir(), "bad.gqlite")); err == nil {
		t.Fatal("tampered single-file restore unexpectedly succeeded")
	}
}

func TestSingleFileMetadataSurvivesCheckpointAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metadata.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutMetadata("schema/constraints", []byte(`{"version":1,"entries":[]}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	value, ok := reopened.Metadata("schema/constraints")
	if !ok || string(value) != `{"version":1,"entries":[]}` {
		t.Fatalf("metadata after reopen = %q, present=%v", value, ok)
	}
}
