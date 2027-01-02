package storage

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/gzigurellasLab/GrafQLite/internal/graph"
)

// In a cluster, several servers have a copy of the same file. A write is then
// not stored at once: it becomes a command that the leader gives to a common
// log, and every server applies the commands in the order of that log.

// versionMetadata is the number of the last command that changed the file, and
// appliedMetadata that of the state that was copied from another server.
const (
	versionMetadata = "cluster/version"
	appliedMetadata = "cluster/applied"
	// groupMetadata is the ID of the copies. An archive has it too, so that a
	// replica in another cluster can begin with it.
	groupMetadata = "cluster/group"
)

// replication is the part of a store that belongs to a cluster.
type replication struct {
	marked  bool // the header says that a cluster writes the file
	propose func(command []byte) (any, error)
	changed func(Foreign)

	writing sync.Mutex // one command at a time

	// SingleFileStore.mu protects the rest.
	version uint64 // the last command that changed the file
	applied uint64 // the command of the last copied state
	waiting []byte // the command that a write of this store waits for
	answer  bool   // its command is applied
	foreign uint64 // the version of the graph that the last other store made
	schema  uint64 // the last command of another store that changed metadata
	read    uint64 // the last one that the database has read
}

// change is a record of the file without its checksum.
type change struct {
	kind    byte
	lsn     uint64
	payload []byte
}

// Foreign is what another store has changed.
type Foreign struct {
	Mutations []Mutation
	Metadata  bool
	State     bool // the whole file is new
}

// MetadataEntry is a named value of a file. A nil value takes it out.
type MetadataEntry struct {
	Name string `json:"name"`
	Data []byte `json:"data"`
}

// ReplicateWith makes all writes go through a common log. The function propose
// returns when this store has applied the command, with its result. The
// function changed is called after a command of another store. It must not wait
// for a write. The group is the ID of the copies.
func (s *SingleFileStore) ReplicateWith(group string, propose func(command []byte) (any, error), changed func(Foreign)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replication.propose = propose
	s.replication.changed = changed
	if s.replication.marked {
		return nil
	}
	s.replication.marked = true
	if group != "" {
		s.metadata[groupMetadata] = []byte(group)
	}
	if err := s.checkpointLocked(); err != nil {
		s.replication.marked, s.replication.propose = false, nil
		return err
	}
	return nil
}

// ForgetReplication makes a file independent of its cluster, and of the database
// that it was before.
func (s *SingleFileStore) ForgetReplication() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.replication.marked && s.metadata[logMetadata] == nil {
		return nil
	}
	if s.log != nil {
		s.log.close()
		s.log = nil
	}
	if err := RemoveLog(s.path); err != nil {
		return err
	}
	delete(s.metadata, logMetadata)
	delete(s.metadata, versionMetadata)
	delete(s.metadata, appliedMetadata)
	delete(s.metadata, groupMetadata)
	delete(s.metadata, upstreamMetadata)
	s.loadReplication()
	s.replication.marked, s.replication.propose = false, nil
	return s.checkpointLocked()
}

func (s *SingleFileStore) reportChange(foreign Foreign) {
	s.mu.Lock()
	changed := s.replication.changed
	s.mu.Unlock()
	if changed != nil {
		changed(foreign)
	}
}

// Origin returns the ID of the copies to which a file belongs, or "", and the
// number of its last change there.
func (s *SingleFileStore) Origin() (group string, version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.metadata[groupMetadata]), s.replication.version
}

// Replicated tells whether the file belongs to a cluster.
func (s *SingleFileStore) Replicated() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replication.marked
}

// loadReplication reads the numbers of the metadata.
func (s *SingleFileStore) loadReplication() {
	number := func(name string) uint64 {
		if value := s.metadata[name]; len(value) == 8 {
			return binary.BigEndian.Uint64(value)
		}
		return 0
	}
	s.replication.version, s.replication.applied = number(versionMetadata), number(appliedMetadata)
	s.replication.schema, s.replication.read = 0, 0
}

// Applied returns the number of the last command that the file has. Commands
// after it can have been refused.
func (s *SingleFileStore) Applied() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.replication.version, s.replication.applied)
}

// Version returns the number of the last change. In a cluster, all copies have
// the same number for it, and changes of the metadata count too. Otherwise, it
// is the LSN.
func (s *SingleFileStore) Version() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replication.marked {
		return s.replication.version
	}
	return s.lsn
}

// ForeignLSN returns the version of the graph after the last change by another
// store. The locks of this one did not hold it off.
func (s *SingleFileStore) ForeignLSN() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replication.foreign
}

// SchemaVersion returns the number of the last change of the metadata by
// another store. After the database has read them, it calls SchemaIsRead.
func (s *SingleFileStore) SchemaVersion() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replication.schema
}

// SchemaIsCurrent tells whether the database has read all changes of the
// metadata.
func (s *SingleFileStore) SchemaIsCurrent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.replication.read >= s.replication.schema
}

// SchemaIsRead allows writes again. They would otherwise overwrite a change of
// the metadata, or violate a constraint, that the database does not know.
func (s *SingleFileStore) SchemaIsRead(version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.replication.read = max(s.replication.read, version)
}

// PutMetadataTogether changes several values, or none of them.
func (s *SingleFileStore) PutMetadataTogether(entries []MetadataEntry) error {
	return s.write(func() ([]change, error) {
		changes := make([]change, len(entries))
		for i, entry := range entries {
			changes[i] = s.encodeMetadata(entry)
		}
		return changes, nil
	}, func() error {
		for _, entry := range entries {
			if err := s.putMetadataLocked(entry.Name, entry.Data); err != nil {
				return err
			}
		}
		return nil
	})
}

// write stores a change. In a cluster, it proposes what encode returns, and
// otherwise it calls local. Both functions are called with the lock.
func (s *SingleFileStore) write(encode func() ([]change, error), local func() error) error {
	s.mu.Lock()
	if s.replication.propose == nil {
		defer s.mu.Unlock()
		if s.replication.marked {
			return errors.New("storage: the file belongs to a cluster, and can only be changed there")
		}
		return local()
	}
	s.mu.Unlock()

	s.replication.writing.Lock()
	defer s.replication.writing.Unlock()
	s.mu.Lock()
	command, err := s.encodeCommand(encode)
	s.replication.waiting, s.replication.answer = command, false
	propose := s.replication.propose
	s.mu.Unlock()
	if command == nil {
		return err
	}
	result, err := propose(command)
	if refused, ok := result.(error); ok && err == nil {
		err = refused
	}
	s.mu.Lock()
	s.replication.waiting = nil
	missed := err != nil && s.replication.answer // the database takes it for refused
	if missed {
		s.replication.schema = s.replication.version
	}
	s.mu.Unlock()
	if missed {
		s.reportChange(Foreign{Metadata: true})
	}
	return err
}

func (s *SingleFileStore) encodeCommand(encode func() ([]change, error)) ([]byte, error) {
	if s.replication.read < s.replication.schema {
		return nil, ErrStale
	}
	changes, err := encode()
	if err != nil || len(changes) == 0 {
		return nil, err
	}
	size := s.end
	for _, change := range changes {
		if err := s.checkSize(change); err != nil {
			return nil, err
		}
		size += int64(len(change.payload))
	}
	if size > s.maxBytes {
		return nil, fmt.Errorf("storage: single-file database would be %d bytes; maximum is %d", size, s.maxBytes)
	}
	identity := make([]byte, commandIdentity)
	if _, err := rand.Read(identity); err != nil {
		return nil, fmt.Errorf("storage: name a command: %w", err)
	}
	return append(identity, encodeReplicated(s.replication.version, changes)...), nil
}

func (s *SingleFileStore) checkSize(c change) error {
	if c.kind != singleMetadataKind && int64(len(c.payload)) > s.maxMutationPayloadBytes {
		return fmt.Errorf("storage: single-file transaction payload is %d bytes; maximum is %d", len(c.payload), s.maxMutationPayloadBytes)
	}
	return nil
}

// commandIdentity is the number of random bytes at the start of a command. Two
// stores can want the same change of the same version, and only one gets it.
const commandIdentity = 16

// After its identity, a command has the version that it changes. In the file,
// it begins with its own number instead.
func encodeReplicated(number uint64, changes []change) []byte {
	data := binary.BigEndian.AppendUint64(nil, number)
	for _, c := range changes {
		data = append(data, c.kind)
		data = binary.BigEndian.AppendUint64(data, c.lsn)
		data = binary.BigEndian.AppendUint64(data, uint64(len(c.payload)))
		data = append(data, c.payload...)
	}
	return data
}

func decodeReplicated(data []byte) (number uint64, changes []change, err error) {
	if len(data) < 8 {
		return 0, nil, errors.New("the command is truncated")
	}
	number, data = binary.BigEndian.Uint64(data), data[8:]
	for len(data) != 0 {
		if len(data) < singleFrameHeader {
			return 0, nil, errors.New("the header of a change is truncated")
		}
		c := change{kind: data[0], lsn: binary.BigEndian.Uint64(data[1:])}
		length := binary.BigEndian.Uint64(data[9:])
		data = data[singleFrameHeader:]
		if length > uint64(len(data)) {
			return 0, nil, errors.New("a change is truncated")
		}
		c.payload, data = data[:length], data[length:]
		changes = append(changes, c)
	}
	return number, changes, nil
}

// ApplyReplicated stores a command of the common log. All stores refuse the
// same commands. Then the result is an error, which the writer gets. The other
// error means that this store could not write.
func (s *SingleFileStore) ApplyReplicated(index uint64, command []byte) (refused, err error) {
	if len(command) < commandIdentity {
		return nil, errors.New("storage: decode replicated change: the command is truncated")
	}
	base, changes, err := decodeReplicated(command[commandIdentity:])
	if err != nil {
		return nil, fmt.Errorf("storage: decode replicated change: %w", err)
	}
	s.mu.Lock()
	own := s.replication.waiting != nil && bytes.Equal(s.replication.waiting, command)
	foreign, refused, err := s.applyReplicated(index, base, changes)
	applied := refused == nil && err == nil
	switch {
	case applied && own:
		s.replication.waiting, s.replication.answer = nil, true
	case applied:
		s.replication.foreign = s.lsn
		if foreign.Metadata {
			s.replication.schema = index
		}
	}
	s.mu.Unlock()
	if applied && !own {
		s.reportChange(foreign)
	}
	return refused, err
}

func (s *SingleFileStore) applyReplicated(index, base uint64, changes []change) (foreign Foreign, refused, err error) {
	if base != s.replication.version {
		return foreign, ErrStale, nil
	}
	old := s.copyOfContent()
	defer func() {
		if refused != nil || err != nil {
			s.g, s.lsn, s.metadata, s.changeBatches = old.graph, old.lsn, old.metadata, old.changeBatches
			s.replication.version = base
		}
	}()
	next := graph.Clone(s.g)
	foreign, err = s.applyChanges(next, index, changes)
	if err != nil {
		return foreign, err, nil
	}
	if err := s.appendLocked(encodeSingleFrame(singleReplicatedKind, s.lsn, encodeReplicated(index, changes))); err != nil {
		return foreign, nil, err
	}
	next.Publish()
	s.g = next
	for _, c := range changes {
		s.logLocked(c)
	}
	return foreign, nil, nil
}

// applyChanges changes g and the rest of the store.
func (s *SingleFileStore) applyChanges(g *graph.Graph, index uint64, changes []change) (all Foreign, err error) {
	for _, c := range changes {
		var mutations []Mutation
		var captured []byte
		var err error
		switch c.kind {
		case singleMetadataKind:
			name, value, err := decodeSingleMetadata(c.payload)
			if err != nil {
				return all, err
			}
			epoch := s.changeCaptureEpochLocked()
			s.metadata[name], all.Metadata = value, true
			if name == changeCaptureModeMetadata && epoch != s.changeCaptureEpochLocked() {
				s.changeBatches = nil
			}
			continue
		case singleMutationKind:
			mutations, err = UnmarshalMutations(c.payload)
		case singleChangeCommitKind:
			mutations, captured, err = decodeChangeCommit(c.payload)
		default:
			err = fmt.Errorf("unknown kind of change %d", c.kind)
		}
		if err != nil {
			return all, err
		}
		if c.lsn != s.lsn+1 {
			return all, ErrStale
		}
		if err := ApplyMutations(g, mutations); err != nil {
			return all, err
		}
		s.lsn = c.lsn
		all.Mutations = append(all.Mutations, mutations...)
		if captured != nil {
			s.changeBatches = append(s.changeBatches, ChangeBatch{LSN: c.lsn, Data: captured})
		}
	}
	s.replication.version = index
	s.metadata[versionMetadata] = binary.BigEndian.AppendUint64(nil, index)
	return all, nil
}

func (s *SingleFileStore) copyOfContent() *fileContent {
	c := s.content()
	c.metadata, c.changeBatches = maps.Clone(c.metadata), slices.Clip(c.changeBatches)
	return &c
}

// Capture returns a function that encodes the current state for another store.
func (s *SingleFileStore) Capture() func() ([]byte, error) {
	_, capture := s.VersionedState()
	return capture
}

// VersionedState is Capture with the version of the state.
func (s *SingleFileStore) VersionedState() (version uint64, capture func() ([]byte, error)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	content := s.copyOfContent()
	delete(content.metadata, appliedMetadata)
	return s.replication.version, func() ([]byte, error) { return content.encode(replicatedFlag), nil }
}

// RestoreState replaces the whole file by the state that another store had
// after the given command.
func (s *SingleFileStore) RestoreState(index uint64, state []byte) error {
	next, err := readState(filepath.Dir(s.path), state, s.maxBytes)
	if err != nil {
		return fmt.Errorf("storage: read the state of another store: %w", err)
	}
	next.metadata[appliedMetadata] = binary.BigEndian.AppendUint64(nil, index)
	s.mu.Lock()
	next.graph.SetIndexCatalog(s.g.IndexCatalog())
	s.replication.marked = true
	if err := s.installLocked(next.encode(replicatedFlag)); err != nil {
		s.mu.Unlock()
		return err
	}
	s.g, s.lsn, s.metadata, s.changeBatches = next.graph, next.lsn, next.metadata, next.changeBatches
	s.loadReplication()
	s.replication.schema, s.replication.foreign = index, s.lsn
	s.restartLogLocked()
	s.mu.Unlock()
	s.reportChange(Foreign{Metadata: true, State: true})
	return nil
}

// readState reads a state like a file, with all its checks.
func readState(directory string, state []byte, maxBytes int64) (*fileContent, error) {
	temporary, err := os.MkdirTemp(directory, ".state-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(temporary) //nolint:errcheck
	path := filepath.Join(temporary, "state.gqlite")
	if err := os.WriteFile(path, state, 0o600); err != nil {
		return nil, err
	}
	store, err := OpenSingleFile(path, maxBytes)
	if err != nil {
		return nil, err
	}
	defer store.Close() //nolint:errcheck
	if err := store.CheckIntegrity(); err != nil {
		return nil, err
	}
	if store.end != int64(len(state)) {
		return nil, errors.New("the state is truncated")
	}
	content := store.content()
	return &content, nil
}
