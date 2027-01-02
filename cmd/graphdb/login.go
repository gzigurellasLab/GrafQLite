package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
)

// decideLogin sets whether clients must log in, and returns the users that the
// server begins with. Clients must do so if there are users, in the options or
// stored, or if the setting of Neo4j asks for it.
func (o *serveOptions) decideLogin(stored func() (bool, error)) (map[string]boltserver.User, error) {
	users := o.users()
	value, given := cypher.SettingAtStartup(cypher.AuthEnabledSetting)
	wanted := strings.EqualFold(value, "true")
	if given && !wanted && len(users) != 0 {
		return nil, errors.New(cypher.AuthEnabledSetting + "=false excludes --user")
	}
	o.login = len(users) != 0
	if !o.login && wanted {
		var err error
		if o.login, err = stored(); err != nil {
			return nil, err
		}
		if !o.login && given {
			o.login = true
			users = map[string]boltserver.User{"neo4j": {Password: "neo4j", Roles: []string{"admin"}, PasswordChangeRequired: true}}
			fmt.Fprintln(os.Stderr, "There are no users yet. Log in as the user neo4j with the password neo4j, and change it.")
		}
	}
	cypher.SetAuthEnabled(o.login)
	return users, validateServeSecurity(o.addresses(), o.login)
}
