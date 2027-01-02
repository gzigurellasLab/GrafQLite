package db

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/gzigurellasLab/GrafQLite/internal/gqlstatus"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// In a cluster, several servers have a copy of a database. This file connects
// one copy with the common log of all of them.

// ErrNotLeader is the error of a write to another copy than the leader's.
var ErrNotLeader = commandErrorf("Neo.ClientError.Cluster.NotALeader",
	"No write operations are allowed directly on this database. Connect to the leader directly or enable server-side routing by setting `dbms.routing.enabled=true`.").
	with(gqlstatus.New("08N07"))

// ErrLeaderChanged is the error of a transaction whose locks another leader did
// not know.
var ErrLeaderChanged = commandErrorf("Neo.TransientError.Transaction.LeaderSwitch",
	"Failed to write to the database due to a cluster leader change. Retrying your request at a later time may succeed.").
	with(gqlstatus.New("51N34"))

// ErrNotConfirmed is the error of a write that most of the other servers did not
// confirm in time. They can still do so later.
var ErrNotConfirmed = commandErrorf("Neo.TransientError.Cluster.ReplicationFailure",
	"This member failed to replicate transaction, try again.").with(gqlstatus.New("51N33"))

// changedElsewhere tells whether another copy has changed the graph since the
// given version.
func (d *DB) changedElsewhere(lsn uint64) bool {
	file, ok := d.ds.(*storage.SingleFileStore)
	return ok && d.mayWrite != nil && file.ForeignLSN() > lsn
}

// Replica applies the commands of the log to a file.
type Replica struct{ file *storage.SingleFileStore }

// Replicate makes the database a copy that only changes through a common log.
// The function propose gives a command to the log and returns when this copy
// has applied it, and mayWrite returns an error if this copy takes no writes.
// It is called before the database is used.
func (d *DB) Replicate(propose func(command []byte) (any, error), mayWrite func() error) (*Replica, error) {
	file, ok := d.ds.(*storage.SingleFileStore)
	if !ok {
		return nil, errors.New("only a .gqlite file can be a copy in a cluster")
	}
	if d.schemaReader == nil {
		d.schemaReader = make(chan struct{}, 1)
		var ctx context.Context
		ctx, d.stopReplication = context.WithCancel(context.Background())
		go follow(ctx, d.schemaReader, func() { d.readForeignSchema(file) })
	}
	d.mayWrite = mayWrite
	if err := file.ReplicateWith(d.group, propose, d.noteForeignChange); err != nil {
		return nil, err
	}
	// Each copy has the log, as the next backup can come from any of them.
	if err := file.KeepLog(); err != nil {
		slog.Warn("cannot keep transactions for differential backups", "database", d.databaseName, "error", err)
	}
	return &Replica{file}, nil
}

// Applied returns the number of the last command that changed the database.
func (r *Replica) Applied() uint64 { return r.file.Applied() }

// Apply executes a command. The result is an error if all copies refuse it.
func (r *Replica) Apply(index uint64, command []byte) (any, error) {
	refused, err := r.file.ApplyReplicated(index, command)
	if refused != nil {
		return refused, err
	}
	return nil, err
}

// Snapshot returns a function that encodes the current state.
func (r *Replica) Snapshot() func() ([]byte, error) { return r.file.Capture() }

// Version returns the number of the last command that has changed the database.
func (r *Replica) Version() uint64 { return r.file.Version() }

// VersionedState is Snapshot with the version of the state.
func (r *Replica) VersionedState() (version uint64, encode func() ([]byte, error)) {
	return r.file.VersionedState()
}

// Restore replaces the database by the state of another copy.
func (r *Replica) Restore(index uint64, state []byte) error { return r.file.RestoreState(index, state) }

// noteForeignChange is called after a command of another copy. It cannot wait
// for constraintsMu, as a write that holds it can wait for the next command.
func (d *DB) noteForeignChange(change storage.Foreign) {
	d.known.add(change.Mutations)
	if change.State {
		d.known.mu.Lock()
		d.known.readPropertyKeys = false
		d.known.mu.Unlock()
	}
	if change.Metadata {
		poke(d.schemaReader)
	}
}

// poke wakes the goroutine of follow. One that is awake reads this change too.
func poke(wake chan struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

// follow calls read for each poke.
func follow(ctx context.Context, wake <-chan struct{}, read func()) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			read()
		}
	}
}

// readForeignSchema reads the schema again when another copy has changed it.
// Until then, the file refuses writes.
func (d *DB) readForeignSchema(file *storage.SingleFileStore) {
	d.constraintsMu.Lock()
	defer d.constraintsMu.Unlock()
	version := file.SchemaVersion()
	next, err := loadSchema(d.schemaStore)
	if err != nil {
		d.schemaFailure.Store(&err)
		return
	}
	info, err := loadDatabaseInfoFrom(d.schemaStore) // is another one after a new state
	if err != nil {
		d.schemaFailure.Store(&err)
		return
	}
	d.info.Store(&info)
	d.setSchema(next.schemaState)
	d.catalog.CopyFrom(next.catalog())
	d.tokens.mu.Lock()
	d.tokens.tokens = next.tokens
	d.tokens.mu.Unlock()
	d.readOnly.Store(next.readOnly)
	d.schemaFailure.Store(nil)
	file.SchemaIsRead(version)
}

// Upstream returns the ID of the database in another cluster that this one
// follows, and the version of it that this one has.
func (r *Replica) Upstream() (database string, version uint64) { return r.file.Upstream() }

// UpstreamArchive returns the name of the archive that a replica comes from.
func (r *Replica) UpstreamArchive() string { return r.file.UpstreamArchive() }

// Follow makes a command for the log of the commands of another cluster. It is
// nil if none of them changes the database.
func (r *Replica) Follow(commands []storage.UpstreamCommand) ([]byte, error) {
	return r.file.Follow(commands)
}

// WriteState makes a file of the state of a copy in another cluster, whose
// database has the given ID.
func WriteState(state io.Reader, path, database string, version uint64) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".state-*.gqlite")
	if err != nil {
		return err
	}
	defer func() { _ = storage.RemoveFile(temporary.Name()) }()
	_, err = io.Copy(temporary, state)
	if err := errors.Join(err, temporary.Close()); err != nil {
		return err
	}
	return restoreUpstream(temporary.Name(), path, database, version, "")
}
