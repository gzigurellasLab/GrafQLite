package boltserver

import (
	"strings"
	"testing"

	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// The hashes are of "secret123". Neo4j 5.26 and 2026.11 accept that password
// for users with them.
func TestEncryptedPasswordsOfNeo4j(t *testing.T) {
	server, run := roleServer(t)
	connect := serveUsers(t, server)
	for version, encrypted := range map[string]string{
		"0": "0,3893f6743547bf4cf7776477d6ba41a90951a671b09ed926307a3704aed5a9fa,2bc990059473448e6ebd442aa16bfaa0567ac03dd094876bdb1fd834abe42c1e",
		"1": "1,8166b2828967570a3c557c3796554114f0ff50f1a04cbe116de62c65b432c5bd,dc90cf07de907ccc64636ceddb38e552a1a0d984743b1f36a447b73877012c39",
	} {
		name := "moved" + version
		run("CREATE USER " + name + " SET ENCRYPTED PASSWORD '" + encrypted + "' CHANGE NOT REQUIRED")
		run("GRANT ROLE reader TO " + name)
		user, _ := server.lookupUser(name)
		if !verifyPassword(user, "secret123") || verifyPassword(user, "secret124") {
			t.Errorf("version %s: the password is not checked", version)
		}
		command := run("SHOW USERS AS COMMANDS YIELD command, user WHERE user = '" + name + "' RETURN command")[0]
		if !strings.Contains(command, encrypted) {
			t.Errorf("version %s: %s", version, command)
		}
		run("ALTER USER bob SET AUTH 'native' {SET ENCRYPTED PASSWORD '" + strings.ToUpper(encrypted) + "' SET PASSWORD CHANGE NOT REQUIRED}")
		if user, _ := server.lookupUser("bob"); !verifyPassword(user, "secret123") {
			t.Errorf("version %s: ALTER USER does not set the password", version)
		}
		run("ALTER USER " + name + " SET PASSWORD 'secret124' CHANGE NOT REQUIRED")
		if user, _ := server.lookupUser(name); !verifyPassword(user, "secret124") || verifyPassword(user, "secret123") {
			t.Errorf("version %s: the password cannot be changed", version)
		}
	}
	const wrong = "Incorrect format of encrypted password. Correct format is '<encryption-version>,<hash>,<salt>'."
	hash := strings.Repeat("ab", 32)
	for text, want := range map[string]string{
		"2," + hash + ",ab":    "The encryption version specified is not available.",
		"gql3," + hash + ",ab": wrong,
		"1," + hash + ",zz":    wrong,
		"1," + hash + ",":      wrong,
		"1," + hash:            wrong,
		"1,abc,ab":             wrong,
		"1," + hash + ",ab,c":  wrong,
		"01," + hash + ",ab":   wrong,
		" 1," + hash + ",ab":   wrong,
		"":                     wrong,
	} {
		err := runForError(t, connect("neo4j"), "system", "CREATE USER broken SET ENCRYPTED PASSWORD '"+text+"'")
		if err.Msg != want {
			t.Errorf("%q: %s; want %s", text, err.Msg, want)
		}
	}
}

func TestEncryptedPasswordSurvivesARestart(t *testing.T) {
	manager, err := db.OpenManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	server := NewServerWithManagerUsers(manager, "test", map[string]User{"admin": {Password: "admin", Roles: []string{"admin"}}})
	query := "CREATE USER moved SET ENCRYPTED PASSWORD '1,8166b2828967570a3c557c3796554114f0ff50f1a04cbe116de62c65b432c5bd,dc90cf07de907ccc64636ceddb38e552a1a0d984743b1f36a447b73877012c39'"
	if _, _, err := server.executeAdminQueryWithParams(&connState{principal: "admin"}, query, nil); err != nil {
		t.Fatal(err)
	}
	if user, _ := NewServerWithManagerUsers(manager, "test", nil).lookupUser("moved"); !verifyPassword(user, "secret123") {
		t.Errorf("the password does not work after a restart: %+v", user)
	}
}
