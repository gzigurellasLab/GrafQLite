package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/gzigurellasLab/GrafQLite/internal/boltserver"
	"github.com/gzigurellasLab/GrafQLite/internal/cypher"
	"github.com/gzigurellasLab/GrafQLite/internal/queryapi"
	"github.com/gzigurellasLab/GrafQLite/internal/webserver"
)

// serveHTTP answers HTTP requests, unless the settings forbid it: statements of
// the Query API, and questions about the cluster. It returns the servers that
// it has started.
func (o *serveOptions) serveHTTP(srv *boltserver.Server, bolt net.Addr, clustered bool) ([]*http.Server, error) {
	origin, originGiven := cypher.SettingAtStartup(cypher.AllowOriginSetting)
	aboutCluster := clustered && cypher.SettingHas(cypher.HTTPModulesSetting, cypher.ClusterModule)
	handler := http.Handler(queryapi.New(queryapi.Config{
		Connect: srv.Connect, Idle: cypher.QueryAPIIdleTimeout(), OlderIdle: cypher.OlderAPIIdleTimeout(), BoltAddress: boltAddress(bolt), InCluster: aboutCluster,
		AllowOrigin:     origin,
		WithoutQueryAPI: !cypher.SettingHas(cypher.HTTPModulesSetting, cypher.QueryAPIModule),
		WithoutOlderAPI: !cypher.SettingHas(cypher.HTTPModulesSetting, cypher.OlderAPIModule),
		Forwarding: queryapi.Forwarding{
			Enabled: isTrue(cypher.ForwardedSetting), PrivateHosts: isTrue(cypher.ForwardedPrivateSetting),
			Hosts: cypher.SettingList(cypher.ForwardedHostsSetting), Proxies: cypher.SettingList(cypher.ForwardedProxiesSetting),
		},
	}))
	if aboutCluster {
		mux := http.NewServeMux()
		mux.Handle("/", handler)
		mux.Handle("/dbms/cluster/", srv.ClusterStatusHandler())
		mux.Handle("/db/{database}/cluster/", srv.ClusterStatusHandler())
		handler = mux
	}
	if !o.login {
		origins := http.NewCrossOriginProtection()
		if originGiven && origin != "*" {
			if err := origins.AddTrustedOrigin(origin); err != nil {
				return nil, fmt.Errorf("%s: %w", cypher.AllowOriginSetting, err)
			}
		}
		handler = webserver.RefuseOtherSites("a server without users", handler, origins, queryapi.Forbid)
	}
	handler = srv.LogRequests(handler)
	var servers []*http.Server
	_, asked := cypher.SettingAtStartup(cypher.HTTPSetting)
	// Who encrypts Bolt with the options may not expect passwords in the clear
	// at another port.
	if isTrue(cypher.HTTPSetting) && (asked || clustered || o.certFile == "") {
		server, err := o.listenHTTP("http", handler, nil, asked || clustered)
		if err != nil {
			return nil, err
		}
		if server != nil {
			servers = append(servers, server)
		}
	}
	if !isTrue(cypher.HTTPSSetting) {
		return servers, nil
	}
	policy := clusterPolicyOfSettings("https")
	if policy == nil {
		return nil, fmt.Errorf("%s needs %senabled=true", cypher.HTTPSSetting, cypher.PolicySettings("https"))
	}
	encryption, reload, err := policy.open()
	if err != nil {
		return nil, fmt.Errorf("the policy for HTTPS: %w", err)
	}
	o.reloads = append(o.reloads, reload)
	srv.SetTLSReloader(o.reload)
	server, err := o.listenHTTP("https", handler, encryption, true)
	if err != nil {
		return nil, err
	}
	return append(servers, server), nil
}

// listenHTTP starts a server for http or https. If nobody has asked for it, a
// server that cannot have the address does without it.
func (o *serveOptions) listenHTTP(scheme string, handler http.Handler, encryption *tls.Config, asked bool) (*http.Server, error) {
	setting, port := cypher.HTTPListenSetting, "7474"
	if encryption != nil {
		setting, port = cypher.HTTPSListenSetting, "7473"
	}
	where := net.JoinHostPort(o.listen, port)
	if _, given := cypher.SettingAtStartup(setting); given {
		where, asked = address(setting, cypher.DefaultListenSetting, port), true
	}
	if open, err := openToOthers([]string{where}, o.login); err != nil {
		return nil, err
	} else if open != "" {
		return nil, fmt.Errorf("refusing unauthenticated non-loopback HTTP bind %q; configure --user/--password (and TLS for untrusted networks)", open)
	}
	listener, err := net.Listen("tcp", where)
	if err != nil {
		if asked {
			return nil, fmt.Errorf("%s: %w", setting, err)
		}
		fmt.Fprintf(os.Stderr, "gql: no HTTP at %s, which another program may use (see the setting %s): %v\n", where, setting, err)
		return nil, nil
	}
	if header, _ := cypher.SettingAtStartup(cypher.StrictTransportSetting); encryption != nil && header != "" {
		handler = strictTransport(header, handler)
	}
	versions := new(http.Protocols)
	versions.SetHTTP1(cypher.SettingHas(cypher.HTTPTransportsSetting, cypher.HTTP1))
	versions.SetHTTP2(cypher.SettingHas(cypher.HTTPTransportsSetting, cypher.HTTP2))
	versions.SetUnencryptedHTTP2(versions.HTTP2())
	server := &http.Server{Handler: handler, TLSConfig: encryption, Protocols: versions, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	fmt.Printf("Query API listening on %s://%s\n", scheme, listener.Addr())
	go func() {
		serve := server.Serve
		if encryption != nil {
			serve = func(listener net.Listener) error { return server.ServeTLS(listener, "", "") }
		}
		if err := serve(listener); !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "gql: requests over %s: %v\n", scheme, err)
		}
	}()
	return server, nil
}

// strictTransport tells browsers not to use HTTP for this server.
func strictTransport(header string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Strict-Transport-Security", header)
		next.ServeHTTP(w, r)
	})
}

// boltAddress returns where the settings say that drivers reach the server. The
// host is empty if they say nothing.
func boltAddress(listener net.Addr) string {
	_, port, _ := net.SplitHostPort(listener.String())
	_, given := cypher.SettingAtStartup(cypher.BoltAdvertisedSetting)
	if _, hostGiven := cypher.SettingAtStartup(cypher.DefaultAdvertisedSetting); given || hostGiven {
		return address(cypher.BoltAdvertisedSetting, cypher.DefaultAdvertisedSetting, port)
	}
	return ":" + port
}

// stopHTTP lets the servers take no more requests. The function that it returns
// waits for the answers to the last ones, whose transactions have ended.
func stopHTTP(servers []*http.Server) func() {
	ctx, cancel := context.WithCancel(context.Background())
	var stopping sync.WaitGroup
	for _, server := range servers {
		stopping.Go(func() {
			_ = server.Shutdown(ctx)
			_ = server.Close()
		})
	}
	return func() {
		defer time.AfterFunc(2*time.Second, cancel).Stop()
		stopping.Wait()
		cancel()
	}
}
