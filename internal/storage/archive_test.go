package storage

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

func TestVersionedNativeBackupFixtureRestores(t *testing.T) {
	encoded, err := os.ReadFile(filepath.Join("testdata", "backup-v2.gqlb.b64"))
	if err != nil {
		t.Fatal(err)
	}
	archive, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "fixture.gqlb")
	if err := os.WriteFile(source, archive, 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "restored.gqlite")
	if err := RestoreNativeArchive(source, destination); err != nil {
		t.Fatalf("restore versioned fixture: %v", err)
	}
	store, err := OpenSingleFile(destination, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	node := store.Graph().Node(0)
	if node == nil || node.Props["id"] != int64(42) || node.Props["kind"] != "archive-v2" {
		t.Fatalf("fixture restore produced unexpected node: %#v", node)
	}
	if err := store.CheckIntegrity(); err != nil {
		t.Fatalf("fixture restore integrity: %v", err)
	}
}

func TestNativeBackupArchiveRestoresLegacyNativeV1(t *testing.T) {
	root := t.TempDir()
	legacy := append(singleFileHeaderV1Bytes(), encodeSingleFrame(
		singleMutationKind,
		1,
		MarshalMutations([]Mutation{{Op: opCreateNode, ID: 42, Props: graph.Properties{"legacy": true}}}),
	)...)
	archive := filepath.Join(root, "legacy-native.gqlb")
	if err := writeBackupArchive(archive, map[string][]byte{backupNativeFileName: legacy}); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "restored.gqlite")
	if err := RestoreNativeArchive(archive, destination); err != nil {
		t.Fatalf("restore legacy native archive: %v", err)
	}
	store, err := OpenSingleFile(destination, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close() //nolint:errcheck
	if node := store.Graph().Node(42); node == nil || node.Props["legacy"] != true {
		t.Fatalf("legacy native archive lost node: %#v", node)
	}
	if err := store.CheckIntegrity(); err != nil {
		t.Fatalf("legacy native archive integrity: %v", err)
	}
}

func TestBackupArchivesPublishFromUniqueStages(t *testing.T) {
	for _, backend := range []string{"native", "directory"} {
		t.Run(backend, func(t *testing.T) {
			root := t.TempDir()
			var backup func(string) error
			var closeStore func() error
			if backend == "native" {
				store, err := OpenSingleFile(filepath.Join(root, "source.gqlite"), 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				backup = store.BackupArchive
				closeStore = store.Close
			} else {
				store, err := OpenDurable(filepath.Join(root, "source"), 0)
				if err != nil {
					t.Fatal(err)
				}
				backup = store.BackupArchive
				closeStore = store.Close
			}
			defer func() {
				if err := closeStore(); err != nil {
					t.Error(err)
				}
			}()

			destination := filepath.Join(root, "backup.gqlb")
			sentinel := []byte("user-owned temp file")
			if err := os.WriteFile(destination+".tmp", sentinel, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := backup(destination); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(destination + ".tmp")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, sentinel) {
				t.Fatalf("archive changed conventional temp file: %q", got)
			}
			reader, err := zip.OpenReader(destination)
			if err != nil {
				t.Fatalf("published archive is invalid: %v", err)
			}
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(destination)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0o077 != 0 {
				t.Fatalf("backup archive permissions = %o, want owner-only", info.Mode().Perm())
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".backup.gqlb.tmp-") {
					t.Fatalf("archive writer left staging file %q", entry.Name())
				}
			}
		})
	}
}

func TestCreateBackupArchiveStageFailure(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(file, []byte("caller data"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, stage, err := createBackupArchiveStage(filepath.Join(file, "backup.gqlb"))
	if err == nil || f != nil || stage != "" {
		t.Fatalf("createBackupArchiveStage on invalid parent = (%v, %q, %v)", f, stage, err)
	}
}

func TestWriteBackupArchiveWriteFailureDoesNotPublishOrTouchTempSentinel(t *testing.T) {
	root := t.TempDir()
	destination := filepath.Join(root, "failed.gqlb")
	sentinel := []byte("user-owned temp file")
	if err := os.WriteFile(destination+".tmp", sentinel, 0o600); err != nil {
		t.Fatal(err)
	}
	longZipEntryName := strings.Repeat("x", 1<<16)
	if err := writeBackupArchive(destination, map[string][]byte{longZipEntryName: []byte("payload")}); err == nil {
		t.Fatal("archive writer unexpectedly accepted an entry name too long for ZIP")
	}
	if _, err := os.Stat(destination); err == nil {
		t.Fatal("failed archive unexpectedly published destination")
	}
	got, err := os.ReadFile(destination + ".tmp")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, sentinel) {
		t.Fatalf("failed archive changed conventional temp file: %q", got)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".failed.gqlb.tmp-") {
			t.Fatalf("failed archive left staging file %q", entry.Name())
		}
	}
}

func TestRestoreArchiveRejectsManifestMismatch(t *testing.T) {
	source := filepath.Join(t.TempDir(), "source")
	ds, err := OpenDurable(source, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"name": "safe"}}}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "backup.gqlb")
	if err := ds.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var tampered bytes.Buffer
	writer := zip.NewWriter(&tampered)
	for _, entry := range reader.File {
		in, err := entry.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(in)
		_ = in.Close()
		if err != nil {
			t.Fatal(err)
		}
		if entry.Name == "snapshot.bin" && len(content) > 0 {
			content[len(content)-1] ^= 0x01
		}
		header := entry.FileHeader
		out, err := writer.CreateHeader(&header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := out.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	tamperedPath := filepath.Join(t.TempDir(), "tampered.gqlb")
	if err := os.WriteFile(tamperedPath, tampered.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "restored")
	if err := RestoreArchive(tamperedPath, destination); err == nil {
		t.Fatal("tampered archive restored successfully")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed restore left destination behind: %v", err)
	}
}

func TestRestoreArchiveRejectsNativeArchiveForDirectoryDestination(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.gqlite")
	store, err := OpenSingleFile(source, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 1, Props: graph.Properties{"name": "native"}}}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "native.gqlb")
	if err := store.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(root, "restored.db")
	if err := RestoreArchive(archive, destination); err == nil {
		t.Fatal("native archive was accepted as a directory-backed restore")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("rejected restore left destination behind: %v", err)
	}
}

func TestRestoreArchiveRejectsUnsupportedVersionsWithoutOutput(t *testing.T) {
	for _, version := range []string{"GrafQLite backup v1", "GrafQLite backup v99"} {
		t.Run(version, func(t *testing.T) {
			var data bytes.Buffer
			writer := zip.NewWriter(&data)
			header := &zip.FileHeader{Name: ".gqlb-version", Method: zip.Store}
			entry, err := writer.CreateHeader(header)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := entry.Write([]byte(version)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			source := filepath.Join(t.TempDir(), "future.gqlb")
			if err := os.WriteFile(source, data.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(t.TempDir(), "restored")
			if err := RestoreArchive(source, destination); err == nil {
				t.Fatal("unsupported archive version restored successfully")
			}
			if _, err := os.Stat(destination); !os.IsNotExist(err) {
				t.Fatalf("unsupported archive restore left destination behind: %v", err)
			}
		})
	}
}

func TestRestoreArchiveRejectsUnsafePaths(t *testing.T) {
	for _, entryName := range []string{"../escape", "/absolute/escape"} {
		t.Run(entryName, func(t *testing.T) {
			var data bytes.Buffer
			writer := zip.NewWriter(&data)
			version, err := writer.Create(".gqlb-version")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := version.Write([]byte(backupArchiveComment)); err != nil {
				t.Fatal(err)
			}
			unsafe, err := writer.Create(entryName)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := unsafe.Write([]byte("must not be extracted")); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}

			root := t.TempDir()
			source := filepath.Join(root, "unsafe.gqlb")
			if err := os.WriteFile(source, data.Bytes(), 0o644); err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(root, "restored")
			if err := RestoreArchive(source, destination); err == nil {
				t.Fatal("unsafe archive path restored successfully")
			}
			if _, err := os.Stat(destination); !os.IsNotExist(err) {
				t.Fatalf("unsafe restore left destination behind: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, "escape")); !os.IsNotExist(err) {
				t.Fatalf("unsafe restore escaped into source directory: %v", err)
			}
		})
	}
}

func TestRestoreArchiveCleansStagingOnExtractionFailure(t *testing.T) {
	root := t.TempDir()
	archive := filepath.Join(root, "conflicting.gqlb")
	if err := writeBackupArchive(archive, map[string][]byte{
		"a":   []byte("file"),
		"a/b": []byte("conflicts with file a"),
	}); err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(root, "restored")
	if err := RestoreArchive(archive, destination); err == nil {
		t.Fatal("archive with conflicting extraction paths restored successfully")
	}
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatalf("failed restore left destination behind: %v", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".gqlb-restore-") {
			t.Fatalf("failed restore left staging directory %q", entry.Name())
		}
	}
}

func TestArchiveOperationsRefuseExistingDestinations(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	ds, err := OpenDurable(source, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := ds.Commit([]Mutation{{Op: opCreateNode, ID: 1}}); err != nil {
		ds.Close() //nolint:errcheck
		t.Fatal(err)
	}
	archive := filepath.Join(root, "backup.gqlb")
	if err := ds.BackupArchive(archive); err != nil {
		ds.Close() //nolint:errcheck
		t.Fatal(err)
	}
	before, err := os.ReadFile(archive)
	if err != nil {
		ds.Close() //nolint:errcheck
		t.Fatal(err)
	}
	if err := ds.BackupArchive(archive); err == nil {
		ds.Close() //nolint:errcheck
		t.Fatal("backup overwrote an existing archive")
	}
	after, err := os.ReadFile(archive)
	if err != nil {
		ds.Close() //nolint:errcheck
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		ds.Close() //nolint:errcheck
		t.Fatal("existing archive changed after rejected backup")
	}
	if err := ds.Close(); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(root, "existing")
	if err := os.MkdirAll(destination, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(destination, "sentinel")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RestoreArchive(archive, destination); err == nil {
		t.Fatal("restore overwrote an existing destination")
	}
	got, err := os.ReadFile(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "keep" {
		t.Fatalf("existing destination changed after rejected restore: %q", got)
	}
}

func TestNativeBackupArchiveRoundTrip(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.gqlite")
	store, err := OpenSingleFile(source, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Commit([]Mutation{{Op: opCreateNode, ID: 42, Props: graph.Properties{"kind": "native"}}}); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "backup.gqlb")
	if err := store.BackupArchive(archive); err != nil {
		t.Fatal(err)
	}
	secondArchive := filepath.Join(root, "backup-second.gqlb")
	if err := store.BackupArchive(secondArchive); err != nil {
		t.Fatal(err)
	}
	firstBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	secondBytes, err := os.ReadFile(secondArchive)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(firstBytes, secondBytes) {
		t.Fatal("native backup archives are not byte-for-byte deterministic")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(root, "restored.gqlite")
	if err := RestoreNativeArchive(archive, restored); err != nil {
		t.Fatal(err)
	}
	check, err := OpenSingleFile(restored, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close() //nolint:errcheck
	node := check.Graph().Node(42)
	if node == nil || node.Props["kind"] != "native" {
		t.Fatalf("native archive restore lost node: %#v", node)
	}
	if err := check.CheckIntegrity(); err != nil {
		t.Fatal(err)
	}
}
