package db

import (
	"testing"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/neo4j/neo4j-go-driver/v6/neo4j/config"
)

func TestSettingsOfRemoteConnections(t *testing.T) {
	const prefix = "dbms.routing.driver.connection."
	check := func(name string, options map[string]any, connect, lifetime, acquisition, idle time.Duration, most int) {
		t.Helper()
		var config config.Config
		remoteDriverConfig(options)(&config)
		got := []any{config.SocketConnectTimeout, config.MaxConnectionLifetime, config.ConnectionAcquisitionTimeout, config.ConnectionLivenessCheckTimeout, config.MaxConnectionPoolSize}
		for i, want := range []any{connect, lifetime, acquisition, idle, most} {
			if got[i] != want {
				t.Errorf("%s: value %d is %v, not %v", name, i, got[i], want)
			}
		}
	}
	check("defaults", nil, 5*time.Second, time.Hour, time.Minute, 0, -1)
	for name, values := range map[string][2]string{
		"connect_timeout": {"7s", "5s"}, "max_lifetime": {"2h", "1h"}, "pool.acquisition_timeout": {"3s", "1m"},
		"pool.idle_test": {"4s", ""}, "pool.max_size": {"6", "-1"},
	} {
		if err := cypher.SetAtStartup(prefix + name + "=" + values[0]); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cypher.SetAtStartup(prefix + name + "=" + values[1]) })
	}
	check("settings", nil, 7*time.Second, 2*time.Hour, 3*time.Second, 4*time.Second, 6)
	check("options of the alias", map[string]any{"connection_timeout": int64(time.Second), "connection_pool_max_size": int64(9)},
		time.Second, 2*time.Hour, 3*time.Second, 4*time.Second, 9)
	if err := cypher.SetAtStartup(prefix + "pool.max_size=0"); err == nil {
		t.Error("a pool without connections was accepted")
	}
}

func TestUnusedRemoteDriverIsClosed(t *testing.T) {
	var drivers remoteDrivers
	alias := func(password string) remoteAlias {
		return remoteAlias{URI: "bolt://localhost:1", Username: "a", Password: []byte(password)}
	}
	one, releaseOne, err := drivers.take(alias("x"), "")
	must(t, err)
	same, releaseSame, err := drivers.take(alias("x"), "")
	must(t, err)
	other, releaseOther, err := drivers.take(alias("y"), "")
	must(t, err)
	if one != same || one == other {
		t.Errorf("shared with the same password %t, with another %t", one == same, one == other)
	}
	releaseOne()
	releaseOne() // has no effect
	releaseOther()
	drivers.close()
	if len(drivers.open) != 1 {
		t.Errorf("%d drivers after the end, 1 in use", len(drivers.open))
	}
	releaseSame()
	if len(drivers.open) != 0 {
		t.Errorf("%d drivers after the last use", len(drivers.open))
	}
}
