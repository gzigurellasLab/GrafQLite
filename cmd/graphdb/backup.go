package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// serverBackup writes archives of databases that a server has open.
type serverBackup struct {
	from, directory, user, password string
	databases                       []string // names, or patterns such as film*
}

func (b *serverBackup) flags() map[string]*string {
	return map[string]*string{"--from": &b.from, "--to-path": &b.directory, "--user": &b.user, "--password": &b.password}
}

func parseServerBackup(args []string) (*serverBackup, error) {
	b := &serverBackup{user: os.Getenv("GQL_BOLT_USERNAME"), password: os.Getenv("GQL_BOLT_PASSWORD")}
	flags := b.flags()
	for i := 0; i < len(args); i++ {
		value, known := flags[args[i]]
		switch {
		case known && i+1 == len(args):
			return nil, fmt.Errorf("missing value for %s", args[i])
		case known:
			i++
			*value = args[i]
		case strings.HasPrefix(args[i], "--"):
			return nil, fmt.Errorf("unknown flag %q", args[i])
		default:
			b.databases = append(b.databases, args[i])
		}
	}
	if b.directory == "" {
		return nil, errors.New("--to-path must name a directory for the archives")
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
	driver, err := neo4j.NewDriverWithContext(b.from, token)
	if err != nil {
		return err
	}
	defer driver.Close(ctx) //nolint:errcheck
	names, err := b.findDatabases(ctx, driver)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.directory, 0o750); err != nil {
		return err
	}
	var failures []error
	for _, name := range names {
		archive, err := b.write(ctx, driver, name)
		if err != nil {
			failures = append(failures, fmt.Errorf("back up %s: %w", name, err))
			continue
		}
		fmt.Printf("backup OK: %s\n", archive)
	}
	return errors.Join(failures...)
}

// findDatabases replaces the patterns by names.
func (b *serverBackup) findDatabases(ctx context.Context, driver neo4j.DriverWithContext) ([]string, error) {
	var names []string
	var known []string
	for _, wanted := range b.databases {
		if !strings.ContainsAny(wanted, "*?[") {
			names = append(names, wanted)
			continue
		}
		if known == nil {
			result, err := neo4j.ExecuteQuery(ctx, driver, `SHOW DATABASES YIELD name, type, currentStatus
				WHERE NOT type IN ['system', 'composite'] AND currentStatus = 'online' RETURN DISTINCT name`, nil,
				neo4j.EagerResultTransformer, neo4j.ExecuteQueryWithDatabase("system"))
			if err != nil {
				return nil, err
			}
			for _, record := range result.Records {
				name, _ := record.Values[0].(string)
				known = append(known, name)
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
// checked.
func (b *serverBackup) write(ctx context.Context, driver neo4j.DriverWithContext, name string) (archive string, err error) {
	workplace, err := os.MkdirTemp(b.directory, ".backup-*")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(workplace) //nolint:errcheck
	part := filepath.Join(workplace, "archive")
	if err := receive(ctx, driver, name, part); err != nil {
		return "", err
	}
	if err := db.RestoreArchive(part, filepath.Join(workplace, "check.gqlite")); err != nil {
		if err := db.RestoreArchive(part, filepath.Join(workplace, "check.db")); err != nil {
			return "", err
		}
	}
	archive = filepath.Join(b.directory, strings.ToLower(name)+"-"+time.Now().UTC().Format("2006-01-02T15-04-05")+".backup")
	return archive, os.Link(part, archive) // not in place of another file
}

func receive(ctx context.Context, driver neo4j.DriverWithContext, name, file string) (err error) {
	session := driver.NewSession(ctx, neo4j.SessionConfig{DatabaseName: name, AccessMode: neo4j.AccessModeRead, FetchSize: 8})
	defer session.Close(ctx) //nolint:errcheck
	result, err := session.Run(ctx, `CALL grafqlite.backup() YIELD data`, nil)
	if err != nil {
		return err
	}
	out, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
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
