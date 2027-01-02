package boltserver

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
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
