package boltserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
	"github.com/gzigurellasLab/GrafQLite/internal/storage"
)

// usersFile is next to a database, or in the directory of several databases.
func usersFile(d *db.DB) string { return d.Path() + ".auth.json" }

func usersFileOf(m *db.Manager) string { return filepath.Join(m.Root(), "auth.json") }

// HasUsers tells whether users are stored for a database.
func HasUsers(d *db.DB) (bool, error) { return hasUsers(&Server{usersPath: usersFile(d)}) }

// HasUsersOf tells whether users are stored for the databases of a manager, or in
// its cluster.
func HasUsersOf(m *db.Manager) (bool, error) {
	stored := &Server{manager: m, usersPath: usersFileOf(m)}
	data, err := m.SharedEntry("auth.json")
	if errors.Is(err, os.ErrNotExist) {
		return hasUsers(stored)
	}
	err = stored.decodeUsers(data, err)
	return stored.authEnabled(), err
}

func hasUsers(stored *Server) (bool, error) {
	err := stored.loadUsers()
	return stored.authEnabled(), err
}

// SetInitialPassword stores the administrator neo4j for the first start of a
// server. The path is the one of a database, or the directory of several ones.
func SetInitialPassword(path string, severalDatabases bool, password string, changeRequired bool) error {
	if err := validateNewPassword(password); err != nil {
		return err
	}
	file := path + ".auth.json"
	if severalDatabases {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
		file = filepath.Join(path, "auth.json")
	}
	data, err := os.ReadFile(file) // #nosec G304 -- next to the database of the caller
	if err == nil {
		var before persistedAuth
		if err := json.Unmarshal(data, &before); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		if !before.NotUsedYet {
			return fmt.Errorf("there are users already in %s. Change a password with ALTER USER", file)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	user := User{Roles: []string{"admin"}, PasswordChangeRequired: changeRequired}
	(&passwordValue{text: password}).setOn(&user)
	data, err = json.MarshalIndent(persistedAuth{
		Users: map[string]User{"neo4j": user}, RolePrivileges: map[string][]Privilege{"public": defaultPublicPrivileges()}, NotUsedYet: true,
	}, "", "  ")
	if err != nil {
		return err
	}
	return storage.ReplaceFile(file, data)
}
