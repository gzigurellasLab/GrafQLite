package boltserver

import "testing"

func TestListsOfShowCommands(t *testing.T) {
	_, run := roleServer(t)
	for query, want := range map[string]string{
		"SHOW USERS YIELD user, roles WHERE 'reader' IN roles RETURN user":           "ann",
		"SHOW USERS YIELD user, roles WHERE size(roles) >= 1 RETURN count(*)":        "3",
		"SHOW USERS YIELD user, roles UNWIND roles AS role RETURN count(role)":       "6",
		"SHOW USERS YIELD user, roles WHERE 'reader' IN roles RETURN roles[0] + '!'": "reader!",
	} {
		if rows := run(query); len(rows) != 1 || rows[0] != want {
			t.Errorf("%s: %v; want %s", query, rows, want)
		}
	}
}
