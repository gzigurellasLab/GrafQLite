package cypher

import (
	"io/fs"
	"path/filepath"
)

// The settings of the socket file for clients on the same computer.
const (
	UnixSocketSetting       = "server.bolt.unix_socket_enabled"
	UnixSocketPathSetting   = "server.bolt.unix_socket_path"
	UnixSocketDeleteSetting = "server.bolt.unix_socket_delete"
	UnixSocketLoginSetting  = "server.bolt.unix_socket_auth"
	unixSocketModeSetting   = "server.bolt.unix_socket_permission_mask"
)

var unixSocketSettings = []setting{
	{name: UnixSocketSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether clients on the same computer can connect through a file."},
	{name: UnixSocketPathSetting, valid: validValues{"An absolute path.", filepath.IsAbs}, nullable: true, used: true,
		description: "The absolute path of this file. The server creates it, and removes it when it stops."},
	{name: UnixSocketDeleteSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether the server replaces a socket that a server left behind at this path."},
	{name: UnixSocketLoginSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether clients that use the file have to log in. Otherwise they may do everything."},
	{name: unixSocketModeSetting, value: "rwx--x--x", valid: validValues{"Permissions such as rwx--x--x.", func(text string) bool {
		_, ok := fileMode(text)
		return ok
	}}, used: true, description: "Who can use the file. A client needs the right to write."},
}

// UnixSocketMode returns the permissions of the socket file.
func UnixSocketMode() fs.FileMode {
	mode, _ := fileMode(settingNamed(unixSocketModeSetting).atStartup())
	return mode
}

// fileMode reads permissions in the form of ls.
func fileMode(text string) (mode fs.FileMode, ok bool) {
	const all = "rwxrwxrwx"
	if len(text) != len(all) {
		return 0, false
	}
	for i := range all {
		mode <<= 1
		switch text[i] {
		case all[i]:
			mode |= 1
		case '-':
		default:
			return 0, false
		}
	}
	return mode, true
}
