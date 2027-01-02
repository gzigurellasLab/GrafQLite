package storage

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc64"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	onlineArchiveComment  = "GrafQLite backup v3"
	backupInformationName = "information.json"
	backupChangesName     = "changes.log"
)

// BackupInformation describes an archive of a running database.
type BackupInformation struct {
	Database   string    `json:"database"`
	DatabaseID string    `json:"databaseId"`
	Time       time.Time `json:"time"`
	// Full archives have the database, others the changes after the position
	// After.
	Full       bool `json:"full"`
	Compressed bool `json:"compressed"`
	Recovered  bool `json:"recovered"` // has no transactions to apply
	Empty      bool `json:"empty"`     // has no changes at all
	// The transactions that it has, or 0
	LowestTransaction  uint64    `json:"lowestTransaction"`
	HighestTransaction uint64    `json:"highestTransaction"`
	After              *Position `json:"after,omitempty"`
	Position           Position  `json:"position"`
	// Version is the number of the last change in a cluster.
	Version  uint64 `json:"version,omitempty"`
	Metadata uint64 `json:"metadata"` // a checksum
}

// BackupRequest says what OnlineBackup makes. With After, it has only the
// changes after this position. Metadata is the checksum of the metadata then.
type BackupRequest struct {
	Database, DatabaseID string
	Compress             bool
	After                *Position
	Metadata             uint64
}

// OnlineBackup returns an archive. The store keeps its transactions from then
// on, so that later archives can have only the new ones.
func (s *SingleFileStore) OnlineBackup(request BackupRequest) ([]byte, error) {
	if request.After == nil {
		if err := s.KeepLog(); err != nil {
			s.reportLog(err) // and the next backup is a full one again
		}
	}
	s.mu.Lock()
	if s.f == nil {
		s.mu.Unlock()
		return nil, errClosedFile
	}
	content, flags := s.copyOfContent(), s.flags()
	information := BackupInformation{
		Database: request.Database, DatabaseID: request.DatabaseID, Time: time.Now().UTC(), Full: request.After == nil,
		Compressed: request.Compress, Recovered: request.After == nil, After: request.After, Position: s.positionLocked(),
		Version: s.replication.version, Metadata: checksumOfMetadata(s.metadata),
	}
	var log *openedLog
	var err error
	if request.After != nil {
		log, err = s.openLogLocked(*request.After)
	}
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if request.After == nil {
		information.LowestTransaction, information.HighestTransaction = 1, content.lsn
		return encodeOnlineArchive(information, backupNativeFileName, content.encode(flags))
	}
	changes, err := log.read()
	if err != nil {
		return nil, err
	}
	if content.lsn > request.After.LSN {
		information.LowestTransaction, information.HighestTransaction = request.After.LSN+1, content.lsn
	}
	information.Empty = content.lsn == request.After.LSN && information.Metadata == request.Metadata
	return encodeOnlineArchive(information, backupChangesName, changes)
}

func checksumOfMetadata(metadata map[string][]byte) uint64 {
	sum := uint64(0)
	for _, name := range slices.Sorted(maps.Keys(metadata)) {
		if !isMetadataOfFile(name) {
			sum = crc64.Update(sum, singleFileCRC, encodeSingleMetadata(name, metadata[name]))
		}
	}
	return sum
}

func encodeOnlineArchive(information BackupInformation, name string, data []byte) ([]byte, error) {
	described, err := json.Marshal(information)
	if err != nil {
		return nil, err
	}
	digest := func(data []byte) string {
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	manifest, err := json.Marshal(backupManifest{backupInformationName: digest(described), name: digest(data)})
	if err != nil {
		return nil, err
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	writer.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) { return flate.NewWriter(out, flate.BestSpeed) })
	for _, entry := range []struct {
		name     string
		data     []byte
		compress bool
	}{
		{".gqlb-version", []byte(onlineArchiveComment), false},
		{backupInformationName, described, false},
		{name, data, information.Compressed},
		{backupManifestName, manifest, false},
	} {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Store, Modified: information.Time}
		if entry.compress {
			header.Method = zip.Deflate
		}
		out, err := writer.CreateHeader(header)
		if err != nil {
			return nil, err
		}
		if _, err := out.Write(entry.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return archive.Bytes(), nil
}

// onlineArchive is an archive of version 3.
type onlineArchive struct {
	path string
	BackupInformation
	files    *zip.Reader
	close    func() error
	manifest backupManifest
}

var errOtherArchive = errors.New("storage: the archive does not come from a running database")

// openOnlineArchive returns errOtherArchive for archives of other versions.
func openOnlineArchive(path string) (*onlineArchive, error) {
	files, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("storage: open backup archive: %w", err)
	}
	a := &onlineArchive{path: path, files: &files.Reader, close: files.Close}
	if err := a.readInformation(); err != nil {
		_ = a.close()
		return nil, err
	}
	return a, nil
}

func (a *onlineArchive) readInformation() error {
	if version, err := a.entry(".gqlb-version"); err != nil || string(version) != onlineArchiveComment {
		return errOtherArchive
	}
	manifest, err := a.entry(backupManifestName)
	if err == nil {
		err = json.Unmarshal(manifest, &a.manifest)
	}
	if err != nil {
		return fmt.Errorf("storage: invalid backup manifest: %w", err)
	}
	information, err := a.checked(backupInformationName)
	if err == nil {
		err = json.Unmarshal(information, &a.BackupInformation)
	}
	if err != nil {
		return fmt.Errorf("storage: invalid information in a backup archive: %w", err)
	}
	entries := 2
	if a.manifest[backupCommandsName] != "" {
		entries++
	}
	if a.Full == (a.After != nil) || len(a.manifest) != entries || len(a.files.File) != entries+2 {
		return fmt.Errorf("storage: invalid backup archive %s", a.path)
	}
	return nil
}

func (a *onlineArchive) entry(name string) ([]byte, error) {
	for _, file := range a.files.File {
		if file.Name != name {
			continue
		}
		in, err := file.Open()
		if err != nil {
			return nil, err
		}
		defer in.Close() //nolint:errcheck
		return io.ReadAll(in)
	}
	return nil, fmt.Errorf("storage: the archive has no %s", name)
}

// checked returns an entry whose checksum is right.
func (a *onlineArchive) checked(name string) ([]byte, error) {
	data, err := a.entry(name)
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != a.manifest[name] {
		return nil, fmt.Errorf("storage: backup checksum mismatch for %q", name)
	}
	return data, nil
}

// ReadBackupInformation returns what an archive says about itself. It does not
// read the data.
func ReadBackupInformation(path string) (BackupInformation, error) {
	archive, err := openOnlineArchive(path)
	if err != nil {
		return BackupInformation{}, err
	}
	return archive.BackupInformation, archive.close()
}

// ReadBackupInformationFrom is ReadBackupInformation for an archive that is not
// a file here.
func ReadBackupInformationFrom(file io.ReaderAt, size int64) (BackupInformation, error) {
	files, err := zip.NewReader(file, size)
	if err != nil {
		return BackupInformation{}, fmt.Errorf("storage: open backup archive: %w", err)
	}
	a := &onlineArchive{files: files}
	return a.BackupInformation, a.readInformation()
}

// backupCommandsName is for the commands that create the users and roles of a
// database.
const backupCommandsName = "restore_metadata.cypher"

// ReadCommands returns what AddCommands has written, if anything.
func ReadCommands(path string) (string, error) {
	archive, err := openOnlineArchive(path)
	if errors.Is(err, errOtherArchive) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer archive.close() //nolint:errcheck
	if archive.manifest[backupCommandsName] == "" {
		return "", nil
	}
	commands, err := archive.checked(backupCommandsName)
	return string(commands), err
}

// AddCommands writes commands into an archive that has none.
func AddCommands(path, commands string) (err error) {
	archive, err := openOnlineArchive(path)
	if err != nil {
		return err
	}
	defer archive.close() //nolint:errcheck
	if archive.manifest[backupCommandsName] != "" {
		return errors.New("storage: the archive has commands already")
	}
	sum := sha256.Sum256([]byte(commands))
	archive.manifest[backupCommandsName] = hex.EncodeToString(sum[:])
	manifest, err := json.Marshal(archive.manifest)
	if err != nil {
		return err
	}
	out, err := os.CreateTemp(filepath.Dir(path), ".gqlb-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(out.Name())
		}
	}()
	writer := zip.NewWriter(out)
	for _, file := range archive.files.File {
		if file.Name != backupManifestName {
			err = errors.Join(err, writer.Copy(file))
		}
	}
	for name, data := range map[string][]byte{backupCommandsName: []byte(commands), backupManifestName: manifest} {
		entry, createErr := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: archive.Time})
		if createErr == nil {
			_, createErr = entry.Write(data)
		}
		err = errors.Join(err, createErr)
	}
	if err = errors.Join(err, writer.Close(), out.Sync(), out.Close()); err != nil {
		return err
	}
	return os.Rename(out.Name(), path)
}

// CheckChanges checks a differential archive, without the ones it continues.
func CheckChanges(path string) (BackupInformation, error) {
	archive, err := openOnlineArchive(path)
	if err != nil {
		return BackupInformation{}, err
	}
	data, err := archive.checked(backupChangesName)
	if err := errors.Join(err, archive.close()); err != nil {
		return BackupInformation{}, err
	}
	_, err = ReadLog(data)
	return archive.BackupInformation, err
}

// BackupFile is an archive in a folder.
type BackupFile struct {
	Path string
	BackupInformation
}

// BackupsIn returns the archives of running databases in a folder. It passes
// over other files. The problems are about archives that it cannot read.
func BackupsIn(folder string) (files []BackupFile, problems []error, err error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		if extension := filepath.Ext(entry.Name()); entry.IsDir() || extension != ".backup" && extension != ".gqlb" {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		information, err := ReadBackupInformation(path)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", path, err))
			continue
		}
		files = append(files, BackupFile{path, information})
	}
	return files, problems, nil
}

// Until is the end of the changes that a restored database has: those before a
// transaction, or before a time. Without both, it has all.
type Until struct {
	Transaction uint64
	Time        time.Time
}

func (u Until) excludes(r LogRecord) bool {
	return u.Transaction != 0 && r.LSN >= u.Transaction || !u.Time.IsZero() && !r.Time.Before(u.Time)
}

// Allows tells whether a full archive can be the start.
func (u Until) Allows(full BackupInformation) bool {
	return (u.Transaction == 0 || full.Position.LSN < u.Transaction) && (u.Time.IsZero() || !full.Time.After(u.Time))
}

// continues tells whether a differential archive can follow another archive. It
// can have changes that the other one has too.
func (b BackupInformation) continues(parent BackupInformation) bool {
	from, at := b.After, parent.Position
	return from != nil && from.ID != "" && from.ID == at.ID && from.LSN <= at.LSN && at.LSN <= b.Position.LSN &&
		(from.LSN != at.LSN || !from.differs(at.Checksum)) &&
		!parent.Time.After(b.Time)
}

// BackupChain returns the archives that are necessary for the last one, with a
// full one first. They are among files.
func BackupChain(last BackupFile, files []BackupFile, until Until) ([]BackupFile, error) {
	// A later start needs less work, and a full archive needs no other one.
	files = slices.Clone(files)
	slices.SortStableFunc(files, func(a, b BackupFile) int {
		if a.Full != b.Full {
			return map[bool]int{true: -1, false: 1}[a.Full]
		}
		return b.Time.Compare(a.Time)
	})
	seen := map[string]bool{}
	var find func(BackupFile) []BackupFile
	find = func(file BackupFile) []BackupFile {
		if file.Full {
			if until.Allows(file.BackupInformation) {
				return []BackupFile{file}
			}
			return nil
		}
		seen[file.Path] = true
		for _, parent := range files {
			if !seen[parent.Path] && file.continues(parent.BackupInformation) {
				if chain := find(parent); chain != nil {
					return append(chain, file)
				}
			}
		}
		return nil
	}
	if chain := find(last); chain != nil {
		return chain, nil
	}
	if until != (Until{}) {
		return nil, fmt.Errorf("storage: no full backup from before the wanted end leads to %s", last.Path)
	}
	return nil, fmt.Errorf("storage: the backups that %s continues are not complete: no full backup of '%s' leads to the transaction %d",
		last.Path, last.Database, last.After.LSN)
}

// RestoreNativeArchiveUntil is RestoreNativeArchive for the state at a former
// time. The archives that a differential one needs must be in its folder.
func RestoreNativeArchiveUntil(source, destination string, until Until) error {
	information, err := ReadBackupInformation(source)
	if errors.Is(err, errOtherArchive) && until == (Until{}) {
		return restoreNativeArchive(source, destination)
	}
	if err != nil {
		return err
	}
	file := BackupFile{source, information}
	chain := []BackupFile{file}
	if !information.Full || !until.Allows(information) {
		files, _, err := BackupsIn(filepath.Dir(source))
		if err != nil {
			return err
		}
		if chain, err = BackupChain(file, files, until); err != nil {
			return err
		}
	}
	return RestoreChain(chain, destination, until)
}

// RestoreChain makes a database of what BackupChain returns.
func RestoreChain(chain []BackupFile, destination string, until Until) error {
	if err := mustNotExist(destination); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		return err
	}
	workplace, err := os.MkdirTemp(filepath.Dir(destination), ".gqlb-native-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workplace) //nolint:errcheck
	stage := filepath.Join(workplace, backupNativeFileName)
	if err := joinChain(chain, stage, until); err != nil {
		return err
	}
	return RestoreSingleFile(stage, destination)
}

// AggregateChain returns a full archive in place of what BackupChain returns.
// Other archives can continue it.
func AggregateChain(chain []BackupFile) ([]byte, error) {
	last := chain[len(chain)-1]
	workplace, err := os.MkdirTemp(filepath.Dir(last.Path), ".gqlb-native-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(workplace) //nolint:errcheck
	stage := filepath.Join(workplace, backupNativeFileName)
	if err := joinChain(chain, stage, Until{}); err != nil {
		return nil, err
	}
	store, err := OpenSingleFile(stage, 0)
	if err != nil {
		return nil, err
	}
	defer store.Close() //nolint:errcheck
	if err := store.CheckIntegrity(); err != nil {
		return nil, err
	}
	information := last.BackupInformation
	information.Full, information.Recovered, information.Empty, information.After = true, true, false, nil
	information.LowestTransaction, information.HighestTransaction = 1, store.lsn
	if now := store.Position(); now.ID != last.Position.ID || now.LSN != last.Position.LSN || now.differs(last.Position.Checksum) || checksumOfMetadata(store.metadata) != last.Metadata {
		return nil, fmt.Errorf("storage: the chain ends at %+v, and not at %+v", now, last.Position)
	}
	return encodeOnlineArchive(information, backupNativeFileName, store.content().encode(store.flags()))
}

func mustNotExist(destination string) error {
	if _, err := os.Stat(destination); err == nil {
		return fmt.Errorf("storage: restore destination already exists: %s", destination)
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

// joinChain writes the full database, and the records of the other archives
// behind it.
func joinChain(chain []BackupFile, stage string, until Until) (err error) {
	out, err := os.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	var at Position
	var version uint64
	complete := true
	for i, file := range chain {
		archive, err := openOnlineArchive(file.Path)
		if err != nil {
			return err
		}
		name := backupChangesName
		if i == 0 {
			name = backupNativeFileName
		}
		data, err := archive.checked(name)
		if err := errors.Join(err, archive.close()); err != nil {
			return err
		}
		if i == 0 {
			at = archive.Position
			if _, err := out.Write(data); err != nil {
				return err
			}
			continue
		}
		records, err := ReadLog(data)
		if err != nil {
			return fmt.Errorf("%s: %w", file.Path, err)
		}
		for _, record := range records {
			if complete = complete && !until.excludes(record); !complete {
				break
			}
			transaction := record.kind != singleMetadataKind
			if record.LSN < at.LSN || transaction && record.LSN == at.LSN {
				if transaction && record.LSN == at.LSN && at.differs(record.checksum()) {
					return fmt.Errorf("storage: %s does not continue the backup before it", file.Path)
				}
				continue
			}
			if !record.follows(at.LSN) {
				return fmt.Errorf("storage: the backups do not have the transaction %d", at.LSN+1)
			}
			if transaction {
				at.LSN, at.Checksum = record.LSN, record.checksum()
			}
			if _, err := out.Write(encodeSingleFrame(record.kind, record.LSN, record.payload)); err != nil {
				return err
			}
		}
		if complete && at.LSN != archive.Position.LSN {
			return fmt.Errorf("storage: %s does not have all its transactions", file.Path)
		}
		version = archive.Version
	}
	if version != 0 && complete {
		if _, err := out.Write(encodeSingleFrame(singleMetadataKind, at.LSN, encodeSingleMetadata(versionMetadata, binary.BigEndian.AppendUint64(nil, version)))); err != nil {
			return err
		}
	}
	return out.Sync()
}
