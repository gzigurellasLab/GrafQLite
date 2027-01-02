package storage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ReplaceFile gives a file new content. After a crash or a loss of power the
// file has the old content or the new one. After an error it has the old one,
// as far as the disk still allows that.
func ReplaceFile(path string, data []byte) error {
	return replaceFile(path, data, (*os.File).Sync)
}

func replaceFile(path string, data []byte, syncDirectory func(*os.File) error) error {
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer directory.Close() //nolint:errcheck
	old, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := installFile(path, data); err != nil {
		return err
	}
	if err := syncDirectory(directory); err != nil {
		if existed {
			_ = installFile(path, old)
		} else {
			_ = os.Remove(path)
		}
		return err
	}
	return nil
}

// RemoveFile removes a file for good, if it exists.
func RemoveFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDirectory(filepath.Dir(path))
}

// MoveFile gives a file another name in the same directory for good.
func MoveFile(from, to string) error {
	if err := os.Rename(from, to); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(to))
}

func installFile(path string, data []byte) (err error) {
	temporary := path + ".tmp"
	file, err := os.OpenFile(temporary, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(temporary)
		}
	}()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

// ErrInUse says that a program has a database open.
var ErrInUse = errors.New("another program uses the database")

// LockUnused locks a database file until release, or says who uses it.
func LockUnused(path string) (release func(), err error) {
	_, release, err = lockUnused(path)
	return release, err
}

func lockUnused(path string) (file *os.File, release func(), err error) {
	if file, err = os.Open(path); err != nil {
		return nil, nil, err
	}
	if information, err := file.Stat(); err != nil || !information.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, errors.Join(err, fmt.Errorf("%s is not a file", path))
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w %s", ErrInUse, path)
	}
	return file, func() { _ = file.Close() }, nil
}
