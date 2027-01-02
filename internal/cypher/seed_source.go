package cypher

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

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
		return fmt.Errorf("no provider reads addresses with %s:", parsed.Scheme)
	case provider[0] == '?':
		return fmt.Errorf("the setting %s does not have %s", seedProvidersSetting, provider[1:])
	case cloudstorage.IsURI(uri):
		if strings.HasSuffix(parsed.Path, "/") {
			return errors.New("it names a folder. Only a single archive is supported")
		}
		return cloudstorage.Check(uri)
	case parsed.Host == "" && scheme != "file":
		return errors.New("it names no server")
	}
	return nil
}

// SeedOptions are what CREATE DATABASE can say about a source at Amazon S3.
type SeedOptions struct{ Region, Key, Secret string }

// OpenSeed reads an archive that has another address than file: or server:.
func OpenSeed(ctx context.Context, uri string, given SeedOptions) (io.ReadCloser, error) {
	if cloudstorage.IsURI(uri) {
		options := cloudOptions()
		options.Region, options.Key, options.Secret = given.Region, given.Key, given.Secret
		response, err := cloudstorage.Get(ctx, uri, options)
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

// OpenSeedFile opens an archive in the seeds directory of this server. Without
// the name of a file, it finds the newest archive of a database there.
func OpenSeedFile(root, file, database string) (*os.File, error) {
	directory := settingNamed(seedDirectorySetting).current()
	if !strings.HasPrefix(directory, "/") {
		directory = root + "/" + directory
	}
	if file == "" {
		newest, err := newestArchive(directory, database)
		if err != nil {
			return nil, err
		}
		file = newest
	}
	if !isArchiveName(file) && !strings.HasSuffix(strings.ToLower(file), ".dump") {
		return nil, fmt.Errorf("%s does not end with .backup, .gqlb, or .dump", file)
	}
	return os.OpenInRoot(directory, file)
}

func isArchiveName(file string) bool {
	lower := strings.ToLower(file)
	return strings.HasSuffix(lower, ".backup") || strings.HasSuffix(lower, ".gqlb")
}

// newestArchive finds films.backup and names such as
// films-2026-01-01T10-20-30.backup for the database films.
func newestArchive(directory, database string) (string, error) {
	files, err := os.ReadDir(directory)
	if err != nil {
		return "", err
	}
	var newest os.FileInfo
	for _, file := range files {
		rest, ours := strings.CutPrefix(strings.ToLower(file.Name()), strings.ToLower(database))
		if !ours || !isArchiveName(rest) || rest[0] != '.' && (len(rest) < 2 || rest[0] != '-' || rest[1] < '0' || rest[1] > '9') {
			continue
		}
		if info, err := file.Info(); err == nil && info.Mode().IsRegular() && (newest == nil || info.ModTime().After(newest.ModTime())) {
			newest = info
		}
	}
	if newest == nil {
		return "", fmt.Errorf("the seeds directory has no archive of database %s", database)
	}
	return newest.Name(), nil
}
