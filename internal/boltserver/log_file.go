package boltserver

import (
	"fmt"
	"os"
	"sync"
)

// logFile is a file that starts again when it is full. The files before it get
// the names path.01 (the newest), path.02 and so on.
type logFile struct {
	path  string
	limit int64 // in bytes, more only for a single entry
	kept  int   // earlier files

	mu   sync.Mutex
	file *os.File
	size int64
}

// Write adds an entry.
func (l *logFile) Write(entry []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.open(); err != nil {
		return 0, err
	}
	if l.size > 0 && l.size+int64(len(entry)) > l.limit {
		if err := l.startAgain(); err != nil {
			return 0, err
		}
	}
	written, err := l.file.Write(entry)
	l.size += int64(written)
	return written, err
}

func (l *logFile) open() error {
	if l.file != nil {
		return nil
	}
	// Queries can contain private data.
	file, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return err
	}
	l.file, l.size = file, info.Size()
	return nil
}

func (l *logFile) startAgain() error {
	err := l.file.Close()
	l.file = nil
	if err != nil {
		return err
	}
	earlier := func(number int) string {
		if number == 0 {
			return l.path
		}
		return fmt.Sprintf("%s.%02d", l.path, number)
	}
	for number := l.kept; number > 0; number-- {
		if err := os.Rename(earlier(number-1), earlier(number)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return l.open()
}

func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	return file.Close()
}
