package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// backupFolder has archives. It is a directory, or a folder in cloud storage
// such as s3://bucket/backups.
type backupFolder string

func openBackupFolder(name string) (backupFolder, error) {
	name = strings.TrimPrefix(name, "file://")
	if !backupFolder(name).inCloud() {
		return backupFolder(name), nil
	}
	if err := cloudstorage.CheckFolder(name); err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	return backupFolder(strings.TrimRight(name, "/")), nil
}

func (f backupFolder) inCloud() bool { return strings.Contains(string(f), "://") }

// workplace makes a temporary directory for an archive that is not complete.
func (f backupFolder) workplace(temporary string) (string, error) {
	if f.inCloud() {
		return os.MkdirTemp(temporary, ".backup-*")
	}
	// An archive can get its name only where it is.
	if err := os.MkdirAll(string(f), 0o750); err != nil {
		return "", err
	}
	return os.MkdirTemp(string(f), ".backup-*")
}

// archives returns the archives of running databases.
func (f backupFolder) archives(ctx context.Context) (files []storage.BackupFile, problems []error, err error) {
	if !f.inCloud() {
		return storage.BackupsIn(string(f))
	}
	entries, err := cloudstorage.List(ctx, string(f), cypher.CloudOptions())
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", f, err)
	}
	for _, entry := range entries {
		address, err := url.Parse(entry.URI)
		if err != nil {
			return nil, nil, err
		}
		if !isArchive(address.Path) {
			continue
		}
		information, err := storage.ReadBackupInformationFrom(cloudstorage.At(ctx, entry, cypher.CloudOptions()), entry.Size)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", entry.URI, err))
			continue
		}
		files = append(files, storage.BackupFile{Path: entry.URI, BackupInformation: information})
	}
	return files, problems, nil
}

// backups are the archives of a folder.
type backups struct {
	folder   backupFolder
	files    []storage.BackupFile
	problems []error
	named    *storage.BackupFile // nil if the whole folder was named
}

// openBackups reads the archives that a path names: one, or those of a folder.
func openBackups(ctx context.Context, name string) (b backups, err error) {
	name = strings.TrimPrefix(name, "file://")
	folder := name
	cloud := backupFolder(name).inCloud()
	if cloud && isArchive(name) {
		folder = name[:strings.LastIndex(name, "/")]
	} else if !cloud {
		status, err := os.Stat(name)
		if err != nil {
			return b, err
		}
		if !status.IsDir() {
			information, err := storage.ReadBackupInformation(name)
			if err != nil {
				return b, err
			}
			folder, b.named = filepath.Dir(name), &storage.BackupFile{Path: name, BackupInformation: information}
		}
	}
	if b.folder, err = openBackupFolder(folder); err != nil {
		return b, err
	}
	if b.files, b.problems, err = b.folder.archives(ctx); err != nil {
		return b, err
	}
	if cloud && isArchive(name) {
		wanted, err := url.Parse(name)
		if err != nil {
			return b, err
		}
		for i, file := range b.files {
			if address, err := url.Parse(file.Path); err == nil && path.Base(address.Path) == path.Base(wanted.Path) {
				b.named = &b.files[i]
			}
		}
		if b.named == nil {
			return b, errors.Join(append(b.problems, fmt.Errorf("%s: there is no such archive of a running database", name))...)
		}
	}
	return b, nil
}

// fetch returns a file with an archive, which is in the workplace if it comes
// from cloud storage.
func (f backupFolder) fetch(ctx context.Context, archive, workplace string) (string, error) {
	if !f.inCloud() {
		return archive, nil
	}
	response, err := cloudstorage.Get(ctx, archive, cypher.CloudOptions())
	if err != nil {
		return "", fmt.Errorf("%s: %w", archive, err)
	}
	defer response.Body.Close()
	out, err := os.CreateTemp(workplace, "archive-*")
	if err != nil {
		return "", err
	}
	_, err = io.Copy(out, response.Body)
	return out.Name(), errors.Join(err, out.Close())
}

func (f backupFolder) remove(ctx context.Context, archive string) error {
	if f.inCloud() {
		return cloudstorage.Remove(ctx, archive, cypher.CloudOptions())
	}
	return os.Remove(archive)
}

func isArchive(name string) bool {
	extension := path.Ext(name)
	return extension == ".backup" || extension == ".gqlb"
}

// add gives an archive in the workplace its name in the folder. It never
// replaces another file.
func (f backupFolder) add(ctx context.Context, part, database string) (string, error) {
	for {
		now := time.Now().UTC()
		name := strings.ToLower(database) + "-" + now.Format("2006-01-02T15-04-05") + ".backup"
		archive := filepath.Join(string(f), name)
		var err error
		if f.inCloud() {
			archive = string(f) + "/" + url.PathEscape(name)
			err = upload(ctx, part, archive)
		} else {
			err = os.Link(part, archive)
		}
		if !errors.Is(err, fs.ErrExist) {
			return archive, err
		}
		time.Sleep(time.Until(now.Truncate(time.Second).Add(time.Second)))
	}
}

func upload(ctx context.Context, file, uri string) error {
	in, err := os.Open(file)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck
	status, err := in.Stat()
	if err != nil {
		return err
	}
	if err := cloudstorage.Write(ctx, uri, in, status.Size(), cypher.CloudOptions()); err != nil {
		return fmt.Errorf("%s: %w", uri, err)
	}
	return nil
}
