// Package rotate writes files that start again when they are full.
package rotate

import (
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// File is a file that starts again when it is full. The files before it get
// the names Path.01 (the newest), Path.02 and so on.
type File struct {
	Path        string
	Limit       int64  // in bytes, more only for a single entry; 0 for none
	Kept        int    // earlier files
	Header      string // the beginning of each file
	Compression string // of earlier files: ZIP, GZ, or "" and NONE

	mu   sync.Mutex
	file *os.File
	size int64
}

// Write adds an entry.
func (f *File) Write(entry []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.open(); err != nil {
		return 0, err
	}
	if f.Limit > 0 && f.size > int64(len(f.Header)) && f.size+int64(len(entry)) > f.Limit {
		if err := f.startAgain(); err != nil {
			return 0, err
		}
	}
	written, err := f.file.Write(entry)
	f.size += int64(written)
	return written, err
}

func (f *File) open() error {
	if f.file != nil {
		return nil
	}
	// The files can contain private data.
	file, err := os.OpenFile(f.Path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	size := int64(0)
	if err == nil {
		size = info.Size()
	}
	if err == nil && size == 0 && f.Header != "" {
		var written int
		written, err = file.WriteString(f.Header)
		size = int64(written)
	}
	if err != nil {
		_ = file.Close()
		return err
	}
	f.file, f.size = file, size
	return nil
}

func (f *File) startAgain() error {
	err := f.file.Close()
	f.file = nil
	if err != nil {
		return err
	}
	ending, pack := "", func(io.Writer) (io.WriteCloser, error) { return nil, nil }
	switch strings.ToUpper(f.Compression) {
	case "ZIP":
		ending, pack = ".zip", f.zip
	case "GZ":
		ending, pack = ".gz", func(to io.Writer) (io.WriteCloser, error) { return gzip.NewWriter(to), nil }
	}
	earlier := func(number int) string { return fmt.Sprintf("%s.%02d%s", f.Path, number, ending) }
	for number := f.Kept; number > 1; number-- {
		if err := os.Rename(earlier(number-1), earlier(number)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if ending == "" {
		err = os.Rename(f.Path, earlier(1))
	} else {
		err = f.compress(earlier(1), pack)
	}
	if err != nil {
		return err
	}
	return f.open()
}

// compress replaces the file by a compressed one.
func (f *File) compress(path string, pack func(io.Writer) (io.WriteCloser, error)) error {
	from, err := os.Open(f.Path)
	if err != nil {
		return err
	}
	defer func() { _ = from.Close() }()
	unfinished := path + ".tmp"
	to, err := os.OpenFile(unfinished, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	packed, err := pack(to)
	if err == nil {
		_, err = io.Copy(packed, from)
		err = errors.Join(err, packed.Close())
	}
	if err = errors.Join(err, to.Close()); err == nil {
		err = os.Rename(unfinished, path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(unfinished))
	}
	return os.Remove(f.Path)
}

// zipEntry is the only entry of an archive.
type zipEntry struct {
	io.Writer
	archive *zip.Writer
}

func (e zipEntry) Close() error { return e.archive.Close() }

func (f *File) zip(to io.Writer) (io.WriteCloser, error) {
	archive := zip.NewWriter(to)
	entry, err := archive.Create(filepath.Base(f.Path))
	return zipEntry{entry, archive}, err
}

// Close closes the file until the next entry.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.file == nil {
		return nil
	}
	file := f.file
	f.file = nil
	return file.Close()
}
