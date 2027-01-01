package cypher

import (
	"math"
	"strconv"
	"time"
)

const (
	remoteLifetimeSetting    = "dbms.routing.driver.connection.max_lifetime"
	remoteAcquisitionSetting = "dbms.routing.driver.connection.pool.acquisition_timeout"
	remoteIdleTestSetting    = "dbms.routing.driver.connection.pool.idle_test"
	remoteMostSetting        = "dbms.routing.driver.connection.pool.max_size"
)

// remoteSettings are about the connections of remote aliases. The DRIVER options
// of an alias go before them.
var remoteSettings = []setting{
	{name: remoteLifetimeSetting, value: "1h", valid: aDuration("", math.MinInt64), used: true,
		description: "How old a connection of a remote alias can get before a new one replaces it. Zero or less stands for no limit."},
	{name: remoteAcquisitionSetting, value: "1m", valid: aDuration("", math.MinInt64), used: true,
		description: "How long a query waits for a connection of a remote alias when all are in use. Less than zero stands for no limit."},
	{name: remoteIdleTestSetting, valid: aDuration("", 0), nullable: true, used: true,
		description: "How long a connection of a remote alias can be idle before the server tests it ahead of the next query. Without a value it always does."},
	{name: remoteMostSetting, value: "-1", valid: validValues{"An integer that is not `0`.",
		func(value string) bool { number, err := strconv.Atoi(value); return err == nil && number != 0 }}, used: true,
		description: "How many connections remote aliases can have to one address with one user. Less than zero stands for no limit."},
}

// RemoteConnections says how remote aliases connect.
type RemoteConnections struct {
	ConnectTimeout, Lifetime, AcquisitionTimeout, IdleTest time.Duration
	Most                                                   int
}

func RemoteConnectionSettings() RemoteConnections {
	return RemoteConnections{
		ConnectTimeout: RoutingTimeout(), Lifetime: durationSetting(remoteLifetimeSetting),
		AcquisitionTimeout: durationSetting(remoteAcquisitionSetting), IdleTest: durationSetting(remoteIdleTestSetting), Most: integerSetting(remoteMostSetting),
	}
}
