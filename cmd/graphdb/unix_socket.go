package main

import (
	"fmt"
	"net"
	"os"
	"syscall"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// listenOnUnixSocket opens the file through which clients on the same computer
// can connect. It returns nil if the settings do not ask for it.
func listenOnUnixSocket() (net.Listener, error) {
	if !isTrue(cypher.UnixSocketSetting) {
		return nil, nil
	}
	path, _ := cypher.SettingAtStartup(cypher.UnixSocketPathSetting)
	if path == "" {
		return nil, fmt.Errorf("%s needs %s", cypher.UnixSocketSetting, cypher.UnixSocketPathSetting)
	}
	if isTrue(cypher.UnixSocketDeleteSetting) {
		switch file, err := os.Lstat(path); {
		case os.IsNotExist(err):
		case err != nil:
			return nil, err
		case file.Mode().Type() != os.ModeSocket:
			return nil, fmt.Errorf("%s: %s is not a socket, so the server does not delete it", cypher.UnixSocketPathSetting, path)
		default:
			if err := os.Remove(path); err != nil {
				return nil, err
			}
		}
	}
	// Nobody else can connect before the file has its permissions.
	before := syscall.Umask(0o077)
	listener, err := net.Listen("unix", path)
	syscall.Umask(before)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, cypher.UnixSocketMode()); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}
