package storage

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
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

func TestSingleFileInitializationRequiresParentDirectorySync(t *testing.T) {
	initialized, err := OpenSingleFile(filepath.Join(t.TempDir(), "success.gqlite"), 1<<20)
	if err != nil {
		t.Fatalf("initialize file and sync parent directory: %v", err)
	}
	if err := initialized.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "new.gqlite")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	store := &SingleFileStore{
		path: path,
		f:    f,
		g:    graph.New(),
		testSyncCreateDir: func(string) error {
			return fmt.Errorf("injected directory sync failure")
		},
	}
	err = store.load()
	if err == nil || !strings.Contains(err.Error(), "fsync single-file parent directory") {
		t.Fatalf("initialization error = %v, want parent-directory sync failure", err)
	}
	if closeErr := store.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != singleFileHeaderSize || string(data[:8]) != singleFileMagic {
		t.Fatalf("initialized file after directory-sync failure = %x, want valid header", data)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatalf("reopen valid initialized file: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	closed, err := os.OpenFile(filepath.Join(t.TempDir(), "closed.gqlite"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	writeFailure := &SingleFileStore{path: closed.Name(), f: closed}
	if err := writeFailure.initializeEmptyFile(); err == nil || !strings.Contains(err.Error(), "initialize single-file header") {
		t.Fatalf("closed-file initialization error = %v, want header write error", err)
	}

	syncPath := filepath.Join(t.TempDir(), "file-sync.gqlite")
	syncFile, err := os.OpenFile(syncPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	fileSyncFailure := &SingleFileStore{
		path: syncPath,
		f:    syncFile,
		testSyncCreateFile: func() error {
			return fmt.Errorf("injected file sync failure")
		},
	}
	if err := fileSyncFailure.initializeEmptyFile(); err == nil || !strings.Contains(err.Error(), "fsync initialized single-file database") {
		t.Fatalf("file-sync initialization error = %v, want file sync error", err)
	}
	if err := syncFile.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureDirectoryDurableSyncsNewAncestors(t *testing.T) {
	root := t.TempDir()
	createdPath := filepath.Join(root, "nested", "database-parent")
	var synced []string
	if err := ensureDirectoryDurable(createdPath, func(path string) error {
		synced = append(synced, path)
		return syncDirectory(path)
	}); err != nil {
		t.Fatalf("create durable parent hierarchy: %v", err)
	}
	if len(synced) != 2 || synced[0] != root || synced[1] != filepath.Join(root, "nested") {
		t.Fatalf("synced parent directories = %v, want [%s %s]", synced, root, filepath.Join(root, "nested"))
	}
	if err := ensureDirectoryDurable(createdPath, func(string) error {
		t.Fatal("existing directory unexpectedly triggered a parent sync")
		return nil
	}); err != nil {
		t.Fatalf("accept existing directory: %v", err)
	}

	failedPath := filepath.Join(root, "failure", "child")
	wantErr := fmt.Errorf("injected parent sync failure")
	if err := ensureDirectoryDurable(failedPath, func(string) error { return wantErr }); err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("sync failure = %v, want wrapped %v", err, wantErr)
	}

	filePath := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(filePath, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ensureDirectoryDurable(filepath.Join(filePath, "child"), syncDirectory); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("non-directory ancestor error = %v", err)
	}
}

func TestEnsureDirectoryDurableErrorPaths(t *testing.T) {
	root := t.TempDir()
	notADirectory := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(notADirectory, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantErr := fmt.Errorf("injected directory operation failure")
	tests := []struct {
		name  string
		path  string
		stat  func(string) (os.FileInfo, error)
		mkdir func(string, os.FileMode) error
		want  string
	}{
		{
			name:  "stat failure",
			path:  filepath.Join(root, "stat-error"),
			stat:  func(string) (os.FileInfo, error) { return nil, wantErr },
			mkdir: os.Mkdir,
			want:  wantErr.Error(),
		},
		{
			name:  "root missing",
			path:  string(filepath.Separator),
			stat:  func(string) (os.FileInfo, error) { return nil, os.ErrNotExist },
			mkdir: os.Mkdir,
			want:  os.ErrNotExist.Error(),
		},
		{
			name: "mkdir failure",
			path: filepath.Join(root, "mkdir-error"),
			stat: func(path string) (os.FileInfo, error) {
				if path == filepath.Join(root, "mkdir-error") {
					return nil, os.ErrNotExist
				}
				return os.Stat(path)
			},
			mkdir: func(string, os.FileMode) error { return wantErr },
			want:  wantErr.Error(),
		},
		{
			name: "mkdir already exists",
			path: filepath.Join(root, "existing-race"),
			stat: func(path string) (os.FileInfo, error) {
				if path == filepath.Join(root, "existing-race") {
					if _, err := os.Stat(path); err != nil {
						return nil, os.ErrNotExist
					}
				}
				return os.Stat(path)
			},
			mkdir: func(path string, mode os.FileMode) error {
				if err := os.Mkdir(path, mode); err != nil {
					return err
				}
				return os.ErrExist
			},
		},
		{
			name: "post-mkdir stat failure",
			path: filepath.Join(root, "post-stat-error"),
			stat: func(path string) (os.FileInfo, error) {
				if path == filepath.Join(root, "post-stat-error") {
					if _, err := os.Stat(path); err == nil {
						return nil, wantErr
					}
					return nil, os.ErrNotExist
				}
				return os.Stat(path)
			},
			mkdir: os.Mkdir,
			want:  wantErr.Error(),
		},
		{
			name: "post-mkdir non-directory race",
			path: filepath.Join(root, "post-mkdir-file"),
			stat: func(path string) (os.FileInfo, error) {
				if path == filepath.Join(root, "post-mkdir-file") {
					if _, err := os.Stat(path); err == nil {
						return os.Stat(notADirectory)
					}
					return nil, os.ErrNotExist
				}
				return os.Stat(path)
			},
			mkdir: func(path string, _ os.FileMode) error {
				if err := os.WriteFile(path, []byte("racing file"), 0o600); err != nil {
					return err
				}
				return os.ErrExist
			},
			want: "is not a directory",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := ensureDirectoryDurableWithOps(test.path, test.stat, test.mkdir, syncDirectory)
			if test.want == "" {
				if err != nil {
					t.Fatalf("directory operation failed: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("directory operation error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestSingleFileCreatesNestedParentDirectoriesDurably(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "nested", "graph.gqlite")
	store, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatalf("open nested single-file database: %v", err)
	}
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"durable": true}}}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatalf("reopen nested single-file database: %v", err)
	}
	defer reopened.Close() //nolint:errcheck
	if node := reopened.Graph().Node(1); node == nil || node.Props["durable"] != true {
		t.Fatalf("reopened nested database node = %#v", node)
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

func TestSingleFileCommitTxRejectsStaleStructuralWriteWithoutPartialWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transactions.gqlite")
	store, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit([]Mutation{
		{Op: opCreateNode, ID: 1, Props: graph.Properties{"value": int64(0)}},
		{Op: opCreateNode, ID: 2, Props: graph.Properties{"value": int64(0)}},
	}); err != nil {
		t.Fatal(err)
	}
	base := store.LSN()

	if err := store.CommitTx(base, []Mutation{{
		Op: opAddLabel, Entity: entityNode, ID: 1, Key: "first",
	}}); err != nil {
		t.Fatalf("commit against current snapshot: %v", err)
	}
	if err := store.CommitTx(base, []Mutation{{
		Op: opAddLabel, Entity: entityNode, ID: 1, Key: "stale",
	}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale commit error = %v, want ErrConflict", err)
	}
	if got := store.Graph().Node(1); !reflect.DeepEqual(got.Labels, []string{"first"}) {
		t.Fatalf("graph after rejected stale commit = %#v, want only first label", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if got := reopened.Graph().Node(1); !reflect.DeepEqual(got.Labels, []string{"first"}) {
		t.Fatalf("recovered graph after stale commit = %#v, want only first label", got)
	}
}

func TestSingleFileCommitTxRebasesPropertiesAndDropsWritesAfterDelete(t *testing.T) {
	store, err := OpenSingleFile(filepath.Join(t.TempDir(), "property-rebase.gqlite"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	if err := store.Commit([]Mutation{
		{Op: opCreateNode, ID: 1, Props: graph.Properties{"value": int64(0)}},
		{Op: opCreateNode, ID: 2, Props: graph.Properties{"value": int64(0)}},
	}); err != nil {
		t.Fatal(err)
	}
	base := store.LSN()
	if err := store.CommitTx(base, []Mutation{{
		Op: opSetProp, Entity: entityNode, ID: 1, Key: "value", Value: int64(1),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitTx(base, []Mutation{
		{Op: opSetProp, Entity: entityNode, ID: 1, Key: "value", Value: int64(2)},
		{Op: opSetProp, Entity: entityNode, ID: 1, Key: "other", Value: int64(3)},
	}); err != nil {
		t.Fatalf("rebase stale property delta: %v", err)
	}
	if got := store.Graph().Node(1).Props; got["value"] != int64(2) || got["other"] != int64(3) {
		t.Fatalf("rebased properties = %#v, want value=2 and other=3", got)
	}

	base = store.LSN()
	if err := store.CommitTx(base, []Mutation{{Op: opDeleteNode, ID: 1}}); err != nil {
		t.Fatalf("delete node: %v", err)
	}
	deletedLSN := store.LSN()
	if err := store.CommitTx(base, []Mutation{{
		Op: opSetProp, Entity: entityNode, ID: 1, Key: "late", Value: int64(4),
	}, {
		Op: opSetProp, Entity: entityNode, ID: 2, Key: "survivor", Value: true,
	}}); err != nil {
		t.Fatalf("rebase surviving property alongside stale deleted-row write: %v", err)
	}
	if store.LSN() != deletedLSN+1 || store.Graph().Node(1) != nil || store.Graph().Node(2).Props["survivor"] != true {
		t.Fatalf("rebased property batch state: lsn=%d deleted=%v survivor=%v", store.LSN(), store.Graph().Node(1), store.Graph().Node(2).Props)
	}
	noOpLSN := store.LSN()
	if err := store.CommitTx(base, []Mutation{{
		Op: opSetProp, Entity: entityNode, ID: 1, Key: "ignored", Value: true,
	}}); err != nil || store.LSN() != noOpLSN {
		t.Fatalf("fully dropped stale property batch err=%v lsn=%d, want nil and unchanged %d", err, store.LSN(), noOpLSN)
	}
	if err := store.CommitTx(store.LSN(), []Mutation{{
		Op: opSetProp, Entity: entityNode, ID: 999, Key: "missing", Value: true,
	}}); err == nil {
		t.Fatal("property mutation targeting a missing node unexpectedly succeeded")
	}
	if err := store.CommitTx(store.LSN()+1, []Mutation{{
		Op: opCreateNode, ID: 2,
	}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("future snapshot error = %v, want ErrConflict", err)
	}
	if err := store.CommitTx(store.LSN(), nil); err != nil {
		t.Fatalf("empty transaction: %v", err)
	}
}

func TestSingleFileCommitTxRebasesConcurrentNumericIncrements(t *testing.T) {
	path := filepath.Join(t.TempDir(), "increment-rebase.gqlite")
	store, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit([]Mutation{
		{Op: opCreateNode, ID: 1, Props: graph.Properties{"value": int64(0)}},
		{Op: opCreateNode, ID: 2},
		{Op: opCreateRel, ID: 1, Start: 1, End: 2, Type: "INCREMENT", Props: graph.Properties{"value": int64(0)}},
	}); err != nil {
		t.Fatal(err)
	}
	base := store.LSN()
	increment := func() Mutation {
		return Mutation{Op: opSetProp, Entity: entityNode, ID: 1, Key: "value", Value: int64(1), Additive: true, Delta: int64(1)}
	}
	if err := store.CommitTx(base, []Mutation{increment()}); err != nil {
		t.Fatalf("first increment: %v", err)
	}
	if err := store.CommitTx(base, []Mutation{increment()}); err != nil {
		t.Fatalf("rebased increment: %v", err)
	}
	if got := store.Graph().Node(1).Props["value"]; got != int64(2) {
		t.Fatalf("rebased increment value = %v, want 2", got)
	}
	relIncrement := Mutation{Op: opSetProp, Entity: entityRel, ID: 1, Key: "value", Value: int64(1), Additive: true, Delta: int64(1)}
	relBase := store.LSN()
	if err := store.CommitTx(relBase, []Mutation{relIncrement}); err != nil {
		t.Fatalf("first relationship increment: %v", err)
	}
	if err := store.CommitTx(relBase, []Mutation{relIncrement}); err != nil {
		t.Fatalf("rebased relationship increment: %v", err)
	}
	if got := store.Graph().Rel(1).Props["value"]; got != int64(2) {
		t.Fatalf("rebased relationship increment value = %v, want 2", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if got := reopened.Graph().Node(1).Props["value"]; got != int64(2) {
		t.Fatalf("reopened increment value = %v, want 2", got)
	}
	if got := reopened.Graph().Rel(1).Props["value"]; got != int64(2) {
		t.Fatalf("reopened relationship increment value = %v, want 2", got)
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

func TestSingleFileCheckpointPreservesConventionalTempFile(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "success"
		if fail {
			name = "failure"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "database.gqlite")
			s, err := OpenSingleFile(path, 1<<20)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
				t.Fatal(err)
			}
			sentinel := []byte("user-owned temp file")
			if err := os.WriteFile(path+".tmp", sentinel, 0o600); err != nil {
				t.Fatal(err)
			}
			if fail {
				s.testBeforeCheckpointWrite = func([]byte) error { return fmt.Errorf("injected ENOSPC") }
				if err := s.Checkpoint(); err == nil {
					t.Fatal("checkpoint unexpectedly succeeded")
				}
			} else if err := s.Checkpoint(); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path + ".tmp")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, sentinel) {
				t.Fatalf("checkpoint changed conventional temp file: %q", got)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".database.gqlite.tmp-") {
					t.Fatalf("checkpoint left staging file %q", entry.Name())
				}
			}
		})
	}
}

func TestSingleFileCheckpointStageCreationFailureKeepsStoreUsable(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "database.gqlite")
	s, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(root, "missing-directory", "database.gqlite")
	if err := s.Checkpoint(); err == nil {
		t.Fatal("checkpoint unexpectedly succeeded without a staging directory")
	}
	s.path = path
	if err := s.Commit([]Mutation{{Op: opCreateNode, ID: 2}}); err != nil {
		t.Fatalf("store unusable after staging failure: %v", err)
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
	data[11] = 4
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

func TestSingleFileV1MigratesToCurrentVersion(t *testing.T) {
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

func TestSingleFileV2MigratesToCurrentVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-v2.gqlite")
	header := make([]byte, singleFileHeaderSize)
	copy(header, singleFileMagic)
	binary.BigEndian.PutUint32(header[8:12], singleFileVersionV2)
	frame := encodeSingleFrame(singleMutationKind, 1, MarshalMutations([]Mutation{{Op: opCreateNode, ID: 43}}))
	data := append(header, frame...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if store.Graph().Node(43) == nil {
		t.Fatal("v2 mutation was lost during migration")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := binary.BigEndian.Uint32(migrated[8:12]); got != singleFileVersion {
		t.Fatalf("migrated version = %d, want %d", got, singleFileVersion)
	}
}

func TestSingleFileChangeBatchesCommitAndSurviveCheckpoint(t *testing.T) {
	path := filepath.Join(t.TempDir(), "changes.gqlite")
	store, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	change := []byte(`{"operation":"create","entity":"node","id":17}`)
	if err := store.SetChangeCaptureMode("FULL"); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitTxWithChanges(0, []Mutation{{Op: opCreateNode, ID: 17}}, change); err != nil {
		t.Fatal(err)
	}
	if got := store.ChangeBatchesAfter(0); len(got) != 1 || got[0].LSN != 1 || string(got[0].Data) != string(change) {
		t.Fatalf("change batches after initial commit = %#v", got)
	}
	if err := store.Checkpoint(); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if reopened.Graph().Node(17) == nil {
		t.Fatal("graph mutation was lost across checkpoint and reopen")
	}
	if got := reopened.ChangeBatchesAfter(0); len(got) != 1 || got[0].LSN != 1 || string(got[0].Data) != string(change) {
		t.Fatalf("change batches after checkpoint and reopen = %#v", got)
	}
	if got := reopened.ChangeBatchesAfter(1); len(got) != 0 {
		t.Fatalf("exclusive change cursor returned %#v", got)
	}
	got := reopened.ChangeBatchesAfter(0)
	got[0].Data[0] ^= 0xff
	if stored := reopened.ChangeBatchesAfter(0); string(stored[0].Data) != string(change) {
		t.Fatal("returned change payload aliases durable store state")
	}
}

func TestSingleFileChangeCaptureModeStartsFreshHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "change-mode.gqlite")
	store, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if got := store.ChangeCaptureMode(); got != "OFF" {
		t.Fatalf("new file capture mode = %q, want OFF", got)
	}
	if err := store.SetChangeCaptureMode("unknown"); err == nil {
		t.Fatal("invalid change capture mode was accepted")
	}
	if err := store.SetChangeCaptureMode("DIFF"); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitTxWithChanges(0, []Mutation{{Op: opCreateNode, ID: 23}}, []byte("first history")); err != nil {
		t.Fatal(err)
	}
	if err := store.SetChangeCaptureMode("OFF"); err != nil {
		t.Fatal(err)
	}
	if got := store.ChangeBatchesAfter(0); len(got) != 0 {
		t.Fatalf("disabled change history retained %#v", got)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenSingleFile(path, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close() //nolint:errcheck
	if got := reopened.ChangeCaptureMode(); got != "OFF" {
		t.Fatalf("reopened capture mode = %q, want OFF", got)
	}
	if got := reopened.ChangeBatchesAfter(0); len(got) != 0 {
		t.Fatalf("reopened disabled history retained %#v", got)
	}
	if err := reopened.CommitTxWithChanges(reopened.LSN(), []Mutation{{Op: opSetProp, Entity: entityNode, ID: 23, Key: "x", Value: 1}}, []byte("disabled")); err == nil {
		t.Fatal("change batch was accepted while capture was disabled")
	}
}

func TestSingleFileChangeBatchRollsBackWithFailedCommit(t *testing.T) {
	store, err := OpenSingleFile(filepath.Join(t.TempDir(), "failed-change.gqlite"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	store.testBeforeCommitSync = func() error { return fmt.Errorf("injected sync failure") }
	if err := store.CommitTxWithChanges(0, []Mutation{{Op: opCreateNode, ID: 21}}, []byte("event")); err == nil {
		t.Fatal("expected injected commit failure")
	}
	if store.Graph().Node(21) != nil {
		t.Fatal("failed commit published its graph mutation")
	}
	if got := store.ChangeBatchesAfter(0); len(got) != 0 {
		t.Fatalf("failed commit published change batches: %#v", got)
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

func TestRestoreSingleFileLeavesLegacySourceUnchanged(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "legacy-v1.gqlite")
	legacy := append(singleFileHeaderV1Bytes(), encodeSingleFrame(
		singleMutationKind,
		1,
		MarshalMutations([]Mutation{{Op: opCreateNode, ID: 84, Props: graph.Properties{"legacy": true}}}),
	)...)
	if err := os.WriteFile(source, legacy, 0o600); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "restored.gqlite")
	if err := RestoreSingleFile(source, destination); err != nil {
		t.Fatalf("restore legacy source: %v", err)
	}
	got, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(legacy) {
		t.Fatal("restoring a legacy backup modified the source file")
	}
	store, err := OpenSingleFile(destination, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	if node := store.Graph().Node(84); node == nil || node.Props["legacy"] != true {
		t.Fatalf("restored legacy data missing: %#v", node)
	}
}

func TestRestoreSingleFileDoesNotCreateMissingSource(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "missing.gqlite")
	destination := filepath.Join(root, "restored.gqlite")
	if err := RestoreSingleFile(source, destination); err == nil {
		t.Fatal("restore from a missing source unexpectedly succeeded")
	}
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatalf("missing restore source was created: err=%v", err)
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed restore left a destination: err=%v", err)
	}
}

func TestRestoreSingleFileRejectsInvalidInputsWithoutPublishing(t *testing.T) {
	root := t.TempDir()
	validSource := filepath.Join(root, "valid.gqlite")
	store, err := OpenSingleFile(validSource, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 85}}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	assertFailedWithoutDestination := func(name, source, destination string) {
		t.Helper()
		if err := RestoreSingleFile(source, destination); err == nil {
			t.Fatalf("%s: restore unexpectedly succeeded", name)
		}
		if _, err := os.Lstat(destination); err == nil {
			t.Fatalf("%s: failed restore left destination", name)
		}
	}

	locked, err := OpenSingleFile(validSource, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	assertFailedWithoutDestination("locked source", validSource, filepath.Join(root, "locked.gqlite"))
	if err := locked.Close(); err != nil {
		t.Fatal(err)
	}

	corrupt := filepath.Join(root, "corrupt.gqlite")
	if err := os.WriteFile(corrupt, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertFailedWithoutDestination("invalid source image", corrupt, filepath.Join(root, "corrupt-restore.gqlite"))

	oversized := filepath.Join(root, "oversized.gqlite")
	file, err := os.Create(oversized)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(DefaultMaxSnapshotBytes + 1); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	assertFailedWithoutDestination("oversized source", oversized, filepath.Join(root, "oversized-restore.gqlite"))

	parentFile := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(parentFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertFailedWithoutDestination("non-directory destination parent", validSource, filepath.Join(parentFile, "restore.gqlite"))

	existing := filepath.Join(root, "existing.gqlite")
	if err := os.WriteFile(existing, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSingleFile(validSource, existing); err == nil {
		t.Fatal("restore overwrote existing destination")
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "preserve" {
		t.Fatalf("existing destination = %q, err=%v", got, err)
	}

	badDestination := filepath.Join(root, "bad\x00destination.gqlite")
	if err := RestoreSingleFile(validSource, badDestination); err == nil {
		t.Fatal("restore accepted a destination path containing NUL")
	}
}

func TestRestoreSingleFileRejectsUnwritableDestinationDirectories(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.gqlite")
	store, err := OpenSingleFile(source, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	readonly := filepath.Join(root, "readonly")
	if err := os.Mkdir(readonly, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readonly, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(readonly, 0o700) //nolint:errcheck
	probe := filepath.Join(readonly, "write-probe")
	if f, err := os.OpenFile(probe, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		_ = f.Close()
		_ = os.Remove(probe)
		t.Skip("filesystem user can write despite read-only mode")
	}

	for _, destination := range []string{
		filepath.Join(readonly, "restore.gqlite"),
		filepath.Join(readonly, "child", "restore.gqlite"),
	} {
		if err := RestoreSingleFile(source, destination); err == nil {
			t.Fatalf("restore into unwritable directory %q unexpectedly succeeded", destination)
		}
		if _, err := os.Lstat(destination); err == nil {
			t.Fatalf("failed restore left destination %q", destination)
		}
	}
}

func TestRestoreSingleFileWithOpsCoversFailureStages(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.gqlite")
	store, err := OpenSingleFile(source, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name  string
		alter func(*singleFileRestoreOps, error)
	}{
		{"lock", func(ops *singleFileRestoreOps, injected error) {
			ops.lockSource = func(*os.File) error { return injected }
		}},
		{"source stat", func(ops *singleFileRestoreOps, injected error) {
			ops.statSource = func(*os.File) (os.FileInfo, error) { return nil, injected }
		}},
		{"stage creation", func(ops *singleFileRestoreOps, injected error) {
			ops.createStage = func(string) (*os.File, string, error) { return nil, "", injected }
		}},
		{"stage write", func(ops *singleFileRestoreOps, injected error) {
			ops.writeStage = func(out *os.File, _ io.Reader, _ int64) error {
				_ = out.Close()
				return injected
			}
		}},
		{"stage validation", func(ops *singleFileRestoreOps, injected error) {
			ops.validateStage = func(string) (*SingleFileStore, error) { return nil, injected }
		}},
		{"integrity validation", func(ops *singleFileRestoreOps, injected error) {
			ops.checkIntegrity = func(*SingleFileStore) error { return injected }
		}},
		{"validated close", func(ops *singleFileRestoreOps, injected error) {
			ops.closeValidated = func(db *SingleFileStore) error {
				_ = db.Close()
				return injected
			}
		}},
		{"publication", func(ops *singleFileRestoreOps, injected error) {
			ops.publish = func(string, string) error { return injected }
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ops := defaultSingleFileRestoreOps()
			injected := fmt.Errorf("injected %s failure", tc.name)
			tc.alter(&ops, injected)
			destination := filepath.Join(root, tc.name+"-restore.gqlite")
			if err := restoreSingleFileWithOps(source, destination, ops); err == nil {
				t.Fatal("restore unexpectedly succeeded")
			}
			if _, err := os.Lstat(destination); err == nil {
				t.Fatal("failed restore published a destination")
			}
		})
	}

	t.Run("non-contention lock failure", func(t *testing.T) {
		ops := defaultSingleFileRestoreOps()
		ops.lockSource = func(*os.File) error { return syscall.EPERM }
		if err := restoreSingleFileWithOps(source, filepath.Join(root, "lock-error.gqlite"), ops); err == nil {
			t.Fatal("unexpected lock error succeeded")
		}
	})
}

func TestSingleFileBackupAndRestorePreserveConventionalTempFiles(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.gqlite")
	store, err := OpenSingleFile(source, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 73, Props: graph.Properties{"preserved": true}}}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}

	backup := filepath.Join(root, "backup.gqlite")
	backupTemp := backup + ".tmp"
	if err := os.WriteFile(backupTemp, []byte("user backup data"), 0o600); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	if err := store.Backup(backup); err != nil {
		_ = store.Close()
		t.Fatalf("backup with conventional temp-path file present: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(backupTemp); err != nil || string(got) != "user backup data" {
		t.Fatalf("backup temp-path sentinel = %q, err=%v", got, err)
	}

	restored := filepath.Join(root, "restored.gqlite")
	restoreTemp := restored + ".tmp"
	if err := os.WriteFile(restoreTemp, []byte("user restore data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreSingleFile(backup, restored); err != nil {
		t.Fatalf("restore with conventional temp-path file present: %v", err)
	}
	if got, err := os.ReadFile(restoreTemp); err != nil || string(got) != "user restore data" {
		t.Fatalf("restore temp-path sentinel = %q, err=%v", got, err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".backup.gqlite.tmp-") || strings.HasPrefix(entry.Name(), ".restored.gqlite.tmp-") {
			t.Fatalf("single-file operation leaked its staging file: %q", entry.Name())
		}
	}
	check, err := OpenSingleFile(restored, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close() //nolint:errcheck
	if node := check.Graph().Node(73); node == nil || node.Props["preserved"] != true {
		t.Fatalf("restored data missing despite preserving sentinel: %#v", node)
	}
}

func TestPublishSingleFileNoReplaceDoesNotOverwriteDestination(t *testing.T) {
	root := t.TempDir()
	destination := filepath.Join(root, "database.gqlite")
	if err := os.WriteFile(destination, []byte("existing destination"), 0o600); err != nil {
		t.Fatal(err)
	}
	stage, err := os.CreateTemp(root, ".database.gqlite.tmp-*")
	if err != nil {
		t.Fatal(err)
	}
	stagePath := stage.Name()
	defer os.Remove(stagePath) //nolint:errcheck
	if _, err := stage.Write([]byte("new backup")); err != nil {
		_ = stage.Close()
		t.Fatal(err)
	}
	if err := stage.Sync(); err != nil {
		_ = stage.Close()
		t.Fatal(err)
	}
	if err := stage.Close(); err != nil {
		t.Fatal(err)
	}
	if err := publishSingleFileNoReplace(stagePath, destination); err == nil {
		t.Fatal("publishing over an existing destination succeeded")
	}
	got, err := os.ReadFile(destination)
	if err != nil || string(got) != "existing destination" {
		t.Fatalf("existing destination = %q, err=%v", got, err)
	}
}

func TestCreateSingleFileStageRejectsMissingParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "database.gqlite")
	if stage, name, err := createSingleFileStage(path); err == nil {
		_ = stage.Close()
		_ = os.Remove(name)
		t.Fatal("staging file was created without its parent directory")
	}
}

func TestWriteSingleFileRestoreStageHandlesCopyAndDurabilityErrors(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		out, err := os.CreateTemp(t.TempDir(), "restore-stage")
		if err != nil {
			t.Fatal(err)
		}
		if err := writeSingleFileRestoreStage(out, strings.NewReader("db"), 2, out.Sync, out.Close); err != nil {
			t.Fatalf("write restore stage: %v", err)
		}
	})

	t.Run("bounded copy", func(t *testing.T) {
		out, err := os.CreateTemp(t.TempDir(), "restore-stage")
		if err != nil {
			t.Fatal(err)
		}
		closed := false
		err = writeSingleFileRestoreStage(out, strings.NewReader("too large"), 2, out.Sync, func() error {
			closed = true
			return out.Close()
		})
		if err == nil || !closed {
			t.Fatalf("oversized stage err=%v closed=%v", err, closed)
		}
	})

	t.Run("copy error", func(t *testing.T) {
		out, err := os.CreateTemp(t.TempDir(), "restore-stage")
		if err != nil {
			t.Fatal(err)
		}
		reader, writer := io.Pipe()
		wantErr := fmt.Errorf("injected read failure")
		if err := writer.CloseWithError(wantErr); err != nil {
			t.Fatal(err)
		}
		closed := false
		gotErr := writeSingleFileRestoreStage(out, reader, 16, out.Sync, func() error {
			closed = true
			return out.Close()
		})
		_ = reader.Close()
		if gotErr == nil || !closed {
			t.Fatalf("copy failure err=%v closed=%v", gotErr, closed)
		}
	})

	t.Run("sync error", func(t *testing.T) {
		out, err := os.CreateTemp(t.TempDir(), "restore-stage")
		if err != nil {
			t.Fatal(err)
		}
		wantErr := fmt.Errorf("injected sync failure")
		gotErr := writeSingleFileRestoreStage(out, strings.NewReader("db"), 16, func() error {
			return wantErr
		}, out.Close)
		if gotErr != wantErr {
			t.Fatalf("sync failure err=%v, want %v", gotErr, wantErr)
		}
	})

	t.Run("close error", func(t *testing.T) {
		out, err := os.CreateTemp(t.TempDir(), "restore-stage")
		if err != nil {
			t.Fatal(err)
		}
		wantErr := fmt.Errorf("injected close failure")
		gotErr := writeSingleFileRestoreStage(out, strings.NewReader("db"), 16, func() error {
			return nil
		}, func() error {
			_ = out.Close()
			return wantErr
		})
		if gotErr != wantErr {
			t.Fatalf("close failure err=%v, want %v", gotErr, wantErr)
		}
	})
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
