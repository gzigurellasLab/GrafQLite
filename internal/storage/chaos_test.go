package storage

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
	"github.com/gzigurellasLab/GrafQLite/internal/wal"
)

func TestCommitInjectedWALSyncFailureDoesNotPublishOrRecover(t *testing.T) {
	dir := t.TempDir()
	fail := true
	ds, err := OpenDurableWithHooks(dir, 0, nil, &wal.FaultHooks{BeforeSync: func(uint64, []byte) error {
		if fail {
			fail = false
			return errors.New("injected fsync failure")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 900}}); err == nil {
		t.Fatal("commit unexpectedly succeeded")
	}
	if ds.NodeCount() != 0 {
		t.Fatalf("failed commit published %d nodes", ds.NodeCount())
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.NodeCount() != 0 {
		t.Fatalf("failed commit became recoverable: %d nodes", reopened.NodeCount())
	}
}

func TestInvalidCommitDoesNotLeaveRecoverableWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = ds.Commit([]Mutation{{Op: opSetVector, ID: 1}})
	if err == nil {
		t.Fatal("invalid empty-vector commit unexpectedly succeeded")
	}
	if ds.NodeCount() != 0 || ds.LSN() != 0 {
		t.Fatalf("failed commit published state: nodes=%d lsn=%d", ds.NodeCount(), ds.LSN())
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen after failed commit: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.NodeCount() != 0 || reopened.LSN() != 0 {
		t.Fatalf("failed commit became recoverable: nodes=%d lsn=%d", reopened.NodeCount(), reopened.LSN())
	}
}

func TestCheckpointInjectedENOSPCPreservesPreviousSnapshotAndWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	snapshotPath := filepath.Join(dir, "snapshot.bin")
	before, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 2}}); err != nil {
		t.Fatal(err)
	}
	ds.testBeforeCheckpointWrite = func([]byte) error { return errors.New("injected ENOSPC") }
	if err := ds.Checkpoint(); err == nil {
		t.Fatal("checkpoint unexpectedly succeeded after injected ENOSPC")
	}
	after, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("failed checkpoint replaced the previous snapshot")
	}
	if _, err := os.Stat(snapshotPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("failed checkpoint left temporary snapshot: %v", err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.NodeCount() != 2 {
		t.Fatalf("WAL after failed checkpoint lost committed state: nodes=%d", reopened.NodeCount())
	}
}

func TestCheckpointInjectedFsyncFailurePreservesPreviousSnapshotAndWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	snapshotPath := filepath.Join(dir, "snapshot.bin")
	before, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 2}}); err != nil {
		t.Fatal(err)
	}
	ds.testBeforeCheckpointSync = func([]byte) error { return errors.New("injected fsync failure") }
	if err := ds.Checkpoint(); err == nil {
		t.Fatal("checkpoint unexpectedly succeeded after injected fsync failure")
	}
	after, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("failed checkpoint replaced the previous snapshot")
	}
	if _, err := os.Stat(snapshotPath + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("failed fsync checkpoint left temporary snapshot: %v", err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.NodeCount() != 2 {
		t.Fatalf("WAL after failed fsync checkpoint lost committed state: nodes=%d", reopened.NodeCount())
	}
}

// TestCrashHelperAfterCommit is run in a subprocess by
// TestCrashAfterConfirmedCommit. It deliberately exits without closing the
// store immediately after Commit returns, modelling a process crash after the
// durability point has been acknowledged to the caller.
func TestCrashHelperAfterCommit(t *testing.T) {
	if os.Getenv("GQLITE_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	ds, err := OpenDurable(os.Getenv("GQLITE_CRASH_DIR"), 0)
	if err != nil {
		os.Exit(20)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 700, Labels: []string{"Crash"}, Props: graph.Properties{"committed": true}}}); err != nil {
		os.Exit(21)
	}
	os.Exit(23)
}

func TestCrashHelperAfterWAL(t *testing.T) {
	if os.Getenv("GQLITE_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	ds, err := OpenDurable(os.Getenv("GQLITE_CRASH_DIR"), 0)
	if err != nil {
		os.Exit(30)
	}
	ds.testAfterWAL = func() { os.Exit(24) }
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 701, Labels: []string{"Crash"}, Props: graph.Properties{"wal": true}}}); err != nil {
		os.Exit(31)
	}
	os.Exit(32)
}

// TestCrashHelperAfterMassImportWAL simulates a bulk import whose complete
// transaction is durable in the WAL while the process dies before publication.
func TestCrashHelperAfterMassImportWAL(t *testing.T) {
	if os.Getenv("GQLITE_MASS_IMPORT_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	ds, err := OpenDurable(os.Getenv("GQLITE_CRASH_DIR"), 1<<20)
	if err != nil {
		os.Exit(40)
	}
	ds.testAfterWAL = func() { os.Exit(44) }
	batch := make([]Mutation, 0, 1000)
	for id := uint64(1); id <= 1000; id++ {
		batch = append(batch, Mutation{Op: opCreateNode, ID: id, Labels: []string{"Imported"}, Props: graph.Properties{"ordinal": int64(id)}})
	}
	if err := ds.Commit(batch); err != nil {
		os.Exit(41)
	}
	os.Exit(42)
}

// TestCrashAfterConfirmedCommit proves the process-level contract: once
// Commit has returned nil, an abrupt process death cannot lose that commit.
func TestCrashAfterConfirmedCommit(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperAfterCommit$")
	cmd.Env = append(os.Environ(),
		"GQLITE_CRASH_HELPER=1",
		"GQLITE_CRASH_DIR="+dir,
	)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 23 {
		t.Fatalf("crash helper exit = %v, want status 23", err)
	}

	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen after process crash: %v", err)
	}
	defer ds.Close() //nolint:errcheck
	n := ds.Graph().Node(700)
	if n == nil || n.Props["committed"] != true {
		t.Fatalf("confirmed commit lost after process crash: node=%v", n)
	}
}

// TestCrashAfterWALBeforePublish verifies recovery from the commit window in
// which the WAL is durable but the process has not published the new graph.
func TestCrashAfterWALBeforePublish(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperAfterWAL$")
	cmd.Env = append(os.Environ(),
		"GQLITE_CRASH_HELPER=1",
		"GQLITE_CRASH_DIR="+dir,
	)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 24 {
		t.Fatalf("crash-after-WAL helper exit = %v, want status 24", err)
	}
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen after WAL-window crash: %v", err)
	}
	defer ds.Close() //nolint:errcheck
	n := ds.Graph().Node(701)
	if n == nil || n.Props["wal"] != true {
		t.Fatalf("WAL-durable commit was not recovered: node=%v", n)
	}
}

// TestCrashAfterMassImportWAL verifies that a bulk import is all-or-nothing
// across the WAL-before-publication crash window.
func TestCrashAfterMassImportWAL(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperAfterMassImportWAL$")
	cmd.Env = append(os.Environ(),
		"GQLITE_MASS_IMPORT_HELPER=1",
		"GQLITE_CRASH_DIR="+dir,
	)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 44 {
		t.Fatalf("mass-import crash helper exit = %v, want status 44", err)
	}
	ds, err := OpenDurable(dir, 1<<20)
	if err != nil {
		t.Fatalf("reopen after mass-import crash: %v", err)
	}
	defer ds.Close() //nolint:errcheck
	if ds.NodeCount() != 1000 || ds.LSN() != 1 {
		t.Fatalf("recovered mass import nodes=%d lsn=%d, want 1000/1", ds.NodeCount(), ds.LSN())
	}
	for _, id := range []uint64{1, 500, 1000} {
		n := ds.Graph().Node(id)
		if n == nil || n.Props["ordinal"] != int64(id) {
			t.Fatalf("recovered imported node %d = %+v", id, n)
		}
	}
}

// TestCrashHelperDuringRecovery exits after replaying a prefix of the WAL.
// The next process must replay the complete WAL again and publish one coherent
// state; the partially recovered in-memory graph must never become durable.
func TestCrashHelperDuringRecovery(t *testing.T) {
	if os.Getenv("GQLITE_RECOVERY_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	_, err := openDurableWithRecoveryHook(os.Getenv("GQLITE_CRASH_DIR"), 0, nil, defaultLimits, nil, func(lsn uint64) {
		if lsn == 2 {
			os.Exit(66)
		}
	})
	if err != nil {
		os.Exit(60)
	}
	os.Exit(61)
}

func TestCrashDuringRecoveryReplaysCompleteWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	for id := uint64(1); id <= 3; id++ {
		if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: id, Labels: []string{"Recovery"}}}); err != nil {
			ds.Close() //nolint:errcheck
			t.Fatal(err)
		}
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperDuringRecovery$")
	cmd.Env = append(os.Environ(),
		"GQLITE_RECOVERY_CRASH_HELPER=1",
		"GQLITE_CRASH_DIR="+dir,
	)
	err = cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 66 {
		t.Fatalf("recovery crash helper exit = %v, want status 66", err)
	}

	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen after recovery crash: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.NodeCount() != 3 || reopened.LSN() != 3 {
		t.Fatalf("recovered state nodes=%d lsn=%d, want 3/3", reopened.NodeCount(), reopened.LSN())
	}
	for id := uint64(1); id <= 3; id++ {
		if node := reopened.Graph().Node(id); node == nil {
			t.Fatalf("recovered node %d is missing", id)
		}
	}
}

// TestCrashHelperAfterCheckpointRename exits after the checkpoint snapshot
// has been renamed and its directory synced, but before the WAL reset.
func TestCrashHelperAfterCheckpointRename(t *testing.T) {
	if os.Getenv("GQLITE_CHECKPOINT_CRASH_HELPER") != "1" {
		t.Skip("subprocess crash helper")
	}
	ds, err := OpenDurable(os.Getenv("GQLITE_CRASH_DIR"), 0)
	if err != nil {
		os.Exit(50)
	}
	if err := ds.Commit([]Mutation{
		{Op: opCreateNode, ID: 1, Labels: []string{"Checkpoint"}, Props: graph.Properties{"ordinal": int64(1)}},
		{Op: opCreateNode, ID: 8, Labels: []string{"Checkpoint"}, Props: graph.Properties{"ordinal": int64(8)}},
		{Op: opCreateRel, ID: 500, Type: "EDGE", Start: 1, End: 8, Props: graph.Properties{"weight": int64(7)}},
	}); err != nil {
		os.Exit(51)
	}
	ds.testAfterCheckpointRename = func() { os.Exit(56) }
	if err := ds.Checkpoint(); err != nil {
		os.Exit(52)
	}
	os.Exit(53)
}

// TestCrashAfterCheckpointRename proves recovery when the checkpoint is
// durable but the old WAL is still present. Recovery must not lose state or
// double-apply the idempotent checkpointed frame.
func TestCrashAfterCheckpointRename(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelperAfterCheckpointRename$")
	cmd.Env = append(os.Environ(),
		"GQLITE_CHECKPOINT_CRASH_HELPER=1",
		"GQLITE_CRASH_DIR="+dir,
	)
	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 56 {
		t.Fatalf("checkpoint crash helper exit = %v, want status 56", err)
	}

	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen after checkpoint crash: %v", err)
	}
	defer ds.Close() //nolint:errcheck
	if err := ds.CheckIntegrity(); err != nil {
		t.Fatalf("integrity after checkpoint crash: %v", err)
	}
	if ds.NodeCount() != 2 || ds.RelCount() != 1 || ds.LSN() != 1 {
		t.Fatalf("recovered checkpoint state nodes=%d rels=%d lsn=%d, want 2/1/1", ds.NodeCount(), ds.RelCount(), ds.LSN())
	}
	if n := ds.Graph().Node(8); n == nil || n.Props["ordinal"] != int64(8) {
		t.Fatalf("checkpointed node 8 = %+v", n)
	}
	if r := ds.Graph().Rel(500); r == nil || r.Props["weight"] != int64(7) {
		t.Fatalf("checkpointed relationship 500 = %+v", r)
	}
}

// TestConcurrentReadersObserveAtomicCommittedSnapshots exercises the reader
// side while writers publish many committed versions. A reader must never see
// an LSN and graph from different versions.
func TestConcurrentReadersObserveAtomicCommittedSnapshots(t *testing.T) {
	ds, err := OpenDurable(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer ds.Close() //nolint:errcheck

	const writes = 200
	const readers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, readers)
	for r := 0; r < readers; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < writes*20; i++ {
				lsn, g := ds.Snapshot()
				if g.NodeCount() != int(lsn) {
					errCh <- fmt.Errorf("snapshot skew: lsn=%d nodes=%d", lsn, g.NodeCount())
					return
				}
			}
		}()
	}
	for id := uint64(1); id <= writes; id++ {
		if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: id, Labels: []string{"Concurrent"}}}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	if ds.LSN() != writes || ds.NodeCount() != writes {
		t.Fatalf("final durable state lsn=%d nodes=%d, want %d", ds.LSN(), ds.NodeCount(), writes)
	}
}

// TestConcurrentWritersAndReaders exercises the complete embedded durability
// boundary: several writers commit concurrently while readers observe atomic
// snapshots. Every writer uses disjoint node IDs, so the final cardinality is
// an exact, independently checkable no-lost-commit invariant.
func TestConcurrentWritersAndReaders(t *testing.T) {
	ds, err := OpenDurable(t.TempDir(), 128)
	if err != nil {
		t.Fatal(err)
	}
	defer ds.Close() //nolint:errcheck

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
				if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: id, Labels: []string{"Concurrent"}}}); err != nil {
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
				lsn, g := ds.Snapshot()
				if g.NodeCount() > int(lsn) {
					errCh <- fmt.Errorf("snapshot contains more nodes than committed LSN: lsn=%d nodes=%d", lsn, g.NodeCount())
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
	if ds.LSN() != total || ds.NodeCount() != total {
		t.Fatalf("concurrent final state lsn=%d nodes=%d, want %d/%d", ds.LSN(), ds.NodeCount(), total, total)
	}

	dir := ds.Path()
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(dir, 128)
	if err != nil {
		t.Fatalf("reopen after concurrent commits: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.LSN() != total || reopened.NodeCount() != total {
		t.Fatalf("recovered concurrent state lsn=%d nodes=%d, want %d/%d", reopened.LSN(), reopened.NodeCount(), total, total)
	}
}

// newestSegPath returns the path of the single WAL segment used when OpenDurable is called with an unbounded segment size
// (0), which keeps every frame in one file for deterministic truncation.
func newestSegPath(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, "wal", "wal-00000001.seg")
}

// TestChaosTornWALAppendRecovery simulates a hard crash mid-write of a WAL frame (power loss / SIGKILL during the append). It
// truncates the segment to an offset inside the second commit's frame and asserts recovery yields exactly the last consistent
// prefix — every fully-written commit intact, the torn one dropped.
func TestChaosTornWALAppendRecovery(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0) // unbounded single segment
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var batchA []Mutation
	for id := uint64(1); id <= 5; id++ {
		batchA = append(batchA, Mutation{Op: opCreateNode, ID: id, Labels: []string{"A"}, Props: graph.Properties{"id": int64(id)}})
	}
	if err := ds.Commit(batchA); err != nil {
		t.Fatalf("Commit A: %v", err)
	}

	segPath := newestSegPath(t, dir)
	stA, err := os.Stat(segPath)
	if err != nil {
		t.Fatalf("stat after batch A: %v", err)
	}
	sizeAfterA := stA.Size()

	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 99, Labels: []string{"B"}, Props: graph.Properties{"id": int64(99)}}}); err != nil {
		t.Fatalf("Commit B: %v", err)
	}
	stB, err := os.Stat(segPath)
	if err != nil {
		t.Fatalf("stat after batch B: %v", err)
	}
	sizeAfterB := stB.Size()
	if sizeAfterB <= sizeAfterA {
		t.Fatalf("WAL segment did not grow after the second commit (%d -> %d)", sizeAfterA, sizeAfterB)
	}

	// Crash mid-append of batch B: cut the file to an offset inside its frame.
	ds.Close() //nolint:errcheck
	cut := sizeAfterA + (sizeAfterB-sizeAfterA)/2
	if err := os.Truncate(segPath, cut); err != nil {
		t.Fatalf("truncate WAL segment: %v", err)
	}

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen after torn WAL append: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	got := ds2.Graph()
	if n := got.NodeCount(); n != 5 {
		t.Fatalf("recovered NodeCount=%d, want 5 (batch A intact, torn batch B dropped)", n)
	}
	for id := uint64(1); id <= 5; id++ {
		if nd := got.Node(id); nd == nil || nd.Props["id"] != int64(id) {
			t.Fatalf("node %d missing or corrupted after torn-WAL recovery", id)
		}
	}
	if got.Node(99) != nil {
		t.Fatal("torn batch B node 99 must not be recovered")
	}
}

// TestChaosCheckpointRenameWindowRecovery simulates a crash in the gap between Checkpoint's atomic snapshot rename and its WAL
// Reset: the new whole-graph snapshot is on disk, but the log still holds every frame already folded into it. Recovery must load
// the snapshot AND replay those frames without double-applying or losing state — i.e., it must reproduce the exact pre-crash
// graph. This guards the invariant that mutation ops are safe to re-apply on top of their own final state (creates overwrite,
// sets are idempotent).
func TestChaosCheckpointRenameWindowRecovery(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	var ms []Mutation
	for id := uint64(1); id <= 8; id++ {
		ms = append(ms, Mutation{Op: opCreateNode, ID: id, Labels: []string{"N"}, Props: graph.Properties{"id": int64(id), "v": int64(id * 3)}})
	}
	ms = append(ms,
		Mutation{Op: opSetProp, Entity: entityNode, ID: 2, Key: "v", Value: int64(99)}, // overwrite an earlier value
		Mutation{Op: opCreateRel, ID: 500, Type: "E", Start: 1, End: 8, Props: graph.Properties{"w": int64(7)}},
	)
	if err := ds.Commit(ms); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	wantNodes, wantRels := ds.NodeCount(), ds.RelCount()
	if wantNodes != 8 || wantRels != 1 {
		t.Fatalf("pre-crash state unexpected: nodes=%d rels=%d, want 8/1", wantNodes, wantRels)
	}

	// Reproduce the crash window by hand: snapshot is on disk, WAL still holds the already-folded frames.
	snapPath := filepath.Join(dir, "snapshot.bin")
	if err := os.WriteFile(snapPath, MarshalBytes(ds.Graph()), 0o644); err != nil { //nolint:gosec
		t.Fatalf("write snapshot: %v", err)
	}
	ds.Close() //nolint:errcheck

	ds2, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Reopen in checkpoint-rename window: %v", err)
	}
	defer ds2.Close() //nolint:errcheck
	got := ds2.Graph()
	if got.NodeCount() != wantNodes || got.RelCount() != wantRels {
		t.Fatalf("recovered counts nodes=%d rels=%d, want %d/%d (snapshot + replayed frames must equal pre-crash state)",
			got.NodeCount(), got.RelCount(), wantNodes, wantRels)
	}
	for id := uint64(1); id <= 8; id++ {
		if nd := got.Node(id); nd == nil || nd.Props["id"] != int64(id) {
			t.Fatalf("node %d missing or corrupted after snapshot+WAL-window recovery", id)
		}
	}
	if v, ok := got.Node(2).Props["v"]; !ok || v.(int64) != 99 {
		t.Fatalf("node 2 prop v = %v (present=%v), want int64(99)", v, ok)
	}
	if r := got.Rel(500); r == nil || r.Props["w"] != int64(7) {
		t.Fatal("relationship 500 missing or corrupted after snapshot+WAL-window recovery")
	}
}

// TestChaosCorruptSnapshotFailsClosed verifies that a truncated (torn) whole-graph snapshot file does not silently yield a partial
// graph: the store must refuse to open rather than expose garbage. This is the fail-closed guarantee at the storage rename
// boundary — a torn replace cannot masquerade as valid data because snapshots are checksummed end-to-end.
func TestChaosCorruptSnapshotFailsClosed(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for id := uint64(1); id <= 5; id++ {
		if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: id, Labels: []string{"A"}, Props: graph.Properties{}}}); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}
	// Fold state into a real snapshot file so there is something to corrupt.
	if err := ds.Checkpoint(); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	ds.Close() //nolint:errcheck

	snapPath := filepath.Join(dir, "snapshot.bin")
	buf, err := os.ReadFile(snapPath)
	if err != nil || len(buf) < 32 {
		t.Fatalf("read snapshot for corruption (len=%d): %v", len(buf), err)
	}
	if err := os.WriteFile(snapPath, buf[:len(buf)/2], 0o644); err != nil { //nolint:gosec
		t.Fatalf("truncation write: %v", err)
	}

	if _, err := OpenDurable(dir, 0); err == nil {
		t.Fatal("expected open to fail on a torn snapshot file (fail-closed), got success")
	}
}

func TestIntegrityDetectsCorruptWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1, Labels: []string{"A"}}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 2, Labels: []string{"B"}}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	path := newestSegPath(t, dir)
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 8 {
		t.Fatalf("read WAL: len=%d err=%v", len(data), err)
	}
	data[len(data)-1] ^= 0xFF
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDurable(dir, 0); err == nil {
		t.Fatal("open accepted a checksum-corrupt WAL")
	}
}

func TestIntegrityAllowsTornFinalWAL(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1, Labels: []string{"Committed"}}}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	path := newestSegPath(t, dir)
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 5 {
		t.Fatalf("read WAL: len=%d err=%v", len(data), err)
	}
	if err := os.WriteFile(path, data[:len(data)-5], 0o644); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatalf("reopen after torn WAL tail: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if err := reopened.CheckIntegrity(); err != nil {
		t.Fatalf("integrity rejected expected torn final tail: %v", err)
	}
	if reopened.NodeCount() != 0 {
		t.Fatalf("torn-only commit unexpectedly recovered: nodes=%d", reopened.NodeCount())
	}
}

func TestRecoveryFailsClosedOnInvalidMutationPayload(t *testing.T) {
	dir := t.TempDir()
	ds, err := OpenDurable(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := wal.Open(filepath.Join(dir, "wal"), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(1, []byte{0xff, 0x00, 0x01}); err != nil {
		t.Fatal(err)
	}
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenDurable(dir, 0); err == nil {
		t.Fatal("recovery accepted a checksum-valid but malformed mutation payload")
	}
}
