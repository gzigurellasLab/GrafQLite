package cypher

import (
	"net"
	"slices"
	"strconv"
	"strings"
)

// The settings of a server in a cluster, and of its addresses.
const (
	ClusterEndpointsSetting        = "dbms.cluster.endpoints"
	ClusterResolverSetting         = "dbms.cluster.discovery.resolver_type"
	ClusterMinimumSetting          = "dbms.cluster.minimum_initial_system_primaries_count"
	ClusterSystemModeSetting       = "server.cluster.system_database_mode"
	ClusterListenSetting           = "server.cluster.listen_address"
	ClusterAdvertisedSetting       = "server.cluster.advertised_address"
	RaftListenSetting              = "server.cluster.raft.listen_address"
	RaftAdvertisedSetting          = "server.cluster.raft.advertised_address"
	BoltListenSetting              = "server.bolt.listen_address"
	BoltAdvertisedSetting          = "server.bolt.advertised_address"
	DefaultListenSetting           = "server.default_listen_address"
	DefaultAdvertisedSetting       = "server.default_advertised_address"
	InitialPrimariesSetting        = "initial.dbms.default_primaries_count"
	InitialSecondariesSetting      = "initial.dbms.default_secondaries_count"
	InitialEnableServersSetting    = "initial.dbms.automatically_enable_free_servers"
	InitialTagsSetting             = "initial.server.tags"
	InitialModeSetting             = "initial.server.mode_constraint"
	InitialAllowedDatabasesSetting = "initial.server.allowed_databases"
	InitialDeniedDatabasesSetting  = "initial.server.denied_databases"
)

var (
	aSocketAddress = validValues{
		"A socket address in the format of `hostname:port`, `hostname`, or `:port`.",
		func(value string) bool { _, _, valid := SplitAddress(value, "localhost", "0"); return valid },
	}
	socketAddresses = validValues{
		"A comma-separated list where each element is a socket address in the format of `hostname:port`, `hostname`, or `:port`.",
		func(value string) bool {
			return !slices.ContainsFunc(namesIn(value), func(one string) bool { return !aSocketAddress.accepts(one) })
		},
	}
	aHostname = validValues{"A hostname that has no specified port.", func(value string) bool {
		_, port, valid := SplitAddress(value, "", "")
		return valid && port == ""
	}}
	someTexts = validValues{"A comma-separated list where each element is a string.", func(value string) bool {
		return !slices.Contains(namesIn(value), "")
	}}
)

var clusterSettings = []setting{
	{name: ClusterEndpointsSetting, valid: socketAddresses, used: true,
		description: "The cluster addresses of the servers of a cluster, separated by commas. With it, serve-root is one of them."},
	{name: ClusterResolverSetting, value: "LIST", valid: oneOf("LIST", "DNS", "SRV"), used: true,
		description: "What " + ClusterEndpointsSetting + " has: the addresses themselves (LIST), names with the addresses of all servers (DNS), or a name with SRV records (SRV)."},
	{name: ClusterMinimumSetting, value: "3", valid: anInteger("1", 1), used: true,
		description: "The number of servers that it takes to start a new cluster."},
	{name: ClusterSystemModeSetting, value: "PRIMARY", valid: oneOf("PRIMARY", "SECONDARY"), used: true,
		description: "Whether the server decides with others about the system database, or only has a copy of it."},
	{name: ClusterListenSetting, value: ":6000", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for the other servers of the cluster."},
	{name: ClusterAdvertisedSetting, value: ":6000", valid: aSocketAddress, used: true,
		description: "The address at which the other servers of the cluster find this one."},
	{name: RaftListenSetting, value: ":7000", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for the changes of the other servers of the cluster."},
	{name: RaftAdvertisedSetting, value: ":7000", valid: aSocketAddress, used: true,
		description: "The address to which the other servers of the cluster send their changes."},
	{name: BoltListenSetting, value: ":7687", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for clients. The options --listen and --port win over it."},
	{name: BoltAdvertisedSetting, value: ":7687", valid: aSocketAddress, used: true,
		description: "The address at which clients find the server in a cluster."},
	{name: DefaultListenSetting, value: "localhost", valid: aHostname, used: true,
		description: "The host in the addresses at which the server waits, if they name none. 0.0.0.0 stands for all networks of the machine."},
	{name: DefaultAdvertisedSetting, value: "localhost", valid: aHostname, used: true,
		description: "The host in the addresses that the server tells others, if they name none."},
	{name: InitialPrimariesSetting, value: "1", valid: anIntegerBetween(1, 11), used: true,
		description: "The number of primaries, in a new cluster, of a database whose creation does not say it."},
	{name: InitialSecondariesSetting, value: "0", valid: anIntegerBetween(0, 20), used: true,
		description: "The number of secondaries, in a new cluster, of a database whose creation does not say it."},
	{name: InitialEnableServersSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether servers that join a cluster later get databases without ENABLE SERVER. Counts for a new cluster."},
	{name: InitialTagsSetting, valid: someTexts, used: true,
		description: "The tags of the server when it joins a cluster."},
	{name: InitialModeSetting, value: "NONE", valid: oneOf("PRIMARY", "SECONDARY", "NONE"), used: true,
		description: "Whether the server only gets primaries or only secondaries, from when it joins a cluster."},
	{name: InitialAllowedDatabasesSetting, valid: someTexts, used: true,
		description: "The only databases that the server gets, from when it joins a cluster. Names can have the wildcards * and ?."},
	{name: InitialDeniedDatabasesSetting, valid: someTexts, used: true,
		description: "The databases that the server does not get, from when it joins a cluster. Names can have the wildcards * and ?."},
}

func anIntegerBetween(least, most int64) validValues {
	return validValues{
		"An integer that is minimum `" + strconv.FormatInt(least, 10) + "` and is maximum `" + strconv.FormatInt(most, 10) + "`.",
		func(value string) bool {
			number, err := strconv.ParseInt(value, 10, 64)
			return err == nil && number >= least && number <= most
		},
	}
}

// SettingAtStartup returns the value of a setting, and whether someone gave it.
func SettingAtStartup(name string) (value string, given bool) {
	s := settingNamed(name)
	return s.atStartup(), s.startup != ""
}

// SettingList returns the elements of a setting that is a list.
func SettingList(name string) []string { return namesIn(settingNamed(name).atStartup()) }

// SplitAddress reads an address such as server01:6000, server01, :6000, or
// [::1]:6000. It puts a default in place of a part that is missing.
func SplitAddress(value, defaultHost, defaultPort string) (host, port string, valid bool) {
	host, port, err := net.SplitHostPort(value)
	if err != nil { // no port
		host, port = strings.TrimSuffix(strings.TrimPrefix(value, "["), "]"), ""
		if strings.Contains(host, ":") && net.ParseIP(host) == nil {
			return "", "", false
		}
	} else if number, err := strconv.ParseUint(port, 10, 16); err != nil || number > 65535 {
		return "", "", false
	}
	if value == "" || strings.ContainsAny(host, " /,") {
		return "", "", false
	}
	if host == "" {
		host = defaultHost
	}
	if port == "" {
		port = defaultPort
	}
	return host, port, true
}
