package storage

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
)

// upstreamMetadata says which change of a database in another cluster is the
// last that the file has.
const upstreamMetadata = "cluster/upstream"

type upstreamChange struct {
	Database string `json:"database"` // its ID
	Version  uint64 `json:"version"`
	Archive  string `json:"archive,omitempty"` // the name of the one it comes from
}

// UpstreamCommand is a command of another cluster, which can have been refused.
type UpstreamCommand struct {
	Index uint64
	Data  []byte
}

// Upstream returns the database of another cluster that the file comes from,
// and its last change that the file has.
func (s *SingleFileStore) Upstream() (database string, version uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.upstreamLocked()
	return last.Database, last.Version
}

// UpstreamArchive returns the name of the archive that the file comes from.
func (s *SingleFileStore) UpstreamArchive() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upstreamLocked().Archive
}

func (s *SingleFileStore) upstreamLocked() (last upstreamChange) {
	_ = json.Unmarshal(s.metadata[upstreamMetadata], &last) // zero if there is none
	return last
}

// SetUpstream notes where the content of a file comes from.
func (s *SingleFileStore) SetUpstream(database string, version uint64, archive string) error {
	data, err := json.Marshal(upstreamChange{database, version, archive})
	if err != nil {
		return err
	}
	return s.PutMetadataTogether([]MetadataEntry{{Name: upstreamMetadata, Data: data}})
}

// Follow makes a single command of several ones of another cluster. Those that
// were refused there, and those that the file has already, are left out. The
// result is nil if no others are left. All stores of this cluster refuse the
// command if the file has changed in the meantime.
func (s *SingleFileStore) Follow(commands []UpstreamCommand) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	last := s.upstreamLocked()
	before := last.Version
	var all []change
	for _, command := range commands {
		if len(command.Data) < commandIdentity {
			return nil, fmt.Errorf("storage: command %d of another cluster is truncated", command.Index)
		}
		base, changes, err := decodeReplicated(command.Data[commandIdentity:])
		if err != nil {
			return nil, fmt.Errorf("storage: read command %d of another cluster: %w", command.Index, err)
		}
		if command.Index > last.Version && base == last.Version {
			all, last.Version = append(all, changes...), command.Index
		}
	}
	if last.Version == before {
		return nil, nil
	}
	data, err := json.Marshal(last)
	if err != nil {
		return nil, err
	}
	all = append(all, s.encodeMetadata(MetadataEntry{Name: upstreamMetadata, Data: data}))
	identity := make([]byte, commandIdentity)
	if _, err := rand.Read(identity); err != nil {
		return nil, fmt.Errorf("storage: name a command: %w", err)
	}
	return append(identity, encodeReplicated(s.replication.version, all)...), nil
}
