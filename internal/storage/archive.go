package storage

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const backupArchiveComment = "GrafQLite backup v2"

const backupManifestName = ".gqlb-manifest"
const backupNativeFileName = "database.gqlite"

type backupManifest map[string]string

// BackupArchive writes a deterministic single-file backup container. The live
// database remains snapshot+WAL; this format is the portable single-file
// interchange/backup contract for the directory-backed engine.
func (ds *DurableStore) BackupArchive(destination string) error {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	if ds.closed {
		return fmt.Errorf("storage: store is closed")
	}
	if err := ds.checkpointLocked(); err != nil {
		return err
	}
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: backup destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	f, stage, err := createBackupArchiveStage(destination)
	if err != nil {
		return err
	}
	defer os.Remove(stage) //nolint:errcheck
	zw := zip.NewWriter(f)
	versionHeader := &zip.FileHeader{Name: ".gqlb-version", Method: zip.Store}
	versionHeader.SetModTime(time.Unix(0, 0).UTC())
	if w, createErr := zw.CreateHeader(versionHeader); createErr != nil {
		err = createErr
	} else if _, writeErr := w.Write([]byte(backupArchiveComment)); writeErr != nil {
		err = writeErr
	}
	var files []string
	manifest := backupManifest{}
	if err == nil {
		files, err = regularFiles(ds.dir)
	}
	if err == nil && len(files) > 0 {
		for _, file := range files {
			rel, relErr := filepath.Rel(ds.dir, file)
			if relErr != nil {
				err = relErr
				break
			}
			info, statErr := os.Stat(file)
			if statErr != nil {
				err = statErr
				break
			}
			// Checkpoint leaves an empty WAL segment whose sequence number
			// advances on every checkpoint. It is recreated on restore, so omit
			// it to keep archive bytes deterministic.
			if strings.HasPrefix(filepath.ToSlash(rel), "wal/") && info.Size() == 0 {
				continue
			}
			data, readErr := os.ReadFile(file)
			if readErr != nil {
				err = readErr
				break
			}
			sum := sha256.Sum256(data)
			manifest[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
			h := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Store}
			h.SetModTime(time.Unix(0, 0).UTC())
			w, createErr := zw.CreateHeader(h)
			if createErr != nil {
				err = createErr
				break
			}
			if _, writeErr := w.Write(data); writeErr != nil {
				err = writeErr
				break
			}
		}
	}
	if err == nil {
		data, marshalErr := json.Marshal(manifest)
		if marshalErr != nil {
			err = marshalErr
		} else {
			h := &zip.FileHeader{Name: backupManifestName, Method: zip.Store}
			h.SetModTime(time.Unix(0, 0).UTC())
			w, createErr := zw.CreateHeader(h)
			if createErr != nil {
				err = createErr
			} else if _, writeErr := w.Write(data); writeErr != nil {
				err = writeErr
			}
		}
	}
	if closeErr := zw.Close(); err == nil {
		err = closeErr
	}
	if syncErr := f.Sync(); err == nil {
		err = syncErr
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("storage: write backup archive: %w", err)
	}
	if err := publishSingleFileNoReplace(stage, destination); err != nil {
		return fmt.Errorf("storage: install backup archive: %w", err)
	}
	return nil
}

// writeBackupArchive writes the deterministic .gqlb container used by both
// directory-backed and native single-file databases.
func writeBackupArchive(destination string, files map[string][]byte) error {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: backup destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	f, stage, err := createBackupArchiveStage(destination)
	if err != nil {
		return err
	}
	defer os.Remove(stage) //nolint:errcheck
	zw := zip.NewWriter(f)
	writeEntry := func(name string, data []byte) error {
		h := &zip.FileHeader{Name: name, Method: zip.Store}
		h.SetModTime(time.Unix(0, 0).UTC())
		w, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	writeErr := writeEntry(".gqlb-version", []byte(backupArchiveComment))
	manifest := backupManifest{}
	var names []string
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	if writeErr == nil {
		for _, name := range names {
			data := files[name]
			sum := sha256.Sum256(data)
			manifest[name] = hex.EncodeToString(sum[:])
			if writeErr = writeEntry(name, data); writeErr != nil {
				break
			}
		}
	}
	if writeErr == nil {
		data, marshalErr := json.Marshal(manifest)
		if marshalErr != nil {
			writeErr = marshalErr
		} else {
			writeErr = writeEntry(backupManifestName, data)
		}
	}
	if closeErr := zw.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if syncErr := f.Sync(); writeErr == nil {
		writeErr = syncErr
	}
	if closeErr := f.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr == nil {
		writeErr = syncDirectory(filepath.Dir(destination))
	}
	if writeErr != nil {
		return fmt.Errorf("storage: write backup archive: %w", writeErr)
	}
	if err := publishSingleFileNoReplace(stage, destination); err != nil {
		return fmt.Errorf("storage: install backup archive: %w", err)
	}
	return nil
}

func createBackupArchiveStage(destination string) (*os.File, string, error) {
	pattern := "." + filepath.Base(destination) + ".tmp-*"
	f, err := os.CreateTemp(filepath.Dir(destination), pattern)
	if err != nil {
		return nil, "", fmt.Errorf("storage: create backup archive staging file: %w", err)
	}
	return f, f.Name(), nil
}

// RestoreArchive extracts a single-file backup into a new database directory.
// It rejects path traversal and refuses to overwrite an existing destination.
// Extraction happens in a sibling temporary directory and is published with a
// rename only after all entries, checksums, and directory syncs succeed.
func RestoreArchive(source, destination string) (err error) {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: restore destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	r, err := zip.OpenReader(source)
	if err != nil {
		return fmt.Errorf("storage: open backup archive: %w", err)
	}
	defer r.Close()
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, ".gqlb-restore-*")
	if err != nil {
		return fmt.Errorf("storage: create restore staging directory: %w", err)
	}
	defer func() {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
	}()
	versionSeen := false
	manifestSeen := false
	manifest := backupManifest{}
	type restoredFile struct {
		name string
		data []byte
	}
	var files []restoredFile
	for _, entry := range r.File {
		clean := path.Clean(entry.Name)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return fmt.Errorf("storage: unsafe backup entry %q", entry.Name)
		}
		if clean == backupNativeFileName {
			return fmt.Errorf("storage: native backup archive requires a .gqlite destination")
		}
		if clean == ".gqlb-version" {
			in, err := entry.Open()
			if err != nil {
				return err
			}
			data, readErr := io.ReadAll(in)
			_ = in.Close()
			if readErr != nil || string(data) != backupArchiveComment {
				return fmt.Errorf("storage: unsupported backup archive version")
			}
			versionSeen = true
			continue
		}
		if clean == backupManifestName {
			in, readErr := entry.Open()
			if readErr != nil {
				return readErr
			}
			data, readErr := io.ReadAll(in)
			_ = in.Close()
			if readErr != nil || json.Unmarshal(data, &manifest) != nil {
				return fmt.Errorf("storage: invalid backup manifest")
			}
			manifestSeen = true
			continue
		}
		if entry.FileInfo().IsDir() {
			continue
		}
		in, err := entry.Open()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(in)
		_ = in.Close()
		if readErr != nil {
			return fmt.Errorf("storage: restore %q: %w", entry.Name, readErr)
		}
		files = append(files, restoredFile{name: clean, data: data})
	}
	if !versionSeen || !manifestSeen {
		return fmt.Errorf("storage: unsupported backup archive version")
	}
	if len(files) != len(manifest) {
		return fmt.Errorf("storage: backup manifest/file count mismatch")
	}
	for _, file := range files {
		expected, ok := manifest[file.name]
		if !ok {
			return fmt.Errorf("storage: backup manifest missing entry %q", file.name)
		}
		sum := sha256.Sum256(file.data)
		if hex.EncodeToString(sum[:]) != expected {
			return fmt.Errorf("storage: backup checksum mismatch for %q", file.name)
		}
		target := filepath.Join(tmpDir, filepath.FromSlash(file.name))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644) //nolint:gosec
		if err == nil {
			_, err = out.Write(file.data)
			if err == nil {
				err = out.Sync()
			}
			if closeErr := out.Close(); err == nil {
				err = closeErr
			}
		}
		if err != nil {
			return fmt.Errorf("storage: restore %q: %w", file.name, err)
		}
	}
	if err := syncDirectoryTree(tmpDir); err != nil {
		return fmt.Errorf("storage: fsync restored staging directory: %w", err)
	}
	if err := os.Rename(tmpDir, destination); err != nil {
		return fmt.Errorf("storage: publish restored archive: %w", err)
	}
	tmpDir = ""
	if err := syncDirectory(parent); err != nil {
		return fmt.Errorf("storage: fsync restore parent directory: %w", err)
	}
	return nil
}

// RestoreNativeArchive validates and installs a native single-file database
// stored in a .gqlb container. The archive is never extracted into the final
// destination before its manifest and the single-file integrity are checked.
func RestoreNativeArchive(source, destination string) error {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: restore destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	r, err := zip.OpenReader(source)
	if err != nil {
		return fmt.Errorf("storage: open backup archive: %w", err)
	}
	defer r.Close()
	versionSeen, manifestSeen := false, false
	manifest := backupManifest{}
	var native []byte
	for _, entry := range r.File {
		clean := path.Clean(entry.Name)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return fmt.Errorf("storage: unsafe backup entry %q", entry.Name)
		}
		in, openErr := entry.Open()
		if openErr != nil {
			return openErr
		}
		data, readErr := io.ReadAll(in)
		_ = in.Close()
		if readErr != nil {
			return readErr
		}
		switch clean {
		case ".gqlb-version":
			if string(data) != backupArchiveComment {
				return fmt.Errorf("storage: unsupported backup archive version")
			}
			versionSeen = true
		case backupManifestName:
			if json.Unmarshal(data, &manifest) != nil {
				return fmt.Errorf("storage: invalid backup manifest")
			}
			manifestSeen = true
		case backupNativeFileName:
			if native != nil {
				return fmt.Errorf("storage: duplicate native backup entry")
			}
			native = data
		default:
			if !entry.FileInfo().IsDir() {
				return fmt.Errorf("storage: native backup contains unexpected entry %q", clean)
			}
		}
	}
	if !versionSeen || !manifestSeen || native == nil || len(manifest) != 1 {
		return fmt.Errorf("storage: invalid native backup archive")
	}
	expected, ok := manifest[backupNativeFileName]
	if !ok {
		return fmt.Errorf("storage: native backup manifest missing entry")
	}
	sum := sha256.Sum256(native)
	if hex.EncodeToString(sum[:]) != expected {
		return fmt.Errorf("storage: backup checksum mismatch for %q", backupNativeFileName)
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(destination), ".gqlb-native-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmp := filepath.Join(tmpDir, backupNativeFileName)
	if err := os.WriteFile(tmp, native, 0o600); err != nil {
		return err
	}
	return RestoreSingleFile(tmp, destination)
}

func regularFiles(root string) ([]string, error) {
	var files []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			if filepath.Base(path) == "database.lock" {
				return nil
			}
			if !info.Mode().IsRegular() {
				return fmt.Errorf("storage: unsupported backup entry %s", path)
			}
			files = append(files, path)
		}
		return nil
	})
	sort.Strings(files)
	return files, err
}
