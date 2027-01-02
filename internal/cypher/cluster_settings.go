package cypher

import (
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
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
	RoutingSetting                 = "dbms.routing.enabled"
	RoutingListenSetting           = "server.routing.listen_address"
	RoutingAdvertisedSetting       = "server.routing.advertised_address"
	RoutingTimeoutSetting          = "dbms.routing.driver.connection.connect_timeout"
	BoltListenSetting              = "server.bolt.listen_address"
	MoreBoltAddressesSetting       = "server.bolt.additional_listen_addresses"
	BoltTLSSetting                 = "server.bolt.tls_level"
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
	HTTPSetting                    = "server.http.enabled"
	HTTPListenSetting              = "server.http.listen_address"
	HTTPAdvertisedSetting          = "server.http.advertised_address"
	HTTPSSetting                   = "server.https.enabled"
	HTTPSListenSetting             = "server.https.listen_address"
	HTTPSAdvertisedSetting         = "server.https.advertised_address"
	statusUserSetting              = "dbms.security.cluster_status_auth_enabled"
	archivesSetting                = "db.cluster.backup.pull_interval"
	changesSetting                 = "db.cluster.catchup.pull_interval"
	balancingSetting               = "dbms.cluster.raft.leader_transfer.balancing_strategy"
	leaderTagSetting               = "db.cluster.raft.leader_transfer.priority_tag"
	// KubernetesSettings is how the names of the settings for Kubernetes begin.
	KubernetesSettings = "dbms.kubernetes."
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

// RoutingTimeout is how long a server waits for a connection with another one
// to which it passes a transaction. Zero means that there is no limit.
func RoutingTimeout() time.Duration { return durationSetting(RoutingTimeoutSetting) }

// BalancesLeaders reports whether the servers of a cluster share the databases
// whose writes they take evenly.
func BalancesLeaders() bool {
	return strings.EqualFold(settingNamed(balancingSetting).current(), "EQUAL_BALANCING")
}

// ClusterStatusNeedsUser reports whether HTTP requests about a cluster need a
// user.
func ClusterStatusNeedsUser() bool {
	return strings.EqualFold(settingNamed(statusUserSetting).current(), "true")
}

// ChangesInterval returns how often a replica asks another cluster for changes.
func ChangesInterval() time.Duration { return durationSetting(changesSetting) }

// ArchivesInterval is how often a replica looks for newer archives.
func ArchivesInterval() time.Duration { return durationSetting(archivesSetting) }

// LeaderTag returns the tag of the servers that should take the writes of a
// database, or "" for any.
func LeaderTag(database string) string {
	if own := settingNamed(leaderTagSetting + "." + database); own != nil {
		return own.current()
	}
	return settingNamed(leaderTagSetting).current()
}

// serviceAccount is where Kubernetes puts files for the programs in a pod.
const serviceAccount = "/var/run/secrets/kubernetes.io/serviceaccount/"

// PolicySettings returns how the names of the settings begin that encrypt the
// connections of a kind: bolt, cluster, or https.
func PolicySettings(kind string) string { return "dbms.ssl.policy." + kind + "." }

// certificateSettings returns the settings that encrypt the connections of a kind.
func certificateSettings(kind, enabled, trusted, clientAuthentication, clients string) []setting {
	prefix := PolicySettings(kind)
	return []setting{
		{name: prefix + "enabled", value: "false", valid: aBoolean, used: true, description: enabled},
		{name: prefix + "base_directory", value: "certificates/" + kind, valid: aPath, used: true,
			description: "The directory of the files that the other settings of the policy name."},
		{name: prefix + "private_key", value: "private.key", valid: aPath, used: true,
			description: "The file with the private key of the server."},
		{name: prefix + "private_key_password", valid: aText, secret: true, used: true,
			description: "The password of this file, if the key is encrypted."},
		{name: prefix + "public_certificate", value: "public.crt", valid: aPath, used: true,
			description: "The file with the certificate of the server."},
		{name: prefix + "trusted_dir", value: "trusted", valid: aPath, used: true, description: trusted},
		{name: prefix + "revoked_dir", value: "revoked", valid: aPath, used: true,
			description: "The directory of lists of revoked certificates. It need not exist."},
		{name: prefix + "client_auth", value: clientAuthentication, valid: oneOf("NONE", "OPTIONAL", "REQUIRE"), used: true, description: clients},
		{name: prefix + "verify_hostname", value: "true", valid: aBoolean, used: true,
			description: "Whether the certificate of another server must have its name."},
		{name: prefix + "trust_all", value: "false", valid: aBoolean, used: true,
			description: "Whether the server accepts every certificate. Only for finding problems."},
		{name: prefix + "tls_versions", value: "TLSv1.2,TLSv1.3", valid: someTexts, used: true,
			description: "The versions of TLS that the server uses."},
		{name: prefix + "ciphers", valid: someTexts, used: true,
			description: "The cipher suites for TLSv1.2. Without a value, and for TLSv1.3, all safe ones."},
	}
}

var clusterPolicySettings = certificateSettings("cluster",
	"Whether the servers of a cluster encrypt their connections, and show each other their certificates.",
	"The directory of the certificates that the server trusts. Who has a key for one of them, or for one that they signed, can read and change all databases.",
	"REQUIRE", "Whether a server that connects to this one must show its certificate. With another value than REQUIRE, everybody can connect.")

var boltPolicySettings = append([]setting{
	{name: BoltTLSSetting, value: "DISABLED", valid: oneOf("REQUIRED", "OPTIONAL", "DISABLED"), used: true,
		description: "Whether the connections of clients are encrypted: all (REQUIRED), none (DISABLED), or as each client wants (OPTIONAL)."},
}, certificateSettings("bolt",
	"Whether the server has a certificate for clients. "+BoltTLSSetting+" needs it.",
	"The directory of the certificates that the server trusts when clients show theirs. It need not exist unless they have to.",
	"OPTIONAL", "Whether clients must show a certificate, in addition to their user and password.")...)

var httpsPolicySettings = certificateSettings("https",
	"Whether the server has a certificate for HTTPS. "+HTTPSSetting+" needs it.",
	"The directory of the certificates that the server trusts when clients show theirs. It need not exist unless they have to.",
	"OPTIONAL", "Whether clients must show a certificate, in addition to their user and password.")

var clusterSettings = slices.Concat(clusterOnlySettings, clusterPolicySettings, httpsPolicySettings)

var clusterOnlySettings = []setting{
	{name: ClusterEndpointsSetting, valid: socketAddresses, used: true,
		description: "The cluster addresses of the servers of a cluster, separated by commas. With it, serve-root is one of them."},
	{name: ClusterResolverSetting, value: "LIST", valid: oneOf("LIST", "DNS", "SRV", "K8S"), used: true,
		description: "What " + ClusterEndpointsSetting + " has: the addresses themselves (LIST), names with the addresses of all servers (DNS), or a name with SRV records (SRV). With K8S, the servers are the services of Kubernetes that " + KubernetesSettings + "* describes."},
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
	{name: RoutingSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether a server of a cluster passes transactions that it cannot run to the server that can, for clients that connect with neo4j://."},
	{name: RoutingListenSetting, value: ":7688", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for the transactions that other servers of the cluster pass."},
	{name: RoutingAdvertisedSetting, value: ":7688", valid: aSocketAddress, used: true,
		description: "The address to which the other servers of the cluster pass transactions."},
	{name: RoutingTimeoutSetting, value: "5s", valid: aDuration("", 0), used: true,
		description: "How long a server waits for a connection with the server to which it passes a transaction."},
	{name: BoltListenSetting, value: ":7687", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for clients. The options --listen and --port win over it."},
	{name: MoreBoltAddressesSetting, valid: socketAddresses, used: true,
		description: "More addresses at which the server waits for clients, as it does at the first one."},
	{name: BoltAdvertisedSetting, value: ":7687", valid: aSocketAddress, used: true,
		description: "The address at which clients find the server in a cluster."},
	{name: DefaultListenSetting, value: "localhost", valid: aHostname, used: true,
		description: "The host in the addresses at which the server waits, if they name none. 0.0.0.0 stands for all networks of the machine."},
	{name: DefaultAdvertisedSetting, value: "localhost", valid: aHostname, used: true,
		description: "The host in the addresses that the server tells others, if they name none."},
	{name: KubernetesSettings + "address", value: "kubernetes.default.svc:443", valid: aSocketAddress, used: true,
		description: "The address of the API of Kubernetes."},
	{name: KubernetesSettings + "ca_crt", value: serviceAccount + "ca.crt", valid: aPath, used: true,
		description: "The file with the certificate of the authority of the API of Kubernetes."},
	{name: KubernetesSettings + "token", value: serviceAccount + "token", valid: aPath, used: true,
		description: "The file with the token for the API of Kubernetes. Its account needs the permission to list services."},
	{name: KubernetesSettings + "namespace", value: serviceAccount + "namespace", valid: aPath, used: true,
		description: "The file with the namespace of the services."},
	{name: KubernetesSettings + "cluster_domain", value: "cluster.local", valid: aText, used: true,
		description: "The domain in the names of services."},
	{name: KubernetesSettings + "label_selector", valid: aText, used: true,
		description: "The labels that the services of the servers have, such as app=grafqlite."},
	{name: KubernetesSettings + "discovery.service_port_name", value: "transaction", valid: aText, used: true,
		description: "The name of the cluster port in the services."},
	{name: HTTPSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether the server answers HTTP requests: those of the Query API, and in a cluster those about the cluster."},
	{name: HTTPListenSetting, value: ":7474", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for HTTP requests. Its default host is that of --listen."},
	{name: HTTPAdvertisedSetting, value: ":7474", valid: aSocketAddress, used: true,
		description: "The address for HTTP requests that SHOW SERVERS has."},
	{name: HTTPSSetting, value: "false", valid: aBoolean, used: true,
		description: "Whether the server answers the same requests over HTTPS."},
	{name: HTTPSListenSetting, value: ":7473", valid: aSocketAddress, used: true,
		description: "The address at which the server waits for HTTPS requests. Its default host is that of --listen."},
	{name: HTTPSAdvertisedSetting, value: ":7473", valid: aSocketAddress, used: true,
		description: "The address for HTTPS requests that SHOW SERVERS has."},
	{name: statusUserSetting, value: "true", valid: aBoolean, used: true,
		description: "Whether the HTTP requests about a cluster need a user and a password."},
	{name: archivesSetting, value: "1m", valid: aDuration("", 0), used: true,
		description: "How often a replica of a database in another cluster looks for newer archives in its folder."},
	{name: changesSetting, value: "1s", valid: aDuration("", 0), used: true,
		description: "How often a replica of a database in another cluster asks for changes."},
	{name: balancingSetting, value: "EQUAL_BALANCING", valid: oneOf("NO_BALANCING", "EQUAL_BALANCING"), used: true,
		description: "Whether the servers of a cluster share the databases whose writes they take evenly (EQUAL_BALANCING)."},
	{name: leaderTagSetting, valid: aText, used: true,
		description: "The tag of the servers that should take the writes of databases, before all others. " + leaderTagSetting + ".<database> counts for one database."},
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
