package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// serverBackup writes archives of databases that servers have open.
type serverBackup struct {
	from           []string // addresses, which have the same databases
	folder         backupFolder
	temporary      string // a directory
	user, password string
	kind           string   // FULL, DIFF, or AUTO
	databases      []string // names, or patterns such as film*

	compress, preferDiff, skipEmpty, skipValidation, keepFailed bool
	metadata                                                    backupMetadata
}

func parseServerBackup(args []string) (*serverBackup, error) {
	b := &serverBackup{}
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Func("from", "", func(text string) error {
		for address := range strings.SplitSeq(text, ",") {
			if !strings.Contains(address, "://") {
				address = "bolt://" + address
			}
			b.from = append(b.from, address)
		}
		return nil
	})
	to := flags.String("to-path", "", "")
	flags.StringVar(&b.temporary, "temp-path", "", "")
	flags.StringVar(&b.user, "user", os.Getenv("GQL_BOLT_USERNAME"), "")
	flags.StringVar(&b.password, "password", os.Getenv("GQL_BOLT_PASSWORD"), "")
	flags.StringVar(&b.kind, "type", "AUTO", "")
	flags.BoolVar(&b.compress, "compress", true, "")
	flags.BoolVar(&b.preferDiff, "prefer-diff-as-parent", false, "")
	flags.BoolVar(&b.skipEmpty, "skip-empty-diffs", false, "")
	flags.BoolVar(&b.skipValidation, "skip-backup-chain-validation", false, "")
	flags.BoolVar(&b.keepFailed, "keep-failed", false, "")
	flags.Func("include-metadata", "", b.metadata.set)
	flags.Func("split-archive-part-size", "", func(text string) error {
		if text != "0" {
			return errors.New("gql does not split archives")
		}
		return nil
	})
	// These say how Neo4j shall do its work.
	for _, name := range []string{"verbose", "expand-commands", "parallel-download", "parallel-recovery", "remote-address-resolution", "skip-recovery"} {
		flags.Bool(name, false, "")
	}
	for _, name := range []string{"pagecache", "additional-config"} {
		flags.String(name, "", "")
	}
	var err error
	if b.databases, err = parseMixed(flags, args); err != nil {
		return nil, err
	}
	b.kind = strings.ToUpper(b.kind)
	if !slices.Contains([]string{"FULL", "DIFF", "AUTO"}, b.kind) {
		return nil, fmt.Errorf("--type must be FULL, DIFF, or AUTO, and not %q", b.kind)
	}
	if *to == "" {
		return nil, errors.New("--to-path must name a directory for the archives")
	}
	if b.folder, err = openBackupFolder(*to); err != nil {
		return nil, err
	}
	if len(b.databases) == 0 {
		b.databases = []string{"neo4j"}
	}
	return b, nil
}

func (b *serverBackup) run(ctx context.Context) error {
	token := neo4j.NoAuth()
	if b.user != "" {
		token = neo4j.BasicAuth(b.user, b.password, "")
	}
	var problems []error
	var servers []neo4j.DriverWithContext
	for _, address := range b.from {
		driver, err := neo4j.NewDriverWithContext(address, token)
		if err != nil {
			return err
		}
		defer driver.Close(ctx) //nolint:errcheck
		if err := driver.VerifyConnectivity(ctx); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", address, err))
			continue
		}
		servers = append(servers, driver)
	}
	if len(servers) == 0 {
		return errors.Join(problems...)
	}
	names, err := b.findDatabases(ctx, servers)
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	for _, name := range names {
		archive, err := b.write(ctx, servers, name)
		switch {
		case err != nil:
			problems = append(problems, fmt.Errorf("back up %s: %w", name, err))
		case archive == "":
			fmt.Printf("no changes: %s\n", name)
		default:
			fmt.Printf("backup OK: %s\n", archive)
		}
	}
	return errors.Join(problems...)
}

// findDatabases replaces the patterns by names of databases that a server has.
func (b *serverBackup) findDatabases(ctx context.Context, servers []neo4j.DriverWithContext) ([]string, error) {
	var names []string
	var known []string
	for _, wanted := range b.databases {
		if !strings.ContainsAny(wanted, "*?[") {
			names = append(names, wanted)
			continue
		}
		if known == nil {
			for _, server := range servers {
				result, err := neo4j.ExecuteQuery(ctx, server, `SHOW DATABASES YIELD name, type, currentStatus
					WHERE NOT type IN ['system', 'composite'] AND currentStatus = 'online' RETURN DISTINCT name`, nil,
					neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("system"))
				if err != nil {
					return nil, err
				}
				for _, record := range result.Records {
					if name, _ := record.Values[0].(string); !slices.Contains(known, name) {
						known = append(known, name)
					}
				}
			}
		}
		before := len(names)
		for _, name := range known {
			if matches, err := path.Match(strings.ToLower(wanted), name); err != nil {
				return nil, fmt.Errorf("the pattern %q: %w", wanted, err)
			} else if matches {
				names = append(names, name)
			}
		}
		if len(names) == before {
			return nil, fmt.Errorf("no database has a name like %q", wanted)
		}
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// write writes one archive. It has its name only once it is complete and
// checked. The result is empty if there is nothing to write.
func (b *serverBackup) write(ctx context.Context, servers []neo4j.DriverWithContext, name string) (archive string, err error) {
	parent, err := b.findParent(ctx, name)
	if err != nil {
		return "", err
	}
	workplace, err := b.folder.workplace(b.temporary)
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil && b.keepFailed {
			err = fmt.Errorf("%w (its files are in %s)", err, workplace)
			return
		}
		_ = os.RemoveAll(workplace)
	}()
	part := filepath.Join(workplace, "archive")
	if err = b.receive(ctx, servers, name, parent, part); err != nil && parent != nil && b.kind == "AUTO" &&
		strings.Contains(err.Error(), storage.ErrNoLog.Error()) {
		parent = nil
		err = b.receive(ctx, servers, name, nil, part)
	}
	if err != nil {
		return "", err
	}
	if parent == nil {
		if err := db.RestoreArchive(part, filepath.Join(workplace, "check.gqlite")); err != nil {
			if err := db.RestoreArchive(part, filepath.Join(workplace, "check.db")); err != nil {
				return "", err
			}
		}
	} else if information, err := storage.CheckChanges(part); err != nil || information.Empty && b.skipEmpty {
		return "", err
	}
	if err := b.metadata.add(ctx, servers, name, part); err != nil {
		return "", err
	}
	return b.folder.add(ctx, part, name)
}

// findParent returns the archive that the next one of a database continues, or
// nil for a full one.
func (b *serverBackup) findParent(ctx context.Context, name string) (*storage.BackupFile, error) {
	if b.kind == "FULL" {
		return nil, nil
	}
	files, _, err := b.folder.archives(ctx)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var latest, latestFull, latestDiff *storage.BackupFile
	for i, file := range files {
		if !strings.EqualFold(file.Database, name) || file.Empty || file.Position.ID == "" {
			continue
		}
		own := &latestDiff
		if file.Full {
			own = &latestFull
		}
		for _, newest := range []**storage.BackupFile{&latest, own} {
			if *newest == nil || file.Time.After((*newest).Time) {
				*newest = &files[i]
			}
		}
	}
	if b.preferDiff && latestDiff != nil {
		latest = latestDiff
	}
	switch {
	case latest == nil && b.kind == "AUTO":
		return nil, nil
	case latest == nil:
		return nil, fmt.Errorf("there is no backup in %s that a differential one could continue", b.folder)
	case b.skipValidation:
		return latest, nil
	}
	if _, err := storage.BackupChain(*latest, files, storage.Until{}); err != nil {
		if b.kind == "DIFF" {
			return nil, err
		}
		if b.preferDiff && latestFull != nil && latestFull.Position.ID == latest.Position.ID && latestFull.Position.LSN >= latest.Position.LSN {
			return latestFull, nil
		}
		return nil, nil
	}
	return latest, nil
}

// receive asks one server after another.
func (b *serverBackup) receive(ctx context.Context, servers []neo4j.DriverWithContext, name string, parent *storage.BackupFile, file string) error {
	parameters := map[string]any{"after": "", "compress": b.compress}
	if parent != nil {
		after, err := json.Marshal(parent.BackupInformation)
		if err != nil {
			return err
		}
		parameters["after"] = string(after)
	}
	var problems []error
	for _, server := range servers {
		err := receive(ctx, server, name, parameters, file)
		if err == nil {
			return nil
		}
		if problem := fmt.Errorf("%s: %w", server.Target().Host, err); !slices.ContainsFunc(problems, func(known error) bool { return known.Error() == problem.Error() }) {
			problems = append(problems, problem)
		}
	}
	return errors.Join(problems...)
}

func receive(ctx context.Context, driver neo4j.DriverWithContext, name string, parameters map[string]any, file string) (err error) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: name, AccessMode: neo4j.AccessModeRead, FetchSize: 8})
	defer session.Close(ctx) //nolint:errcheck
	result, err := session.Run(ctx, `CALL grafqlite.backup($after, $compress) YIELD data`, parameters)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) // in place of a part from another server
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	for result.Next(ctx) {
		data, _ := result.Record().Values[0].([]byte)
		if _, err := out.Write(data); err != nil {
			return err
		}
	}
	if err := result.Err(); err != nil {
		return err
	}
	return out.Sync()
}
