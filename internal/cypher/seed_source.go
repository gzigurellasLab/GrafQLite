package cypher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cloudstorage"
)

const (
	seedProvidersSetting = "dbms.databases.seed_from_uri_providers"
	seedDirectorySetting = "server.directories.seeds"
)

// seedProviders has the schemes of the addresses that each provider reads.
var seedProviders = map[string][]string{
	"CloudSeedProvider":         {"s3", "gs", "azb"},
	"S3SeedProvider":            {"s3"},
	"FileSeedProvider":          {"file"},
	"URLConnectionSeedProvider": {"http", "https", "ftp"},
	"ServerSeedProvider":        {"server"},
}

var someSeedProviders = validValues{"A comma-separated list where each element is a string.", func(value string) bool {
	return !slices.ContainsFunc(namesIn(value), func(name string) bool { return seedProviders[name] == nil })
}}

// CheckSeedURI says what is wrong with the address of an archive, if anything
// is. It does not ask whether the archive exists.
func CheckSeedURI(uri string) error {
	parsed, err := url.Parse(uri)
	if err != nil {
		return errors.New("it is not a URI")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if err := checkSeedProvider(scheme); err != nil {
		return err
	}
	switch {
	case cloudstorage.IsURI(uri):
		if strings.HasSuffix(parsed.Path, "/") {
			return cloudstorage.CheckFolder(uri)
		}
		return cloudstorage.Check(uri)
	case parsed.Host == "" && scheme != "file":
		return errors.New("it names no server")
	}
	return nil
}

// checkSeedProvider returns an error if the settings do not let the server read
// addresses with this scheme.
func checkSeedProvider(scheme string) error {
	var provider string
	for _, name := range []string{"CloudSeedProvider", "FileSeedProvider", "URLConnectionSeedProvider", "ServerSeedProvider", "S3SeedProvider"} {
		if !slices.Contains(seedProviders[name], scheme) {
			continue
		}
		if slices.Contains(namesIn(settingNamed(seedProvidersSetting).current()), name) {
			provider = name
			break
		} else if provider == "" {
			provider = "?" + name
		}
	}
	switch {
	case provider == "":
		return fmt.Errorf("no provider reads addresses with %s:", scheme)
	case provider[0] == '?':
		return fmt.Errorf("the setting %s does not have %s", seedProvidersSetting, provider[1:])
	}
	return nil
}

// CheckArchiveFolder says what is wrong with the address of a folder of
// archives, if anything is. It does not ask whether the folder exists.
func CheckArchiveFolder(uri string) error {
	parsed, err := url.Parse(uri)
	if err != nil {
		return errors.New("it is not a URI")
	}
	if err := checkSeedProvider(strings.ToLower(cmp.Or(parsed.Scheme, "file"))); err != nil {
		return err
	}
	if cloudstorage.IsURI(uri) {
		return cloudstorage.CheckFolder(uri)
	}
	switch strings.ToLower(parsed.Scheme) {
	case "", "file":
		if !strings.HasPrefix(parsed.Path, "/") || parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
			return errors.New("it must be a folder that the servers of this cluster can read, such as file:///backups/")
		}
		return nil
	}
	return fmt.Errorf("a folder cannot have an address with %s:", parsed.Scheme)
}

// SeedFile is an archive in a folder.
type SeedFile struct {
	Name, Address string
	Modified      time.Time
}

// NewestArchive returns the address of the newest archive of a database in a
// folder.
func NewestArchive(ctx context.Context, folder, database string) (string, error) {
	if !cloudstorage.IsURI(folder) {
		parsed, err := url.Parse(folder)
		if err != nil {
			return "", err
		}
		folder = parsed.Path
		files, err := archivesIn(os.DirFS(folder), ".")
		if err != nil {
			return "", err
		}
		newest, err := NewestOf(files, folder, database)
		return filepath.Join(folder, newest.Name), err
	}
	files, err := CloudArchives(ctx, folder, SeedOptions{})
	if err != nil {
		return "", err
	}
	newest, err := NewestOf(files, folder, database)
	return newest.Address, err
}

// CloudArchives returns the archives in a folder of cloud storage.
func CloudArchives(ctx context.Context, folder string, given SeedOptions) ([]SeedFile, error) {
	entries, err := cloudstorage.List(ctx, folder, given.cloud())
	if err != nil {
		return nil, fmt.Errorf("the folder %s: %w", folder, err)
	}
	var files []SeedFile
	for _, entry := range entries {
		if address, err := url.Parse(entry.URI); err == nil && isArchiveName(address.Path) {
			files = append(files, SeedFile{path.Base(address.Path), entry.URI, entry.Modified})
		}
	}
	return files, nil
}

// SeedArchives returns the archives in a folder of the seeds directory of this
// server.
func SeedArchives(root, folder string) ([]SeedFile, error) {
	directory, err := os.OpenRoot(seedDirectory(root))
	if err != nil {
		return nil, err
	}
	defer directory.Close() //nolint:errcheck
	return archivesIn(directory.FS(), path.Clean(folder))
}

func archivesIn(directory fs.FS, folder string) ([]SeedFile, error) {
	entries, err := fs.ReadDir(directory, folder)
	if err != nil {
		return nil, err
	}
	var files []SeedFile
	for _, entry := range entries {
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && isArchiveName(entry.Name()) {
			files = append(files, SeedFile{entry.Name(), path.Join(folder, entry.Name()), info.ModTime()})
		}
	}
	return files, nil
}

// NewestOf returns the newest archive of a database.
func NewestOf(files []SeedFile, folder, database string) (newest SeedFile, err error) {
	for _, file := range files {
		if file.IsOf(database) && (newest.Name == "" || isNewer(file.Modified, file.Name, newest.Modified, newest.Name)) {
			newest = file
		}
	}
	if newest.Name == "" {
		return newest, noArchive(folder, database)
	}
	return newest, nil
}

// IsOf accepts films.backup, and names such as
// films-2026-01-01T10-20-30.backup, for the database films.
func (f SeedFile) IsOf(database string) bool { return isArchiveOf(f.Name, database) }

func noArchive(folder, database string) error {
	return fmt.Errorf("the folder %s has no archive of database %s", folder, database)
}

func isArchiveOf(file, database string) bool {
	rest, ours := strings.CutPrefix(strings.ToLower(file), strings.ToLower(database))
	return ours && isArchiveName(rest) && (rest[0] == '.' || len(rest) > 1 && rest[0] == '-' && rest[1] >= '0' && rest[1] <= '9')
}

// isNewer compares two archives. Those of the same second have other names.
func isNewer(modified time.Time, name string, than time.Time, thanName string) bool {
	return modified.After(than) || modified.Equal(than) && name > thanName
}

// SeedOptions are what CREATE DATABASE can say about a source at Amazon S3.
type SeedOptions struct{ Region, Key, Secret string }

func (o SeedOptions) cloud() cloudstorage.Options {
	options := CloudOptions()
	options.Region, options.Key, options.Secret = o.Region, o.Key, o.Secret
	return options
}

// CloudFiles returns the addresses of the files in a folder of cloud storage.
func CloudFiles(ctx context.Context, folder string) ([]string, error) {
	if !cloudstorage.IsURI(folder) {
		return nil, errors.New("only folders of cloud storage have a list of their files")
	}
	entries, err := cloudstorage.List(ctx, folder, CloudOptions())
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.URI
	}
	return names, err
}

// OpenSeed reads an archive that has another address than file: or server:.
func OpenSeed(ctx context.Context, uri string, given SeedOptions) (io.ReadCloser, error) {
	if cloudstorage.IsURI(uri) {
		response, err := cloudstorage.Get(ctx, uri, given.cloud())
		if err != nil {
			return nil, err
		}
		return response.Body, nil
	}
	parsed, err := url.Parse(uri)
	if err != nil {
		return nil, err
	}
	if strings.EqualFold(parsed.Scheme, "ftp") {
		type opened struct {
			source io.ReadCloser
			err    error
		}
		result := make(chan opened)
		go func() {
			source, err := openFTPCSVSource(parsed, LoadCSVAccess{})
			select {
			case result <- opened{source, err}:
			case <-ctx.Done():
				if err == nil {
					_ = source.Close()
				}
			}
		}()
		select {
		case got := <-result:
			return got.source, got.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		return nil, fmt.Errorf("HTTP status %s", response.Status)
	}
	return response.Body, nil
}

// seedDirectory is where a server has archives for others.
func seedDirectory(root string) string {
	directory := settingNamed(seedDirectorySetting).current()
	if !strings.HasPrefix(directory, "/") {
		directory = root + "/" + directory
	}
	return directory
}

// OpenSeedFile opens an archive in the seeds directory of this server.
func OpenSeedFile(root, file string) (*os.File, error) {
	if !isArchiveName(file) && !strings.HasSuffix(strings.ToLower(file), ".dump") {
		return nil, fmt.Errorf("%s does not end with .backup, .gqlb, or .dump", file)
	}
	return os.OpenInRoot(seedDirectory(root), file)
}

func isArchiveName(file string) bool {
	lower := strings.ToLower(file)
	return strings.HasSuffix(lower, ".backup") || strings.HasSuffix(lower, ".gqlb")
}
