package boltserver

import (
	"net"
	"strings"
	"testing"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

func TestLoginLimit(t *testing.T) {
	now := time.Unix(0, 0)
	limit := loginLimit{now: func() time.Time { return now }}
	login := func(user string, correct bool) string {
		err := limit.check(user, func() bool { return correct })
		switch err {
		case nil:
			return "ok"
		case errWrongCredentials:
			return "wrong"
		case errTooManyLogins:
			return "locked"
		}
		return err.Error()
	}
	for i, step := range []struct {
		user    string
		correct bool
		wait    time.Duration
		want    string
	}{
		{"a", false, 0, "wrong"}, {"a", false, 0, "wrong"},
		{"a", true, 0, "ok"}, // forgets the failures
		{"a", false, 0, "wrong"}, {"a", false, 0, "wrong"}, {"a", false, 0, "wrong"},
		{"a", true, 0, "locked"}, {"b", true, 0, "ok"},
		{"a", false, 4 * time.Second, "locked"}, // does not extend the time
		{"a", false, 1100 * time.Millisecond, "wrong"},
		{"a", true, 0, "locked"}, // one failure locks again
		{"a", true, 5100 * time.Millisecond, "ok"},
		{"a", false, 0, "wrong"}, {"a", true, 0, "ok"},
	} {
		now = now.Add(step.wait)
		if got := login(step.user, step.correct); got != step.want {
			t.Errorf("step %d: %s, want %s", i, got, step.want)
		}
	}
	setting := func(assignment string) {
		t.Helper()
		if err := cypher.SetAtStartup(assignment); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		setting("dbms.security.auth_max_failed_attempts=3")
		setting("dbms.security.auth_lock_time=5s")
	})
	setting("dbms.security.auth_max_failed_attempts=0")
	for range 10 {
		login("d", false)
	}
	if got := login("d", true); got != "ok" {
		t.Errorf("without a limit: %s", got)
	}
	setting("dbms.security.auth_max_failed_attempts=1")
	setting("dbms.security.auth_lock_time=1m")
	login("e", false)
	now = now.Add(59 * time.Second)
	if got := login("e", true); got != "locked" {
		t.Errorf("after 59 s of 1 min: %s", got)
	}
	setting("dbms.security.auth_max_failed_attempts=3")

	// A login that was being checked while others failed does not pass.
	if err := limit.check("c", func() bool {
		for range 3 {
			login("c", false)
		}
		return true
	}); err != errTooManyLogins {
		t.Errorf("a login among wrong ones: %v", err)
	}
}

func TestServerLimitsFailedLogins(t *testing.T) {
	database, err := db.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	server := NewServerWithAuth(database, "test", "neo4j", "password")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go server.Serve(listener)
	login := func(user, password string) string {
		driver, err := neo4j.NewDriver("bolt://"+listener.Addr().String(), neo4j.BasicAuth(user, password, ""))
		if err != nil {
			t.Fatal(err)
		}
		defer driver.Close()
		if err := driver.VerifyConnectivity(); err != nil {
			return err.Error()
		}
		return "ok"
	}
	const wrong = "Neo.ClientError.Security.Unauthorized (The client is unauthorized due to authentication failure.)"
	const locked = "Neo.ClientError.Security.AuthenticationRateLimit (The client has provided incorrect authentication details too many times in a row.)"
	for i, step := range [][3]string{
		{"neo4j", "wrong", wrong}, {"neo4j", "wrong", wrong}, {"neo4j", "wrong", wrong}, {"neo4j", "wrong", locked}, {"neo4j", "password", locked},
		{"nobody", "wrong", wrong}, {"nobody", "wrong", wrong}, {"nobody", "wrong", wrong}, {"nobody", "wrong", wrong},
	} {
		if got := login(step[0], step[1]); !strings.Contains(got, step[2]) {
			t.Errorf("login %d: %s, want %s", i, got, step[2])
		}
	}
}
