package cypher

import (
	"errors"
	"testing"
)

func TestSettingsAreDescribed(t *testing.T) {
	g := fixture(t)
	for _, query := range []string{
		"SHOW SETTINGS YIELD name, defaultValue, description, validValues",
		"CALL dbms.listConfig() YIELD name, defaultValue, description, validValues RETURN name, defaultValue, description, validValues",
	} {
		for _, row := range run(t, g, query).Rows {
			name := row[0].(string)
			if row[2] == "" || row[3] == "" {
				t.Errorf("%s: description %q, valid values %q", name, row[2], row[3])
			}
			if value, given := row[1].(string); given {
				if valid, message := checkSetting(name, value); !valid {
					t.Error(message)
				}
			}
		}
	}
}

func TestValuesOfSettings(t *testing.T) {
	for name, test := range map[string]struct{ valid, invalid []string }{
		"db.checkpoint":                                  {[]string{"PERIODIC", "volume"}, []string{"", "no"}},
		"db.checkpoint.interval.time":                    {[]string{"5", "1m30s", "2d", "0s"}, []string{"", "-1s", "5x"}},
		"db.checkpoint.interval.volume":                  {[]string{"1k", "1.5g", "1KiB", "2 MB"}, []string{"", "1b", "abc"}},
		"db.checkpoint.throughput.limit":                 {[]string{"10k", "null"}, []string{"1k"}},
		"db.query.default_language":                      {[]string{"CYPHER_5"}, []string{"5", ""}},
		"dbms.security.auth_max_failed_attempts":         {[]string{"0"}, []string{"-1", "x"}},
		"dbms.security.auth_minimum_password_length":     {[]string{"1"}, []string{"0"}},
		"server.bolt.connection_keep_alive":              {[]string{"1ms"}, []string{"0s"}},
		"server.bolt.connection_keep_alive_for_requests": {[]string{"ALL", "STREAMING", "OFF"}, []string{"READS"}},
	} {
		for _, value := range test.valid {
			if valid, message := checkSetting(name, value); !valid {
				t.Error(message)
			}
		}
		for _, value := range test.invalid {
			if valid, _ := checkSetting(name, value); valid {
				t.Errorf("%s accepts %q", name, value)
			}
		}
	}
}

func TestErrorsOfSetConfigValue(t *testing.T) {
	g := fixture(t)
	for _, arguments := range []string{"'nope', '1'", "'db.checkpoint', 'VOLUME'", "'db.lock.acquisition.timeout', 'x'"} {
		var wrong *ArgumentError
		if err := runErr(t, g, "CALL dbms.setConfigValue("+arguments+")"); !errors.As(err, &wrong) {
			t.Errorf("%s: %v", arguments, err)
		}
	}
}

func TestSettingOfAuthentication(t *testing.T) {
	SetAuthEnabled(false)
	t.Cleanup(func() { SetAuthEnabled(true) })
	row := ConfigurationSettingsResult([]string{AuthEnabledSetting}).Rows[0]
	if row[1] != "false" || row[3] != "true" || row[5] != "false" || row[6] != true {
		t.Errorf("got %v", row)
	}
}
