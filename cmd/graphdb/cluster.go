package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cluster"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/db"
)

// inCluster tells whether the settings say how to find other servers.
func inCluster() bool {
	return inKubernetes() || len(cypher.SettingList(cypher.ClusterEndpointsSetting)) != 0
}

func inKubernetes() bool {
	kind, _ := cypher.SettingAtStartup(cypher.ClusterResolverSetting)
	return strings.EqualFold(kind, "K8S")
}

// openRoot opens the databases in a directory. With the settings of a cluster,
// it returns this server as a part of it too.
func openRoot(root string, options *serveOptions) (*db.Manager, *cluster.Node, error) {
	if !inCluster() {
		m, err := db.OpenManager(root)
		return m, nil, err
	}
	config, err := clusterConfig(root, options)
	if err != nil {
		return nil, nil, err
	}
	node, err := cluster.Open(config)
	if err != nil {
		return nil, nil, err
	}
	return node.Manager(), node, nil
}

func clusterConfig(root string, options *serveOptions) (cluster.Config, error) {
	text := func(name string) string {
		value, _ := cypher.SettingAtStartup(name)
		return value
	}
	number := func(name string) int {
		value, _ := strconv.Atoi(text(name)) // it was checked at the start
		return value
	}
	config := cluster.Config{
		Root:               root,
		Version:            serverVersion,
		BoltAddress:        address(cypher.BoltAdvertisedSetting, cypher.DefaultAdvertisedSetting, options.port),
		ClusterAddress:     address(cypher.ClusterAdvertisedSetting, cypher.DefaultAdvertisedSetting, "6000"),
		RaftAddress:        address(cypher.RaftAdvertisedSetting, cypher.DefaultAdvertisedSetting, "7000"),
		Primary:            strings.EqualFold(text(cypher.ClusterSystemModeSetting), "PRIMARY"),
		MinimumPrimaries:   number(cypher.ClusterMinimumSetting),
		DefaultPrimaries:   number(cypher.InitialPrimariesSetting),
		DefaultSecondaries: number(cypher.InitialSecondariesSetting),
		EnableServers:      strings.EqualFold(text(cypher.InitialEnableServersSetting), "true"),
		BalanceLeaders:     true,
		ServerOptions:      map[string]any{"modeConstraint": text(cypher.InitialModeSetting)},
		Endpoints: func(ctx context.Context) ([]string, error) {
			return findServers(ctx, net.DefaultResolver, strings.ToUpper(text(cypher.ClusterResolverSetting)), cypher.SettingList(cypher.ClusterEndpointsSetting))
		},
	}
	if _, given := cypher.SettingAtStartup(cypher.ClusterMinimumSetting); !given && knowsOnlyItself(config.ClusterAddress) {
		config.MinimumPrimaries = 1 // it will never find others
	}
	for option, setting := range map[string]string{
		"tags": cypher.InitialTagsSetting, "allowedDatabases": cypher.InitialAllowedDatabasesSetting, "deniedDatabases": cypher.InitialDeniedDatabasesSetting,
	} {
		if values := cypher.SettingList(setting); len(values) != 0 {
			list := make([]any, len(values))
			for i, value := range values {
				list[i] = value
			}
			config.ServerOptions[option] = list
		}
	}
	if inKubernetes() {
		config.Endpoints = kubernetesOfSettings().findServers
	}
	if strings.EqualFold(text(cypher.RoutingSetting), "true") {
		config.RoutingAddress = address(cypher.RoutingAdvertisedSetting, cypher.DefaultAdvertisedSetting, "7688")
	}
	if isTrue(cypher.HTTPSetting) {
		config.HTTPAddress = address(cypher.HTTPAdvertisedSetting, cypher.DefaultAdvertisedSetting, "7474")
	}
	if isTrue(cypher.HTTPSSetting) {
		config.HTTPSAddress = address(cypher.HTTPSAdvertisedSetting, cypher.DefaultAdvertisedSetting, "7473")
	}
	var err error
	policy := clusterPolicyOfSettings("cluster")
	if policy != nil {
		var reload func() error
		if config.TLS, reload, err = policy.open(); err != nil {
			return config, fmt.Errorf("the policy for encryption in the cluster: %w", err)
		}
		options.reloads = append(options.reloads, reload)
		options.clusterTLS = config.TLS
	}
	if config.ClusterListener, err = net.Listen("tcp", address(cypher.ClusterListenSetting, cypher.DefaultListenSetting, "6000")); err != nil {
		return config, err
	}
	if config.RaftListener, err = net.Listen("tcp", address(cypher.RaftListenSetting, cypher.DefaultListenSetting, "7000")); err != nil {
		_ = config.ClusterListener.Close()
		return config, err
	}
	host, _, _ := net.SplitHostPort(config.ClusterListener.Addr().String())
	if ip := net.ParseIP(host); policy == nil && ip != nil && !ip.IsLoopback() {
		fmt.Fprintln(os.Stderr, "gql: the connections between the servers of the cluster are not encrypted, and whoever reaches the cluster ports can read and change all databases")
	}
	return config, nil
}

// knowsOnlyItself tells whether a server is the only one in its list. Neo4j
// describes this for a cluster with a single server that writes.
func knowsOnlyItself(own string) bool {
	kind, _ := cypher.SettingAtStartup(cypher.ClusterResolverSetting)
	endpoints := cypher.SettingList(cypher.ClusterEndpointsSetting)
	if !strings.EqualFold(kind, "LIST") || len(endpoints) != 1 {
		return false
	}
	host, port, _ := cypher.SplitAddress(endpoints[0], "localhost", "6000")
	return net.JoinHostPort(host, port) == own
}

// serveRelays lets the servers of the cluster pass transactions to each other,
// unless the settings forbid it.
func serveRelays(srv *boltserver.Server, options *serveOptions) error {
	if enabled, _ := cypher.SettingAtStartup(cypher.RoutingSetting); !strings.EqualFold(enabled, "true") {
		return nil
	}
	listener, err := net.Listen("tcp", address(cypher.RoutingListenSetting, cypher.DefaultListenSetting, "7688"))
	if err != nil {
		return err
	}
	if options.clusterTLS != nil {
		listener = tls.NewListener(listener, options.clusterTLS)
	}
	srv.RelayTo(options.clusterTLS, cypher.RoutingTimeout())
	go func() {
		if err := srv.ServeRelays(listener); err != nil {
			fmt.Fprintln(os.Stderr, "gql: transactions of other servers:", err)
		}
	}()
	return nil
}

// serveStatus answers HTTP requests about the cluster, unless the settings
// forbid it.
func serveStatus(srv *boltserver.Server, options *serveOptions) error {
	if isTrue(cypher.HTTPSetting) {
		if err := serveStatusAt(srv, cypher.HTTPSetting, cypher.HTTPListenSetting, "7474", nil); err != nil {
			return err
		}
	}
	if !isTrue(cypher.HTTPSSetting) {
		return nil
	}
	policy := clusterPolicyOfSettings("https")
	if policy == nil {
		return fmt.Errorf("%s needs %senabled=true", cypher.HTTPSSetting, cypher.PolicySettings("https"))
	}
	encryption, reload, err := policy.open()
	if err != nil {
		return fmt.Errorf("the policy for HTTPS: %w", err)
	}
	options.reloads = append(options.reloads, reload)
	srv.SetTLSReloader(options.reload)
	return serveStatusAt(srv, cypher.HTTPSSetting, cypher.HTTPSListenSetting, "7473", encryption)
}

func isTrue(setting string) bool {
	value, _ := cypher.SettingAtStartup(setting)
	return strings.EqualFold(value, "true")
}

func serveStatusAt(srv *boltserver.Server, enabled, listen, port string, encryption *tls.Config) error {
	listener, err := net.Listen("tcp", address(listen, cypher.DefaultListenSetting, port))
	if err != nil {
		return fmt.Errorf("requests about the cluster (see the settings %s and %s): %w", enabled, listen, err)
	}
	if encryption != nil {
		listener = tls.NewListener(listener, encryption)
	}
	status := &http.Server{Handler: srv.ClusterStatusHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := status.Serve(listener); err != nil {
			fmt.Fprintln(os.Stderr, "gql: requests about the cluster:", err)
		}
	}()
	return nil
}

// address returns an address from the settings. Another setting has the host if
// it names none.
func address(setting, hostSetting, defaultPort string) string {
	value, given := cypher.SettingAtStartup(setting)
	host, _ := cypher.SettingAtStartup(hostSetting)
	if !given && strings.HasPrefix(value, ":") {
		return net.JoinHostPort(host, defaultPort)
	}
	host, port, _ := cypher.SplitAddress(value, host, defaultPort)
	return net.JoinHostPort(host, port)
}

// resolver is the part of net.Resolver that finds the servers of a cluster.
type resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
}

// findServers returns the cluster addresses that the endpoints stand for. See
// dbms.cluster.discovery.resolver_type.
func findServers(ctx context.Context, names resolver, kind string, endpoints []string) ([]string, error) {
	var found []string
	for _, endpoint := range endpoints {
		host, port, _ := cypher.SplitAddress(endpoint, "localhost", "6000")
		switch kind {
		case "DNS":
			hosts, err := names.LookupHost(ctx, host)
			if err != nil {
				return nil, err
			}
			for _, one := range hosts {
				found = append(found, net.JoinHostPort(one, port))
			}
		case "SRV":
			_, records, err := names.LookupSRV(ctx, "", "", host)
			if err != nil {
				return nil, err
			}
			for _, record := range records {
				found = append(found, net.JoinHostPort(strings.TrimSuffix(record.Target, "."), strconv.Itoa(int(record.Port))))
			}
		default:
			found = append(found, net.JoinHostPort(host, port))
		}
	}
	slices.Sort(found)
	return slices.Compact(found), nil
}
