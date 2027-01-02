package storage

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// FileInformation is what a database file says about itself.
type FileInformation struct {
	Format, NewestFormat uint32
	LastTransaction      uint64
	// Unfinished files end with a transaction whose writing was cut off. The next
	// start removes it.
	Unfinished bool
}

// ReadFileInformation reads a file without a change. Its error is ErrInUse if a
// program uses the file.
func ReadFileInformation(path string) (information FileInformation, err error) {
	f, release, err := lockUnused(path)
	if err != nil {
		return information, err
	}
	defer release()
	status, err := f.Stat()
	if err != nil {
		return information, err
	}
	information.Format, information.NewestFormat = singleFileVersion, singleFileVersion
	if status.Size() == 0 {
		return information, nil
	}
	header := make([]byte, singleFileHeaderV1)
	if _, err := f.ReadAt(header, 0); err != nil && !errors.Is(err, io.EOF) {
		return information, err
	}
	if string(header[:len(singleFileMagic)]) != singleFileMagic {
		return information, fmt.Errorf("%s is not a database file", path)
	}
	information.Format = binary.BigEndian.Uint32(header[len(singleFileMagic):])
	start := int64(singleFileHeaderSize)
	switch information.Format {
	case singleFileVersionV1:
		start = singleFileHeaderV1
	case singleFileVersionV2, singleFileVersion:
	default:
		return information, fmt.Errorf("%s has the format %d, which a newer version writes", path, information.Format)
	}
	frames, end, err := readSingleFrames(f, status.Size(), start)
	if err != nil {
		return information, err
	}
	information.Unfinished = end < status.Size()
	for _, frame := range frames {
		switch frame.kind {
		case singleSnapshotKind, singleMutationKind, singleChangeCommitKind:
			information.LastTransaction = frame.lsn
		case singleReplicatedKind:
			_, changes, err := decodeReplicated(frame.payload)
			if err != nil {
				return information, err
			}
			for _, change := range changes {
				information.LastTransaction = max(information.LastTransaction, change.lsn)
			}
		}
	}
	return information, nil
}
