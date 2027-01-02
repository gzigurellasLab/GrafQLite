package cypher

import (
	"testing"
	"time"
)

// startWith applies settings as a server does when it starts.
func startWith(t *testing.T, values ...string) error {
	t.Helper()
	before := make([]string, len(settings))
	for i := range settings {
		before[i] = settings[i].startup
	}
	t.Cleanup(func() {
		for i := range settings {
			settings[i].startup = before[i]
		}
	})
	for _, value := range values {
		if err := SetAtStartup(value); err != nil {
			return err
		}
	}
	return nil
}

func TestSettingsAtStartup(t *testing.T) {
	if err := startWith(t, "db.transaction.timeout=90s", "DBMS.security.auth_minimum_password_length = 12",
		"dbms.security.auth_max_failed_attempts=0", "dbms.security.auth_lock_time=1m", "db.lock.acquisition.timeout=2",
		"db.index.fulltext.default_analyzer=english", "db.import.csv.legacy_quote_escaping=false",
		"db.query.default_language=CYPHER_25", "db.checkpoint=PERIODIC"); err != nil {
		t.Fatal(err)
	}
	if got := TransactionTimeout(); got != 90*time.Second {
		t.Errorf("transaction timeout %s", got)
	}
	if got := LockAcquisitionTimeout(); got != 2*time.Second {
		t.Errorf("lock timeout %s", got)
	}
	if attempts, lock := LoginLimit(); attempts != 0 || lock != time.Minute {
		t.Errorf("login limit %d, %s", attempts, lock)
	}
	if got := MinimumPasswordLength(); got != 12 {
		t.Errorf("minimum password length %d", got)
	}
	if got := DefaultFulltextAnalyzer(); got != "english" {
		t.Errorf("analyzer %s", got)
	}
	if legacyCSVQuoteEscapingEnabled() || DefaultLanguage() != "25" {
		t.Error("quotes or language not set")
	}
	rows := ConfigurationSettingsResult([]string{"db.transaction.timeout"}).Rows
	if row := rows[0]; row[1] != "90s" || row[3] != "0s" || row[5] != "90s" || row[6] != true {
		t.Errorf("SHOW SETTINGS: %v", row)
	}
	// A change while the server runs can be taken back.
	if err := setSetting("db.transaction.timeout", "1s"); err != nil {
		t.Fatal(err)
	}
	if err := setSetting("db.transaction.timeout", ""); err != nil || TransactionTimeout() != 90*time.Second {
		t.Errorf("after a reset: %s, %v", TransactionTimeout(), err)
	}
}

func TestWrongSettingsAtStartup(t *testing.T) {
	for value, want := range map[string]string{
		"db.transaction.timeout": `expected NAME=VALUE, got "db.transaction.timeout"`,
		"db.nope=1":              `Unknown configuration setting "db.nope"`,
		"dbms.security.auth_max_failed_attempts=-1": "Invalid value \"-1\" for setting \"dbms.security.auth_max_failed_attempts\"; expected An integer that is minimum `0`.",
		"db.checkpoint=VOLUME":                      `GrafQLite does not use the setting "db.checkpoint"`,
		"dbms.security.auth_enabled=false":          `"dbms.security.auth_enabled" follows from the options --user and --password`,
	} {
		if err := startWith(t, value); err == nil || err.Error() != want {
			t.Errorf("%s: %v\nwant %s", value, err, want)
		}
	}
}

func TestOnlyListedSettingsChangeWhileTheServerRuns(t *testing.T) {
	const timeout, threshold = "db.transaction.timeout", "db.logs.query.threshold"
	defer setSetting(timeout, "")
	defer setSetting(threshold, "")
	for list, want := range map[string][2]bool{
		"*": {true, true}, "": {false, false}, "[]": {false, false}, "db.transaction.*": {true, false}, "db.transaction": {false, false},
		"db.*.threshold, other": {false, true}, "DB.Transaction.Timeout,db.logs*": {true, true}, "*timeout*": {true, false},
	} {
		if err := startWith(t, "server.dynamic.setting.allowlist="+list); err != nil {
			t.Fatal(err)
		}
		for i, name := range []string{timeout, threshold} {
			err := setSetting(name, "7s")
			if (err == nil) != want[i] {
				t.Errorf("with the list %q, a change of %s gives %v", list, name, err)
			}
		}
	}
	if err := setSetting("server.dynamic.setting.allowlist", "*"); err == nil {
		t.Error("the list itself can change")
	}
}
